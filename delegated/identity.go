package delegated

import (
	"context"
	"errors"
	"time"
)

type Identity struct {
	Token   string
	Issuer  string
	Subject string
	Expiry  time.Time
}

type ctxKey struct{}

func WithIdentity(ctx context.Context, id Identity) context.Context {
	return context.WithValue(ctx, ctxKey{}, id)
}

func FromContext(ctx context.Context) (Identity, bool) {
	id, ok := ctx.Value(ctxKey{}).(Identity)
	if !ok || id.Token == "" {
		return Identity{}, false
	}
	return id, true
}

var ErrNoIdentity = errors.New("delegated authentication requires an authenticated user, but the request has none")

var ErrExchangeFailed = errors.New("delegated authentication failed: the identity provider did not issue an ONTAP token for this user")
