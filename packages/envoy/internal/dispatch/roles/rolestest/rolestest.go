// Package rolestest makes the role sets that tests name role by role. A process reads its own from its
// configuration (roles.Parse).
package rolestest

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/roles"

func Of(named ...roles.Role) roles.Set {
	var set roles.Set
	for _, role := range named {
		set |= roles.Set(role)
	}
	return set
}
