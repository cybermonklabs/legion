package oidc

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
)

const spacedCalls = 50

func TestAKeySetWithNoSpacingIsReadAtEveryKey(t *testing.T) {
	issuer := oidctest.New(t)
	keys, _ := keysFor(t, issuer, "exchange-key")
	keys.FailureSpacing = 0
	issuer.FailKeys(http.StatusServiceUnavailable)
	for call := 1; call <= spacedCalls; call++ {
		if _, err := keys.Key(context.Background(), "exchange-key", testAlgorithm); !errors.Is(err, ErrKeySet) {
			t.Fatalf("Key, call %d, against a key set answering 503 = %v, want ErrKeySet", call, err)
		}
	}
	if fetches := issuer.JWKSFetches(); fetches != spacedCalls {
		t.Fatalf("%d Key calls read the failing key set %d times, want %d", spacedCalls, fetches, spacedCalls)
	}
}

func TestAKeyRotatedInWhileTheKeySetCannotBeReadIsTheOutage(t *testing.T) {
	const calls = 3
	issuer := oidctest.New(t)
	keys, _ := keysFor(t, issuer, "exchange-key")
	keys.FailureSpacing = 0
	if _, err := keys.Key(context.Background(), "exchange-key", testAlgorithm); err != nil {
		t.Fatalf("Key(the published key): %v", err)
	}
	issuer.FailKeys(http.StatusServiceUnavailable)
	for call := 1; call <= calls; call++ {
		if _, err := keys.Key(context.Background(), "rotated-in", testAlgorithm); !errors.Is(err, ErrKeySet) || errors.Is(err, ErrNoKey) {
			t.Fatalf("Key(a key id the set does not hold), call %d, with the key set failing = %v, want ErrKeySet and not ErrNoKey", call, err)
		}
	}
	if fetches := issuer.JWKSFetches(); fetches != 1+calls {
		t.Fatalf("the key set was read %d times, want %d: the first Key and one read for each call naming the unknown key id", fetches, 1+calls)
	}
}
