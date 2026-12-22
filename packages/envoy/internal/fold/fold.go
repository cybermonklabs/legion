// Package fold holds the module's one case fold that lowers ASCII letters and nothing else.
// strings.ToLower and strings.EqualFold fold Unicode, and Unicode lowers some non-ASCII letters
// onto ASCII ones — U+212A KELVIN SIGN to k, U+0130 to i with a combining dot — so an address
// nobody listed would compare equal to one somebody did. A comparison is sound only while both of
// its sides fold the same way, so every person's login and every account address an admission
// compares goes through this one function: the sign-in that writes a login (oidc.WorkspaceLogin,
// the Cognito username rule), the canonical form that compares logins (Login, which Dispatch's and
// the broker's CanonicalLogin both read, and which internal/ciphertoken reads the broker's person
// in) and the listener's account lists. So do the airlock's host and header names
// (internal/cipher/proxyrules and its proxy port), whose Lean model folds exactly this way, so a
// change here is a change to that model's contract, and Dispatch's document-name match, which
// envoy-client ranks the same way. LoginSQL spells Login in SQL, for a statement that compares a
// stored login with one Login folded in Go.
package fold

import (
	"strings"
	"unicode"
)

// ASCII is s with A-Z lowered and every other character kept. On ASCII text it is
// strings.ToLower, byte for byte, so a login written in ASCII compares exactly as it did when
// strings.ToLower folded it.
func ASCII(s string) string {
	for i := range len(s) {
		if 'A' <= s[i] && s[i] <= 'Z' {
			b := []byte(s)
			for j := i; j < len(b); j++ {
				if 'A' <= b[j] && b[j] <= 'Z' {
					b[j] += 'a' - 'A'
				}
			}
			return string(b)
		}
	}
	return s
}

// EqualASCII compares as ASCII(a) == ASCII(b) without copying either string.
func EqualASCII(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range len(a) {
		x, y := a[i], b[i]
		if x == y {
			continue
		}
		if 'A' <= x && x <= 'Z' {
			x += 'a' - 'A'
		}
		if 'A' <= y && y <= 'Z' {
			y += 'a' - 'A'
		}
		if x != y {
			return false
		}
	}
	return true
}

func Login(login string) string {
	return ASCII(strings.TrimSpace(login))
}

// LoginSQL is Login spelled in SQL over the text expression login: every Unicode white space
// trimmed from both ends, as strings.TrimSpace trims it, and the ASCII letters lowered and nothing
// else, as ASCII lowers them. Postgres's lower() would fold a non-ASCII letter too (U+212A KELVIN
// SIGN to "k"), and a btrim() with no set trims the space alone, so either would name a person
// other than the one the writer names.
func LoginSQL(login string) string {
	return `translate(btrim(` + login + `, '` + WhiteSpaceSQL + `'), 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')`
}

// WhiteSpaceSQL is every character unicode.IsSpace reports, the set strings.TrimSpace trims, as
// the body of a SQL string literal. None of them is a quote.
var WhiteSpaceSQL = func() string {
	var set strings.Builder
	for _, span := range unicode.White_Space.R16 {
		for r := rune(span.Lo); r <= rune(span.Hi); r += rune(span.Stride) {
			set.WriteRune(r)
		}
	}
	for _, span := range unicode.White_Space.R32 {
		for r := rune(span.Lo); r <= rune(span.Hi); r += rune(span.Stride) {
			set.WriteRune(r)
		}
	}
	return set.String()
}()
