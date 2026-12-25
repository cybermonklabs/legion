package api

import (
	"iter"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func (s *server) handleHeldAtCall(w http.ResponseWriter, r *http.Request) {
	for _, err := range []error{askedAboveRefusal(r.Method), heldClaimRefusal(r.Method), atCallScopeRefusal(r.Method)} {
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
}

func (s *server) handleDroppedAtCall(w http.ResponseWriter, r *http.Request) {
	for _, err := range []error{droppedAnchorRefusal(r.Method), atCallScopeRefusal(r.Method)} {
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
}

// judgeHeldAtCall answers first the at-call of the asks above the issue where one is held, then
// holds the claim's at-call while the scope rule may still refuse.
func (s *server) judgeHeldAtCall(input string) (*ruleAtCall, error) {
	if above, err := askedAboveAtCall([]string{input}); err != nil || above != nil {
		return above, err
	}
	var atCall *ruleAtCall
	if input == "unread" {
		atCall = ruleAtCallOf(apicode.IssueClaimed, "whether another session claims the issue", heldClaimRefusal)
	}
	if err := atCallScopeRefusal(input); err != nil {
		return nil, err
	}
	return atCall, nil
}

// judgeDroppedAtCall holds the anchor's at-call, and its return for a draft answers neither it nor
// a refusal.
func (s *server) judgeDroppedAtCall(input string) (*ruleAtCall, error) {
	var atCall *ruleAtCall
	if input == "unread" {
		atCall = ruleAtCallOf(apicode.AnchorMissing, "whether the anchor's mark is still in the document", droppedAnchorRefusal)
	}
	if input == "draft" {
		return nil, nil
	}
	if err := atCallScopeRefusal(input); err != nil {
		return nil, err
	}
	return atCall, nil
}

// corpus: judgecarry/admitted-held-atcall
func heldClaimRefusal(state string) error {
	if state == "claimed" {
		return errorf(apicode.IssueClaimed, "another session claimed the issue")
	}
	return nil
}

// corpus: judgecarry/held-atcall-dropped
func droppedAnchorRefusal(state string) error {
	if state == "unanchored" {
		return errorf(apicode.AnchorMissing, "the anchor's mark is gone")
	}
	return nil
}

func atCallScopeRefusal(state string) error {
	if state == "foreign" {
		return errorf(apicode.ProjectScope, "the write names another project")
	}
	return nil
}

// keysAbove is the sequence of the keys above an issue, as ancestorsToReopen gives its rows.
func keysAbove(keys []string) iter.Seq[string] {
	return func(yield func(string) bool) {
		for _, key := range keys {
			if !yield(key) {
				return
			}
		}
	}
}

// askedAboveAtCall answers the at-call or the error of the first key above whose asks hold
// either, from the body of the range over keysAbove, testing the error and then the at-call, as
// reopenAboveAskStatesAtCall does.
// corpus+: judgecarry/admitted-ranged-or-test-atcall
func askedAboveAtCall(keys []string) (*ruleAtCall, error) {
	for key := range keysAbove(keys) {
		if atCall, err := askedAtCall(key); err != nil || atCall != nil {
			return atCall, err
		}
	}
	return nil, nil
}

// askedAtCall names the asks rule at-call where the key holds an ask, and refuses a key gone.
func askedAtCall(key string) (*ruleAtCall, error) {
	switch key {
	case "gone":
		return nil, errRowGone
	case "asked":
		return ruleAtCallOf(apicode.DocSchema, "whether the documents above hold the ask, which only the write loads", askedAboveRefusal), nil
	}
	return nil, nil
}

// corpus: judgecarry/admitted-ranged-or-test-atcall
func askedAboveRefusal(state string) error {
	if state == "asked" {
		return errorf(apicode.DocSchema, "the documents above hold the ask")
	}
	return nil
}
