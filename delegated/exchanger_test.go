package delegated

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/netapp/ontap-mcp/config"
)

type idpStub struct {
	srv   *httptest.Server
	hits  atomic.Int32
	mu    sync.Mutex
	forms []url.Values
	auth  []string
	reply func(f url.Values) (int, string)
}

func newIDPStub(t *testing.T, reply func(f url.Values) (int, string)) *idpStub {
	t.Helper()
	s := &idpStub{reply: reply}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.hits.Add(1)
		_ = r.ParseForm()
		s.mu.Lock()
		s.forms = append(s.forms, r.PostForm)
		s.auth = append(s.auth, r.Header.Get("Authorization"))
		s.mu.Unlock()
		code, body := s.reply(r.PostForm)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *idpStub) form(i int) url.Values {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.forms[i]
}

func (s *idpStub) firstAuthHeader() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.auth[0]
}

func okReply(token string) func(url.Values) (int, string) {
	return func(url.Values) (int, string) {
		return 200, `{"access_token":"` + token + `","token_type":"Bearer","expires_in":120}`
	}
}

func newTestExchanger(t *testing.T, idp *idpStub, cfg config.TokenExchange) *Exchanger { //nolint:unparam
	t.Helper()
	if cfg.ClientID == "" {
		cfg.ClientID = "mcp"
	}
	if cfg.ClientSecret == "" && cfg.ClientSecretFile == "" {
		cfg.ClientSecret = "s3cret"
	}
	cfg.TokenEndpoint = idp.srv.URL
	e, err := NewExchanger(&cfg, "", idp.srv.Client(), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("NewExchanger: %v", err)
	}
	return e
}

func userCtx(token string, exp time.Time) context.Context {
	return WithIdentity(context.Background(), Identity{Token: token, Subject: "sub-" + token, Expiry: exp})
}

func TestToken_RFC8693RequestAndBasicAuth(t *testing.T) {
	idp := newIDPStub(t, okReply("ontap-tok"))
	e := newTestExchanger(t, idp, config.TokenExchange{})

	tok, err := e.Token(userCtx("user-tok", time.Now().Add(time.Hour)), "api://ontap", "ontap.read")
	if err != nil || tok != "ontap-tok" {
		t.Fatalf("Token = %q, %v", tok, err)
	}
	f := idp.form(0)
	want := map[string]string{
		"grant_type":           grantTokenExchange,
		"subject_token":        "user-tok",
		"subject_token_type":   tokenTypeAccess,
		"requested_token_type": tokenTypeAccess,
		"audience":             "api://ontap",
		"scope":                "ontap.read",
	}
	for k, v := range want {
		if f.Get(k) != v {
			t.Errorf("form %s = %q, want %q", k, f.Get(k), v)
		}
	}
	if f.Has("client_secret") {
		t.Error("client_secret_basic must not send the secret in the form")
	}
	if !strings.HasPrefix(idp.firstAuthHeader(), "Basic ") {
		t.Errorf("Authorization = %q, want Basic", idp.firstAuthHeader())
	}
}

func TestToken_CachePerUserAndExpiry(t *testing.T) {
	idp := newIDPStub(t, func(f url.Values) (int, string) {
		return 200, `{"access_token":"ontap-` + f.Get("subject_token") + `","token_type":"Bearer","expires_in":"120"}`
	})
	e := newTestExchanger(t, idp, config.TokenExchange{})
	now := time.Now()
	e.now = func() time.Time { return now }
	exp := now.Add(time.Hour)

	for range 3 {
		if tok, _ := e.Token(userCtx("alice", exp), "aud", ""); tok != "ontap-alice" {
			t.Fatalf("alice got %q", tok)
		}
		if tok, _ := e.Token(userCtx("bob", exp), "aud", ""); tok != "ontap-bob" {
			t.Fatalf("bob got %q", tok)
		}
	}
	if got := idp.hits.Load(); got != 2 {
		t.Fatalf("exchanges = %d, want 2", got)
	}
	// A different audience is a different token.
	_, _ = e.Token(userCtx("alice", exp), "other", "")
	if got := idp.hits.Load(); got != 3 {
		t.Fatalf("exchanges = %d, want 3", got)
	}
	// 120s lifetime minus 30s skew: still cached at 89s, refreshed at 91s.
	now = now.Add(89 * time.Second)
	_, _ = e.Token(userCtx("alice", exp), "aud", "")
	if got := idp.hits.Load(); got != 3 {
		t.Fatalf("exchanges at 89s = %d, want 3", got)
	}
	now = now.Add(2 * time.Second)
	_, _ = e.Token(userCtx("alice", exp), "aud", "")
	if got := idp.hits.Load(); got != 4 {
		t.Fatalf("exchanges at 91s = %d, want 4", got)
	}
}

func TestToken_CacheBoundedBySubjectExpiry(t *testing.T) {
	idp := newIDPStub(t, func(url.Values) (int, string) {
		return 200, `{"access_token":"t","token_type":"Bearer","expires_in":3600}`
	})
	e := newTestExchanger(t, idp, config.TokenExchange{})
	now := time.Now()
	e.now = func() time.Time { return now }
	ctx := userCtx("alice", now.Add(60*time.Second))

	_, _ = e.Token(ctx, "aud", "")
	now = now.Add(35 * time.Second) // past subject expiry minus skew
	_, _ = e.Token(ctx, "aud", "")
	if got := idp.hits.Load(); got != 2 {
		t.Fatalf("exchanges = %d, want 2: a cached token must not outlive the user's token", got)
	}
}

func TestToken_ConcurrentCallersShareOneExchange(t *testing.T) {
	release := make(chan struct{})
	idp := newIDPStub(t, func(f url.Values) (int, string) {
		<-release
		return 200, `{"access_token":"ontap-` + f.Get("subject_token") + `","token_type":"Bearer","expires_in":120}`
	})
	e := newTestExchanger(t, idp, config.TokenExchange{})
	exp := time.Now().Add(time.Hour)

	var wg sync.WaitGroup
	for _, u := range []string{"alice", "bob"} {
		for range 20 {
			wg.Go(func() {
				tok, err := e.Token(userCtx(u, exp), "aud", "")
				if err != nil || tok != "ontap-"+u {
					t.Errorf("%s got %q, %v", u, tok, err)
				}
			})
		}
	}
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()
	if got := idp.hits.Load(); got != 2 {
		t.Fatalf("exchanges = %d, want 2", got)
	}
}

func TestToken_FailsClosed(t *testing.T) {
	tests := []struct {
		name    string
		ctx     context.Context
		reply   func(url.Values) (int, string)
		want    error
		wantHit bool
	}{
		{"no identity", context.Background(), okReply("t"), ErrNoIdentity, false},
		{"expired user token", userCtx("u", time.Now().Add(-time.Second)), okReply("t"), nil, false},
		{"idp refuses", userCtx("u", time.Time{}), func(url.Values) (int, string) {
			return 400, `{"error":"invalid_grant"}`
		}, ErrExchangeFailed, true},
		{"no access_token", userCtx("u", time.Time{}), func(url.Values) (int, string) {
			return 200, `{"token_type":"Bearer"}`
		}, ErrExchangeFailed, true},
		{"not a bearer token", userCtx("u", time.Time{}), func(url.Values) (int, string) {
			return 200, `{"access_token":"x","token_type":"N_A"}`
		}, ErrExchangeFailed, true},
		{"not json", userCtx("u", time.Time{}), func(url.Values) (int, string) {
			return 200, `<html>`
		}, ErrExchangeFailed, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			idp := newIDPStub(t, tt.reply)
			e := newTestExchanger(t, idp, config.TokenExchange{})
			tok, err := e.Token(tt.ctx, "aud", "")
			if err == nil || tok != "" {
				t.Fatalf("Token = %q, %v; want an error and no token", tok, err)
			}
			if tt.want != nil && !errors.Is(err, tt.want) {
				t.Errorf("err = %v, want %v", err, tt.want)
			}
			if hit := idp.hits.Load() > 0; hit != tt.wantHit {
				t.Errorf("IdP called = %v, want %v", hit, tt.wantHit)
			}
			// Failures are not cached.
			if tt.wantHit {
				_, _ = e.Token(tt.ctx, "aud", "")
				if got := idp.hits.Load(); got != 2 {
					t.Errorf("exchanges after retry = %d, want 2", got)
				}
			}
		})
	}
}

func TestToken_NoLifetimeIsNotCached(t *testing.T) {
	idp := newIDPStub(t, func(url.Values) (int, string) {
		return 200, `{"access_token":"t","token_type":"Bearer"}`
	})
	e := newTestExchanger(t, idp, config.TokenExchange{})
	ctx := userCtx("u", time.Time{})
	_, _ = e.Token(ctx, "aud", "")
	_, _ = e.Token(ctx, "aud", "")
	if got := idp.hits.Load(); got != 2 {
		t.Fatalf("exchanges = %d, want 2", got)
	}
}

func TestNewExchanger_ClientSecretFileAndValidation(t *testing.T) {
	dir := t.TempDir()
	secretFile := filepath.Join(dir, "secret")
	if err := os.WriteFile(secretFile, []byte("from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	e, err := NewExchanger(&config.TokenExchange{ClientID: "id", ClientSecretFile: secretFile}, "https://idp/token", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if e.clientSecret != "from-file" || e.tokenEndpoint != "https://idp/token" || e.authMethod != config.ClientSecretBasic {
		t.Errorf("unexpected exchanger: secret=%q endpoint=%q method=%q", e.clientSecret, e.tokenEndpoint, e.authMethod)
	}

	bad := []struct {
		name string
		cfg  config.TokenExchange
		disc string
		want string
	}{
		{"both secrets", config.TokenExchange{ClientID: "id", ClientSecret: "a", ClientSecretFile: secretFile}, "https://idp/t", "only one"},
		{"missing secret file", config.TokenExchange{ClientID: "id", ClientSecretFile: filepath.Join(dir, "nope")}, "https://idp/t", "client_secret_file"},
		{"no endpoint", config.TokenExchange{ClientID: "id", ClientSecret: "a"}, "", "token_endpoint"},
		{"bad endpoint", config.TokenExchange{ClientID: "id", ClientSecret: "a", TokenEndpoint: "ftp://x"}, "", "http(s) URL"},
		{"bad auth method", config.TokenExchange{ClientID: "id", ClientSecret: "a", ClientAuthMethod: "jwt"}, "https://idp/t", "client_auth_method"},
		{"bad timeout", config.TokenExchange{ClientID: "id", ClientSecret: "a", Timeout: "soon"}, "https://idp/t", "timeout"},
	}
	for _, tt := range bad {
		t.Run(tt.name, func(t *testing.T) {
			_, err := NewExchanger(&tt.cfg, tt.disc, nil, nil)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tt.want)
			}
		})
	}
}

func TestRedact(t *testing.T) {
	got := redact(`Post "https://idp/t?x=a b": boom a b`, "a b")
	if strings.Contains(got, "a b") || strings.Contains(got, "a+b") {
		t.Errorf("secret not redacted: %s", got)
	}
}
