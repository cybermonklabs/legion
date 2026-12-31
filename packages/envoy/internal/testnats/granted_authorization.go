package testnats

import "strings"

// GrantedAuthorization is the authorization block that StartGranted gives its server, for a server
// whose other settings the caller writes, such as a member of processhub.Config.
func GrantedAuthorization(users ...GrantedUser) string {
	return strings.TrimPrefix(grantedConfig(users), "jetstream {}\n")
}
