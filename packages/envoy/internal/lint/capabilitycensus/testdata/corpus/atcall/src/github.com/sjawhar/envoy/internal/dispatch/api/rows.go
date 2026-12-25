package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/plantstore"
)

var store = &plantstore.Store{}

func (s *server) writeEach(w http.ResponseWriter, r *http.Request, errs ...error) {
	for _, err := range errs {
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
}

func (s *server) handleHeld(w http.ResponseWriter, r *http.Request) {
	s.writeEach(w, r, store.Hold(r.Method))
}

func (s *server) judgeHeld(input string) (*ruleAtCall, error) {
	return ruleAtCallOf(apicode.PreconditionFailed, "only the store's write decides it", (*plantstore.Store).Hold), nil
}

func (s *server) handleStamped(w http.ResponseWriter, r *http.Request) {
	s.writeEach(w, r, store.Stamp(r.Method))
}

func (s *server) judgeStamped(input string) (*ruleAtCall, error) {
	return ruleAtCallOf(apicode.PreconditionFailed, "only the store's write decides it", (*plantstore.Store).Stamp), nil
}

func (s *server) handleMarked(w http.ResponseWriter, r *http.Request) {
	s.writeEach(w, r, store.Mark(r.Method))
}

func (s *server) judgeMarked(input string) (*ruleAtCall, error) {
	_ = ruleAtCallOf(apicode.PreconditionFailed, "only the store's write decides it", (*plantstore.Store).Mark)
	return nil, nil
}

func (s *server) handleSealed(w http.ResponseWriter, r *http.Request) {
	s.writeEach(w, r, store.Seal(r.Method))
}

func (s *server) sealAtCall(input string) (*ruleAtCall, error) {
	return ruleAtCallOf(apicode.PreconditionFailed, "only the store's write decides it", (*plantstore.Store).Seal), nil
}

func (s *server) judgeSealed(input string) (*ruleAtCall, error) {
	if _, err := s.sealAtCall(input); err != nil {
		return nil, err
	}
	return nil, nil
}

// corpus: atcall/same-code
func refuseSameCode(state string) error {
	if state == "stale" {
		return errorf(apicode.PreconditionFailed, "the precondition is stale")
	}
	return nil
}

func (s *server) handleLocked(w http.ResponseWriter, r *http.Request) {
	s.writeEach(w, r, store.Lock(r.Method), refuseSameCode(r.Method))
}

func (s *server) judgeLocked(input string) (*ruleAtCall, error) {
	return ruleAtCallOf(apicode.PreconditionFailed, "only the store's write decides it", (*plantstore.Store).Lock), nil
}

func (s *server) handleNoted(w http.ResponseWriter, r *http.Request) {
	s.writeEach(w, r, store.Note(r.Method))
}

// corpus: atcall/rule-with-no-reason
func (s *server) judgeNoted(input string) (*ruleAtCall, error) {
	return ruleAtCallOf(apicode.PreconditionFailed, "only the store's write decides it", (*plantstore.Store).Note), nil
}
