package oidc

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
)

func TestReasonNamesEveryClass(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"malformed", fmt.Errorf("%w: payload is not base64url", ErrMalformed), "malformed"},
		{"issuer", fmt.Errorf("%w: %q, want %q", ErrIssuer, "https://other", "https://mine"), "issuer"},
		{"audience", fmt.Errorf("%w: %q, want %q", ErrAudience, []string{"dispatch"}, "envoy"), "audience"},
		{"expired", fmt.Errorf("%w at 2026-01-01T00:00:00Z", ErrExpired), "expired"},
		{"not yet valid", fmt.Errorf("%w: issued at 2026-01-01T00:00:00Z", ErrNotYetValid), "not-yet-valid"},
		{"cancelled", fmt.Errorf("%w: %v", ErrCancelled, context.Canceled), "cancelled"},
		{"issuer unavailable", fmt.Errorf("%w: %w", ErrIssuerUnavailable, fmt.Errorf("%w: https://issuer.example/keys answered 503", ErrKeySet)), "unavailable"},
		{"signature", ErrSignature, "signature"},
		{"an error carrying no sentinel", errors.New("something else"), "signature"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Reason(tc.err); got != tc.want {
				t.Fatalf("Reason(%v) = %q, want %q", tc.err, got, tc.want)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestVerifyDoesNotCallAnEndedRequestAForgery(t *testing.T) {
	issuer := oidctest.New(t)
	signing := issuer.PublishKey(t, "signing-key")
	verifier, err := New(context.Background(), issuer.URL(), testAudience)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	token := issuer.Mint(t, signing, issuer.Claims(testSubject, testAudience))

	issuer.DelayKeys(2 * time.Second)

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = verifier.Verify(cancelled, token)
	if !errors.Is(err, ErrCancelled) {
		t.Fatalf("Verify on an ended context = %v, want ErrCancelled", err)
	}
	if errors.Is(err, ErrSignature) {
		t.Fatalf("an ended request was classified as a signature failure: %v", err)
	}
	if got := Reason(err); got != "cancelled" {
		t.Fatalf("Reason = %q, want %q", got, "cancelled")
	}
}

func TestEndedRequestOutranksTheTokensOwnFault(t *testing.T) {
	issuer := oidctest.New(t)
	keys, signing := keysFor(t, issuer, "signing-key")
	verifier := NewWithKeys(issuer.URL(), testAudience, keys)
	forged := issuer.Mint(t, oidctest.NewKey(t, signing.KeyID()),
		issuer.Claims(testSubject, testAudience))

	if _, err := verifier.Verify(context.Background(), forged); !errors.Is(err, ErrSignature) {
		t.Fatalf("on a live context the forgery = %v, want ErrSignature", err)
	}

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := verifier.Verify(cancelled, forged); Reason(err) != "cancelled" {
		t.Fatalf("on an ended context the forgery = %q, want cancelled", Reason(err))
	}

	wrongAudience := issuer.Claims(testSubject, testAudience)
	wrongAudience["aud"] = []string{"somebody-else"}
	claimBad := issuer.Mint(t, signing, wrongAudience)

	if _, err := verifier.Verify(context.Background(), claimBad); !errors.Is(err, ErrAudience) {
		t.Fatalf("on a live context the wrong audience = %v, want ErrAudience", err)
	}
	if _, err := verifier.Verify(cancelled, claimBad); Reason(err) != "cancelled" {
		t.Fatalf("on an ended context the wrong audience = %q, want cancelled", Reason(err))
	}
}

func TestAKeySetOutageIsNotAForgery(t *testing.T) {
	issuer := oidctest.New(t)
	keys, signing := keysFor(t, issuer, "signing-key")
	keys.FailureSpacing = 0
	verifier := NewWithKeys(issuer.URL(), testAudience, keys)
	sound := issuer.Mint(t, signing, issuer.Claims(testSubject, testAudience))

	issuer.FailKeys(http.StatusInternalServerError)
	_, err := verifier.Verify(context.Background(), sound)
	if !errors.Is(err, ErrIssuerUnavailable) {
		t.Fatalf("Verify while the key set answers 500 = %v, want ErrIssuerUnavailable", err)
	}
	if errors.Is(err, ErrSignature) {
		t.Fatalf("a key-set outage was classified as a signature failure: %v", err)
	}
	if got := Reason(err); got != "unavailable" {
		t.Fatalf("Reason = %q, want %q", got, "unavailable")
	}
	if strings.Contains(err.Error(), sound) {
		t.Errorf("Verify error %q repeats the token", err)
	}

	issuer.FailKeys(0)
	if _, err := verifier.Verify(context.Background(), sound); err != nil {
		t.Fatalf("Verify once the key set reads again: %v", err)
	}

	forged := issuer.Mint(t, oidctest.NewKey(t, "never-published"), issuer.Claims(testSubject, testAudience))
	_, err = verifier.Verify(context.Background(), forged)
	if !errors.Is(err, ErrSignature) {
		t.Fatalf("a token signed by a key the issuer never published = %v, want ErrSignature", err)
	}
	if errors.Is(err, ErrIssuerUnavailable) {
		t.Fatalf("a key id the issuer publishes nothing under was classified as an outage: %v", err)
	}
	if got := Reason(err); got != "signature" {
		t.Fatalf("Reason = %q, want %q", got, "signature")
	}
}
