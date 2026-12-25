package marks

import "github.com/sjawhar/envoy/listenerwire"

// HeadLife is what a stored context head shows of its context's life: Live, RetiredOwn,
// RetiredOther or Unreadable.
type HeadLife int

const (
	// Live is a head whose raw status is not retired.
	Live HeadLife = iota + 1
	// RetiredOwn is a head whose raw status is retired with no Retirement member: the session's own
	// stored retirement, also where the head keeps Lost.
	RetiredOwn
	// RetiredOther is a head whose raw status is retired with a Retirement member, by a request.
	RetiredOther
	// Unreadable is a head key that reads but whose value does not decode, which is no evidence of
	// retirement.
	Unreadable
)

// HeadState is a stored context head whose verified authority names its owner and binding.
type HeadState struct {
	Context  string
	Owner    string
	Binding  uint64
	Projects []string
	Revision uint64
	State    HeadLife
}

// HeadLifeOf is the life a decoded stored head shows, from its raw status and Retirement member
// alone.
func HeadLifeOf(head listenerwire.CatchupContextHead) HeadLife {
	switch {
	case head.Status != listenerwire.CatchupStatusRetired:
		return Live
	case head.Retirement == nil:
		return RetiredOwn
	}
	return RetiredOther
}

// EndCDue is whether the session's own retirement ends the mark of owner and binding by (c), from
// the session's stored heads: where heads hold a context of owner and binding, every such context
// retired by RetiredOwn; where they hold none, every context of owner at binding generation 0, of
// which there is at least one. unattributed, a head whose authority is unknown or a live head whose
// authority is unanswered, holds every end (c) of the session.
func EndCDue(owner string, binding uint64, heads []HeadState, unattributed bool) bool {
	if unattributed {
		return false
	}
	if due, found := allRetiredOwn(owner, binding, heads); found {
		return due
	}
	due, found := allRetiredOwn(owner, 0, heads)
	return found && due
}

func allRetiredOwn(owner string, binding uint64, heads []HeadState) (due, found bool) {
	due = true
	for _, h := range heads {
		if h.Owner == owner && h.Binding == binding {
			found = true
			due = due && h.State == RetiredOwn
		}
	}
	return due, found
}
