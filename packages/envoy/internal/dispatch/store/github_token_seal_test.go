package store

import (
	"encoding/base64"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
)

// These rows hold the seal of the GitHub tokens a linked account keeps (githubTokenSeal), written
// ahead of it. It follows the sign-in pool's refresh-token seal (peoplestore/refresh_token_seal.go): AES-256-GCM
// under a key HKDF derives from the session signing keys, sealing under the current key and opening
// under any key of the set. It differs in three ways these rows hold. Its key has a purpose of its
// own, so neither seal opens the other's values. Its additional data binds the owner, the linked
// person the connection belongs to, and the token's kind, an access token or a refresh token, so a
// value moved to another person's row or to the other column does not open. And its errors carry
// neither the token nor the sealed value, so a refusal never writes either to a log.
//
// The production seam: newGithubTokenSeal(auth.SigningKeys) githubTokenSeal, with
// seal(owner string, kind githubTokenKind, token string) string and
// open(owner string, kind githubTokenKind, sealed string) (string, error), and the two kinds
// githubAccessToken and githubRefreshToken.

// githubTokenKinds is every kind of token the seal binds.
var githubTokenKinds = []githubTokenKind{githubAccessToken, githubRefreshToken}

// The token as stored text in every form a broken store could keep it in while looking sealed: in
// the clear, base64 with and without padding in both alphabets, and hexadecimal (PostgreSQL's
// rendering of bytea).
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

// A sealed token round-trips for its owner and kind, and the value stored holds the token in no
// clear or merely encoded form.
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

// Each seal draws a fresh nonce: one token sealed twice for one owner and kind stores two values.
func TestGithubTokenSealDrawsAFreshNonce(t *testing.T) {
	t.Parallel()
	seal := newGithubTokenSeal(testSigningKey)
	if a, b := seal.seal("person:alice", githubAccessToken, "ghu_one"), seal.seal("person:alice", githubAccessToken, "ghu_one"); a == b {
		t.Fatalf("sealing one token twice stored %q both times, want a fresh nonce each time", a)
	}
}

// A value moved to another person's row, or from one token column to the other, opens under no
// key: the owner and the kind are both authenticated.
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

// The GitHub seal's key has a purpose of its own: a value it seals is no sign-in refresh token,
// and a sign-in refresh token is no GitHub token, under the very same signing keys and owner.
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

// During a key rotation a seal either process makes opens under both orders of the set, and a set
// that never held the sealing key opens nothing.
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

// Every refusal says why without the token or the stored value: an open that fails is logged, and
// neither may reach a log.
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

// The seal refuses to exist without a key, as the refresh-token seal does: an empty set would
// seal under nothing.
func TestGithubTokenSealNeedsASigningKey(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Errorf("newGithubTokenSeal with no signing key returned a seal, want a panic")
		}
	}()
	newGithubTokenSeal(auth.SigningKeys{})
}
