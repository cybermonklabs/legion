package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func (s *server) handleHeldAtCall(w http.ResponseWriter, r *http.Request) {
	for _, err := range []error{heldClaimRefusal(r.Method), atCallScopeRefusal(r.Method)} {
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

// judgeHeldAtCall holds the claim's at-call while the scope rule may still refuse.
func (s *server) judgeHeldAtCall(input string) (*ruleAtCall, error) {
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
