package oidc

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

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

	genuine := googleIdentityClaims(issuer, googleTestAudience)
	genuine["email"] = attacker
	compact := issuer.Mint(t, signing, genuine)

	claims, err := verifier.VerifyGoogleIdentity(context.Background(), compact)
	if err != nil || claims.Email != attacker || !claims.EmailVerified {
		t.Fatalf("control: compact token: claims = %+v, err = %v; want the attacker's own account", claims, err)
	}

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
	if strings.Count(raw, ".") != 2 || !LooksLikeJWT(raw) {
		t.Fatalf("test construction: %q is not three dot-separated segments", raw)
	}

	claims, err = verifier.VerifyGoogleIdentity(context.Background(), raw)
	if err == nil && claims.Email != attacker {
		t.Fatalf("EXPLOIT: a token signed for %s, re-serialized as JWS JSON, verified as %q (email_verified %t)", attacker, claims.Email, claims.EmailVerified)
	}
	t.Logf("JSON-serialized token: claims = %+v, err = %v", claims, err)
}
