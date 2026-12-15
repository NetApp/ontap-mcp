package server

import (
	"context"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/netapp/ontap-mcp/assert"
	"github.com/netapp/ontap-mcp/config"
)

const (
	toolCallBody = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"echo","arguments":{}}}`
	// A JSON-RPC batch that initializes a stateful session and calls a tool in
	// one request, so the caller never needs to read the Mcp-Session-Id header.
	batchBody = `[` +
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"test","version":"0"}}},` +
		`{"jsonrpc":"2.0","method":"notifications/initialized"},` +
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"echo","arguments":{}}}` +
		`]`
	crossOriginDenied = "cross-origin requests are not allowed"
)

// newTestHTTPHandler serves app's HTTP routes with an MCP server that has one
// tool, echo. The returned counter counts how many times echo ran.
func newTestHTTPHandler(app *App) (http.Handler, *atomic.Int32) {
	calls := &atomic.Int32{}
	server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "0"}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: "echo", Description: "returns ok"},
		func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
			calls.Add(1)
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "echo-ok"}}}, nil, nil
		})
	return app.newHTTPHandler(server), calls
}

func newTestApp(stateless bool) *App {
	return &App{
		logger:  slog.New(slog.DiscardHandler),
		options: Options{Stateless: stateless},
	}
}

func newOAuthTestApp() *App {
	return &App{
		logger:       slog.New(slog.DiscardHandler),
		cfg:          &config.ONTAP{},
		options:      Options{Stateless: true},
		oauthEnabled: true,
		audience:     "http://localhost:8080",
		issuer:       "https://issuer.example.test",
	}
}

func newMCPRequest(body, protocolVersion string, headers map[string]string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "http://localhost:8080/", strings.NewReader(body))
	req.Host = "localhost:8080"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Mcp-Protocol-Version", protocolVersion)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return req
}

func newGetRequest(path string, headers map[string]string) *http.Request {
	req := httptest.NewRequest(http.MethodGet, "http://localhost:8080"+path, http.NoBody)
	req.Host = "localhost:8080"
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return req
}

var crossSite = map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "http://attacker.example"}

func TestHTTPHandlerCrossOriginProtection(t *testing.T) {
	tests := []struct {
		name       string
		stateless  bool
		body       string
		version    string
		headers    map[string]string
		wantStatus int
	}{
		{
			name:       "non-browser client is allowed",
			stateless:  true,
			body:       toolCallBody,
			version:    "2025-11-25",
			wantStatus: http.StatusOK,
		},
		{
			name:       "same-origin browser request is allowed",
			stateless:  true,
			body:       toolCallBody,
			version:    "2025-11-25",
			headers:    map[string]string{"Sec-Fetch-Site": "same-origin", "Origin": "http://localhost:8080"},
			wantStatus: http.StatusOK,
		},
		{
			name:       "cross-site browser request is rejected",
			stateless:  true,
			body:       toolCallBody,
			version:    "2025-11-25",
			headers:    crossSite,
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "page on another localhost port is rejected",
			stateless:  true,
			body:       toolCallBody,
			version:    "2025-11-25",
			headers:    map[string]string{"Sec-Fetch-Site": "same-site", "Origin": "http://localhost:18999"},
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "cross-origin request without Sec-Fetch-Site is rejected by Origin",
			stateless:  true,
			body:       toolCallBody,
			version:    "2025-11-25",
			headers:    map[string]string{"Origin": "http://attacker.example"},
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "cross-site simple request with text/plain is rejected",
			stateless:  true,
			body:       toolCallBody,
			version:    "2025-11-25",
			headers:    map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "http://attacker.example", "Content-Type": "text/plain"},
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "stateful non-browser batch is allowed",
			body:       batchBody,
			version:    "2025-03-26",
			wantStatus: http.StatusOK,
		},
		{
			name:       "stateful cross-site batch is rejected",
			body:       batchBody,
			version:    "2025-03-26",
			headers:    crossSite,
			wantStatus: http.StatusForbidden,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			handler, calls := newTestHTTPHandler(newTestApp(tt.stateless))
			resp := httptest.NewRecorder()

			handler.ServeHTTP(resp, newMCPRequest(tt.body, tt.version, tt.headers))

			assert.Equal(t, resp.Code, tt.wantStatus)
			assert.Equal(t, resp.Header().Get("Access-Control-Allow-Origin"), "")
			if tt.wantStatus == http.StatusOK {
				assert.Equal(t, calls.Load(), int32(1))
				assert.Contains(t, resp.Body.String(), "echo-ok")
			} else {
				assert.Equal(t, calls.Load(), int32(0))
				assert.Contains(t, resp.Body.String(), crossOriginDenied)
			}
		})
	}
}

func TestHTTPHandlerSendsNoCORSHeaders(t *testing.T) {
	handler, _ := newTestHTTPHandler(newTestApp(true))
	req := httptest.NewRequest(http.MethodOptions, "http://localhost:8080/", http.NoBody)
	req.Host = "localhost:8080"
	req.Header.Set("Origin", "http://attacker.example")
	req.Header.Set("Access-Control-Request-Method", http.MethodPost)
	req.Header.Set("Access-Control-Request-Headers", "content-type,mcp-protocol-version")
	resp := httptest.NewRecorder()

	handler.ServeHTTP(resp, req)

	assert.Equal(t, resp.Header().Get("Access-Control-Allow-Origin"), "")
	assert.Equal(t, resp.Header().Get("Access-Control-Allow-Methods"), "")
	assert.Equal(t, resp.Header().Get("Access-Control-Allow-Headers"), "")
}

func TestHTTPHandlerHealthAllowsCrossOrigin(t *testing.T) {
	handler, _ := newTestHTTPHandler(newTestApp(true))
	resp := httptest.NewRecorder()

	handler.ServeHTTP(resp, newGetRequest("/health", crossSite))

	assert.Equal(t, resp.Code, http.StatusOK)
	assert.Equal(t, resp.Body.String(), "OK")
}

func TestHTTPHandlerOAuth(t *testing.T) {
	t.Run("health needs no token", func(t *testing.T) {
		handler, _ := newTestHTTPHandler(newOAuthTestApp())
		resp := httptest.NewRecorder()

		handler.ServeHTTP(resp, newGetRequest("/health", crossSite))

		assert.Equal(t, resp.Code, http.StatusOK)
		assert.Equal(t, resp.Body.String(), "OK")
	})

	t.Run("protected resource metadata is served", func(t *testing.T) {
		handler, _ := newTestHTTPHandler(newOAuthTestApp())
		resp := httptest.NewRecorder()

		handler.ServeHTTP(resp, newGetRequest("/.well-known/oauth-protected-resource", crossSite))

		assert.Equal(t, resp.Code, http.StatusOK)
		assert.Contains(t, resp.Body.String(), "https://issuer.example.test")
	})

	t.Run("non-browser request without a token is unauthorized", func(t *testing.T) {
		handler, calls := newTestHTTPHandler(newOAuthTestApp())
		resp := httptest.NewRecorder()

		handler.ServeHTTP(resp, newMCPRequest(toolCallBody, "2025-11-25", nil))

		assert.Equal(t, resp.Code, http.StatusUnauthorized)
		assert.Equal(t, calls.Load(), int32(0))
	})

	t.Run("cross-site request is rejected before the token is checked", func(t *testing.T) {
		handler, calls := newTestHTTPHandler(newOAuthTestApp())
		resp := httptest.NewRecorder()
		headers := map[string]string{"Authorization": "Bearer not-a-real-token"}
		maps.Copy(headers, crossSite)

		handler.ServeHTTP(resp, newMCPRequest(toolCallBody, "2025-11-25", headers))

		assert.Equal(t, resp.Code, http.StatusForbidden)
		assert.Contains(t, resp.Body.String(), crossOriginDenied)
		assert.Equal(t, calls.Load(), int32(0))
	})
}
