package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/plantstore"
)

// The routes of this file have two judges each, behind one declared judge that tests the body as
// the write does: the census holds each judge to the rules of the write's branch it answers for.

func init() {
	declareCapabilityJudge("POST /api/v2/atcall/branched", (*server).judgeBranched)
	declareCapabilityJudge("POST /api/v2/atcall/reopened", (*server).judgeReopened)
	declareCapabilityJudge("POST /api/v2/atcall/archived", (*server).judgeArchived)
}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/atcall/branched", Handler: s.handleBranched, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/atcall/reopened", Handler: s.handleReopened, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/atcall/archived", Handler: s.handleArchived, Versions: onlyV2}
})

type branchedInput struct{ close bool }

func (b branchedInput) closing() bool { return b.close }

func branchedOf(text string) branchedInput { return branchedInput{close: text == "close"} }

// Both branches of the write run Store.Close; only the judge of the closing branch names it.
func (s *server) handleBranched(w http.ResponseWriter, r *http.Request) {
	body := branchedOf(r.Method)
	if body.closing() {
		s.writeEach(w, r, store.Close(r.Method))
		return
	}
	s.writeEach(w, r, store.Close(r.URL.Path))
}

func (s *server) judgeBranched(input string) (*ruleAtCall, error) {
	body := branchedOf(input)
	if body.closing() {
		return s.judgeBranchedClose(input)
	}
	return s.judgeBranchedPlain(input)
}

func (s *server) judgeBranchedClose(input string) (*ruleAtCall, error) {
	return ruleAtCallOf(apicode.PreconditionFailed, "only the store's write decides it", (*plantstore.Store).Close), nil
}

func (s *server) judgeBranchedPlain(input string) (*ruleAtCall, error) {
	return nil, nil
}

// The same shape, where each judge names the rule its branch runs.
func (s *server) handleReopened(w http.ResponseWriter, r *http.Request) {
	body := branchedOf(r.Method)
	if body.closing() {
		s.writeEach(w, r, store.Reopen(r.Method))
		return
	}
	s.writeEach(w, r, store.Reopen(r.URL.Path))
}

func (s *server) judgeReopened(input string) (*ruleAtCall, error) {
	body := branchedOf(input)
	if body.closing() {
		return s.judgeReopenedClose(input)
	}
	return s.judgeReopenedPlain(input)
}

func (s *server) judgeReopenedClose(input string) (*ruleAtCall, error) {
	return ruleAtCallOf(apicode.PreconditionFailed, "only the store's write decides it", (*plantstore.Store).Reopen), nil
}

func (s *server) judgeReopenedPlain(input string) (*ruleAtCall, error) {
	return ruleAtCallOf(apicode.PreconditionFailed, "only the store's write decides it", (*plantstore.Store).Reopen), nil
}

// A write that does not test the body as its judge does: the census cannot tell which judge
// answers for which of its rules, so it holds each judge to every rule the write runs.
func (s *server) handleArchived(w http.ResponseWriter, r *http.Request) {
	s.writeEach(w, r, store.Archive(r.Method))
}

// corpus+: atcall/unpaired-judge-held-to-every-rule
func (s *server) judgeArchived(input string) (*ruleAtCall, error) {
	body := branchedOf(input)
	if body.closing() {
		return s.judgeArchivedClose(input)
	}
	return s.judgeArchivedPlain(input)
}

func (s *server) judgeArchivedClose(input string) (*ruleAtCall, error) {
	return ruleAtCallOf(apicode.PreconditionFailed, "only the store's write decides it", (*plantstore.Store).Archive), nil
}

func (s *server) judgeArchivedPlain(input string) (*ruleAtCall, error) {
	return nil, nil
}
