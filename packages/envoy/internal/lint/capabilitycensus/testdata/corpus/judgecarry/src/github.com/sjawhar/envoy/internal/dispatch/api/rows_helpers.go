package api

import (
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// errClaimUnread and errOwnerUnread are a predicate's answer that it cannot read what it judges.
var (
	errClaimUnread = errors.New("the claim cannot be read")
	errOwnerUnread = errors.New("the owner cannot be read")
)

func (s *server) handleHelpers(w http.ResponseWriter, r *http.Request) {
	if err := claimRefusal(r.Method); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
}

func (s *server) judgeHelpers(input string) (*ruleAtCall, error) {
	atCall, err := claimAtCall(claimRefusal(input), "whether another session claims the issue")
	if err != nil {
		return nil, err
	}
	if atCall != nil {
		return atCall, nil
	}
	return ownerAtCall(ownerRefusal(input), "who owns the issue")
}

func claimRefusal(state string) error {
	switch state {
	case "unread":
		return errClaimUnread
	case "claimed":
		return errorf(apicode.IssueClaimed, "another session claimed the issue")
	}
	return nil
}

// corpus: judgecarry/admitted-carry-helper
func claimAtCall(err error, detail string) (*ruleAtCall, error) {
	if errors.Is(err, errClaimUnread) {
		return ruleAtCallOf(apicode.IssueClaimed, detail, claimRefusal), nil
	}
	return nil, err
}

// ownerRefusal is the owner rule; only the judge's walk runs it.
func ownerRefusal(state string) error {
	switch state {
	case "unread":
		return errOwnerUnread
	case "impersonated":
		return errorf(apicode.ActorSessionMismatch, "the step names another owner")
	}
	return nil
}

// A named carry helper whose error position answers nil where the owner is unread.
// corpus: judgecarry/carry-helper-nil-path
func ownerAtCall(err error, detail string) (*ruleAtCall, error) {
	if errors.Is(err, errOwnerUnread) {
		return nil, nil
	}
	return nil, err
}
