// Package shellword quotes text as POSIX shell words, for the command lines the agent-secrets CLI
// and its secret stores print for a person to run. It holds no store and no CLI state, so a
// package that prints a command imports it without the secret-store seam.
package shellword

import (
	"regexp"
	"strings"
)

// unsafe is any character outside the set a POSIX shell reads literally in a bare word.
var unsafe = regexp.MustCompile(`[^A-Za-z0-9_./:@-]`)

// Word is s as one shell word: bare when every character is literal, else single-quoted with each
// `'` closed, escaped and reopened.
func Word(s string) string {
	if s != "" && !unsafe.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// Command is the agent-secrets command line a form prints for the person to run: prefix (the
// writer's RerunPrefix, which carries the sign-in), agent-secrets, then words, each a Word, so
// running it signs in the same way.
func Command(prefix string, words ...string) string {
	quoted := make([]string, len(words))
	for i, w := range words {
		quoted[i] = Word(w)
	}
	return prefix + "agent-secrets " + strings.Join(quoted, " ")
}
