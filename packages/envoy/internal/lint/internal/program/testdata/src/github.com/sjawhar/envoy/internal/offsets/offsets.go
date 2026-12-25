// Package offsets reads an offset with a function of its own package (offset) and with an equal
// one of another package (units.Offset), each of which answers a plain error, and answers that
// error as a SpanError at the check after the call: the summary keeps both calls, each with the
// translation its check makes.
package offsets

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/offsets/units"
)

type SpanError struct{ Reason string }

func (e *SpanError) Error() string { return e.Reason }

func offset(body string, at int) (int, error) {
	if at < 0 || at > len(body) {
		return 0, fmt.Errorf("offset %d is outside the body", at)
	}
	return at, nil
}

func Own(body string, at int) (int, error) {
	from, err := offset(body, at) // want `kept result 1 carried true needs "err != nil" #1`
	if err != nil {
		return 0, &SpanError{Reason: err.Error()}
	}
	return from, nil
}

func Imported(body string, at int) (int, error) {
	from, err := units.Offset(body, at) // want `kept result 1 carried true needs "err != nil" #1`
	if err != nil {
		return 0, &SpanError{Reason: err.Error()}
	}
	return from, nil
}
