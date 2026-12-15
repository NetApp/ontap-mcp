package rest

import (
	"context"
	"errors"
	"testing"

	"github.com/netapp/ontap-mcp/config"
)

type stubTokens struct {
	token string
	err   error
	aud   string
	scope string
}

func (s *stubTokens) Token(_ context.Context, audience, scope string) (string, error) {
	s.aud, s.scope = audience, scope
	return s.token, s.err
}

func delegatedPoller() *config.Poller {
	return &config.Poller{
		Name: "c1", Addr: "10.0.0.1", AuthMode: config.AuthModeDelegated,
		DelegatedAudience: "api://ontap", DelegatedScope: "ontap.read",
		Username: "admin", Password: "never-used",
	}
}

func TestGetAuth_DelegatedUsesTokenSource(t *testing.T) {
	ts := &stubTokens{token: "user-ontap-token"} //nolint:gosec // G101: test value
	c := New(delegatedPoller()).WithTokenSource(ts)

	creds, err := c.getAuth(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if creds.AuthToken != "user-ontap-token" || creds.Username != "" || creds.Password != "" {
		t.Errorf("creds = %+v, want only the delegated token", creds)
	}
	if ts.aud != "api://ontap" || ts.scope != "ontap.read" {
		t.Errorf("Token called with audience=%q scope=%q", ts.aud, ts.scope)
	}
}

func TestGetAuth_DelegatedFailsClosed(t *testing.T) {
	boom := errors.New("exchange failed")
	tests := []struct {
		name string
		ts   TokenSource
	}{
		{"no token source", nil},
		{"exchange error", &stubTokens{err: boom}},
		{"empty token", &stubTokens{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := New(delegatedPoller())
			if tt.ts != nil {
				c.WithTokenSource(tt.ts)
			}
			creds, err := c.getAuth(context.Background())
			if err == nil {
				t.Fatalf("expected error, got creds %+v", creds)
			}
			if creds != (credentials{}) {
				t.Errorf("no credentials may be returned on failure, got %+v", creds)
			}
		})
	}
}
