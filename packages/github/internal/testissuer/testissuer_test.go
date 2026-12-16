package testissuer_test

import (
	"testing"

	"github.com/sjawhar/envoy/githubwire/callerid"
	"github.com/sjawhar/legion/github/internal/testissuer"
)

// TestATokenItSignsVerifiesAsItsWorkload: the verifier the gateway runs takes the issuer's
// discovery, key set and tokens as a cluster's, and reads from a token the workload it was signed
// for.
func TestATokenItSignsVerifiesAsItsWorkload(t *testing.T) {
	t.Parallel()
	issuer := testissuer.Start(t)
	verifier, err := callerid.NewVerifier(t.Context(), callerid.Config{Issuer: issuer.URL(), Audience: "github-gateway", Client: issuer.Client()})
	if err != nil {
		t.Fatalf("start a verifier of the issuer: %v", err)
	}
	caller, err := verifier.Verify(t.Context(), issuer.Token(t, "dispatch", "envoy-broker", "github-gateway"))
	if err != nil {
		t.Fatalf("verify the issuer's token: %v", err)
	}
	want := callerid.Caller{Issuer: issuer.URL(), Namespace: "dispatch", ServiceAccount: "envoy-broker", Pod: "envoy-broker-0"}
	if caller != want {
		t.Fatalf("the token names %+v, want %+v", caller, want)
	}
	if _, err := verifier.Verify(t.Context(), issuer.Token(t, "dispatch", "envoy-broker", "another-audience")); err == nil {
		t.Fatal("a token for another audience verified")
	}
}
