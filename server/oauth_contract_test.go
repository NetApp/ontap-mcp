package server

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"math/big"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/netapp/ontap-mcp/assert"
)

// TestOAuthBearerTokenContract drives signed bearer tokens through the HTTP handler against a
// JWKS served by a fake issuer. It is the server-side counterpart of the integration suite's
// TestMCPAuthBearer cases: valid, expired, wrong signing key and wrong algorithm.
func TestOAuthBearerTokenContract(t *testing.T) {
	const kid = "contract-kid"

	issuerKey := mustRSAKey(t)
	otherKey := mustRSAKey(t)
	ecKey, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatalf("generate EC key: %v", err)
	}

	jwks := `{"keys":[{"kty":"RSA","kid":"` + kid + `","alg":"RS256","use":"sig",` +
		`"n":"` + base64.RawURLEncoding.EncodeToString(issuerKey.N.Bytes()) + `",` +
		`"e":"` + base64.RawURLEncoding.EncodeToString(big.NewInt(int64(issuerKey.E)).Bytes()) + `"}]}`
	issuer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(jwks))
	}))
	t.Cleanup(issuer.Close)

	app := newOAuthTestApp()
	claims := func(mutate func(jwt.MapClaims)) jwt.MapClaims {
		now := time.Now()
		c := jwt.MapClaims{
			"iss": app.issuer,
			"aud": app.audience,
			"sub": "contract-client",
			"iat": now.Unix(),
			"exp": now.Add(time.Hour).Unix(),
		}
		if mutate != nil {
			mutate(c)
		}
		return c
	}
	sign := func(method jwt.SigningMethod, key any, c jwt.MapClaims) string {
		token := jwt.NewWithClaims(method, c)
		token.Header["kid"] = kid
		s, err := token.SignedString(key)
		if err != nil {
			t.Fatalf("sign token: %v", err)
		}
		return s
	}

	tests := []struct {
		name       string
		token      string
		wantStatus int
	}{
		{
			name:       "valid token reaches the tool",
			token:      sign(jwt.SigningMethodRS256, issuerKey, claims(nil)),
			wantStatus: http.StatusOK,
		},
		{
			name: "expired token is rejected",
			token: sign(jwt.SigningMethodRS256, issuerKey, claims(func(c jwt.MapClaims) {
				c["iat"] = time.Now().Add(-2 * time.Hour).Unix()
				c["exp"] = time.Now().Add(-time.Hour).Unix()
			})),
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "token signed by another key is rejected",
			token:      sign(jwt.SigningMethodRS256, otherKey, claims(nil)),
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "token with an algorithm the issuer does not use is rejected",
			token:      sign(jwt.SigningMethodES384, ecKey, claims(nil)),
			wantStatus: http.StatusUnauthorized,
		},
		{
			name: "token for another audience is rejected",
			token: sign(jwt.SigningMethodRS256, issuerKey, claims(func(c jwt.MapClaims) {
				c["aud"] = "http://other.example.test"
			})),
			wantStatus: http.StatusUnauthorized,
		},
		{
			name: "token from another issuer is rejected",
			token: sign(jwt.SigningMethodRS256, issuerKey, claims(func(c jwt.MapClaims) {
				c["iss"] = "https://attacker.example.test"
			})),
			wantStatus: http.StatusUnauthorized,
		},
		{
			name: "token without expiry is rejected",
			token: sign(jwt.SigningMethodRS256, issuerKey, claims(func(c jwt.MapClaims) {
				delete(c, "exp")
			})),
			wantStatus: http.StatusUnauthorized,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := newOAuthTestApp()
			a.jwksURI = issuer.URL
			a.httpClient = issuer.Client()
			// Startup pre-warms the JWKS, which also derives the permitted algorithms.
			if err := a.refreshJWKS(); err != nil {
				t.Fatalf("refreshJWKS: %v", err)
			}
			handler, calls := newTestHTTPHandler(a)
			resp := httptest.NewRecorder()

			handler.ServeHTTP(resp, newMCPRequest(toolCallBody, "2025-11-25", map[string]string{"Authorization": "Bearer " + tt.token}))

			assert.Equal(t, resp.Code, tt.wantStatus)
			if tt.wantStatus == http.StatusOK {
				assert.Equal(t, calls.Load(), int32(1))
				assert.Contains(t, resp.Body.String(), "echo-ok")
			} else {
				assert.Equal(t, calls.Load(), int32(0))
			}
		})
	}
}

func mustRSAKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate RSA key: %v", err)
	}
	return key
}
