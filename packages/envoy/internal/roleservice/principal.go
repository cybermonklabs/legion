package roleservice

import (
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

// PrincipalOf names the person or program behind a session's or an unnamed caller's rights, and is empty for one
// whom nobody verified, so that no two of those count as the same.
func PrincipalOf(scope native.CanonicalScope) string {
	if scope.OnBehalfOf == native.RoleUnverified {
		return ""
	}
	return rolelease.PrincipalDigest(oauthwire.Principal(scope.OnBehalfOf, scope.Scope, scope.Projects, scope.ReadOnly))
}
