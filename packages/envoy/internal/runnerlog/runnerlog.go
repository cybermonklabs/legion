package runnerlog

import (
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

func Say(w io.Writer, prefix, format string, args ...any) {
	fmt.Fprintln(w, Printable(prefix+fmt.Sprintf(format, args...)))
}

func Printable(s string) string {
	if !utf8.ValidString(s) || strings.ContainsFunc(s, escaped) {
		var b strings.Builder
		for i := 0; i < len(s); {
			r, size := utf8.DecodeRuneInString(s[i:])
			if (r == utf8.RuneError && size == 1) || escaped(r) {
				var quoted [12]byte
				escape := strconv.AppendQuote(quoted[:0], s[i:i+size])
				b.Write(escape[1 : len(escape)-1])
			} else {
				b.WriteString(s[i : i+size])
			}
			i += size
		}
		s = b.String()
	}
	return strings.ReplaceAll(s, "##[", `##\x5b`)
}

func escaped(r rune) bool {
	return unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp)
}
