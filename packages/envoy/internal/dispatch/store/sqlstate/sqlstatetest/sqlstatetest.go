// Package sqlstatetest finds the SQLSTATE codes that a log line or a printed error names.
package sqlstatetest

import (
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/sqlstate"
)

// InText reports whether text names one of codes, written as Postgres's errors print it: "SQLSTATE " and the code.
func InText(text string, codes ...string) bool {
	const codeLen = 5
	for {
		before, after, found := strings.Cut(text, "SQLSTATE ")
		if !found {
			return false
		}
		text = after
		if len(before) != 0 && wordByte(before[len(before)-1]) {
			continue
		}
		if len(after) < codeLen || len(after) > codeLen && wordByte(after[codeLen]) {
			continue
		}
		code := after[:codeLen]
		valid := true
		for i := range codeLen {
			if !codeByte(code[i]) {
				valid = false
				break
			}
		}
		if valid && sqlstate.Of(code).Is(codes...) {
			return true
		}
	}
}

func codeByte(c byte) bool { return '0' <= c && c <= '9' || 'A' <= c && c <= 'Z' }

func wordByte(c byte) bool { return codeByte(c) || 'a' <= c && c <= 'z' || c == '_' }
