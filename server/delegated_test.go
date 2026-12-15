package server

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/netapp/ontap-mcp/config"
)

const (
	delegatedAudience = "api://ontap-c1"
	idpClientID       = "ontap-mcp"
	idpClientSecret   = "idp-secret"
	mcpAudience       = "mcp-aud"
)

type testIDP struct {
	t        *testing.T
	srv      *httptest.Server
	key      *rsa.PrivateKey
	exchange atomic.Int32
}

func newTestIDP(t *testing.T) *testIDP {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	idp := &testIDP{t: t, key: key}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		if err := json.NewEncoder(w).Encode(map[string]string{
			"issuer":         idp.srv.URL,
			"jwks_uri":       idp.srv.URL + "/jwks",
			"token_endpoint": idp.srv.URL + "/token",
		}); err != nil {
			idp.t.Errorf("encode OIDC configuration: %v", err)
		}
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(rsaJWKS(t, "RS256", &key.PublicKey)))
	})
	mux.HandleFunc("/token", idp.token)
	idp.srv = httptest.NewServer(mux)
	t.Cleanup(idp.srv.Close)
	return idp
}

func (idp *testIDP) token(w http.ResponseWriter, r *http.Request) {
	idp.exchange.Add(1)
	w.Header().Set("Content-Type", "application/json")
	if id, secret, ok := r.BasicAuth(); !ok || id != idpClientID || secret != idpClientSecret {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"invalid_client"}`))
		return
	}
	if err := r.ParseForm(); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	f := r.PostForm
	if f.Get("grant_type") != grantTypeTokenExchange || f.Get("audience") != delegatedAudience ||
		f.Get("subject_token_type") != "urn:ietf:params:oauth:token-type:access_token" {
		idp.t.Errorf("unexpected token exchange form: %v", f)
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"invalid_request"}`))
		return
	}
	tok, _, err := jwt.NewParser().ParseUnverified(f.Get("subject_token"), jwt.MapClaims{})
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	sub, _ := tok.Claims.GetSubject()
	if sub == "mallory" {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"subject not allowed"}`))
		return
	}
	resp := struct {
		AccessToken string `json:"access_token"`
		TokenType   string `json:"token_type"`
		ExpiresIn   int    `json:"expires_in"`
	}{"ontap-" + sub, "Bearer", 300}
	if err := json.NewEncoder(w).Encode(resp); err != nil { //nolint:gosec // G117: test token in a test IdP
		idp.t.Errorf("encode token response: %v", err)
	}
}

const grantTypeTokenExchange = "urn:ietf:params:oauth:grant-type:token-exchange" //nolint:gosec // G101: OAuth URN

func (idp *testIDP) userToken(t *testing.T, sub string) string {
	t.Helper()
	tok := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{
		"aud": mcpAudience,
		"iss": idp.srv.URL,
		"sub": sub,
		"exp": time.Now().Add(time.Hour).Unix(),
	})
	tok.Header["kid"] = "rsa-1"
	s, err := tok.SignedString(idp.key)
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	return s
}

type recordingONTAP struct {
	mu   sync.Mutex
	seen []string
}

func (o *recordingONTAP) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	who := "none"
	if user, _, ok := r.BasicAuth(); ok {
		who = "basic:" + user
	} else if tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		who = "bearer:" + tok
	}
	o.mu.Lock()
	o.seen = append(o.seen, who)
	o.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	if r.URL.Path == "/api/cluster" {
		_, _ = w.Write([]byte(`{"name":"c1","uuid":"u1","version":{"full":"9.16.1","generation":9,"major":16,"minor":1}}`))
		return
	}
	type record struct {
		Name string `json:"name"`
	}
	resp := struct {
		Records    []record `json:"records"`
		NumRecords int      `json:"num_records"`
	}{[]record{{Name: who}}, 1}
	if err := json.NewEncoder(w).Encode(resp); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func (o *recordingONTAP) credentials() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]string(nil), o.seen...)
}

type delegatedEnv struct {
	idp    *testIDP
	ontap  *recordingONTAP
	app    *App
	mcpURL string
}

func newDelegatedEnv(t *testing.T) *delegatedEnv {
	t.Helper()
	idp := newTestIDP(t)
	ontapTest := &recordingONTAP{}
	ts := httptest.NewTLSServer(ontapTest)
	t.Cleanup(ts.Close)

	pool := x509.NewCertPool()
	pool.AddCert(ts.Certificate())
	httpClient := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}}
	t.Cleanup(httpClient.CloseIdleConnections)

	addr := ts.Listener.Addr().String()
	cfg := &config.ONTAP{
		McpAuth: &config.OAuth{
			Issuer:   idp.srv.URL,
			Audience: mcpAudience,
			TokenExchange: &config.TokenExchange{
				ClientID:     idpClientID,
				ClientSecret: idpClientSecret,
			},
		},
		Pollers: map[string]*config.Poller{
			"c1": {Name: "c1", Addr: addr, AuthMode: config.AuthModeDelegated, DelegatedAudience: delegatedAudience,
				Username: "admin", Password: "should-not-be-used"},
			"legacy": {Name: "legacy", Addr: addr, Username: "admin", Password: "pw"},
		},
		PollersOrdered: []string{"c1", "legacy"},
	}
	app, err := NewApp(cfg, Options{TestHTTPClient: httpClient}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("NewApp: %v", err)
	}
	srv := app.createMCPServer()
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)
	mcpSrv := httptest.NewServer(app.OAuthMiddleware(handler))
	t.Cleanup(mcpSrv.Close)

	return &delegatedEnv{idp: idp, ontap: ontapTest, app: app, mcpURL: mcpSrv.URL}
}

type bearerTransport struct{ token string }

func (b bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(r)
}

func (e *delegatedEnv) session(t *testing.T, userToken string) *mcp.ClientSession {
	t.Helper()
	tr := &mcp.StreamableClientTransport{
		Endpoint:   e.mcpURL,
		HTTPClient: &http.Client{Transport: bearerTransport{token: userToken}},
		MaxRetries: -1,
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "delegated-test", Version: "test"}, nil).Connect(t.Context(), tr, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func getVolumes(t *testing.T, cs *mcp.ClientSession, cluster string) (string, bool) {
	t.Helper()
	return callTool(t, cs, "ontap_get", map[string]any{"cluster_name": cluster, "path": "/storage/volumes"})
}

func TestDelegated_ConcurrentUsersGetOwnIdentity(t *testing.T) {
	env := newDelegatedEnv(t)
	users := []string{"alice", "bob"}
	const wantExchanges = 2 // one per user, then cached

	var wg sync.WaitGroup
	for _, u := range users {
		cs := env.session(t, env.idp.userToken(t, u))
		for range 5 {
			wg.Go(func() {
				out, isErr := getVolumes(t, cs, "c1")
				if isErr {
					t.Errorf("%s: tool error: %s", u, out)
					return
				}
				if want := "bearer:ontap-" + u; !strings.Contains(out, want) {
					t.Errorf("%s: ONTAP answered as someone else: %s (want %s)", u, out, want)
				}
			})
		}
	}
	wg.Wait()

	for _, c := range env.ontap.credentials() {
		if c != "bearer:ontap-alice" && c != "bearer:ontap-bob" {
			t.Errorf("ONTAP received a non-delegated credential for a delegated poller: %s", c)
		}
	}
	if got := env.idp.exchange.Load(); got != wantExchanges {
		t.Errorf("token exchanges = %d, want %d (one per user, then cached)", got, wantExchanges)
	}
}

func TestDelegated_ExchangeRefusedFailsClosed(t *testing.T) {
	env := newDelegatedEnv(t)
	cs := env.session(t, env.idp.userToken(t, "mallory"))

	out, isErr := getVolumes(t, cs, "c1")
	if !isErr {
		t.Fatalf("expected a tool error, got: %s", out)
	}
	if !strings.Contains(out, "delegated authentication failed") {
		t.Errorf("error does not explain the failure: %s", out)
	}
	if strings.Contains(out, "subject not allowed") {
		t.Errorf("IdP error details leaked to the client: %s", out)
	}
	if seen := env.ontap.credentials(); len(seen) != 0 {
		t.Errorf("ONTAP must receive no request when the exchange fails, got %v", seen)
	}
}

func TestDelegated_PollerModeUnchanged(t *testing.T) {
	env := newDelegatedEnv(t)
	cs := env.session(t, env.idp.userToken(t, "alice"))

	out, isErr := getVolumes(t, cs, "legacy")
	if isErr {
		t.Fatalf("tool error: %s", out)
	}
	if !strings.Contains(out, "basic:admin") {
		t.Errorf("poller-mode cluster should use its own credentials, got: %s", out)
	}
	if got := env.idp.exchange.Load(); got != 0 {
		t.Errorf("poller-mode call must not exchange tokens, got %d exchanges", got)
	}
}

func TestDelegated_NoIdentityFailsClosed(t *testing.T) {
	env := newDelegatedEnv(t)

	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	ss, err := env.app.createMCPServer().Connect(t.Context(), serverTransport, nil)
	if err != nil {
		t.Fatalf("server connect: %v", err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "anon", Version: "test"}, nil).Connect(t.Context(), clientTransport, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })

	out, isErr := getVolumes(t, cs, "c1")
	if !isErr {
		t.Fatalf("expected a tool error, got: %s", out)
	}
	if !strings.Contains(out, "requires an authenticated user") {
		t.Errorf("unexpected error: %s", out)
	}
	if seen := env.ontap.credentials(); len(seen) != 0 {
		t.Errorf("ONTAP must receive no request without a user identity, got %v", seen)
	}
}

func TestVerifyBearerToken_KeepsRawTokenOnlyWhenDelegated(t *testing.T) {
	env := newDelegatedEnv(t)
	tok := env.idp.userToken(t, "alice")

	info, err := env.app.verifyBearerToken(t.Context(), tok, nil)
	if err != nil {
		t.Fatalf("verifyBearerToken: %v", err)
	}
	if info.Extra[extraToken] != tok {
		t.Error("raw token not kept for delegated exchange")
	}
	if want := env.idp.srv.URL + "|alice"; info.UserID != want {
		t.Errorf("UserID = %q, want %q", info.UserID, want)
	}

	env.app.exchanger = nil
	info, err = env.app.verifyBearerToken(t.Context(), tok, nil)
	if err != nil {
		t.Fatalf("verifyBearerToken: %v", err)
	}
	if _, ok := info.Extra[extraToken]; ok || info.UserID != "" {
		t.Error("without delegated pollers, the raw token must not be kept and UserID must stay unset")
	}
}

func TestNewApp_DelegatedValidation(t *testing.T) {
	idp := newTestIDP(t)
	te := &config.TokenExchange{ClientID: idpClientID, ClientSecret: idpClientSecret}
	auth := func(te *config.TokenExchange) *config.OAuth {
		return &config.OAuth{Issuer: idp.srv.URL, Audience: mcpAudience, TokenExchange: te}
	}
	delegatedPoller := func() map[string]*config.Poller {
		return map[string]*config.Poller{"c1": {Addr: "x", AuthMode: "delegated", DelegatedAudience: "api://ontap"}}
	}

	tests := []struct {
		name    string
		cfg     *config.ONTAP
		wantErr string
	}{
		{"no McpAuth", &config.ONTAP{Pollers: delegatedPoller()}, "requires the McpAuth section"},
		{"no token_exchange", &config.ONTAP{McpAuth: auth(nil), Pollers: delegatedPoller()}, "requires McpAuth.token_exchange"},
		{"no audience", &config.ONTAP{McpAuth: auth(te), Pollers: map[string]*config.Poller{"c1": {Addr: "x", AuthMode: "delegated"}}}, "requires delegated_audience"},
		{"bad auth_mode", &config.ONTAP{McpAuth: auth(te), Pollers: map[string]*config.Poller{"c1": {Addr: "x", AuthMode: "token"}}}, "auth_mode must be"},
		{"no client_id", &config.ONTAP{McpAuth: auth(&config.TokenExchange{ClientSecret: "s"}), Pollers: delegatedPoller()}, "client_id is required"},
		{"no secret", &config.ONTAP{McpAuth: auth(&config.TokenExchange{ClientID: "id"}), Pollers: delegatedPoller()}, "client_secret"},
		{"bad style", &config.ONTAP{McpAuth: auth(&config.TokenExchange{ClientID: "id", ClientSecret: "s", Style: "passthrough"}), Pollers: delegatedPoller()}, "style must be"},
		{"valid", &config.ONTAP{McpAuth: auth(te), Pollers: delegatedPoller()}, ""},
		{"poller mode needs nothing", &config.ONTAP{Pollers: map[string]*config.Poller{"c1": {Addr: "x", AuthMode: "poller"}}}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			app, err := NewApp(tt.cfg, Options{TestHTTPClient: idp.srv.Client()}, slog.New(slog.DiscardHandler))
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if delegated := tt.cfg.Pollers["c1"].IsDelegated(); delegated != (app.exchanger != nil) {
					t.Errorf("exchanger configured = %v, want %v", app.exchanger != nil, delegated)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}
