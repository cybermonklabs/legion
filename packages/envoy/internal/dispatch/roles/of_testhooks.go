//go:build testhooks

package roles

// Of is the set of roles.
func Of(roles ...Role) Set {
	var set Set
	for _, role := range roles {
		set |= Set(role)
	}
	return set
}
