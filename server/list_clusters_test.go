package server

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/netapp/ontap-mcp/assert"
	"github.com/netapp/ontap-mcp/config"
	"github.com/netapp/ontap-mcp/ontap"
	"github.com/netapp/ontap-mcp/rest"
)

const listCDOT = `{"name":"c1","uuid":"u1","version":{"full":"NetApp Release 9.16.1","generation":9,"major":16,"minor":1},"san_optimized":false,"disaggregated":false}`

// countingHandler counts every request it serves.
type countingHandler struct {
	n atomic.Int32
	h http.HandlerFunc
}

func (c *countingHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.n.Add(1)
	c.h(w, r)
}

func counting(h http.HandlerFunc) *countingHandler {
	return &countingHandler{h: h}
}

// hang never responds. It returns once the client gives up, so httptest can close cleanly.
func hang(_ http.ResponseWriter, r *http.Request) {
	<-r.Context().Done()
}

func unauthorizedEmpty(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusUnauthorized)
}

func clusterOK(resp string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/cluster" {
			_, _ = io.WriteString(w, resp)
			return
		}
		_, _ = io.WriteString(w, `{"num_records":0,"records":[]}`)
	}
}

// phasedHandler serves with before until flip is called, then with after.
type phasedHandler struct {
	flipped       atomic.Bool
	before, after http.Handler
}

func (p *phasedHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if p.flipped.Load() {
		p.after.ServeHTTP(w, r)
		return
	}
	p.before.ServeHTTP(w, r)
}

func (p *phasedHandler) flip() { p.flipped.Store(true) }

func listLimits(deadline time.Duration, concurrency int) func(*App) {
	return func(a *App) {
		a.listDeadline = deadline
		a.listConcurrency = concurrency
	}
}

func TestListClustersReportsErrorsWithinDeadline(t *testing.T) {
	handlers := map[string]http.Handler{
		"alpha": http.HandlerFunc(hang),
		"beta":  http.HandlerFunc(unauthorizedEmpty),
		"gamma": clusterOK(listCDOT),
	}
	cs, _ := newHandlerSession(t, "multiplex", handlers, sessionOptions{app: listLimits(300*time.Millisecond, 2)})

	text, isErr := callTool(t, cs, "list_registered_clusters", map[string]any{})

	assert.False(t, isErr)
	assert.Equal(t, text, `[{"name":"alpha","ontap_version":"","model":"","error":"timeout"},`+
		`{"name":"beta","ontap_version":"","model":"","error":"HTTP 401"},`+
		`{"name":"gamma","ontap_version":"9.16","model":"cdot"}]`)
}

func TestListClustersCachesProbeFailures(t *testing.T) {
	dead := counting(hang)
	denied := counting(unauthorizedEmpty)
	cs, _ := newHandlerSession(t, "multiplex", map[string]http.Handler{"dead": dead, "denied": denied},
		sessionOptions{app: listLimits(200*time.Millisecond, 2)})

	want := `[{"name":"dead","ontap_version":"","model":"","error":"timeout"},` +
		`{"name":"denied","ontap_version":"","model":"","error":"HTTP 401"}]`
	for range 2 {
		text, isErr := callTool(t, cs, "list_registered_clusters", map[string]any{})
		assert.False(t, isErr)
		assert.Equal(t, text, want)
	}
	assert.Equal(t, dead.n.Load(), int32(1))
	assert.Equal(t, denied.n.Load(), int32(1))
}

func TestListClustersNotCheckedWhenNoSlot(t *testing.T) {
	a, b, c := counting(hang), counting(hang), counting(hang)
	cs, app := newHandlerSession(t, "multiplex", map[string]http.Handler{"a": a, "b": b, "c": c},
		sessionOptions{app: listLimits(300*time.Millisecond, 1)})

	// One slot: a holds it until the deadline, so b and c never start.
	text, isErr := callTool(t, cs, "list_registered_clusters", map[string]any{})
	assert.False(t, isErr)
	assert.Equal(t, text, `[{"name":"a","ontap_version":"","model":"","error":"timeout"},`+
		`{"name":"b","ontap_version":"","model":"","error":"not checked: deadline reached"},`+
		`{"name":"c","ontap_version":"","model":"","error":"not checked: deadline reached"}]`)
	assert.Equal(t, a.n.Load(), int32(1))
	assert.Equal(t, b.n.Load(), int32(0))
	assert.Equal(t, c.n.Load(), int32(0))

	_, cachedA := app.probeFailures.Load("a")
	_, cachedB := app.probeFailures.Load("b")
	_, cachedC := app.probeFailures.Load("c")
	assert.True(t, cachedA)
	assert.False(t, cachedB)
	assert.False(t, cachedC)
}

func TestListClustersFailureDoesNotAffectOtherTools(t *testing.T) {
	fake := &fakeONTAP{t: t, cluster: contractCluster, captures: &captures{values: map[string]any{}}, script: []exchange{
		getCluster(afxClusterResp),
		{method: http.MethodPost, path: "/api/storage/volumes", status: http.StatusAccepted, resp: jobAccepted,
			body: `{"svm":{"name":"marketing"},"name":"docs","size":52428800}`},
		jobSuccess,
	}}
	t.Cleanup(fake.assertDone)
	h := &phasedHandler{before: http.HandlerFunc(unauthorizedEmpty), after: fake}
	cs, _ := newHandlerSession(t, "multiplex", map[string]http.Handler{contractCluster: h},
		sessionOptions{app: listLimits(time.Second, 2)})

	text, _ := callTool(t, cs, "list_registered_clusters", map[string]any{})
	assert.Contains(t, text, `"error":"HTTP 401"`)

	// The cached list failure must not stop create_volume from looking up the model itself.
	// AFX volumes omit aggregates; a CDOT fallback would fail because no aggregate is given.
	h.flip()
	text, isErr := callTool(t, cs, "create_volume", map[string]any{"cluster_name": contractCluster, "svm_name": "marketing",
		"volume_name": "docs", "size": "50MB"})
	assert.False(t, isErr)
	assert.Contains(t, text, "Volume created successfully")

	// The lookup create_volume cached now wins over the list failure. The fake's script rules out a new probe.
	text, _ = callTool(t, cs, "list_registered_clusters", map[string]any{})
	assert.Equal(t, text, `[{"name":"`+contractCluster+`","ontap_version":"9.17","model":"afx"}]`)
}

func TestListClustersReusesClient(t *testing.T) {
	var clusterGETs atomic.Int32
	ok := clusterOK(listCDOT)
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/cluster" && r.URL.Query().Get("fields") == "*" {
			clusterGETs.Add(1)
		}
		ok(w, r)
	})
	cs, app := newHandlerSession(t, "multiplex", map[string]http.Handler{"gamma": h}, sessionOptions{})

	callTool(t, cs, "list_registered_clusters", map[string]any{})
	assert.Equal(t, clusterGETs.Load(), int32(1))

	app.versionCache.Delete("gamma")
	callTool(t, cs, "list_registered_clusters", map[string]any{})
	_, isErr := callTool(t, cs, "ontap_get", map[string]any{"cluster_name": "gamma", "path": "/storage/volumes"})
	assert.False(t, isErr)
	assert.Equal(t, clusterGETs.Load(), int32(2))

	c1, err := app.getClient("gamma")
	assert.Nil(t, err)
	c2, err := app.getClient("GAMMA")
	assert.Nil(t, err)
	assert.True(t, c1 == c2)
}

func TestListClustersCredentialsErrorsDoNotLeak(t *testing.T) {
	const secret = "hunter2-do-not-leak"
	script := filepath.Join(t.TempDir(), "creds.sh")
	//nolint:gosec // G306: the script must be executable
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho \"password: "+secret+"\" >&2\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}

	var logs bytes.Buffer
	cluster := counting(clusterOK(listCDOT))
	cs, _ := newHandlerSession(t, "multiplex", map[string]http.Handler{"gamma": cluster}, sessionOptions{
		poller: func(p *config.Poller) {
			p.Password = ""
			p.CredentialsScript = config.CredentialsScript{Path: script}
		},
		logger: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		app:    listLimits(2*time.Second, 2),
	})

	text, _ := callTool(t, cs, "list_registered_clusters", map[string]any{})
	assert.Equal(t, text, `[{"name":"gamma","ontap_version":"","model":"","error":"credentials: script failed: exit status 1"}]`)

	text, isErr := callTool(t, cs, "ontap_get", map[string]any{"cluster_name": "gamma", "path": "/storage/volumes"})
	assert.True(t, isErr)
	assert.Contains(t, text, "credentials: script failed: exit status 1")
	assert.False(t, strings.Contains(text, secret))
	assert.False(t, strings.Contains(logs.String(), secret))
	assert.Equal(t, cluster.n.Load(), int32(0))
}

func TestShortReason(t *testing.T) {
	get := func(err error) error { return &url.Error{Op: "Get", URL: "https://c1/api/cluster", Err: err} }
	dial := func(err error) error { return get(&net.OpError{Op: "dial", Net: "tcp", Err: err}) }
	tests := []struct {
		name string
		err  error
		want string
	}{
		{"credentials", fmt.Errorf("%w: script failed: exit status 1", rest.ErrCredentials), "credentials: script failed: exit status 1"},
		{"ontap status", fmt.Errorf("wrapped: %w", ontap.ClusterError{StatusCode: http.StatusForbidden}), "HTTP 403"},
		{"context deadline", get(context.DeadlineExceeded), "timeout"},
		{"net timeout", dial(os.ErrDeadlineExceeded), "timeout"},
		{"unknown authority", get(&tls.CertificateVerificationError{Err: x509.UnknownAuthorityError{}}), "TLS: certificate not trusted"},
		{"hostname mismatch", get(&tls.CertificateVerificationError{Err: x509.HostnameError{Host: "c1"}}), "TLS: certificate not trusted"},
		{"refused", dial(os.NewSyscallError("connect", syscall.ECONNREFUSED)), "unreachable"},
		{"no route", dial(os.NewSyscallError("connect", syscall.EHOSTUNREACH)), "unreachable"},
		{"dns", dial(&net.DNSError{Err: "no such host", Name: "c1", IsNotFound: true}), "unreachable"},
		{"anything else", errors.New("decode failed near password=hunter2"), "error (see server log)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, shortReason(tt.err), tt.want)
		})
	}
}

func TestProbeFailedCaching(t *testing.T) {
	live := context.Background()
	expired, cancelExpired := context.WithDeadline(live, time.Now().Add(-time.Second))
	defer cancelExpired()
	cancelled, cancel := context.WithCancel(live)
	cancel()
	longAgo := time.Now().Add(-time.Minute)

	tests := []struct {
		name         string
		caller, list context.Context
		start        time.Time
		err          error
		want         string
		cached       bool
	}{
		{"real error", live, live, time.Now(), ontap.ClusterError{StatusCode: http.StatusUnauthorized}, "HTTP 401", true},
		{"deadline after a fair chance", live, expired, longAgo, context.DeadlineExceeded, "timeout", true},
		{"deadline after a late start", live, expired, time.Now(), context.DeadlineExceeded, notCheckedReason, false},
		{"caller cancelled", cancelled, cancelled, longAgo, context.Canceled, notCheckedReason, false},
		{"real error just as a late start hits the deadline", live, expired, time.Now(), ontap.ClusterError{StatusCode: http.StatusUnauthorized}, "HTTP 401", true},
		{"script stopped by the deadline after a fair chance", live, expired, longAgo, fmt.Errorf("%w: script stopped: %w", rest.ErrCredentials, context.DeadlineExceeded), "timeout", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := &App{logger: slog.New(slog.DiscardHandler), listDeadline: 10 * time.Second}
			assert.Equal(t, a.probeFailed(tt.caller, tt.list, "c1", tt.start, tt.err), tt.want)
			_, cached := a.probeFailures.Load("c1")
			assert.Equal(t, cached, tt.cached)
		})
	}
}
