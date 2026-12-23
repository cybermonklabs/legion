package oidc

import (
	"context"
	"fmt"

	jose "github.com/go-jose/go-jose/v4"
)

var keySetAlgorithms = []jose.SignatureAlgorithm{jose.RS256, jose.ES256}

type keySet struct{ keys KeySource }

// VerifySignature resolves the key raw's header names and returns the payload that key's
// signature covers. go-oidc has parsed raw already and keeps the result on ctx under a key of its
// own, which this package cannot read, so the token is parsed a second time here, in the compact
// serialization only (ParseSignedCompact): the JSON serialization go-jose's ParseSigned also takes
// can carry text beside its signed members, so a payload verified from it need not be the token's
// middle segment, which is what a reader of the raw token would take for it.
func (s keySet) VerifySignature(ctx context.Context, raw string) ([]byte, error) {
	signed, err := jose.ParseSignedCompact(raw, keySetAlgorithms)
	if err != nil {
		return nil, fmt.Errorf("oidc: malformed token: %w", err)
	}
	if len(signed.Signatures) != 1 {
		return nil, fmt.Errorf("oidc: token carries %d signatures, want one", len(signed.Signatures))
	}
	header := signed.Signatures[0].Header
	key, err := s.keys.Key(ctx, header.KeyID, header.Algorithm)
	if err != nil {
		return nil, recordKeySetError(ctx, err)
	}
	payload, err := signed.Verify(key)
	if err != nil {
		return nil, fmt.Errorf("oidc: the signature under key id %s does not verify: %w", keyIDName(header.KeyID), err)
	}
	return payload, nil
}

type keySetError struct{ err error }

type keySetErrorKey struct{}

func withKeySetError(ctx context.Context) (context.Context, *keySetError) {
	slot := &keySetError{}
	return context.WithValue(ctx, keySetErrorKey{}, slot), slot
}

func recordKeySetError(ctx context.Context, err error) error {
	if slot, ok := ctx.Value(keySetErrorKey{}).(*keySetError); ok {
		slot.err = err
	}
	return err
}
