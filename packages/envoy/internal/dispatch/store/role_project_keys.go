package store

import (
	"strings"

	"github.com/sjawhar/envoy/internal/contracts/keyshape"
)

// RoleProjectKeysSQL gives, for the role name in the SQL expression role, one expression for each place where the name can hold
// a project's key: before the dot of a claim, in a Legion role, and in the issue that a Legion worker works on. An expression is
// null where its place holds none. api's projectsNamedByRole is the same rule in Go, in the same order. translate upper-cases a
// token the same in every locale.
func RoleProjectKeysSQL(role string) [3]string {
	key, small := keyshape.ProjectKeyShape, strings.ToLower(keyshape.ProjectKeyShape)
	named := `regexp_replace(` + role + `, '^(?:_|` + key + `)\.([^.]+)$', '\1')`
	keyIn := func(pattern string) string {
		return `translate(substring(` + named + ` from '` + pattern + `'), 'abcdefghijklmnopqrstuvwxyz', 'ABCDEFGHIJKLMNOPQRSTUVWXYZ')`
	}
	return [3]string{
		`substring(` + role + ` from '^(` + key + `)\.[^.]+$')`,
		keyIn(`^legion-(` + small + `)-.`),
		keyIn(`^legion-[a-z0-9]+-(` + small + `)-[0-9]+-(?!controller$)[a-z][a-z0-9-]{0,31}$`),
	}
}
