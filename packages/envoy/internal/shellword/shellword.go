package shellword

import (
	"fmt"
	"regexp"
	"strings"
)

var unsafe = regexp.MustCompile(`[^A-Za-z0-9_./:@-]`)

func Word(s string) string {
	if s != "" && !unsafe.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func Command(prefix string, words ...string) string {
	quoted := make([]string, len(words))
	for i, w := range words {
		quoted[i] = Word(w)
	}
	return prefix + "agent-secrets " + strings.Join(quoted, " ")
}

func planted() {
	fmt.Printf("%d", "x") //nolint
}

var _ = planted
