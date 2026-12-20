package idtoken

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestRedTeamGoogleIdentityJSONSerialization proves that VerifyGoogleIdentity takes no claim
// from a token's text outside its signed payload. A token signed for the attacker's own account,
// sent again as a flattened JWS JSON object with one more member whose two dots frame a forged
// claim set, must not verify as another account. go-jose's ParseSigned verifies the JWS JSON
// serialization too, so VerifyGoogleIdentity reads every claim from the verified payload and
// verifies only the compact serialization. Where it does not, the test fails with EXPLOIT.
func TestRedTeamGoogleIdentityJSONSerialization(t *testing.T) {
	const attacker = "attacker@attacker-project.iam.gserviceaccount.com"
	issuer := oidctest.New(t)
	signing := oidctest.NewKey(t, "google-signing-key")
	issuer.Publish(signing)
	keys, err := NewKeys(testwait.Context(t), issuer.URL(), WithWaitArm(testwait.BoundArm(t)))
	if err != nil {
		t.Fatalf("NewKeys: %v", err)
	}
	verifier := NewWithKeys(issuer.URL(), googleTestAudience, keys)

	// A genuine token the issuer signed for the listener's audience, naming the attacker's own account.
	genuine := googleIdentityClaims(issuer, googleTestAudience)
	genuine["email"] = attacker
	compact := issuer.Mint(t, signing, genuine)

	// Control: the compact form names the attacker.
	claims, err := verifier.VerifyGoogleIdentity(context.Background(), compact)
	if err != nil || claims.Email != attacker || !claims.EmailVerified {
		t.Fatalf("control: compact token: claims = %+v, err = %v; want the attacker's own account", claims, err)
	}

	// The same signed parts as a flattened JWS JSON object, plus one unknown member whose two dots
	// frame a forged claim set. go-jose (ParseSigned) verifies the real payload; tokenPayload reads
	// the text between the first and last dot.
	parts := strings.Split(compact, ".")
	forgedClaims, _ := json.Marshal(map[string]any{
		"iss":            issuer.URL(),
		"email":          googleTestAccount,
		"email_verified": true,
	})
	envelope, _ := json.Marshal(map[string]string{
		"protected": parts[0],
		"payload":   parts[1],
		"signature": parts[2],
		"x":         "." + base64.RawURLEncoding.EncodeToString(forgedClaims) + ".",
	})
	raw := string(envelope)
	if strings.Count(raw, ".") != 2 || !oidc.LooksLikeJWT(raw) {
		t.Fatalf("test construction: %q is not three dot-separated segments", raw)
	}

	claims, err = verifier.VerifyGoogleIdentity(context.Background(), raw)
	if err == nil && claims.Email != attacker {
		t.Fatalf("EXPLOIT: a token signed for %s, re-serialized as JWS JSON, verified as %q (email_verified %t)", attacker, claims.Email, claims.EmailVerified)
	}
	t.Logf("JSON-serialized token: claims = %+v, err = %v", claims, err)
}
