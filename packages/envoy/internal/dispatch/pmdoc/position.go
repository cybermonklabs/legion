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

// contexts16 answers context16 for one text many times. It goes on from where the last context began, so contexts in the
// order of the text read it once between them, and not once each.
type contexts16 struct {
	value     string
	units, at int
}

func (c *contexts16) between(from, to int) string {
	if from < c.units {
		c.units, c.at = 0, 0
	}
	advance, splits := text.DisplayByte16(c.value[c.at:], from-c.units)
	findWork.Add(uint64(advance))
	c.at += advance
	c.units = from
	if splits {
		c.units--
	}
	return context16(c.value[c.at:], from-c.units, to-c.units)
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
