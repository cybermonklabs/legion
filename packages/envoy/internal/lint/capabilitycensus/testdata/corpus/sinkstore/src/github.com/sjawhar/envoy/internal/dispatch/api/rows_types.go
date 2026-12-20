package api

import (
	"fmt"
	"net/http"
)

// Values whose type the census does not read as error-holding, which a write turns back into an
// error and answers.

// retiredError is an error only through its pointer, with no code of its own; writeHandlerError
// answers it 409.
type retiredError struct{ name string }

func (e *retiredError) Error() string { return e.name + " is retired" }

// readRetired is a Drops stop whose result's type implements error only through its pointer.
// corpus+: sink/pointer-error-answered
func readRetired(text string) (retiredError, bool) {
	if text == "retired" {
		return retiredError{name: text}, false
	}
	return retiredError{}, true
}

// corpus: sink/pointer-error-answered
func (s *server) handlePointerError(w http.ResponseWriter, r *http.Request) {
	retired, ok := readRetired(r.Method)
	if !ok {
		s.writeHandlerError(w, r, &retired)
	}
}

func (s *server) judgePointerError(input string) (*ruleAtCall, error) { return nil, nil }

// claimedError is a concrete error that also prints itself.
type claimedError struct{ by string }

func (e *claimedError) Error() string  { return "claimed by " + e.by }
func (e *claimedError) String() string { return e.by }

// readPrintable is a Drops stop whose result is an fmt.Stringer holding a concrete error.
// corpus+: sink/stringer-asserted-answered
func readPrintable(text string) fmt.Stringer {
	if text == "claimed" {
		return &claimedError{by: text}
	}
	return nil
}

// corpus: sink/stringer-asserted-answered
func (s *server) handleStringer(w http.ResponseWriter, r *http.Request) {
	if printed := readPrintable(r.Method); printed != nil {
		if err, ok := printed.(error); ok {
			s.writeHandlerError(w, r, err)
		}
	}
}

func (s *server) judgeStringer(input string) (*ruleAtCall, error) { return nil, nil }
