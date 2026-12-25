package api

import "net/http"

// keepFailed keeps the rule's error in a field of the server.
func (s *server) keepFailed(text string) {
	s.kept = refuseRow(text)
}

// A Holds stop that returns a kept failure, which its pins do not name.
// corpus: sink/holds-returns-kept-failure
func (s *server) keptFailure() error {
	return s.kept
}

// corpus+: sink/holds-returns-kept-failure
func (s *server) handleKept(w http.ResponseWriter, r *http.Request) {
	s.keepFailed(r.Method)
	if err := s.keptFailure(); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) judgeKept(input string) (*ruleAtCall, error) {
	if err := refuseRow(input); err != nil {
		return nil, err
	}
	return nil, nil
}

// keepFailedPinned keeps the rule's error in another field of the server.
func (s *server) keepFailedPinned(text string) {
	s.keptPinned = refuseRow(text)
}

// The same Holds stop shape, whose pins name the kept failure it returns.
// corpus: sink/admitted-holds-returns-kept-failure-pinned
func (s *server) keptFailurePinned() error {
	return s.keptPinned
}

// corpus+: sink/admitted-holds-returns-kept-failure-pinned
func (s *server) handleKeptPinned(w http.ResponseWriter, r *http.Request) {
	s.keepFailedPinned(r.Method)
	if err := s.keptFailurePinned(); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) judgeKeptPinned(input string) (*ruleAtCall, error) {
	if err := refuseRow(input); err != nil {
		return nil, err
	}
	return nil, nil
}
