package github

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
)

const sealedTokenPrefix = "gh1:"

// TokenKeyInfo derives, from a signing key, the key that seals a person's GitHub tokens.
const TokenKeyInfo = "dispatch github account tokens v1"

type tokenKind int

const (
	accessTokenKind tokenKind = iota + 1
	refreshTokenKind
)

func (kind tokenKind) String() string {
	switch kind {
	case accessTokenKind:
		return "access"
	case refreshTokenKind:
		return "refresh"
	}
	return fmt.Sprintf("tokenKind(%d)", int(kind))
}

type tokenSeal struct {
	aeads []cipher.AEAD
}

func newTokenSeal(keys auth.SigningKeys) tokenSeal {
	if keys.Empty() {
		panic("dispatch: the GitHub token seal needs a signing key")
	}
	var seal tokenSeal
	for _, key := range keys.Derive(TokenKeyInfo) {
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

func tokenAdditionalData(owner string, kind tokenKind) []byte {
	return []byte(kind.String() + "\x00" + owner)
}

func (s tokenSeal) seal(owner string, kind tokenKind, token string) string {
	return sealedTokenPrefix + base64.RawURLEncoding.EncodeToString(s.aeads[0].Seal(nil, nil, []byte(token), tokenAdditionalData(owner, kind)))
}

// SealedTokenBody cuts the sealed form's prefix off a stored token, and reports whether value has it.
func SealedTokenBody(value string) (string, bool) {
	return strings.CutPrefix(value, sealedTokenPrefix)
}

func (s tokenSeal) open(owner string, kind tokenKind, sealed string) (string, error) {
	encoded, ok := SealedTokenBody(sealed)
	if !ok {
		return "", errors.New("the stored GitHub token is not in the sealed format " + sealedTokenPrefix)
	}
	ciphertext, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return "", errors.New("the sealed GitHub token is not base64url")
	}
	additional := tokenAdditionalData(owner, kind)
	for _, aead := range s.aeads {
		if token, err := aead.Open(nil, nil, ciphertext, additional); err == nil {
			return string(token), nil
		}
	}
	return "", errors.New("the sealed GitHub token does not open under any signing key for this owner and kind")
}
