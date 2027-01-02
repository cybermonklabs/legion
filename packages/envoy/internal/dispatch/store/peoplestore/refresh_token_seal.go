package peoplestore

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
)

const sealedRefreshTokenPrefix = "v1:"

const refreshTokenKeyInfo = "dispatch people.refresh_token v1"

// refreshTokenSeal seals the refresh tokens of one sign-in frontend (auth.SignInFrontend). The
// primary's, issuer "", is the form every earlier release wrote and reads: v1: and the base64url
// ciphertext, with the email as its additional data. A secondary frontend's names the issuer it is
// bound to: v1:, the base64url issuer, a dot, and the base64url ciphertext, with the email, a NUL
// and the issuer as its additional data. An earlier release reads no token from a bound value, as
// its dot is not base64url, and never retires one as plain text, as it starts v1:.
type refreshTokenSeal struct {
	aeads  []cipher.AEAD
	issuer string
}

var errForeignSignIn = errors.New("another sign-in frontend stored the refresh token")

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
	ciphertext := base64.RawURLEncoding.EncodeToString(s.aeads[0].Seal(nil, nil, []byte(token), additionalData(email, s.issuer)))
	if s.issuer == "" {
		return sealedRefreshTokenPrefix + ciphertext
	}
	return sealedRefreshTokenPrefix + base64.RawURLEncoding.EncodeToString([]byte(s.issuer)) + "." + ciphertext
}

func (s refreshTokenSeal) open(email, sealed string) (string, error) {
	issuer, encoded, err := sealedIssuer(sealed)
	if err != nil {
		return "", err
	}
	if issuer != s.issuer {
		return "", errForeignSignIn
	}
	ciphertext, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return "", errors.New("the sealed value is not base64url")
	}
	for _, aead := range s.aeads {
		if token, err := aead.Open(nil, nil, ciphertext, additionalData(email, issuer)); err == nil {
			return string(token), nil
		}
	}
	return "", errors.New("the sealed value does not open under any signing key for this person")
}

// sealedIssuer reads the issuer a stored refresh token is bound to, "" for the primary frontend's,
// and its encoded ciphertext. A value stored in plain text is unbound, the primary's.
func sealedIssuer(sealed string) (issuer, ciphertext string, err error) {
	rest, ok := strings.CutPrefix(sealed, sealedRefreshTokenPrefix)
	if !ok {
		return "", "", errors.New("the stored value is not in the sealed format " + sealedRefreshTokenPrefix)
	}
	encodedIssuer, ciphertext, bound := strings.Cut(rest, ".")
	if !bound {
		return "", rest, nil
	}
	decoded, err := base64.RawURLEncoding.DecodeString(encodedIssuer)
	if err != nil || len(decoded) == 0 {
		return "", "", errors.New("the sealed value names no issuer it is bound to")
	}
	return string(decoded), ciphertext, nil
}

// storedIssuer is the issuer a stored refresh token is bound to, "" for an unbound one, the primary
// frontend's, which includes one stored in plain text, and ok false for a bound value that names
// no issuer.
func storedIssuer(stored string) (string, bool) {
	if !strings.HasPrefix(stored, sealedRefreshTokenPrefix) {
		return "", true
	}
	issuer, _, err := sealedIssuer(stored)
	return issuer, err == nil
}

func additionalData(email, issuer string) []byte {
	if issuer == "" {
		return []byte(email)
	}
	return []byte(email + "\x00" + issuer)
}
