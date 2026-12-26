package legionclaim

import (
	"regexp"
	"strings"
)

var notProjectTokenRune = regexp.MustCompile(`[^a-z0-9]`)

func ProjectToken(project string) string {
	return notProjectTokenRune.ReplaceAllString(strings.ToLower(project), "")
}
