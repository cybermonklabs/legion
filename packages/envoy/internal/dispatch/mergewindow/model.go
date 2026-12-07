// Package mergewindow judges whether a pull request may merge now or must wait for a ready pull
// request of higher delivery rank, or for a merge-queue entry that a queue read found at its head
// on the default branch, whose merge it would conflict with, or for a place in the repository's
// merge queue under its cap. This file holds the model the verdict reads; ready.go holds the
// readiness rule.
package mergewindow

import "time"

// CheckRunName is the name of the check run the window posts, and its one home: delivery never
// names it.
const CheckRunName = "merge-window"

// BotCheckRunName is the name of the check run Dispatch's merge bot posts
// (dispatch://INFRA-7964/spec). It passes on a pull request's head only after the group that
// head was tested in passed, so no readiness read before a group counts it: Ready leaves it out
// of the required checks, as it leaves out the window's own check (correction 1 of
// dispatch://INFRA-7964/artifact/plan-md). GitHub reads it at the queue entry and on each merge
// group. The window neither posts it nor reads it anywhere else.
const BotCheckRunName = "merge-bot"

// The mergeable answers the window keeps of a pull request at its head and base: GitHub's
// mergeable field as the facts record it (PullRequest.Mergeable).
const (
	// MergeableUnknown is no answer for this head and base: GitHub answered UNKNOWN or held no
	// answer while it computes the merge, its last CONFLICTING or MERGEABLE answer was given at
	// another head or base, or no read has answered yet. It is the zero value, so a pull request
	// whose answer was not read is neither mergeable nor conflicting.
	MergeableUnknown = ""
	// MergeableYes is GitHub's MERGEABLE at this head and base: its merge adds no conflict.
	MergeableYes = "MERGEABLE"
	// MergeableConflicting is GitHub's CONFLICTING at this head and base: its merge conflicts
	// with its base.
	MergeableConflicting = "CONFLICTING"
)

// GitHubCaller is the caller kind of every call the merge window makes to GitHub
// (githubrate.WithCaller): the reconcile's complete passes and refreshes
// (delivery.WindowReconcile), and the evaluator's passes, its token mints, the conflict worker's
// among them, and its check-run reads and writes. Dispatch's GitHub rate reading counts the
// window's calls of each installation under it, apart from every other caller.
const GitHubCaller = "merge_window"

// MergeWindowChannel wakes the evaluator when a repository's facts or publications change.
// An issue write that owes a link read and the end of that read also notify it, since they
// change whether the evaluator takes the pull request's rank as read.
const MergeWindowChannel = "dispatch_merge_window"

// The facts a pull request's Unread can name: each one whose last read failed, until a read or
// an event carries it again. Dispatch stores these names in its facts row except for UnreadCarry,
// which the evaluator sets only in memory.
const (
	UnreadState   = "state"          // the head the facts were read at and its draft flag
	UnreadReviews = "reviews"        // the reviewers' opinions
	UnreadChecks  = "checks"         // the failed checks at the head
	UnreadStack   = "stack"          // the GitHub stack the pull request is in
	UnreadQueue   = "queue"          // whether it is in the merge queue
	UnreadCarry   = "approval_carry" // the worker's forward-merge proof
)

// DeliveryRank is a pull request's place in the delivery order: its issue's resolved priority,
// then the issue's board rank. Known is false while the issue could not be read, and Unread then
// says what was not read; HasIssue is false for a pull request with no Dispatch issue, which
// ranks lowest.
type DeliveryRank struct {
	Known             bool
	Unread            string
	HasIssue          bool
	IssueKey, Project string
	Priority          *int
	BoardRank         string
}

// Approval is one reviewer's standing approval, at the commit it was given on, and when it was
// given (At, GitHub's submission time; zero where no record holds it).
type Approval struct {
	Reviewer, Commit string
	At               time.Time
}

// StackPlace is a pull request's GitHub stack and that stack's trunk branch.
type StackPlace struct {
	Number int
	Trunk  string
}

// PullRequest is one pull request as the window judges it. Head is its head row's head and
// FactsHead the head its recorded facts were read at. CarriedFrom marks each approved commit
// from which Head adds only forward merges of the base (the conflict worker's answer).
// FailedChecks are every failed check name at ChecksHead, and PassedChecks every check name
// GitHub concluded a success there. StackKnown says the stack was read at
// Head and BaseRef, and Stack nil then means no stack. Unread holds the facts' unread entries.
// QueueHead is the head the last queue read found it queued at, "" where no read found it queued:
// delivery marks UnreadQueue while a queued pull request's QueueHead differs from Head, and a
// QueueHead that is not "" and differs from Head makes the queue place unread on its own.
//
// QueueStay marks an unread queue place that the last complete read confirmed at the same
// head and base, including a layer in a stack that targets the default branch. A pending
// queue move clears the stay. The verdict does not treat an unread place as queued or ready.
// The evaluator keeps the published run at Head and posts no new one.
//
// Mergeable is GitHub's mergeable answer for Head and BaseRef as the last read that answered it
// gave it: MergeableConflicting, where its merge conflicts with its base, so it is not ready by
// its approval and holds nothing; MergeableYes, where GitHub answers that it merges; and
// MergeableUnknown, the zero value, where no read has answered either for this pair, because
// GitHub answered UNKNOWN or nothing while it computes the merge, because the answer was given
// at another head or base, or because no read has answered yet. The window refuses a conflicting
// pull request and asks nothing of the other two; the merge bot takes MergeableYes alone
// (mergebot.Ready).
type PullRequest struct {
	Number                            int
	Head, FactsHead, HeadRef, BaseRef string
	Draft, Queued                     bool
	QueueHead                         string
	Approvals                         []Approval
	CarriedFrom                       map[string]bool
	FailedChecks, PassedChecks        []string
	ChecksHead                        string
	Stack                             *StackPlace
	StackKnown                        bool
	Rank                              DeliveryRank
	Unread                            []string
	QueueStay                         bool
	Mergeable                         string
}

// Readiness is Ready's answer: whether the pull request is ready, on what Basis ("queued" or
// "approved at <sha7>"), or, when a fact Ready needs was not read, which one: Unread in words for
// the check's summary, and Fact by its name (UnreadState, UnreadReviews, UnreadCarry,
// UnreadChecks or UnreadQueue), for a reader that records it. Reason explains a settled refusal,
// such as GitHub's answer that the pull request conflicts with its base; it is "" for a refusal
// with nothing more to say. Failed is, for a refusal on a required check that failed at Head, the
// name of that check, "" for every other answer. Basis is for ready only. Since is when a pull
// request ready on its approval became ready: the time of the earliest standing approval that
// makes it ready, zero on the queued basis or where no such approval's time is recorded.
type Readiness struct {
	Ready                       bool
	Basis, Unread, Fact, Reason string
	Failed                      string
	Since                       time.Time
}

// QueueEntry is one entry of a repository's merge queue as the reconcile's last read of the
// queue found it: the pull request it names (Number, 0 where GitHub named none) at the head it
// names (Head), the entry's head commit (Group, "" where GitHub answered none), its place as
// GitHub numbers it (Position, 0 where none was read) and its state (State, GitHub's
// MergeQueueEntryState, or "" where none was read), and AgainstHeld, whether a client put it
// in the queue against a held verdict: the window's check posted at Head
// was a failure when a read of the queue first found it there.
type QueueEntry struct {
	Number, Position   int
	Head, Group, State string
	AgainstHeld        bool
}
