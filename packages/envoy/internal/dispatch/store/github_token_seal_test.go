package store

import (
	"encoding/base64"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
)

var githubTokenKinds = []githubTokenKind{githubAccessToken, githubRefreshToken}

func githubTokenForms(token string) []string {
	raw := []byte(token)
	return []string{
		token,
		base64.StdEncoding.EncodeToString(raw),
		base64.RawStdEncoding.EncodeToString(raw),
		base64.URLEncoding.EncodeToString(raw),
		base64.RawURLEncoding.EncodeToString(raw),
		hex.EncodeToString(raw),
	}
}

func TestGithubTokenSealRoundTripsAndHidesTheToken(t *testing.T) {
	t.Parallel()
	seal := newGithubTokenSeal(testSigningKey)
	for _, kind := range githubTokenKinds {
		token := "ghu_e2eSealRow" + strings.Repeat("x", 20)
		sealed := seal.seal("person:alice", kind, token)
		for _, form := range githubTokenForms(token) {
			if strings.Contains(sealed, form) {
				t.Errorf("the %v seal %q holds the token as %q", kind, sealed, form)
			}
		}
		opened, err := seal.open("person:alice", kind, sealed)
		if err != nil || opened != token {
			t.Errorf("open(%v) = %q, %v; want the token back", kind, opened, err)
		}
	}
}

func TestGithubTokenSealDrawsAFreshNonce(t *testing.T) {
	t.Parallel()
	seal := newGithubTokenSeal(testSigningKey)
	if a, b := seal.seal("person:alice", githubAccessToken, "ghu_one"), seal.seal("person:alice", githubAccessToken, "ghu_one"); a == b {
		t.Fatalf("sealing one token twice stored %q both times, want a fresh nonce each time", a)
	}
}

func TestGithubTokenSealBindsTheOwnerAndTheKind(t *testing.T) {
	t.Parallel()
	seal := newGithubTokenSeal(signingKeys(t, "K1 K0"))
	for _, kind := range githubTokenKinds {
		sealed := seal.seal("person:alice", kind, "token-of-alice")
		if token, err := seal.open("person:bob", kind, sealed); err == nil {
			t.Errorf("alice's %v opened for bob as %q", kind, token)
		}
		for _, other := range githubTokenKinds {
			if other == kind {
				continue
			}
			if token, err := seal.open("person:alice", other, sealed); err == nil {
				t.Errorf("alice's %v opened as her %v: %q", kind, other, token)
			}
		}
	}
}

func TestGithubTokenSealHasAPurposeOfItsOwn(t *testing.T) {
	t.Parallel()
	keys := signingKeys(t, "K1 K0")
	github := newGithubTokenSeal(keys)
	people := newRefreshTokenSeal(keys)
	for _, kind := range githubTokenKinds {
		if token, err := people.open("alice@d.example", github.seal("alice@d.example", kind, "ghr_token")); err == nil {
			t.Errorf("a GitHub %v opened as a sign-in refresh token: %q", kind, token)
		}
		if token, err := github.open("alice@d.example", kind, people.seal("alice@d.example", "sign-in-refresh")); err == nil {
			t.Errorf("a sign-in refresh token opened as a GitHub %v: %q", kind, token)
		}
	}
}

func TestGithubTokenSealOpensAcrossARotationOnly(t *testing.T) {
	t.Parallel()
	for _, sealer := range []string{"K0", "K1 K0", "K0 K1"} {
		sealed := newGithubTokenSeal(signingKeys(t, sealer)).seal("person:alice", githubRefreshToken, "ghr_"+sealer)
		for _, opener := range []string{"K1 K0", "K0 K1"} {
			token, err := newGithubTokenSeal(signingKeys(t, opener)).open("person:alice", githubRefreshToken, sealed)
			if err != nil || token != "ghr_"+sealer {
				t.Errorf("a seal made under %q, opened under %q = %q, %v; want ghr_%s", sealer, opener, token, err, sealer)
			}
		}
	}
	sealed := newGithubTokenSeal(signingKeys(t, "K2")).seal("person:alice", githubAccessToken, "ghu_k2")
	if token, err := newGithubTokenSeal(signingKeys(t, "K1 K0")).open("person:alice", githubAccessToken, sealed); err == nil {
		t.Errorf("a seal made under K2 opened under \"K1 K0\" as %q", token)
	}
}

func TestGithubTokenSealRefusalsCarryNoSecret(t *testing.T) {
	t.Parallel()
	seal := newGithubTokenSeal(testSigningKey)
	token := "ghu_secretSealedToken"
	sealed := seal.seal("person:alice", githubAccessToken, token)
	for name, stored := range map[string]string{
		"another person's row": sealed,
		"a plain token":        token,
		"a truncated value":    sealed[:len(sealed)/2],
		"another key's seal":   newGithubTokenSeal(signingKeys(t, "K9")).seal("person:alice", githubAccessToken, token),
	} {
		owner := "person:alice"
		if name == "another person's row" {
			owner = "person:bob"
		}
		opened, err := seal.open(owner, githubAccessToken, stored)
		if err == nil {
			t.Errorf("%s opened as %q, want a refusal", name, opened)
			continue
		}
		if strings.Contains(err.Error(), token) || strings.Contains(err.Error(), stored) {
			t.Errorf("the refusal of %s carries a secret: %q", name, err)
		}
	}
}

func TestGithubTokenSealNeedsASigningKey(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Errorf("newGithubTokenSeal with no signing key returned a seal, want a panic")
		}
	}()
	newGithubTokenSeal(auth.SigningKeys{})
}
