// Package mergewindow judges whether a pull request may merge now or must wait for a ready pull
// request of higher delivery rank, or for a merge-queue entry that a queue read found at its head
// on the default branch, whose merge it would conflict with, or for a place in the repository's
// merge queue under its cap. GitHubAdmission reads the observed readiness of each pull request.
package mergewindow

import (
	"slices"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
)

// The mergeable answers the window keeps of a pull request at its head and base: GitHub's
// mergeable field as the facts record it (PullRequest.Mergeable).
const (
	// MergeableUnknown is no answer that counts for this head and base: GitHub answered UNKNOWN or
	// held no answer while it computes the merge, its last CONFLICTING or MERGEABLE answer was
	// given at another head or base and does not count (PullRequest.ReadinessBeforePush), or no
	// read has answered yet. It is the zero value, so a pull request whose answer was not read is
	// neither mergeable nor conflicting.
	MergeableUnknown = ""
	// MergeableYes is GitHub's MERGEABLE at this head and base: its merge adds no conflict.
	MergeableYes = "MERGEABLE"
	// MergeableConflicting is GitHub's CONFLICTING at this head and base: its merge conflicts
	// with its base.
	MergeableConflicting = "CONFLICTING"
)

const MergeBotApp int64 = 5341240

func IsMergeOutputRun(name string, app int64, pins []int64) bool {
	if name == checknames.MergeBotCheck {
		return app == MergeBotApp || !slices.Contains(pins, app)
	}
	return IsMergeOutputCheck(name)
}

func IsMergeOutputCheck(name string) bool {
	return name == checknames.MergeWindowCheck || name == checknames.MergeOrderCheck || name == checknames.MergeBotCheck
}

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
// commit of any event (events.EventsChannel, on which the process's own read of the log wakes it;
// cmd/dispatch passes both): every write that can move an issue's delivery rank, a move of its board
// rank, a status change to or from done, or a blocked_by link added or removed, appends its event in its
// own transaction, and each pass reads every rank anew, a moved one changing the snapshot's
// fingerprint (fingerprintOf).
const MergeWindowChannel = "dispatch_merge_window"

// Fact keys used in stored window facts and in unread readiness answers.
const (
	UnreadState         = "state"
	UnreadReviews       = "reviews"
	UnreadChecks        = "checks"
	UnreadStack         = "stack"
	UnreadQueue         = "queue"
	UnreadApprovalCheck = "approval_check"
)

// UnreadReviewRules identifies a readiness answer without readable effective rules.
const UnreadReviewRules = "review_rules"

// DeliveryRank is a pull request's place in the delivery order: its issue's rank in the one order
// across every project (Ranked, deliveryrank's), its own board place and the effective rank it
// inherits from each unfinished issue that waits on it. Known is false while the issue or its rank
// could not be read, and Unread then says what was not read; HasIssue is false for a pull request
// with no Dispatch issue, which ranks lowest.
type DeliveryRank struct {
	Known             bool
	Unread            string
	LinkUnread        bool
	HasIssue          bool
	IssueKey, Project string
	Ranked            deliveryrank.Ranked
	Priority          *int
	BoardRank         string
}

// ReviewRules is what the pull_request rules of a pull request's base require of its reviews, as
// the reconcile's last complete read of the base's rules found them: the most approvals any rule
// requires (required_approving_review_count), each of the next three parameters that any rule
// turns on, and RequiredReviewers where a rule's required_reviewers asks an approval of a team or
// a person (an entry with minimum_approvals above 0).
type ReviewRules struct {
	Approvals                                      int
	CodeOwners, LastPushApproval, ThreadResolution bool
	RequiredReviewers                              bool
}

// StackPlace is a pull request's GitHub stack and that stack's trunk branch.
type StackPlace struct {
	Number int
	Trunk  string
}

// PullRequest is one pull request as the window judges it. Head is its head row's head and
// FactsHead the head its recorded facts were read at. StoredHeadRef is the actual head branch;
// HeadRef names only the selected stack layer. GitHubReadiness supplies admission evidence.
// FailedChecks, PassedChecks, RunningChecks and SuccessfulChecks describe the independent
// CI settlement at ChecksHead for direct issue results. StatusContexts and CheckRuns preserve
// the sources of that settlement. StackKnown says the stack was read at Head and
// BaseRef. A nil Stack then means no stack. Unread holds the facts' unread entries, and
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
// CrossRepository is whether its head branch is in another repository than its base, a fork, as
// GitHub's isCrossRepository or a pull_request event's head repository last said it. It is false
// also where neither has said; the merge bot takes no pull request from a fork (mergebot.Ready).
//
// ReadinessBeforePush is whether GitHubReadiness may count although its Base is behind the head of
// the default branch, the pull request's base: a push there takes no answer of GitHub's away, and the
// last one counts until a newer read replaces it. It is false for a member of a staging that passed
// and lands: what is about to land counts only at the head it lands on.
//
// ReadOwedSince is when the window began to owe a read of it (delivery's merge_window_repairs),
// set only once that read has been owed for more than GitHubReadBound (BuildSnapshot): its GitHub
// facts are then its own unread fact, which names that time, and no other pull request's.
//
// HandTrunk is, of a layer of a chain made by hand, the branch that chain lands on (HandChains): a
// pull request from the repository itself whose stack was read now, in no GitHub stack, based on the
// head branch of another pull request of the window, whose layers below reach the default branch or
// a GitHub stack's trunk, each on a branch no other pull request from the repository is based on.
// In land mode the merge bot makes a GitHub stack of such a chain before it merges it, so the layer
// lands where its chain does, and its trunk's rules are the ones it is judged by. GitHub gives its review
// decision under its own base branch's rules until then, so that decision never counts
// (Readiness.AwaitsGitHubStack). It is empty for any other pull request.
type PullRequest struct {
	Number                            int
	Head, FactsHead, HeadRef, BaseRef string
	StoredHeadRef                     string
	Draft, Queued                     bool
	QueueHead                         string
	FailedChecks                      []string
	PassedChecks                      []string
	RunningChecks                     []string
	NotPassedChecks                   map[string]string `json:",omitempty"`
	SuccessfulChecks                  []string
	CheckRuns                         []CheckRun `json:",omitempty"`
	ChecksHead                        string
	Stack                             *StackPlace
	StackKnown                        bool
	HandTrunk                         string `json:",omitempty"`
	Rank                              DeliveryRank
	ClaimIssueMissing                 bool `json:",omitempty"`
	IssueBacklog                      bool `json:",omitempty"`
	Unread                            []string
	UnreadCauses                      map[string]string
	QueueStay                         bool
	GitHubReadiness                   *GitHubReadiness `json:",omitempty"`
	ReadinessBeforePush               bool             `json:",omitempty"`
	Labels                            []string
	CrossRepository                   bool       `json:",omitempty"`
	ReadOwedSince                     *time.Time `json:",omitempty"`
	RequiredCheckStart                time.Time  `json:",omitzero"`
	RunningHolderEnded                bool       `json:",omitempty"`
}

type CommitStatus struct {
	Context, State string
}

// CheckRun is one check run of a pull request's checks at ChecksHead, the newest of its name by
// its App, as the view the four lists of checks come from holds it: its name, the App that posted
// it (App, 0 where the CI record names none), GitHub's conclusion of it ("" while it runs), and
// whether that conclusion failed or was cancelled (Failed). PullRequest.CheckRuns holds one run of
// each name and App, so a newer run of a name by another App hides no run of the App that the
// rules pin the check to. A commit status is no check run.
type CheckRun struct {
	Name, Conclusion string
	App              int64
	Failed           bool
	Running          bool `json:",omitempty"`
}

// Readiness gives the basis for a ready pull request, the fact and cause of an unread
// answer, or the reason for a refusal. Failed names a required check that did not pass.
// GitHub's observation does not establish a ready-since time.
// Copied is whether Basis, Unread or Reason copies text that others choose: the name of a check or
// a branch. Such text can name any pull request.
// AwaitsGitHubStack marks the unread review decision of a layer of a chain made by hand (HandTrunk)
// whose trunk's rules require a review and whose other facts pass: GitHub answers a pull request's
// review decision under the rules of its own base branch, so the layer's decision under its trunk's
// rules is read only once the layer is in a GitHub stack, which the merge bot makes of the chain.
// The window's verdict on a lower layer of the same chain takes no rank such a layer may lend it,
// since no read gives that decision before the merge bot makes the stack; a pull request outside
// the chain is still judged with the rank such a layer may lend the chain.
type Readiness struct {
	Ready, Copied                      bool
	Basis, Unread, Fact, Cause, Reason string
	Failed                             string
	Since                              time.Time
	AwaitsGitHubStack                  bool
}

// QueueEntry is one entry of a repository's merge queue as the reconcile's last read of the
// queue found it: the pull request it names (Number, 0 where GitHub named none) at the head it
// names (Head), the entry's head commit (Group, "" where GitHub answered none), its place as
// GitHub numbers it (Position, 0 where none was read) and its state (State, GitHub's
// MergeQueueEntryState, or "" where none was read), and AgainstHeld, whether a client put it
// in the queue against a held verdict: the window's check posted at Head
// was a failure when a read of the queue first found it there. Titles that say the window
// could not judge leave AgainstHeld clear.
type QueueEntry struct {
	Number, Position   int
	Head, Group, State string
	AgainstHeld        bool
}
