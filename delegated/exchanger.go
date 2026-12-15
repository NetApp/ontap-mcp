package delegated

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/netapp/ontap-mcp/config"
	"golang.org/x/sync/singleflight"
)

const (
	grantTokenExchange = "urn:ietf:params:oauth:grant-type:token-exchange" //nolint:gosec // G101: OAuth URN
	grantJWTBearer     = "urn:ietf:params:oauth:grant-type:jwt-bearer"     //nolint:gosec // G101: OAuth URN
	tokenTypeAccess    = "urn:ietf:params:oauth:token-type:access_token"   //nolint:gosec // G101: OAuth URN

	defaultTimeout  = 10 * time.Second
	expirySkew      = 30 * time.Second
	maxCacheEntries = 4096
	maxResponseSize = 1 << 20
)

// Exchanger obtains ONTAP-audience tokens for the user carried by a request
// context, by exchanging the user's MCP token at the identity provider.
// Exchanged tokens are cached per inbound token, audience and scope, so a token
// is only ever reused for the same user token that produced it.
type Exchanger struct {
	style         string
	tokenEndpoint string
	clientID      string
	clientSecret  string
	authMethod    string
	timeout       time.Duration
	httpClient    *http.Client
	logger        *slog.Logger
	now           func() time.Time

	mu       sync.Mutex
	cache    map[string]cachedToken
	inflight singleflight.Group
}

type cachedToken struct {
	token   string
	expires time.Time
}

func NewExchanger(cfg *config.TokenExchange, discoveredEndpoint string, httpClient *http.Client, logger *slog.Logger) (*Exchanger, error) {
	if cfg == nil {
		return nil, errors.New("McpAuth.token_exchange is required for pollers with auth_mode: delegated")
	}
	if logger == nil {
		logger = slog.Default()
	}
	if httpClient == nil {
		httpClient = &http.Client{}
	}

	style := strings.ToLower(strings.TrimSpace(cfg.Style))
	if style == "" {
		style = config.TokenExchangeRFC8693
	}
	if style != config.TokenExchangeRFC8693 {
		return nil, fmt.Errorf("McpAuth.token_exchange.style must be %q, got %q", config.TokenExchangeRFC8693, cfg.Style)
	}

	endpoint := strings.TrimSpace(cfg.TokenEndpoint)
	if endpoint == "" {
		endpoint = strings.TrimSpace(discoveredEndpoint)
	}
	if endpoint == "" {
		return nil, errors.New("McpAuth.token_exchange.token_endpoint is not set and the issuer's OpenID configuration has no token_endpoint")
	}
	if u, err := url.Parse(endpoint); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, fmt.Errorf("McpAuth.token_exchange.token_endpoint must be an http(s) URL, got %q", endpoint)
	}
	if strings.HasPrefix(endpoint, "http://") {
		logger.Warn("token exchange endpoint uses http, not https; user tokens will cross the network unencrypted", slog.String("token_endpoint", endpoint))
	}

	clientID := strings.TrimSpace(cfg.ClientID)
	if clientID == "" {
		return nil, errors.New("McpAuth.token_exchange.client_id is required")
	}

	secret := cfg.ClientSecret
	if cfg.ClientSecretFile != "" {
		if secret != "" {
			return nil, errors.New("set only one of McpAuth.token_exchange.client_secret and client_secret_file")
		}
		b, err := os.ReadFile(cfg.ClientSecretFile)
		if err != nil {
			return nil, fmt.Errorf("reading McpAuth.token_exchange.client_secret_file: %w", err)
		}
		secret = strings.TrimSpace(string(b))
	}
	if secret == "" {
		return nil, errors.New("McpAuth.token_exchange requires client_secret or client_secret_file")
	}

	method := strings.ToLower(strings.TrimSpace(cfg.ClientAuthMethod))
	switch method {
	case "":
		method = config.ClientSecretBasic
	case config.ClientSecretBasic, config.ClientSecretPost:
	default:
		return nil, fmt.Errorf("McpAuth.token_exchange.client_auth_method must be %q or %q, got %q", config.ClientSecretBasic, config.ClientSecretPost, cfg.ClientAuthMethod)
	}

	timeout := defaultTimeout
	if cfg.Timeout != "" {
		d, err := time.ParseDuration(cfg.Timeout)
		if err != nil || d <= 0 {
			return nil, fmt.Errorf("invalid McpAuth.token_exchange.timeout %q", cfg.Timeout)
		}
		timeout = d
	}

	return &Exchanger{
		style:         style,
		tokenEndpoint: endpoint,
		clientID:      clientID,
		clientSecret:  secret,
		authMethod:    method,
		timeout:       timeout,
		httpClient:    httpClient,
		logger:        logger,
		now:           time.Now,
		cache:         make(map[string]cachedToken),
	}, nil
}

// Token returns an access token for audience and scope on behalf of the user
// carried by ctx. It fails closed: with no user, an expired user token, or any
// exchange failure, it returns an error and no token.
func (e *Exchanger) Token(ctx context.Context, audience, scope string) (string, error) {
	id, ok := FromContext(ctx)
	if !ok {
		return "", ErrNoIdentity
	}
	now := e.now()
	if !id.Expiry.IsZero() && !now.Before(id.Expiry) {
		return "", errors.New("delegated authentication failed: the user's token has expired")
	}

	key := cacheKey(id.Token, audience, scope)
	if tok, ok := e.lookup(key, now); ok {
		return tok, nil
	}

	v, err, _ := e.inflight.Do(key, func() (any, error) {
		if tok, ok := e.lookup(key, e.now()); ok {
			return tok, nil
		}
		// Callers sharing this exchange must not fail because the first
		// caller's request was cancelled.
		xctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), e.timeout)
		defer cancel()
		tok, expires, err := e.exchange(xctx, id, audience, scope)
		if err != nil {
			return "", err
		}
		e.store(key, tok, expires)
		e.logger.Info("delegated token issued",
			slog.String("sub", id.Subject),
			slog.String("audience", audience))
		return tok, nil
	})
	if err != nil {
		return "", err
	}
	return v.(string), nil
}

// cacheKey hashes the inbound token so the cache never holds it and an entry
// can only be served to the same token.
func cacheKey(token, audience, scope string) string {
	h := sha256.New()
	h.Write([]byte(token))
	h.Write([]byte{0})
	h.Write([]byte(audience))
	h.Write([]byte{0})
	h.Write([]byte(scope))
	return hex.EncodeToString(h.Sum(nil))
}

func (e *Exchanger) lookup(key string, now time.Time) (string, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	c, ok := e.cache[key]
	if !ok {
		return "", false
	}
	if !now.Before(c.expires) {
		delete(e.cache, key)
		return "", false
	}
	return c.token, true
}

func (e *Exchanger) store(key, token string, expires time.Time) {
	now := e.now()
	if !expires.After(now) {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.cache) >= maxCacheEntries {
		for k, c := range e.cache {
			if !now.Before(c.expires) {
				delete(e.cache, k)
			}
		}
		// Still full: drop the entry that expires soonest.
		for len(e.cache) >= maxCacheEntries {
			var oldest string
			var at time.Time
			for k, c := range e.cache {
				if oldest == "" || c.expires.Before(at) {
					oldest, at = k, c.expires
				}
			}
			delete(e.cache, oldest)
		}
	}
	e.cache[key] = cachedToken{token: token, expires: expires}
}

type tokenResponse struct {
	AccessToken     string          `json:"access_token"`
	TokenType       string          `json:"token_type"`
	IssuedTokenType string          `json:"issued_token_type"`
	ExpiresIn       json.RawMessage `json:"expires_in"`
}

type errorResponse struct {
	Error            string `json:"error"`
	ErrorDescription string `json:"error_description"`
}

func (e *Exchanger) form(id Identity, audience, scope string) url.Values {
	f := url.Values{}
	f.Set("grant_type", grantTokenExchange)
	f.Set("subject_token", id.Token)
	f.Set("subject_token_type", tokenTypeAccess)
	f.Set("requested_token_type", tokenTypeAccess)
	if audience != "" {
		f.Set("audience", audience)
	}
	if scope != "" {
		f.Set("scope", scope)
	}
	if e.authMethod == config.ClientSecretPost {
		f.Set("client_id", e.clientID)
		f.Set("client_secret", e.clientSecret)
	}
	return f
}

// exchange performs one token request. Errors it returns are safe to show to
// MCP clients; the IdP's details are only logged.
func (e *Exchanger) exchange(ctx context.Context, id Identity, audience, scope string) (string, time.Time, error) {
	fail := func(msg string, attrs ...any) (string, time.Time, error) {
		attrs = append(attrs, slog.String("sub", id.Subject), slog.String("audience", audience), slog.String("token_endpoint", e.tokenEndpoint))
		e.logger.Warn("delegated token exchange failed: "+msg, attrs...)
		return "", time.Time{}, ErrExchangeFailed
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.tokenEndpoint, strings.NewReader(e.form(id, audience, scope).Encode()))
	if err != nil {
		return fail("building request", slog.String("err", err.Error()))
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if e.authMethod == config.ClientSecretBasic {
		// RFC 6749 section 2.3.1: form-encode the id and secret before Basic.
		req.SetBasicAuth(url.QueryEscape(e.clientID), url.QueryEscape(e.clientSecret))
	}

	resp, err := e.httpClient.Do(req)
	if err != nil {
		return fail("request error", slog.String("err", redact(err.Error(), id.Token, e.clientSecret)))
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseSize))
	if err != nil {
		return fail("reading response", slog.String("err", err.Error()))
	}

	if resp.StatusCode != http.StatusOK {
		var er errorResponse
		_ = json.Unmarshal(body, &er)
		return fail("identity provider refused the exchange",
			slog.Int("status", resp.StatusCode),
			slog.String("error", er.Error),
			slog.String("error_description", er.ErrorDescription))
	}

	var tr tokenResponse
	if err := json.Unmarshal(body, &tr); err != nil {
		return fail("response is not JSON", slog.Int("status", resp.StatusCode))
	}
	if tr.AccessToken == "" {
		return fail("response has no access_token")
	}
	if tr.TokenType != "" && !strings.EqualFold(tr.TokenType, "bearer") {
		return fail("issued token is not a bearer token", slog.String("token_type", tr.TokenType))
	}

	now := e.now()
	expires := id.Expiry
	if secs := parseExpiresIn(tr.ExpiresIn); secs > 0 {
		exp := now.Add(time.Duration(secs) * time.Second)
		if expires.IsZero() || exp.Before(expires) {
			expires = exp
		}
	}
	// With no known lifetime, the token is used for this request only.
	if !expires.IsZero() {
		expires = expires.Add(-expirySkew)
	}
	return tr.AccessToken, expires, nil
}

// parseExpiresIn accepts expires_in as a JSON number or, as some IdPs send it,
// a string.
func parseExpiresIn(raw json.RawMessage) int64 {
	if len(raw) == 0 {
		return 0
	}
	s := strings.Trim(string(raw), `"`)
	n, err := strconv.ParseFloat(s, 64)
	if err != nil || n <= 0 {
		return 0
	}
	return int64(n)
}

func redact(s string, secrets ...string) string {
	for _, sec := range secrets {
		if sec != "" {
			s = strings.ReplaceAll(s, sec, "[REDACTED]")
			s = strings.ReplaceAll(s, url.QueryEscape(sec), "[REDACTED]")
		}
	}
	return s
}
