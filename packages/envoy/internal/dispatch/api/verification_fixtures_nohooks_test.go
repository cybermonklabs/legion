//go:build !testhooks

package api

import (
	"crypto/sha256"

	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
)

const verificationAgentTokenPrefixLength = 8 // access.agentTokenPrefixLength

func verificationAgentToken() (string, [sha256.Size]byte) {
	plaintext := auth.RandomToken(apiaccess.PersonalAgentTokenPrefix, 32)
	return plaintext, sha256.Sum256([]byte(plaintext))
}
