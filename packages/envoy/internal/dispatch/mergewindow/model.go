// Package mergewindow judges whether a pull request may merge now or must wait for a ready pull
// request of higher delivery rank, or for a merge-queue entry that a queue read found at its head
// on the default branch, whose merge it would conflict with, or for a place in the repository's
// merge queue under its cap. This file holds the model the verdict reads; ready.go holds the
// readiness rule.
package mergewindow

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
)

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
// among them, its check-run reads and writes, and its writes of HeldLabel (Evaluator.Labels).
// Dispatch's GitHub rate reading counts the window's calls of each installation under it, apart
// from every other caller.
const GitHubCaller = "merge_window"

// MergeWindowChannel wakes the evaluator when a repository's facts or publications change.
// An issue write that owes a link read and the end of that read also notify it, since they
// change whether the evaluator takes the pull request's rank as read. Run's other wake is the
// commit of any event (api.EventsChannel, which migration 0107's trigger notifies; cmd/dispatch
// passes both): every write that can move an issue's delivery rank, a move of its board rank, a
// status change to or from done, or a blocked_by link added or removed, appends its event in its
// own transaction, and each pass reads every rank anew, a moved one changing the snapshot's
// fingerprint (fingerprintOf).
const MergeWindowChannel = "dispatch_merge_window"

// The facts a pull request's Unread can name: each one whose last read failed, until a read or
// an event carries it again. Which approval fact holds readiness depends on the repository's mode
// (Ready): an unread reviews fact in review mode alone, an unread approval check in check mode
// alone.
const (
	UnreadState         = "state"          // the head the facts were read at and its draft flag
	UnreadReviews       = "reviews"        // the reviewers' opinions
	UnreadChecks        = "checks"         // the checks at the head
	UnreadStack         = "stack"          // the GitHub stack the pull request is in
	UnreadQueue         = "queue"          // whether it is in the merge queue
	UnreadApprovalCheck = "approval_check" // the approval check at the head
)

// UnreadCodeOwners is a PullRequest.Unread entry the snapshot derives where the base's rules
// require a code owner's review and the code owners of the pull request's change were not read:
// the base's CODEOWNERS file or the pull request's changed files at its head and base. No facts
// row stores it.
const UnreadCodeOwners = "code_owners"

// UnreadReviewRules is a PullRequest.Unread entry the snapshot derives while no complete read of
// this release has recorded what the base's pull_request rules require of reviews: a repository
// row an older release wrote holds the review columns' defaults, which are no read. No facts row
// stores it.
const UnreadReviewRules = "review_rules"

// The parameters of a pull_request rule that Ready names as an unread Readiness.Fact where the
// base's rules turn one on that Ready does not enforce in the repository's mode (unenforcedRule):
// the last three in either mode, the first two in check mode, where Ready reads no review.
const (
	RuleApprovals         = "required_approving_review_count"
	RuleCodeOwners        = "require_code_owner_review"
	RuleLastPushApproval  = "require_last_push_approval"
	RuleThreadResolution  = "required_review_thread_resolution"
	RuleRequiredReviewers = "required_reviewers"
)

// DeliveryRank is a pull request's place in the delivery order: its issue's rank in the one order
// across every project (Ranked, deliveryrank's), its own board place and the effective rank it
// inherits from each unfinished issue that waits on it. Known is false while the issue or its rank
// could not be read, and Unread then says what was not read; HasIssue is false for a pull request
// with no Dispatch issue, which ranks lowest.
type DeliveryRank struct {
	Known             bool
	Unread            string
	HasIssue          bool
	IssueKey, Project string
	Ranked            deliveryrank.Ranked
	// Priority is the priority the issue resolves to (its own, else its nearest ancestor's; nil
	// for none) and BoardRank its own board rank, as the snapshot read them for a known rank. No
	// rule of the window reads either: CompareRank, the verdicts, the cap's order and the check
	// run's text read Ranked alone. They are carried for readers that show or compare the issue's
	// facts.
	Priority  *int
	BoardRank string
}

// Approval is one reviewer's standing approval, at the commit it was given on, and when it was
// given (At, GitHub's submission time; zero where no record holds it). ReviewID changes when the
// reviewer approves the same commit again, making that a new input to the evaluator. GitHub's
// review rules can count an earlier approval until GitHub dismisses it. Priority also requires
// the review's commit to be the current head or to reach it through verified default-branch merges.
type Approval struct {
	Reviewer, Commit string
	ReviewID         int64
	At               time.Time
}

// ReviewRules is what the pull_request rules of a pull request's base require of its reviews, as
// the reconcile's last complete read of the base's rules found them: the most approvals any rule
// requires (required_approving_review_count), each of the next three parameters that any rule
// turns on, and RequiredReviewers where a rule's required_reviewers asks an approval of a team or
// a person (an entry with minimum_approvals above 0). The zero value requires nothing beyond the
// one approval Ready always requires.
type ReviewRules struct {
	Approvals                                      int
	CodeOwners, LastPushApproval, ThreadResolution bool
	RequiredReviewers                              bool
}

// CodeOwnerSet is one set of owners that the base's CODEOWNERS file gives a changed file of a pull
// request (CodeOwners.Sets): Path is the first such file in path order, Owners the owners its line
// names as written (@login, @org/team or an email), Members the logins of the users it names,
// lower-cased and sorted, whose approval counts for the set, and Team whether it names a team.
// The window reads no team's members, which needs an organization permission: GitHub's review
// decision (PullRequest.ReviewDecision) answers for a set that names a team.
type CodeOwnerSet struct {
	Path            string
	Owners, Members []string
	Team            bool
}

// ReviewDecisionApproved is GitHub's review decision of a pull request whose base's required
// reviews, a code owner's review among them, are met at its head (PullRequest.ReviewDecision).
const ReviewDecisionApproved = "APPROVED"

// StackPlace is a pull request's GitHub stack and that stack's trunk branch.
type StackPlace struct {
	Number int
	Trunk  string
}

// PullRequest is one pull request as the window judges it. Head is its head row's head and
// FactsHead the head its recorded facts were read at. StoredHeadRef is the actual head branch;
// HeadRef names only the selected stack layer. Approvals are the approval evidence of a
// repository in review mode; ApprovalCheck is that of one in check mode (Ready): GitHub's newest
// run of the configured approval check by the trusted App at Head, the head row's head, as the
// loader's last read there found it. It is nil where that read found none, and also where the
// check is unread (Unread holds UnreadApprovalCheck) and in review mode, where the loader reads
// none. Each mode reads only its own evidence.
// IssueBacklog means the linked issue is in Backlog, even if its delivery rank could not be read.
// FailedChecks are every failed check name at ChecksHead, PassedChecks every name whose every
// check run and commit status there passed, and RunningChecks every name with a check run or a
// status there still running and none failed: delivery derives the three from one view of the
// head's checks (windowCheckResults), so no name is in two. SuccessfulChecks holds the names
// GitHub concluded success, excluding neutral and skipped runs. The merge bot requires these
// strict successes. Statuses are the commit statuses at ChecksHead, each with its context and its
// state (success, failure, error or pending), in context order: the four lists merge their results
// with the check runs' of the same name, so a reader of check runs alone can tell a name a status
// shares, and R12's running holder counts each status by its own state (RunningRequiredChecks).
// CheckRuns holds the newest run of each name per App, each with its own state. A rule that pins a
// check to an App reads that App's run (checkRunOfApp). StackKnown says the stack was read at Head
// and BaseRef, and Stack nil then means no stack. Unread holds the facts' unread entries, and
// UnreadCauses, by the name of an entry, the answer of the read that left it unread, where that
// read recorded one.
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
//
// ReviewRules is what the base's pull_request rules require of its reviews, and CodeOwners, where
// they require a code owner's review, each set of owners of its change, which Ready requires an
// approval of; UnreadCodeOwners in Unread marks those owners not read. ChangesRequested is each
// writer, lower-cased, whose latest opinion asks for changes, which GitHub's rules hold until that
// writer approves. ReviewDecision is GitHub's review decision of the pull request as a read at
// Head answered it (APPROVED, CHANGES_REQUESTED, REVIEW_REQUIRED, or NONE where GitHub answered
// none), "" where no read at Head answered it.
//
// RequiredCheckStart is the head's first required-check start as its checks row stores it (spec
// R12, "The limit"; RequiredCheckStartedAt, judged once, by the rules in force at the read that
// stored it, and moved only to an earlier read), zero where none is stored. RunningHolderEnded is
// whether the repository's running-holder limit from that start ended before the pass's now
// (RunningHolderLimits.Apply), so the first pass after the limit is a change of the input
// (fingerprintOf) and judges the repository.
type PullRequest struct {
	Number                            int
	Head, FactsHead, HeadRef, BaseRef string
	StoredHeadRef                     string
	Draft, Queued                     bool
	QueueHead                         string
	Approvals                         []Approval
	ApprovalCheck                     *ApprovalCheckRun
	FailedChecks                      []string
	PassedChecks                      []string
	RunningChecks                     []string
	SuccessfulChecks                  []string
	Statuses                          []CommitStatus `json:",omitempty"`
	CheckRuns                         []CheckRun     `json:",omitempty"`
	ChecksHead                        string
	Stack                             *StackPlace
	StackKnown                        bool
	Rank                              DeliveryRank
	ClaimIssueMissing                 bool `json:",omitempty"`
	IssueBacklog                      bool `json:",omitempty"`
	Unread                            []string
	UnreadCauses                      map[string]string
	QueueStay                         bool
	Mergeable                         string
	ReviewRules                       ReviewRules
	CodeOwners                        []CodeOwnerSet
	ChangesRequested                  []string
	ReviewDecision                    string
	RequiredCheckStart                time.Time `json:",omitzero"`
	RunningHolderEnded                bool      `json:",omitempty"`
	// Labels is the pull request's label names as the reconcile last read them, or as GitHub
	// answered the window's own write of HeldLabel; nil where no read has read them. No verdict
	// reads them: the CI gate compares them with each verdict (Evaluator.CIGate).
	Labels []string
}

// CommitStatus is one commit status at a pull request's ChecksHead: its context and its state.
type CommitStatus struct {
	Context, State string
}

// CheckRun is one check run of a pull request's checks at ChecksHead, the newest of its name by
// its App, as the view the four lists of checks come from holds it: its name, the App that posted
// it (App, 0 where the CI record names none), GitHub's conclusion of it ("" while it runs), and
// whether that conclusion failed or was cancelled (Failed). PullRequest.CheckRuns holds one run of
// each name and App, so a newer run of a name by another App hides no run of the App that the
// rules pin the check to. A commit status is no check run.
// Running says GitHub has not completed the run: it is queued or in progress, with no conclusion
// yet. A run that completed with no conclusion yet is not Running.
type CheckRun struct {
	Name, Conclusion string
	App              int64
	Failed           bool
	Running          bool `json:",omitempty"`
}

// Readiness is Ready's answer: whether the pull request is ready, on what Basis ("queued"; in
// review mode "approved at <sha7>", the approved commit, Head's or an earlier head's; in check mode
// "approval check <name> passed at <sha7>"), or, when a fact Ready needs was not read, which one,
// and Cause, the answer of the read that left that fact unread where one is recorded. Reason
// explains a settled refusal: a conflict with the base; in review mode a writer's request for
// changes that stands, or too few standing approvals, or none by an owner of a changed file; in
// check mode no run of the approval check by its App at the head, or one still running or
// concluded otherwise than success; or a required check that failed, still runs or has no run at
// the head. Basis is for ready only. Since is when a pull request ready on its approval became
// ready: in review mode the time of the earliest standing approval that makes it ready, in check
// mode the time the approval check's run completed; zero on the queued basis or where no such time
// is recorded.
// Fact identifies an unread fact, and Failed names a required check that did not pass.
type Readiness struct {
	Ready                              bool
	Basis, Unread, Fact, Cause, Reason string
	Failed                             string
	Since                              time.Time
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
