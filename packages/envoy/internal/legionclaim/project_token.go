package legionclaim

import (
	"regexp"
	"strings"
)

// notProjectTokenRune is every character a Legion project token drops.
var notProjectTokenRune = regexp.MustCompile(`[^a-z0-9]`)

// ProjectToken is the Legion project token of the Dispatch project project, as the daemon's
// claim.ProjectToken spells it: project lower-cased, every character but a-z and 0-9 dropped
// (INFRA is infra). It is "" for a project that holds no letter or digit, which no daemon serves.
func ProjectToken(project string) string {
	return notProjectTokenRune.ReplaceAllString(strings.ToLower(project), "")
}
