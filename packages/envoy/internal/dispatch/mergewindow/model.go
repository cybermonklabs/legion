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

// BotCheckRunName is the name of the check run Dispatch's merge bot posts.
// It passes on a pull request's head only after the group that
// head was tested in passed, so no readiness read before a group counts it: Ready leaves it out
// of the required checks, as it leaves out the window's own check. GitHub reads it at the queue
// entry and on each merge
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
// an event carries it again. Approval.Proof holds the evaluator's derived proof separately. Which
// approval fact holds readiness depends on the repository's mode (Ready): an unread reviews fact
// in review mode alone, an unread approval check in check mode alone.
const (
	UnreadState         = "state"          // the head the facts were read at and its draft flag
	UnreadReviews       = "reviews"        // the reviewers' opinions
	UnreadChecks        = "checks"         // the checks at the head
	UnreadStack         = "stack"          // the GitHub stack the pull request is in
	UnreadQueue         = "queue"          // whether it is in the merge queue
	UnreadApprovalCheck = "approval_check" // the approval check at the head
)

// UnreadCarry identifies a derived approval proof that the evaluator could not read.
// It is a Readiness.Fact, never a stored PullRequest.Unread entry.
const UnreadCarry = "approval_carry"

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
// given (At, GitHub's submission time; zero where no record holds it). ReviewID changes when the
// reviewer approves the same commit again, making that a new input to the evaluator.
// Proof is derived, never a loader fact or part of a completed-input fingerprint. Its Ready
// means this approval stands at Head or carries through clean base merges, and every required
// conflict resolution has an independent read. Unread and Reason distinguish missing evidence
// from a settled refusal. Basis and Since are unused.
type Approval struct {
	Reviewer, Commit string
	ReviewID         int64
	At               time.Time
	Proof            Readiness `json:"-"`
}

// conflictMerge is a merge the base lacks with at least one parent the base holds, at any position.
// It has more than two parents, or its clean re-merge conflicts or writes another tree.
// Commit names the merge. Author and Committer are its linked GitHub logins as GitHub gives them,
// "" where GitHub links that actor to no account, which refuses an approval rather than leaving
// readiness unread; approvalRefusal compares them through normalizedLogin.
type conflictMerge struct {
	Commit, Author, Committer string
}

// StackPlace is a pull request's GitHub stack and that stack's trunk branch.
type StackPlace struct {
	Number int
	Trunk  string
}

// PullRequest is one pull request as the window judges it. Head is its head row's head and
// FactsHead the head its recorded facts were read at. FirstApproved is the pull request's first
// approved commit, preserved independently of its latest opinions. ApprovalReads holds
// the historical writer approvals that still record independent reads, including reviews made
// stale by later commits. Nil means that history was not read. Those reads do not establish
// readiness: an approval in Approvals must stand at Head or carry through clean base merges.
// Approvals, FirstApproved and ApprovalReads are the approval evidence of a repository in review
// mode; ApprovalCheck is that of one in check mode (Ready): GitHub's newest run of the configured
// approval check by the trusted App at Head, the head row's head, as the loader's last read there
// found it. It is nil where that read found none, and also where the check is unread (Unread holds
// UnreadApprovalCheck) and in review mode, where the loader reads none. Each mode reads only its
// own evidence.
// FailedChecks are every failed check name at ChecksHead, PassedChecks every name whose every
// check run and commit status there passed, and RunningChecks every name with a check run or a
// status there still running and none failed: delivery derives the three from one view of the
// head's checks (windowCheckResults), so no name is in two. SuccessfulChecks holds the names
// GitHub concluded success, excluding neutral and skipped runs. The merge bot requires these
// strict successes. StackKnown says the stack was read at Head and BaseRef, and Stack nil then
// means no stack. Unread holds the facts' unread entries.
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
	FirstApproved                     string
	ApprovalReads                     []Approval
	ApprovalCheck                     *ApprovalCheckRun
	FailedChecks                      []string
	PassedChecks                      []string
	RunningChecks                     []string
	SuccessfulChecks                  []string
	ChecksHead                        string
	Stack                             *StackPlace
	StackKnown                        bool
	Rank                              DeliveryRank
	Unread                            []string
	QueueStay                         bool
	Mergeable                         string
}

// Readiness is Ready's answer: whether the pull request is ready, on what Basis ("queued"; in
// review mode "approved at <sha7>", or "approved at <sha7>, carried across merges of <base>" for
// an approval of an earlier head that Head carries; in check mode "approval check <name> passed
// at <sha7>"), or, when a fact Ready needs was not read, which one. Reason explains a settled
// refusal: a conflict with the base; in review mode a resolution with no independent read when
// no approval makes the pull request ready; in check mode no run of the approval check by its
// App at the head, or one still running or concluded otherwise than success; or a required check
// that failed, still runs or has no run at the head. Basis is for ready only. Since is when a
// pull request ready on its approval became ready: in review mode the time of the earliest
// standing approval whose proof makes it ready, in check mode the time the approval check's run
// completed; zero on the queued basis or where no such time is recorded.
// Fact identifies an unread fact, and Failed names a required check that did not pass.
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
