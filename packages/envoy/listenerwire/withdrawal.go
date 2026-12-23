package listenerwire

import (
	"crypto/sha256"
	"encoding/hex"
)

const WithdrawalReportKeyPrefix = "envoy.dead-letter.withdrawn."

type WithdrawalRequest struct {
	Role string   `json:"role"`
	Keys []string `json:"keys"`
}

func withdrawalDigest(role, originalKey string) [sha256.Size]byte {
	return sha256.Sum256([]byte(role + "\x00" + originalKey))
}

func WithdrawalMarkKey(role, originalKey string) string {
	digest := withdrawalDigest(role, originalKey)
	return hex.EncodeToString(digest[:])
}

func WithdrawalReportKey(role, originalKey string) string {
	digest := withdrawalDigest(role, originalKey)
	var result [len(WithdrawalReportKeyPrefix) + sha256.Size*2]byte
	copy(result[:], WithdrawalReportKeyPrefix)
	hex.Encode(result[len(WithdrawalReportKeyPrefix):], digest[:])
	return string(result[:])
}
