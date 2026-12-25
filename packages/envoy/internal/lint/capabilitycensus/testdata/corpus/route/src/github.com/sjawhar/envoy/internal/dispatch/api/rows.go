package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/plantstore"
)

var store = &plantstore.Store{}

func (s *server) handlePlain(w http.ResponseWriter, r *http.Request) {
	if err := store.Mark(r.Method); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) judgePlain(input string) (*ruleAtCall, error) { return nil, nil }

// checkProvedByCI is the rule both at-call routes' judges name: only CI's own record decides it.
func checkProvedByCI(state string) error {
	if state == "proved" {
		return errorf(apicode.PreconditionFailed, "CI proved this check")
	}
	return nil
}

// corpus: route/atcall-unnamed
func refuseAfterProof(state string) error {
	if state == "closed" {
		return errorf(apicode.IssueClosed, "the issue is closed")
	}
	return nil
}

func (s *server) handleUnnamed(w http.ResponseWriter, r *http.Request) {
	for _, err := range []error{checkProvedByCI(r.Method), refuseAfterProof(r.Method)} {
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
}

func (s *server) judgeUnnamed(input string) (*ruleAtCall, error) {
	return ruleAtCallOf(apicode.PreconditionFailed, "only CI's own record decides it", checkProvedByCI), nil
}

// corpus: route/admitted-atcall
func refuseAfterProofNamed(state string) error {
	if state == "closed" {
		return errorf(apicode.IssueClosed, "the issue is closed")
	}
	return nil
}

func (s *server) handleNamed(w http.ResponseWriter, r *http.Request) {
	for _, err := range []error{checkProvedByCI(r.Method), refuseAfterProofNamed(r.Method)} {
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
}

func (s *server) judgeNamed(input string) (*ruleAtCall, error) {
	return ruleAtCallOf(apicode.PreconditionFailed, "only CI's own record decides it, and the closed-issue rule after it", checkProvedByCI), nil
}
