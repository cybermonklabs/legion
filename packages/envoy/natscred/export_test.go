package natscred

import (
	"context"
	"crypto/ecdsa"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cipherclient"
)

// SessionFrom is Session's credential on a token source of the test's own, which a test of the
// one snapshot per CONNECT rotates between the signature and the token. Sign is its SignatureCB,
// for the control that reads the token again in its TokenHandler.
func SessionFrom(key *ecdsa.PrivateKey, current func(context.Context) (string, error)) (option nats.Option, sign func([]byte) ([]byte, error)) {
	credential := &sessionCredential{key: key, current: func(ctx context.Context) (*cipherclient.Token, error) {
		token, err := current(ctx)
		if err != nil {
			return nil, err
		}
		return &cipherclient.Token{AccessToken: token}, nil
	}, now: time.Now}
	return credential.option(), credential.sign
}

// SessionKeeper is Session's Keeper on a renewal loop of the test's own, which stands in for
// cipherclient.Client.Run and renews each token at renewal, beside a connection that presented
// the token presented.
func SessionKeeper(run func(context.Context, func(context.Context, *cipherclient.Token) error) error,
	renewal func(*cipherclient.Token) time.Time, presented *cipherclient.Token) Keeper {
	return &sessionCredential{run: run, renewal: renewal, presented: presented.AccessToken, expiry: presented.Expiry}
}

// PlaceholderJWT is the user JWT a session's CONNECT names.
const PlaceholderJWT = placeholderJWT

// ExpiryOf is when a platform identity token lapses, read from its 'exp' unverified, for the test
// of what its refusals print.
var ExpiryOf = expiryOf

// ProbeName is the name a renewal probe of a connection of the given name connects with, for the
// test of its word order.
var ProbeName = probeName
