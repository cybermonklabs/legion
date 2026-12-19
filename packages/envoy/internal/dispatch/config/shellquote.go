package config

import "strings"

// ShellQuote is s as one POSIX shell word, by the rule of @legion/envoy-client's shellQuote and
// scripts/dev-postgres.sh's quote: scripts/fixtures/shell-quote.json holds all three to it.
func ShellQuote(s string) string {
	if s == "" {
		return "''"
	}
	if strings.IndexFunc(s, unsafeInShell) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func unsafeInShell(r rune) bool {
	switch {
	case 'a' <= r && r <= 'z', 'A' <= r && r <= 'Z', '0' <= r && r <= '9':
		return false
	}
	return !strings.ContainsRune("_@%+=:,./-", r)
}
