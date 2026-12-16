package rules

import (
	"errors"
	"fmt"
	"strings"
)

// Accepted is GitHub's X-Accepted-GitHub-Permissions: alternatives, any one of which is enough,
// each a conjunction of permissions, every one of which it needs.
type Accepted [][]Permission

// Permission is one permission at one level: read, write or admin; or GitHub's
// allows_permissionless_access at true, which every caller meets.
type Permission struct{ Name, Level string }

const permissionless = "allows_permissionless_access"

var errAccepted = errors.New("X-Accepted-GitHub-Permissions does not parse")

// ParseAccepted reads GitHub's X-Accepted-GitHub-Permissions: alternatives separated by
// semicolons, each permissions separated by commas, each name=level. It refuses a header that names
// nothing, an empty alternative or term, a name that is not lowercase letters, digits and
// underscores, and a level other than read, write and admin (true for
// allows_permissionless_access), since a check that read such a header leniently would pass what
// GitHub did not say.
func ParseAccepted(header string) (Accepted, error) {
	if strings.TrimSpace(header) == "" {
		return nil, fmt.Errorf("%w: it names no permission", errAccepted)
	}
	var a Accepted
	for _, alternative := range strings.Split(header, ";") {
		var all []Permission
		for _, term := range strings.Split(alternative, ",") {
			name, level, ok := strings.Cut(strings.TrimSpace(term), "=")
			switch {
			case !ok || !permissionName(name):
				return nil, fmt.Errorf("%w: %q is no name=level", errAccepted, term)
			case name == permissionless && level != "true":
				return nil, fmt.Errorf("%w: %s is %q, not true", errAccepted, permissionless, level)
			case name != permissionless && rank(level) == 0:
				return nil, fmt.Errorf("%w: %q is no level of read, write and admin", errAccepted, level)
			}
			all = append(all, Permission{Name: name, Level: level})
		}
		a = append(a, all)
	}
	return a, nil
}

func permissionName(s string) bool {
	for i, c := range []byte(s) {
		if !('a' <= c && c <= 'z' || c == '_' || i > 0 && '0' <= c && c <= '9') {
			return false
		}
	}
	return s != ""
}

// Satisfies reports whether held, a caller's permissions, meets one alternative of a whole:
// every permission it names at its level or above. allows_permissionless_access=true is met by
// anyone; an empty Accepted by no one.
func Satisfies(held map[string]string, a Accepted) bool {
	for _, alternative := range a {
		if len(alternative) == 0 {
			continue
		}
		met := true
		for _, p := range alternative {
			if p.Name == permissionless && p.Level == "true" {
				continue
			}
			if rank(p.Level) == 0 || rank(held[p.Name]) < rank(p.Level) {
				met = false
				break
			}
		}
		if met {
			return true
		}
	}
	return false
}

// rank orders GitHub's permission levels; 0 is no level.
func rank(level string) int {
	switch level {
	case "read":
		return 1
	case "write":
		return 2
	case "admin":
		return 3
	}
	return 0
}
