package rolelease

import (
	"crypto/sha256"
	"encoding/hex"
)

// PrincipalDigest is how a Holder and a Caller name the person or program behind a session. text is what a listener
// records and compares for it (oauthwire.Principal). It is empty for an empty text.
func PrincipalDigest(text string) string {
	if text == "" {
		return ""
	}
	digest := sha256.Sum256([]byte(text))
	return hex.EncodeToString(digest[:])
}
