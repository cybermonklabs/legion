package api

import (
	"errors"
	"fmt"
	"net/http"
)

// Errors wrapped or ranged over on their way to the writer: a %w operand and each element of a
// slice literal are followed, and a %v of an error wraps nothing, so the writer answers it 500.

// errMarkGone is a mapped sentinel: writeHandlerError answers it 409.
var errMarkGone = errors.New("the mark is gone")

// markRefusal wraps the mapped sentinel with %w.
func markRefusal(text string) error {
	if text == "gone" {
		return fmt.Errorf("mark %s: %w", text, errMarkGone)
	}
	return nil
}

// The writer's error is followed through the %w to the mapped sentinel, and the judge reaches it.
// corpus: sink/admitted-wrap-w-mapped-sentinel
func (s *server) handleWrapW(w http.ResponseWriter, r *http.Request) {
	if err := markRefusal(r.Method); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) judgeWrapW(input string) (*ruleAtCall, error) {
	if err := markRefusal(input); err != nil {
		return nil, err
	}
	return nil, nil
}

// The rule's error formatted with %v keeps its text and drops what it was: the writer answers it
// 500, which is no refusal.
// corpus: sink/admitted-wrap-v-of-reached-refusal
func (s *server) handleWrapV(w http.ResponseWriter, r *http.Request) {
	if err := refuseRow(r.Method); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("refused: %v", err))
	}
}

func (s *server) judgeWrapV(input string) (*ruleAtCall, error) {
	if err := refuseRow(input); err != nil {
		return nil, err
	}
	return nil, nil
}

// keepRangeErr keeps the rule's error in a field of the server.
// corpus+: sink/range-literal-one-unfollowed
func (s *server) keepRangeErr(text string) {
	s.rangeErr = refuseRow(text)
}

// One element of the ranged literal is a field load.
// corpus: sink/range-literal-one-unfollowed
func (s *server) handleRange(w http.ResponseWriter, r *http.Request) {
	s.keepRangeErr(r.Method)
	for _, err := range []error{refuseRow(r.Method), s.rangeErr} {
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
}

func (s *server) judgeRange(input string) (*ruleAtCall, error) {
	if err := refuseRow(input); err != nil {
		return nil, err
	}
	return nil, nil
}
