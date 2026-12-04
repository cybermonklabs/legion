package replay

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// Fault is a planted fault: a change to the snapshot the evaluator judges (Options.Plant) that
// makes the window break one rule of R3, which Judge must then name.
type Fault struct {
	Name   string
	Breaks Rule
	Plant  func(mergewindow.Snapshot) mergewindow.Snapshot
}

// Faults is the six planted faults, each with the rule it breaks.
func Faults() []Fault {
	return []Fault{
		{Name: "BoardRankFirst", Breaks: RuleHeld, Plant: BoardRankFirst},
		{Name: "EqualRankHolds", Breaks: RuleHeld, Plant: EqualRankHolds},
		{Name: "QueuedWithdrawn", Breaks: RuleQueued, Plant: QueuedWithdrawn},
		{Name: "UnreadLinkSucceeds", Breaks: RuleUnread, Plant: UnreadLinkSucceeds},
		{Name: "QueueLeftOut", Breaks: RuleFree, Plant: QueueLeftOut},
		{Name: "StackLeftOut", Breaks: RuleFree, Plant: StackLeftOut},
	}
}

// BoardRankFirst ranks by board rank before priority: every issue's priority is read as none,
// so the board rank alone orders two issues of one project, and a lower-priority pull request
// earlier on the board holds a higher-priority one.
func BoardRankFirst(s mergewindow.Snapshot) mergewindow.Snapshot {
	return eachPull(s, func(p *mergewindow.PullRequest) {
		if p.Rank.Known && p.Rank.HasIssue {
			p.Rank.Priority = nil
		}
	})
}

// EqualRankHolds reads every issue as one project's, so two pull requests of one priority in
// different projects, which rank equal, are ordered by their board ranks, and one holds the
// other. Neither pull request of the fixture it makes hold, #7 and #8, is in the merge queue, so
// the hold is no entry's, which R25 allows at any rank.
func EqualRankHolds(s mergewindow.Snapshot) mergewindow.Snapshot {
	return eachPull(s, func(p *mergewindow.PullRequest) {
		if p.Rank.Known && p.Rank.HasIssue {
			p.Rank.Project = ""
		}
	})
}

// QueuedWithdrawn reads every queued pull request as not queued, so one that a ready pull
// request of higher rank conflicts with is held while it is in the queue.
func QueuedWithdrawn(s mergewindow.Snapshot) mergewindow.Snapshot {
	return eachPull(s, func(p *mergewindow.PullRequest) { p.Queued = false })
}

// UnreadLinkSucceeds reads a rank that was not read as "no Dispatch issue", so a pull request
// whose issue link was not read can get a new success.
func UnreadLinkSucceeds(s mergewindow.Snapshot) mergewindow.Snapshot {
	return eachPull(s, func(p *mergewindow.PullRequest) {
		if !p.Rank.Known {
			p.Rank = mergewindow.DeliveryRank{Known: true}
		}
	})
}

// QueueLeftOut leaves every pull request in the merge queue out of the snapshot the evaluator
// judges. The true evaluator holds a pull request behind an entry already in the queue, at any
// rank (R25, dispatch://INFRA-7805): it holds the fixture's #10, whose head conflicts with the
// queued #9's, behind #9. The plant hides the queued entries from it, so it sees no entry to hold
// one behind and frees #10, which breaks (b).
func QueueLeftOut(s mergewindow.Snapshot) mergewindow.Snapshot {
	s.PullRequests = slices.DeleteFunc(slices.Clone(s.PullRequests), queuedAndRead)
	return s
}

// StackLeftOut hides every pull request's GitHub stack from the evaluator, reading each pull
// request as in no stack, so no ready upper layer lends its rank to a lower layer (R7). In the
// fixture it leaves #14 at its own P3 rank instead of #15's P1 rank, so the evaluator frees #16
// (P2) even though #16's head conflicts with #14's, which breaks (b).
func StackLeftOut(s mergewindow.Snapshot) mergewindow.Snapshot {
	return eachPull(s, func(p *mergewindow.PullRequest) {
		p.Stack = nil
		p.StackKnown = true
		p.Unread = slices.DeleteFunc(slices.Clone(p.Unread), func(u string) bool { return u == mergewindow.UnreadStack })
	})
}

// QueueRanksFirst is a control, not a fault: it ranks every pull request in the merge queue
// above every priority Dispatch gives (P0 to P3), so even an evaluator that holds only behind
// ready work of higher rank holds a pull request whose head adds a conflict to an entry already
// in the queue behind that entry, whatever their ranks in Dispatch: the hold R25 asks for, in
// which Judge must find no break. In the fixture it holds #10 (P1) behind the queued #9 (P3).
func QueueRanksFirst(s mergewindow.Snapshot) mergewindow.Snapshot {
	first := -1
	return eachPull(s, func(p *mergewindow.PullRequest) {
		if queuedAndRead(*p) {
			p.Rank.Known, p.Rank.Unread, p.Rank.HasIssue, p.Rank.Priority = true, "", true, &first
		}
	})
}

// queuedAndRead is whether p is in the merge queue by a queue fact that was read, as the
// evaluator reads one.
func queuedAndRead(p mergewindow.PullRequest) bool {
	return p.Queued && !slices.Contains(p.Unread, mergewindow.UnreadQueue)
}

// eachPull is s with change applied to a copy of each of its pull requests.
func eachPull(s mergewindow.Snapshot, change func(*mergewindow.PullRequest)) mergewindow.Snapshot {
	s.PullRequests = slices.Clone(s.PullRequests)
	for i := range s.PullRequests {
		change(&s.PullRequests[i])
	}
	return s
}
