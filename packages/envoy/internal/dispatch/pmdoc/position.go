package pmdoc

import (
	"fmt"
	"unicode/utf8"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

func slice16(value string, from, to int) (string, error) {
	start, startSplits := text.DisplayByte16(value, from)
	stop, stopSplits := text.DisplayByte16(value[start:], to-from)
	if startSplits || stopSplits {
		return "", fmt.Errorf("pmdoc: range %d-%d cuts a surrogate pair", from, to)
	}
	cut := value[start : start+stop]
	if !utf8.ValidString(cut) {
		return string([]rune(cut)), nil
	}
	return cut, nil
}

func context16(value string, from, to int) string {
	start, startSplits := text.DisplayByte16(value, from)
	length := to - from
	if startSplits {
		length++
	}
	stop, stopSplits := text.DisplayByte16(value[start:], length)
	if stopSplits {
		_, width := utf8.DecodeRuneInString(value[start+stop:])
		stop += width
	}
	cut := value[start : start+stop]
	if !utf8.ValidString(cut) {
		return string([]rune(cut))
	}
	return cut
}
