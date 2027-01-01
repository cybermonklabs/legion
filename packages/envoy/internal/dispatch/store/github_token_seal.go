package store

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
)

const sealedGithubTokenPrefix = "gh1:"

// GitHubTokenKeyInfo derives, from a signing key, the key that seals a person's GitHub tokens.
const GitHubTokenKeyInfo = "dispatch github account tokens v1"

type githubTokenKind int

const (
	githubAccessToken githubTokenKind = iota + 1
	githubRefreshToken
)

func (kind githubTokenKind) String() string {
	switch kind {
	case githubAccessToken:
		return "access"
	case githubRefreshToken:
		return "refresh"
	}
	return fmt.Sprintf("githubTokenKind(%d)", int(kind))
}

type githubTokenSeal struct {
	aeads []cipher.AEAD
}

func newGithubTokenSeal(keys auth.SigningKeys) githubTokenSeal {
	if keys.Empty() {
		panic("dispatch: the GitHub token seal needs a signing key")
	}
	var seal githubTokenSeal
	for _, key := range keys.Derive(GitHubTokenKeyInfo) {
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

func githubTokenAdditionalData(owner string, kind githubTokenKind) []byte {
	return []byte(kind.String() + "\x00" + owner)
}

func (s githubTokenSeal) seal(owner string, kind githubTokenKind, token string) string {
	return sealedGithubTokenPrefix + base64.RawURLEncoding.EncodeToString(s.aeads[0].Seal(nil, nil, []byte(token), githubTokenAdditionalData(owner, kind)))
}

func sealedGitHubTokenBody(value string) (string, bool) {
	return strings.CutPrefix(value, sealedGithubTokenPrefix)
}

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
