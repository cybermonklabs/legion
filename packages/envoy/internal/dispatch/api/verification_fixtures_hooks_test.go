//go:build testhooks

package api

import (
	"crypto/sha256"

	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
)

const verificationAgentTokenPrefixLength = apiaccess.AgentTokenPrefixLengthForTest

func verificationAgentToken() (string, [sha256.Size]byte) {
	return apiaccess.NewAgentTokenForTest()
}
