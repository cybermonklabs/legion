package store

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
)

// sealedGithubTokenPrefix leads every GitHub token Dispatch keeps sealed: the format's version, so
// a value in any other form is told apart and refused instead of tried.
const sealedGithubTokenPrefix = "gh1:"

// githubTokenKeyInfo is the HKDF info the GitHub token key is derived with: a purpose of its own,
// so the key differs from the refresh-token seal's (peoplestore's refreshTokenKeyInfo) and from every other key
// derived from the same signing key, and neither seal opens the other's values.
const githubTokenKeyInfo = "dispatch github account tokens v1"

// githubTokenKind is which of a linked GitHub account's tokens a sealed value holds. The seal
// authenticates it beside the owner, so a value moved from one token column to the other opens
// under no key.
type githubTokenKind int

const (
	// githubAccessToken is the user access token GitHub issued for the linked account.
	githubAccessToken githubTokenKind = iota + 1
	// githubRefreshToken is the refresh token that renews it.
	githubRefreshToken
)

// String names the kind as the sealed value's additional data binds it.
func (kind githubTokenKind) String() string {
	switch kind {
	case githubAccessToken:
		return "access"
	case githubRefreshToken:
		return "refresh"
	}
	return fmt.Sprintf("githubTokenKind(%d)", int(kind))
}

// githubTokenSeal seals the tokens of a linked GitHub account, as peoplestore's refreshTokenSeal seals the
// sign-in pool's refresh tokens: AES-256-GCM under a key HKDF derives from each session signing key
// (DISPATCH_SIGNING_KEY), with a fresh random nonce for each seal. It seals under the current key
// and opens under any key of the set, trying each in turn, so a value sealed before a rotation
// opens while every process moves. Its additional data binds the owner, the linked person the
// connection belongs to, and the token's kind, so a value moved to another person's row or to the
// other token column opens under no key. A database dump alone holds no usable token.
type githubTokenSeal struct {
	aeads []cipher.AEAD
}

// newGithubTokenSeal is the seal under keys. It panics for an empty set, as peoplestore's newRefreshTokenSeal
// does: an empty set would seal under nothing.
func newGithubTokenSeal(keys auth.SigningKeys) githubTokenSeal {
	if keys.Empty() {
		panic("dispatch: the GitHub token seal needs a signing key")
	}
	var seal githubTokenSeal
	for _, key := range keys.Derive(githubTokenKeyInfo) {
		block, err := aes.NewCipher(key)
		if err != nil {
			panic(fmt.Sprintf("dispatch: GitHub token cipher: %v", err))
		}
		aead, err := cipher.NewGCMWithRandomNonce(block)
		if err != nil {
			panic(fmt.Sprintf("dispatch: GitHub token AEAD: %v", err))
		}
		seal.aeads = append(seal.aeads, aead)
	}
	return seal
}

// githubTokenAdditionalData is what a seal of owner's token of kind authenticates beside its
// ciphertext: the kind and the owner, the kind first so no owner's text can end where another
// kind's would begin.
func githubTokenAdditionalData(owner string, kind githubTokenKind) []byte {
	return []byte(kind.String() + "\x00" + owner)
}

// seal is token sealed for owner as a token of kind, under the current signing key.
func (s githubTokenSeal) seal(owner string, kind githubTokenKind, token string) string {
	return sealedGithubTokenPrefix + base64.RawURLEncoding.EncodeToString(s.aeads[0].Seal(nil, nil, []byte(token), githubTokenAdditionalData(owner, kind)))
}

// sealedGitHubTokenBody is what follows the sealed form's prefix in value, and false for a value
// in any other form, which open refuses.
func sealedGitHubTokenBody(value string) (string, bool) {
	return strings.CutPrefix(value, sealedGithubTokenPrefix)
}

// open is the token sealed holds for owner as a token of kind, sealed under any of the signing
// keys. Its error never carries the token or the stored value: a value in another format, one that
// does not decode, and one sealed under no key of the set, for another owner or as another kind
// each fail with a fixed message.
func (s githubTokenSeal) open(owner string, kind githubTokenKind, sealed string) (string, error) {
	encoded, ok := sealedGitHubTokenBody(sealed)
	if !ok {
		return "", errors.New("the stored GitHub token is not in the sealed format " + sealedGithubTokenPrefix)
	}
	ciphertext, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return "", errors.New("the sealed GitHub token is not base64url")
	}
	additional := githubTokenAdditionalData(owner, kind)
	for _, aead := range s.aeads {
		if token, err := aead.Open(nil, nil, ciphertext, additional); err == nil {
			return string(token), nil
		}
	}
	return "", errors.New("the sealed GitHub token does not open under any signing key for this owner and kind")
}
