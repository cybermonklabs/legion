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

// Faults is the four planted faults, each with the rule it breaks.
func Faults() []Fault {
	return []Fault{
		{Name: "BoardRankFirst", Breaks: RuleHeld, Plant: BoardRankFirst},
		{Name: "EqualRankHolds", Breaks: RuleHeld, Plant: EqualRankHolds},
		{Name: "QueuedWithdrawn", Breaks: RuleQueued, Plant: QueuedWithdrawn},
		{Name: "UnreadLinkSucceeds", Breaks: RuleUnread, Plant: UnreadLinkSucceeds},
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
// other.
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

// eachPull is s with change applied to a copy of each of its pull requests.
func eachPull(s mergewindow.Snapshot, change func(*mergewindow.PullRequest)) mergewindow.Snapshot {
	s.PullRequests = slices.Clone(s.PullRequests)
	for i := range s.PullRequests {
		change(&s.PullRequests[i])
	}
	return s
}
