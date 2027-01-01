package github

import (
	"encoding/base64"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

var tokenKinds = []tokenKind{accessTokenKind, refreshTokenKind}

func tokenForms(token string) []string {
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
	seal := newTokenSeal(testSigningKey)
	for _, kind := range tokenKinds {
		token := "ghu_e2eSealRow" + strings.Repeat("x", 20)
		sealed := seal.seal("person:alice", kind, token)
		for _, form := range tokenForms(token) {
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
	seal := newTokenSeal(testSigningKey)
	if a, b := seal.seal("person:alice", accessTokenKind, "ghu_one"), seal.seal("person:alice", accessTokenKind, "ghu_one"); a == b {
		t.Fatalf("sealing one token twice stored %q both times, want a fresh nonce each time", a)
	}
}

func TestGithubTokenSealBindsTheOwnerAndTheKind(t *testing.T) {
	t.Parallel()
	seal := newTokenSeal(signingKeys(t, "K1 K0"))
	for _, kind := range tokenKinds {
		sealed := seal.seal("person:alice", kind, "token-of-alice")
		if token, err := seal.open("person:bob", kind, sealed); err == nil {
			t.Errorf("alice's %v opened for bob as %q", kind, token)
		}
		for _, other := range tokenKinds {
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
	accounts := newTokenSeal(keys)
	people := newRefreshTokenSeal(keys)
	for _, kind := range tokenKinds {
		if token, err := people.open("alice@d.example", accounts.seal("alice@d.example", kind, "ghr_token")); err == nil {
			t.Errorf("a GitHub %v opened as a sign-in refresh token: %q", kind, token)
		}
		if token, err := accounts.open("alice@d.example", kind, people.seal("alice@d.example", "sign-in-refresh")); err == nil {
			t.Errorf("a sign-in refresh token opened as a GitHub %v: %q", kind, token)
		}
	}
}

func TestGithubTokenSealOpensAcrossARotationOnly(t *testing.T) {
	t.Parallel()
	for _, sealer := range []string{"K0", "K1 K0", "K0 K1"} {
		sealed := newTokenSeal(signingKeys(t, sealer)).seal("person:alice", refreshTokenKind, "ghr_"+sealer)
		for _, opener := range []string{"K1 K0", "K0 K1"} {
			token, err := newTokenSeal(signingKeys(t, opener)).open("person:alice", refreshTokenKind, sealed)
			if err != nil || token != "ghr_"+sealer {
				t.Errorf("a seal made under %q, opened under %q = %q, %v; want ghr_%s", sealer, opener, token, err, sealer)
			}
		}
	}
	sealed := newTokenSeal(signingKeys(t, "K2")).seal("person:alice", accessTokenKind, "ghu_k2")
	if token, err := newTokenSeal(signingKeys(t, "K1 K0")).open("person:alice", accessTokenKind, sealed); err == nil {
		t.Errorf("a seal made under K2 opened under \"K1 K0\" as %q", token)
	}
}

func TestGithubTokenSealRefusalsCarryNoSecret(t *testing.T) {
	t.Parallel()
	seal := newTokenSeal(testSigningKey)
	token := "ghu_secretSealedToken"
	sealed := seal.seal("person:alice", accessTokenKind, token)
	for name, stored := range map[string]string{
		"another person's row": sealed,
		"a plain token":        token,
		"a truncated value":    sealed[:len(sealed)/2],
		"another key's seal":   newTokenSeal(signingKeys(t, "K9")).seal("person:alice", accessTokenKind, token),
	} {
		owner := "person:alice"
		if name == "another person's row" {
			owner = "person:bob"
		}
		opened, err := seal.open(owner, accessTokenKind, stored)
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
			t.Errorf("newTokenSeal with no signing key returned a seal, want a panic")
		}
	}()
	newTokenSeal(auth.SigningKeys{})
}

func TestTheCheckRowsAgreeWithTheirGoCode(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	sealedForm := func(value string) bool {
		_, sealed := sealedTokenBody(value)
		return sealed
	}
	for _, column := range []string{"access_token", "refresh_token"} {
		name := "github_connections_" + column + "_check"
		t.Run(name, func(t *testing.T) {
			rows := append([]storetest.CheckRow{{Name: "NULL", Values: map[string]any{column: nil}, Go: true}},
				storetest.StringCheckRows(column, sealedForm, "gh1:", "gh1:AAAA", "gh2:AAAA", "GH1:AAAA", "", "token")...)
			storetest.HoldCheckRows(t, db, name, rows)
		})
	}
}
