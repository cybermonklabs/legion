package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"golang.org/x/sync/errgroup"
)

// The forms that carry no mapped error, and the forms beside them that can: an error that none of
// the writer's mappings can match is answered 500, which is no refusal, so the census reports it
// only where the error can carry a mapped one.

// A Group's Wait answers the error a function its Go was given returned: a kept value's method.
// corpus: sink/errgroup-wait-answered
func (s *server) handleGroupWait(w http.ResponseWriter, r *http.Request) {
	var group errgroup.Group
	group.Go(func() error { return errMarkGone })
	if err := group.Wait(); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) judgeGroupWait(input string) (*ruleAtCall, error) { return nil, nil }

// lockState decodes a lock word, and refuses a stale one with the writer's mapped sentinel.
type lockState struct{ word string }

func (l *lockState) UnmarshalJSON(data []byte) error {
	if string(data) == `"stale"` {
		return errMarkGone
	}
	l.word = string(data)
	return nil
}

// markedClaim decodes a claim, and refuses a null one with the writer's mapped sentinel.
type markedClaim struct{ mark string }

func (m *markedClaim) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		return errMarkGone
	}
	m.mark = string(data)
	return nil
}

// An any field can hold a pointer to a module type whose UnmarshalJSON json calls.
// corpus: sink/unmarshal-any-field
func (s *server) handleAnyFieldDecode(w http.ResponseWriter, r *http.Request) {
	body := struct{ Claim any }{Claim: &markedClaim{}}
	if err := json.Unmarshal([]byte(r.Header.Get("Body")), &body); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) judgeAnyFieldDecode(input string) (*ruleAtCall, error) { return nil, nil }

// A field of type T whose *T has UnmarshalJSON: json calls it on the addressable field.
// corpus: sink/unmarshal-field-unmarshaler
func (s *server) handleFieldUnmarshaler(w http.ResponseWriter, r *http.Request) {
	var body struct{ Lock lockState }
	if err := json.Unmarshal([]byte(r.Header.Get("Body")), &body); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) judgeFieldUnmarshaler(input string) (*ruleAtCall, error) { return nil, nil }

// json.Unmarshal(data, &t) for a T whose *T has UnmarshalJSON.
// corpus: sink/unmarshal-pointer-method-sentinel
func (s *server) handleMarkedClaim(w http.ResponseWriter, r *http.Request) {
	var claim markedClaim
	if err := json.Unmarshal([]byte(r.Header.Get("Body")), &claim); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) judgeMarkedClaim(input string) (*ruleAtCall, error) { return nil, nil }

// claimEnvelope embeds markedClaim, so it has the promoted (*markedClaim).UnmarshalJSON.
type claimEnvelope struct {
	markedClaim
}

// corpus: sink/unmarshal-promoted-method
func (s *server) handleClaimEnvelope(w http.ResponseWriter, r *http.Request) {
	var envelope claimEnvelope
	if err := json.Unmarshal([]byte(r.Header.Get("Body")), &envelope); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) judgeClaimEnvelope(input string) (*ruleAtCall, error) { return nil, nil }

// stamped holds only inert types: time.Time's UnmarshalJSON reaches no module code.
type stamped struct {
	At   time.Time
	Note string
}

// corpus: sink/admitted-unmarshal-time-field
func (s *server) handleStamped(w http.ResponseWriter, r *http.Request) {
	var body stamped
	if err := json.Unmarshal([]byte(r.Header.Get("Body")), &body); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) judgeStamped(input string) (*ruleAtCall, error) { return nil, nil }

// A format that is not a constant can hold a %w for the mapped sentinel it is given.
// corpus: sink/errorf-format-not-constant
func (s *server) handleFormat(w http.ResponseWriter, r *http.Request) {
	if format := r.Header.Get("Format"); format != "" {
		s.writeHandlerError(w, r, fmt.Errorf(format, errMarkGone))
	}
}

func (s *server) judgeFormat(input string) (*ruleAtCall, error) { return nil, nil }

// corpus: sink/admitted-errorf-constant-no-wrap
func (s *server) handlePlainErrorf(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Key") == "" {
		s.writeHandlerError(w, r, fmt.Errorf("no key on %s", r.URL.Path))
	}
}

func (s *server) judgePlainErrorf(input string) (*ruleAtCall, error) { return nil, nil }

// %v prints the mapped sentinel and wraps nothing, so the error carries no mapped one.
// corpus: sink/admitted-errorf-verb-v-of-sentinel
func (s *server) handlePrintedSentinel(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Key") == "" {
		s.writeHandlerError(w, r, fmt.Errorf("mark: %v", errMarkGone))
	}
}

func (s *server) judgePrintedSentinel(input string) (*ruleAtCall, error) { return nil, nil }

// An indexed %w wraps the mapped sentinel as a plain %w does.
// corpus: sink/errorf-indexed-wrap
func (s *server) handleIndexedWrap(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Key") == "" {
		s.writeHandlerError(w, r, fmt.Errorf("x: %[1]w", errMarkGone))
	}
}

func (s *server) judgeIndexedWrap(input string) (*ruleAtCall, error) { return nil, nil }

// A bad index prints BADINDEX and takes no argument, so the %w after it wraps the mapped sentinel.
// corpus: sink/wrap-bad-index-mapped-sentinel
func (s *server) handleBadIndexWrap(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Key") == "" {
		s.writeHandlerError(w, r, fmt.Errorf("%[x]v: %w", errMarkGone))
	}
}

func (s *server) judgeBadIndexWrap(input string) (*ruleAtCall, error) { return nil, nil }

// staleMark is a module error outside the writer's mapped set whose Is answers true for the mapped
// sentinel, so errors.Is(err, errMarkGone) matches it.
type staleMark struct{ mark string }

func (e staleMark) Error() string        { return "stale mark " + e.mark }
func (e staleMark) Is(target error) bool { return target == errMarkGone }

// corpus: sink/is-method-matches-sentinel
func (s *server) handleStaleMark(w http.ResponseWriter, r *http.Request) {
	if mark := r.Header.Get("Mark"); mark != "" {
		s.writeHandlerError(w, r, staleMark{mark: mark})
	}
}

func (s *server) judgeStaleMark(input string) (*ruleAtCall, error) { return nil, nil }

// No module type implements context.Context in this tree, so ctx.Err() is context.Canceled or
// context.DeadlineExceeded, which no mapping matches.
// corpus: sink/admitted-ctx-err
func (s *server) handleContextErr(w http.ResponseWriter, r *http.Request) {
	if err := r.Context().Err(); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) judgeContextErr(input string) (*ruleAtCall, error) { return nil, nil }
