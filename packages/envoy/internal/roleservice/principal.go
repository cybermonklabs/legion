package roleservice

import (
	"crypto/sha256"
	"encoding/hex"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// PrincipalOf names the person or program behind a session's or an unnamed caller's rights, and is empty for one
// whom nobody verified, so that no two of those count as the same.
func PrincipalOf(scope native.CanonicalScope) string {
	if scope.OnBehalfOf == native.RoleUnverified {
		return ""
	}
	digest := sha256.Sum256([]byte(oauthwire.Principal(scope.OnBehalfOf, scope.Scope, scope.Projects, scope.ReadOnly)))
	return hex.EncodeToString(digest[:])
}
