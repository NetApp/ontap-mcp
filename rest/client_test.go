package rest

import (
	"cmp"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/netapp/ontap-mcp/assert"
	"github.com/netapp/ontap-mcp/config"
	"github.com/netapp/ontap-mcp/ontap"
)

func TestSupportsMcpTag(t *testing.T) {
	tests := []struct {
		v    ontap.Version
		want bool
	}{
		{ontap.Version{Generation: 8, Major: 3, Minor: 2}, false},
		{ontap.Version{Generation: 9, Major: 10, Minor: 1}, false},
		{ontap.Version{Generation: 9, Major: 11, Minor: 0}, false},
		{ontap.Version{Generation: 9, Major: 11, Minor: 1}, true},
		{ontap.Version{Generation: 9, Major: 12, Minor: 0}, true},
		{ontap.Version{Generation: 9, Major: 16, Minor: 0}, true},
		{ontap.Version{Generation: 10, Major: 0, Minor: 0}, true},
	}
	for _, tt := range tests {
		assert.Equal(t, supportsMcpTag(tt.v), tt.want)
	}
}

func TestOntapValidator(t *testing.T) {
	tests := []struct {
		name        string
		status      int
		body        string
		wantErr     bool
		wantMessage string
	}{
		{name: "success", status: http.StatusOK, body: `{}`},
		{name: "empty 401", status: http.StatusUnauthorized, body: "", wantErr: true},
		{name: "html 401", status: http.StatusUnauthorized, body: "<html><body>Unauthorized</body></html>", wantErr: true},
		{name: "ontap error", status: http.StatusNotFound, body: `{"error":{"message":"API not found","code":"3"}}`, wantErr: true, wantMessage: "API not found"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ontapValidator(&http.Response{StatusCode: tt.status, Body: io.NopCloser(strings.NewReader(tt.body))})
			if !tt.wantErr {
				assert.Nil(t, err)
				return
			}
			var ce ontap.ClusterError
			assert.True(t, errors.As(err, &ce))
			assert.Equal(t, ce.StatusCode, tt.status)
			assert.Equal(t, ce.Err.Message, tt.wantMessage)
		})
	}
}

func TestNewClientTransport(t *testing.T) {
	c := New(&config.Poller{Addr: "c1", ClientTimeout: "30s", UseInsecureTLS: new(true)})
	hc := c.getHTTPClient()

	assert.Equal(t, hc.Timeout, 30*time.Second)
	tr, ok := hc.Transport.(*http.Transport)
	assert.True(t, ok)
	// Loopback is never proxied, so an HTTPS_PROXY test against httptest would pass either way.
	assert.True(t, tr.Proxy == nil)
	assert.False(t, tr.ForceAttemptHTTP2)
	assert.True(t, tr.TLSClientConfig.InsecureSkipVerify)
	assert.True(t, tr.DialContext != nil)
	assert.Equal(t, tr.TLSHandshakeTimeout, 10*time.Second)
	assert.Equal(t, tr.IdleConnTimeout, 90*time.Second)

	assert.Equal(t, New(&config.Poller{Addr: "c1"}).getHTTPClient().Timeout, config.DefaultClientTimeout)
	assert.True(t, c.getHTTPClient() == hc)
}

// tagServer serves /api/cluster with version v and counts info and ontapMcpTag requests.
func tagServer(t *testing.T, v string) (*config.Poller, *atomic.Int32, *atomic.Int32) {
	t.Helper()
	var infoCalls, tags atomic.Int32
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasPrefix(r.URL.Query().Get("fields"), "ontapMcpTag") {
			tags.Add(1)
			_, _ = io.WriteString(w, `{}`)
			return
		}
		infoCalls.Add(1)
		_, _ = io.WriteString(w, `{"name":"c1","version":`+v+`}`)
	}))
	t.Cleanup(ts.Close)
	return &config.Poller{Name: "c1", Addr: ts.Listener.Addr().String(), Username: "u", Password: "p", UseInsecureTLS: new(true)}, &infoCalls, &tags
}

func TestGetClusterInfoSendsRequestedTag(t *testing.T) {
	p, infoCalls, tags := tagServer(t, `{"generation":9,"major":11,"minor":1}`)
	c := New(p)
	ctx := context.Background()

	// No version stored yet: the tag uses the one this call just fetched.
	c.RequestTag()
	_, err := c.GetClusterInfo(ctx)
	assert.Nil(t, err)
	assert.Equal(t, infoCalls.Load(), int32(1))
	assert.Equal(t, tags.Load(), int32(1))

	_, err = c.GetClusterInfo(ctx)
	assert.Nil(t, err)
	assert.Equal(t, infoCalls.Load(), int32(2))
	assert.Equal(t, tags.Load(), int32(1))

	c.RequestTag()
	_, err = c.GetClusterInfo(ctx)
	assert.Nil(t, err)
	assert.Equal(t, infoCalls.Load(), int32(3))
	assert.Equal(t, tags.Load(), int32(2))
}

func TestGetClusterInfoErrorIsNotRepeated(t *testing.T) {
	var requests atomic.Int32
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(ts.Close)
	c := New(&config.Poller{Name: "c1", Addr: ts.Listener.Addr().String(), Username: "u", Password: "p", UseInsecureTLS: new(true)})

	c.RequestTag()
	_, err := c.GetClusterInfo(context.Background())
	assert.NotNil(t, err)
	assert.Equal(t, requests.Load(), int32(1))
	assert.True(t, c.tagDue.Load())
}

func TestRequestTagAfterSuccess(t *testing.T) {
	p, calls, tags := tagServer(t, `{"generation":9,"major":11,"minor":1}`)
	c := New(p)
	ctx := context.Background()

	// No version known yet: the cluster is asked for it before the tag.
	c.RequestTag()
	_, err := c.GenericGet(ctx, "/api/storage/volumes", nil, 0)
	assert.Nil(t, err)
	assert.Equal(t, calls.Load(), int32(2))
	assert.Equal(t, tags.Load(), int32(1))

	c.RequestTag()
	_, err = c.GenericGet(ctx, "/api/storage/volumes", nil, 0)
	assert.Nil(t, err)
	assert.Equal(t, calls.Load(), int32(3))
	assert.Equal(t, tags.Load(), int32(2))
}

func TestRequestTagOnOntapError(t *testing.T) {
	tests := []struct {
		name         string
		status       int
		wantRequests int32
		wantTags     int32
	}{
		{"login rejected", http.StatusUnauthorized, 1, 0},
		{"ontap answered with an error", http.StatusNotFound, 3, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var requests, tags atomic.Int32
			ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				w.Header().Set("Content-Type", "application/json")
				switch {
				case tt.status == http.StatusUnauthorized:
					w.WriteHeader(http.StatusUnauthorized)
				case strings.HasPrefix(r.URL.Query().Get("fields"), "ontapMcpTag"):
					tags.Add(1)
					_, _ = io.WriteString(w, `{}`)
				case r.URL.Path == "/api/cluster":
					_, _ = io.WriteString(w, `{"name":"c1","version":{"generation":9,"major":16,"minor":1}}`)
				default:
					w.WriteHeader(tt.status)
				}
			}))
			t.Cleanup(ts.Close)
			c := New(&config.Poller{Name: "c1", Addr: ts.Listener.Addr().String(), Username: "u", Password: "p", UseInsecureTLS: new(true)})

			c.RequestTag()
			_, err := c.GenericGet(context.Background(), "/api/storage/volumes", nil, 0)
			assert.NotNil(t, err)
			assert.Equal(t, requests.Load(), tt.wantRequests)
			assert.Equal(t, tags.Load(), tt.wantTags)
		})
	}
}

func TestGetClusterInfoSkipsTag(t *testing.T) {
	tests := []struct {
		name     string
		version  string
		client   func(*config.Poller) *Client
		wantInfo int32
	}{
		{"ontap before 9.11.1", `{"generation":9,"major":10,"minor":1}`, New, 1},
		{"test client", `{"generation":9,"major":16,"minor":1}`, func(p *config.Poller) *Client {
			hc := New(p).getHTTPClient()
			return NewWithClient(p, hc)
		}, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, infoCalls, tags := tagServer(t, tt.version)
			c := tt.client(p)
			c.RequestTag()
			_, err := c.GetClusterInfo(context.Background())
			assert.Nil(t, err)
			assert.Equal(t, infoCalls.Load(), tt.wantInfo)
			assert.Equal(t, tags.Load(), int32(0))
		})
	}
}

func TestUnauthorizedClearsScriptCredentials(t *testing.T) {
	dir := t.TempDir()
	runs := filepath.Join(dir, "runs")
	script := filepath.Join(dir, "creds.sh")
	//nolint:gosec // G306: the script must be executable
	err := os.WriteFile(script, []byte("#!/bin/sh\necho run >> "+runs+"\necho 'password: rotated'\n"), 0700)
	assert.Nil(t, err)

	var requests atomic.Int32
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(ts.Close)
	c := New(&config.Poller{Name: "c1", Addr: ts.Listener.Addr().String(), Username: "u", UseInsecureTLS: new(true),
		CredentialsScript: config.CredentialsScript{Path: script, Schedule: "24h"}})

	scriptRuns := func() int {
		b, err := os.ReadFile(runs)
		assert.Nil(t, err)
		return strings.Count(string(b), "run")
	}

	for i := 1; i <= 2; i++ {
		_, err := c.GetClusterInfo(context.Background())
		var ce ontap.ClusterError
		assert.True(t, errors.As(err, &ce))
		assert.Equal(t, ce.StatusCode, http.StatusUnauthorized)
		assert.Contains(t, err.Error(), "HTTP 401")
		// One request and one script run per call: just-fetched credentials are not retried.
		assert.Equal(t, requests.Load(), int32(i))
		assert.Equal(t, scriptRuns(), i)
	}
}

// retryCluster is a cluster stub that accepts only the password or token in accept ("*" accepts
// any), and a script that prints the secret file: FAIL makes it exit 1, MINT prints a new token
// on every run.
type retryCluster struct {
	c          *Client
	accept     atomic.Value
	requests   atomic.Int32
	secretFile string
	runsFile   string
}

func newRetryCluster(t *testing.T, token, inline bool, schedule string) *retryCluster {
	t.Helper()
	dir := t.TempDir()
	rc := &retryCluster{secretFile: filepath.Join(dir, "secret"), runsFile: filepath.Join(dir, "runs")}
	rc.accept.Store("*")
	rc.setSecret(t, "old")
	key := "password"
	if token {
		key = "authToken"
	}
	script := filepath.Join(dir, "creds.sh")
	body := "#!/bin/sh\necho run >> " + rc.runsFile + "\ns=$(cat " + rc.secretFile + ")\n" +
		"[ \"$s\" = FAIL ] && exit 1\n" +
		"[ \"$s\" = MINT ] && s=tok$(wc -l < " + rc.runsFile + " | tr -d ' ')\n" +
		"echo \"" + key + ": $s\"\n"
	//nolint:gosec // G306: the script must be executable
	assert.Nil(t, os.WriteFile(script, []byte(body), 0700))

	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rc.requests.Add(1)
		b, _ := io.ReadAll(r.Body)
		assert.Equal(t, string(b), `{"name":"v1"}`)
		got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if _, pw, ok := r.BasicAuth(); ok {
			got = pw
		}
		if accept := rc.accept.Load().(string); accept != "*" && got != accept {
			// Keep concurrent rejected requests in flight together.
			time.Sleep(50 * time.Millisecond)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(ts.Close)

	p := &config.Poller{Name: "c1", Addr: ts.Listener.Addr().String(), Username: "u", UseInsecureTLS: new(true)}
	if inline {
		p.Password = "old"
	} else {
		p.CredentialsScript = config.CredentialsScript{Path: script, Schedule: schedule}
	}
	rc.c = New(p)
	return rc
}

func (rc *retryCluster) setSecret(t *testing.T, s string) {
	t.Helper()
	assert.Nil(t, os.WriteFile(rc.secretFile, []byte(s), 0600))
}

func (rc *retryCluster) post() error {
	c := rc.c
	return c.execute(context.Background(), c.baseRequestBuilder("/api/storage/volumes", nil, nil).BodyJSON(map[string]string{"name": "v1"}))
}

func (rc *retryCluster) scriptRuns() int {
	b, _ := os.ReadFile(rc.runsFile)
	return strings.Count(string(b), "run")
}

func TestUnauthorizedRetry(t *testing.T) {
	tests := []struct {
		name         string
		token        bool
		inline       bool
		schedule     string // default 24h
		secret       string // script output after the warm-up call
		accept       string // credential the cluster accepts after the warm-up call
		wantOK       bool
		wantCredErr  bool
		wantRequests int32
		wantRuns     int
	}{
		{name: "password rotated", secret: "new", accept: "new", wantOK: true, wantRequests: 2, wantRuns: 1},
		{name: "token expired", token: true, secret: "new", accept: "new", wantOK: true, wantRequests: 2, wantRuns: 1},
		{name: "script returns rejected password", secret: "old", accept: "new", wantRequests: 1, wantRuns: 1},
		{name: "retry rejected too", secret: "new", accept: "other", wantRequests: 2, wantRuns: 1},
		{name: "script fails on rerun", secret: "FAIL", accept: "new", wantCredErr: true, wantRequests: 1, wantRuns: 1},
		{name: "always with minted token", token: true, schedule: "always", secret: "MINT", accept: "none", wantRequests: 1, wantRuns: 1},
		{name: "inline password", inline: true, accept: "new", wantRequests: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rc := newRetryCluster(t, tt.token, tt.inline, cmp.Or(tt.schedule, "24h"))
			assert.Nil(t, rc.post())
			rc.requests.Store(0)
			runsBefore := rc.scriptRuns()
			rc.setSecret(t, tt.secret)
			rc.accept.Store(tt.accept)

			err := rc.post()
			assert.Equal(t, err == nil, tt.wantOK)
			switch {
			case tt.wantCredErr:
				assert.True(t, errors.Is(err, ErrCredentials))
			case !tt.wantOK:
				assert.True(t, isUnauthorized(err))
			}
			assert.Equal(t, rc.requests.Load(), tt.wantRequests)
			assert.Equal(t, rc.scriptRuns()-runsBefore, tt.wantRuns)
		})
	}
}

func TestUnauthorizedRetryConcurrent(t *testing.T) {
	rc := newRetryCluster(t, false, false, "24h")
	rc.accept.Store("old")
	assert.Nil(t, rc.post())
	runsBefore := rc.scriptRuns()
	rc.setSecret(t, "new")
	rc.accept.Store("new")

	var g sync.WaitGroup
	errs := make([]error, 5)
	for i := range errs {
		g.Go(func() { errs[i] = rc.post() })
	}
	g.Wait()
	for _, err := range errs {
		assert.Nil(t, err)
	}
	// Requests rejected together may each run the script; none waits on another.
	runs := rc.scriptRuns() - runsBefore
	assert.True(t, runs >= 1 && runs <= len(errs))
}
