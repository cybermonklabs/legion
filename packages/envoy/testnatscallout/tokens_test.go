package testnatscallout

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/identity"
)

// UnsignedToken's token reads back through ReadUnsignedToken as the account and the two times it
// was made with, to the second, a JWT's grain; ServiceToken answers it as a Kubernetes account's
// caller, and as a Google account's where the Verifier says google. A token that is no JWT, and one
// whose claims are no base64 JSON, are refused.
func TestUnsignedTokenReadsBackThroughTheVerifier(t *testing.T) {
	const account = "system:serviceaccount:example-ns:example-daemon"
	issued := time.Unix(1_800_000_000, 0)
	expiry := issued.Add(time.Hour)
	raw := UnsignedToken(account, issued.Add(400*time.Millisecond), expiry)

	got, google, gotIssued, gotExpiry, err := ReadUnsignedToken(t.Context(), raw)
	if err != nil || got != account || google || !gotIssued.Equal(issued) || !gotExpiry.Equal(expiry) {
		t.Fatalf("ReadUnsignedToken = %q, %t, %s, %s, %v; want %q, false, %s, %s, nil", got, google, gotIssued, gotExpiry, err, account, issued, expiry)
	}
	caller, err := ServiceToken(ReadUnsignedToken)(t.Context(), raw)
	want := identity.Caller{Account: identity.Account{Kind: kubernetesAccountKind, Address: account}, IssuedAt: issued, Expiry: expiry}
	if err != nil || caller != want {
		t.Fatalf("ServiceToken(ReadUnsignedToken) = %+v, %v; want %+v", caller, err, want)
	}
	googleVerifier := func(ctx context.Context, raw string) (string, bool, time.Time, time.Time, error) {
		account, _, issued, expiry, err := ReadUnsignedToken(ctx, raw)
		return account, true, issued, expiry, err
	}
	if caller, err := ServiceToken(googleVerifier)(t.Context(), raw); err != nil || caller.Account.Kind != googleAccountKind {
		t.Fatalf("ServiceToken of a Verifier that says google = %+v, %v; want the %q kind", caller, err, googleAccountKind)
	}
	for _, bad := range []string{"no-jwt", "a.b", "header.!!!.unsigned", "header.bm90IGpzb24.unsigned"} {
		if _, _, _, _, err := ReadUnsignedToken(t.Context(), bad); err == nil {
			t.Errorf("ReadUnsignedToken(%q) read it; want it refused", bad)
		}
		if _, err := ServiceToken(ReadUnsignedToken)(t.Context(), bad); err == nil {
			t.Errorf("ServiceToken(ReadUnsignedToken)(%q) answered a caller; want the refusal", bad)
		}
	}
}
