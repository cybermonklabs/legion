package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// Errors kept where a write reads them back: an error loaded from a field, a package variable, a
// slice element, a pointer the callee wrote through, an any, a captured variable, a channel or a
// recover reaches the writer with no origin the census follows.

// refuseRow is the rule whose refusal each store keeps.
func refuseRow(text string) error {
	if text == "claimed" {
		return errorf(apicode.IssueClaimed, "another session claimed the row")
	}
	return nil
}

// recordFailure is a Drops stop that keeps the rule's error in a field of the server.
func (s *server) recordFailure(text string) int {
	if err := refuseRow(text); err != nil {
		s.lastFailure = err
		return 0
	}
	return len(text)
}

// corpus: sink/stored-field-answered
func (s *server) handleStoredField(w http.ResponseWriter, r *http.Request) {
	_ = s.recordFailure(r.Method)
	_ = s.recordUnread(r.Method)
	if s.lastFailure != nil {
		s.writeHandlerError(w, r, s.lastFailure)
	}
}

func (s *server) judgeStoredField(input string) (*ruleAtCall, error) { return nil, nil }

// A Drops stop that keeps the rule's error in a field no write reads back.
// corpus: sink/admitted-stored-field-unread
func (s *server) recordUnread(text string) int {
	if err := refuseRow(text); err != nil {
		s.unreadFailure = err
		return 0
	}
	return len(text)
}

// lastCoverageErr is the last error recordPackage kept.
var lastCoverageErr error

// recordPackage is a Drops stop that keeps the rule's error in a package variable.
func recordPackage(text string) int {
	if err := refuseRow(text); err != nil {
		lastCoverageErr = err
		return 0
	}
	return len(text)
}

// corpus: sink/ow10-stored-package-var
func (s *server) handlePackageVar(w http.ResponseWriter, r *http.Request) {
	_ = recordPackage(r.Method)
	if lastCoverageErr != nil {
		s.writeHandlerError(w, r, lastCoverageErr)
	}
}

func (s *server) judgePackageVar(input string) (*ruleAtCall, error) { return nil, nil }

// fillFailures is a Drops stop that writes the rule's error into its slice parameter's element.
// corpus+: sink/slice-element-answered
func fillFailures(text string, failures []error) int {
	if err := refuseRow(text); err != nil {
		failures[0] = err
		return 0
	}
	return len(text)
}

// corpus: sink/slice-element-answered
func (s *server) handleSliceElement(w http.ResponseWriter, r *http.Request) {
	failures := make([]error, 1)
	_ = fillFailures(r.Method, failures)
	if failures[0] != nil {
		s.writeHandlerError(w, r, failures[0])
	}
}

func (s *server) judgeSliceElement(input string) (*ruleAtCall, error) { return nil, nil }

// readInto writes the rule's error through its pointer parameter.
// corpus+: sink/out-param-returned
func readInto(text string, out *error) {
	*out = refuseRow(text)
}

// loadFailure returns the error readInto wrote.
// corpus+: sink/out-param-returned
func (s *server) loadFailure(text string) error {
	var failure error
	readInto(text, &failure)
	return failure
}

// corpus: sink/out-param-returned
func (s *server) handleOutParam(w http.ResponseWriter, r *http.Request) {
	if err := s.loadFailure(r.Method); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) judgeOutParam(input string) (*ruleAtCall, error) {
	if err := refuseRow(input); err != nil {
		return nil, err
	}
	return nil, nil
}

// keepValue keeps the rule's error in a field of type any.
// corpus+: sink/any-field-asserted
func (s *server) keepValue(text string) {
	if err := refuseRow(text); err != nil {
		s.lastValue = err
	}
}

// corpus: sink/any-field-asserted
func (s *server) handleAnyField(w http.ResponseWriter, r *http.Request) {
	s.keepValue(r.Method)
	if err, ok := s.lastValue.(error); ok {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) judgeAnyField(input string) (*ruleAtCall, error) {
	if err := refuseRow(input); err != nil {
		return nil, err
	}
	return nil, nil
}

// keepCode keeps a refusal's code in a field of the server.
// corpus+: sink/code-field-written
func (s *server) keepCode(text string) {
	if text == "claimed" {
		s.lastCode = apicode.IssueClaimed
	}
}

// corpus: sink/code-field-written
func (s *server) handleCodeField(w http.ResponseWriter, r *http.Request) {
	s.keepCode(r.Method)
	if s.lastCode != (apicode.Code{}) {
		writeError(w, r, s.lastCode, "another session claimed the row")
	}
}

func (s *server) judgeCodeField(input string) (*ruleAtCall, error) { return nil, nil }

// keepErr keeps the rule's error in a field of the server.
// corpus+: sink/helper-returns-field
func (s *server) keepErr(text string) {
	s.lastErr = refuseRow(text)
}

// lastError returns the error keepErr kept.
// corpus+: sink/helper-returns-field
func (s *server) lastError() error {
	return s.lastErr
}

// corpus: sink/helper-returns-field
func (s *server) handleHelperField(w http.ResponseWriter, r *http.Request) {
	s.keepErr(r.Method)
	if err := s.lastError(); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) judgeHelperField(input string) (*ruleAtCall, error) {
	if err := refuseRow(input); err != nil {
		return nil, err
	}
	return nil, nil
}

// corpus: sink/captured-var-answered
func (s *server) handleCaptured(w http.ResponseWriter, r *http.Request) {
	var failure error
	record := func() { failure = refuseRow(r.Method) }
	record()
	if failure != nil {
		s.writeHandlerError(w, r, failure)
	}
}

func (s *server) judgeCaptured(input string) (*ruleAtCall, error) {
	if err := refuseRow(input); err != nil {
		return nil, err
	}
	return nil, nil
}

// corpus: sink/channel-receive-answered
func (s *server) handleChannel(w http.ResponseWriter, r *http.Request) {
	failures := make(chan error, 1)
	failures <- refuseRow(r.Method)
	if err := <-failures; err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) judgeChannel(input string) (*ruleAtCall, error) {
	if err := refuseRow(input); err != nil {
		return nil, err
	}
	return nil, nil
}

// panicRefusal panics with the rule's error.
// corpus+: sink/recovered-answered
func panicRefusal(text string) {
	if err := refuseRow(text); err != nil {
		panic(err)
	}
}

// corpus: sink/recovered-answered
func (s *server) handleRecovered(w http.ResponseWriter, r *http.Request) {
	defer func() {
		if value := recover(); value != nil {
			if err, ok := value.(error); ok {
				s.writeHandlerError(w, r, err)
			}
		}
	}()
	panicRefusal(r.Method)
}

func (s *server) judgeRecovered(input string) (*ruleAtCall, error) {
	if err := refuseRow(input); err != nil {
		return nil, err
	}
	return nil, nil
}

// buildFailure returns the rule's error as it is made.
func (s *server) buildFailure(text string) error {
	return refuseRow(text)
}

// The error the writer gets is followed to where it was made, and the judge reaches it.
// corpus: sink/admitted-followed-to-its-rule
func (s *server) handleFollowed(w http.ResponseWriter, r *http.Request) {
	if err := s.buildFailure(r.Method); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) judgeFollowed(input string) (*ruleAtCall, error) {
	if err := s.buildFailure(input); err != nil {
		return nil, err
	}
	return nil, nil
}
