package peoplestore

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
)

const sealedRefreshTokenPrefix = "v1:"

const refreshTokenKeyInfo = "dispatch people.refresh_token v1"

type refreshTokenSeal struct {
	aeads []cipher.AEAD
}

func newRefreshTokenSeal(keys auth.SigningKeys) refreshTokenSeal {
	if keys.Empty() {
		panic("dispatch: the refresh-token seal needs a signing key")
	}
	var seal refreshTokenSeal
	for _, key := range keys.Derive(refreshTokenKeyInfo) {
		block, err := aes.NewCipher(key)
		if err != nil {
			panic(fmt.Sprintf("dispatch: refresh-token cipher: %v", err))
		}
		aead, err := cipher.NewGCMWithRandomNonce(block)
		if err != nil {
			panic(fmt.Sprintf("dispatch: refresh-token AEAD: %v", err))
		}
		seal.aeads = append(seal.aeads, aead)
	}
	return seal
}

func (s refreshTokenSeal) seal(email, token string) string {
	return sealedRefreshTokenPrefix + base64.RawURLEncoding.EncodeToString(s.aeads[0].Seal(nil, nil, []byte(token), []byte(email)))
}

func (s refreshTokenSeal) open(email, sealed string) (string, error) {
	encoded, ok := strings.CutPrefix(sealed, sealedRefreshTokenPrefix)
	if !ok {
		return "", errors.New("the stored value is not in the sealed format " + sealedRefreshTokenPrefix)
	}
	ciphertext, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return "", errors.New("the sealed value is not base64url")
	}
	for _, aead := range s.aeads {
		if token, err := aead.Open(nil, nil, ciphertext, []byte(email)); err == nil {
			return string(token), nil
		}
	}
	return "", errors.New("the sealed value does not open under any signing key for this person")
}
