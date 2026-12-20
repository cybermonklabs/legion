package testnatscallout

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/identity"
)

// UnsignedToken is a platform identity token shaped as a projected Kubernetes ServiceAccount token
// naming account, issued at issued and lapsing at expiry: a JWT whose header is {"alg":"none"},
// whose claims are sub (account), iat and exp, and whose signature is the word unsigned. Nothing
// verifies it: a client reads its expiry unverified (natscred.Identity), and ReadUnsignedToken, a
// test's Verifier in the broker's place, reads its account and times.
func UnsignedToken(account string, issued, expiry time.Time) string {
	encode := func(value any) string {
		raw, _ := json.Marshal(value)
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	return encode(map[string]string{"alg": "none"}) + "." +
		encode(map[string]any{"sub": account, "iat": issued.Unix(), "exp": expiry.Unix()}) + ".unsigned"
}

// ReadUnsignedToken is a Verifier of UnsignedToken's tokens: the account, a Kubernetes
// ServiceAccount's subject, and the issue and expiry raw names, unverified. It refuses a token that
// is no JWT and one whose claims do not decode.
func ReadUnsignedToken(_ context.Context, raw string) (account string, google bool, issued, expiry time.Time, err error) {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return "", false, time.Time{}, time.Time{}, errors.New("testnatscallout: the service token is no JWT")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", false, time.Time{}, time.Time{}, fmt.Errorf("testnatscallout: the service token's claims: %w", err)
	}
	var claims struct {
		Sub string `json:"sub"`
		Iat int64  `json:"iat"`
		Exp int64  `json:"exp"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return "", false, time.Time{}, time.Time{}, fmt.Errorf("testnatscallout: the service token's claims: %w", err)
	}
	return claims.Sub, false, time.Unix(claims.Iat, 0), time.Unix(claims.Exp, 0), nil
}

// ServiceToken is verify in the broker's place, in the form the auth service asks it
// (natscallout.Deps.ServiceToken): the caller of the account verify answers, a Google account where
// verify says so and a Kubernetes ServiceAccount otherwise, issued and expiring when verify says,
// or verify's error. Start's hub asks its Verifier through it, and a test that starts the auth
// service itself passes it as Deps.ServiceToken.
func ServiceToken(verify Verifier) func(ctx context.Context, raw string) (identity.Caller, error) {
	return func(ctx context.Context, raw string) (identity.Caller, error) {
		account, google, issued, expiry, err := verify(ctx, raw)
		if err != nil {
			return identity.Caller{}, err
		}
		kind := kubernetesAccountKind
		if google {
			kind = googleAccountKind
		}
		return identity.Caller{Account: identity.Account{Kind: kind, Address: account}, IssuedAt: issued, Expiry: expiry}, nil
	}
}
