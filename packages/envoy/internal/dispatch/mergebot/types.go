// Package mergebot is Dispatch's merge bot: at each pass of the merge window that
// judges a configured repository it chooses the group of ready pull requests it
// would build, in the window's admission order, and it records each queue read's entries by merge
// group, each pull-request head's outcome and each failed run's cause, so the day's groups can be
// read beside GitHub's merge-group runs. Owner acceptance and before_merge results are rechecked
// between judgements too, so a superseding acceptance attempt or a retracted gate pass changes
// the next group. mergebotstore keeps these records in Postgres.
//
// The package imports mergewindow and nothing of delivery, and neither of those imports this
// package: the window reaches the bot through Evaluator.OnEvaluation and OnPass.
package mergebot

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// The modes of the merge bot of one repository: off, which records nothing, and print, which
// records the group it would build at each pass that judges and acts on none of it. Group.Mode
// holds the mode the bot recorded the group in. Drain is the handover out of land, set with a
// drain id of its own (drain:<id>): it records no group, starts no staging and merges nothing; it reads
// each pending merge call until it settles, posts merge-bot failure on each head where a success
// of the bot's stands and did not merge, keeps the success of each head that merged, and writes
// the journal's drained row with its drain id once no call is pending and a read of each such head
// shows none standing.
const (
	ModeOff   = "off"
	ModePrint = "print"
	ModeStage = "stage"
	ModeDrain = "drain"
	ModeLand  = "land"
)

// The kinds of an Outcome.
const (
	// OutcomeLanded is a pull-request head that merged.
	OutcomeLanded = "landed"
	// OutcomeLeftOwnFailure is a head that left the merge queue because the cause of the failed
	// run that removed it names this pull request.
	OutcomeLeftOwnFailure = "left_own_failure"
	// OutcomeLeftOther is a head that left the merge queue for any other reason.
	OutcomeLeftOther = "left_other"
)

// Group is the group of ready pull requests the bot chose for Repo at one pass of the merge
// window that judged it, recorded once (Store.RecordGroup). Judgement is the database-issued
// identity of that evaluation, not a pod-clock timestamp. ID is the record's UUIDv7, and
// PassAt is database time: the initial evaluation's time, or the time a changed
// recheck was recorded. BaseSHA is the snapshot's base.
// Members holds the pull requests in admission order. Size is the configured maximum N.
// LeftOut are the pull requests of the window's admission list
// the group does not hold, each with why. Mode is the bot's mode when it recorded the group
// (ModePrint). Waits is why the group, once its staging passes, would not land yet, empty where
// nothing holds it back. Verdicts is the window's evidence for each member of an in-flight
// staging or a pending half that the group holds no row for (WindowVerdict, Input.EvidenceFor),
// so a member of a split's half that the group omits can be told why (StagingDrop).
type Group struct {
	Repo      string
	ID        uuid.UUID
	PassAt    time.Time
	Judgement int64
	BaseSHA   string
	Members   []Member
	Size      int
	LeftOut   []LeftOut
	Mode      string
	Waits     LandingWait
	Verdicts  []WindowVerdict
}

// WindowVerdict is the merge window's evidence for one pull request of its read at the head it
// read. Where the window judged it, whatever the verdict and queued or not, Line is its rendered
// verdict (mergewindow.PullRequestVerdict.Line), the line the window's check run at that head
// shows, and Fact is empty. Where the window gave it no verdict, Fact is the snapshot fact that
// kept it from judging it (WindowFactOtherTrunk, with the trunk in Trunk and the default branch in
// DefaultBranch; WindowFactUnjudged; or, in a group the release before recorded,
// WindowFactDraft), and Line is empty: the cause that names
// it is written when a drop is (StagingDrop), so the evidence holds nothing that differs from one
// pass to the next.
type WindowVerdict struct {
	Number        int
	Head          string
	Line          string
	Fact          string
	Trunk         string
	DefaultBranch string
	Named         []int
}

// The snapshot facts for which the merge window gives a pull request of its read no verdict.
const (
	// WindowFactDraft is a draft that is not in the merge queue, as the release before recorded
	// it. This release judges every draft, so it writes this fact no more and reads it only in
	// a group recorded before it.
	WindowFactDraft = "draft"
	// WindowFactOtherTrunk is a pull request whose trunk, read, is not the default branch.
	WindowFactOtherTrunk = "other_trunk"
	// WindowFactUnjudged is a pull request the window read and gave no verdict for another reason.
	WindowFactUnjudged = "unjudged"
)

// LandingWait is why a land-mode group does not land once its staging passes, a code and never
// free text.
type LandingWait string

// WaitsRulesetNotCutOver is a land-mode group recorded while the rules GitHub applies to the
// default branch, as the window last read them, do not require merge-bot from
// mergewindow.MergeBotApp or still hold a merge_queue rule (rulesetCutOver). The bot starts no
// staging from it. A staging that passed before stays in flight, and the bot posts no merge-bot
// success and merges nothing until the rules are cut over. It still settles the merges it recorded
// and takes back the successes that no merge holds.
const WaitsRulesetNotCutOver LandingWait = "ruleset_not_cut_over"

// Member is one pull request of a Group: its number, the head the group holds it at, and its
// delivery rank as the window read it at that pass.
type Member struct {
	Number int
	Head   string
	Rank   mergewindow.DeliveryRank
	Lower  int
}

// LeftOut is one pull request of the window's admission list that a Group does not hold: its
// head as judged, its delivery rank, and why the group leaves it out (Reason). A stack_not_proven
// row also gives the layer's OwnReadiness: OwnReadinessReady, a readiness reason, or empty if
// unrecorded. Check, Behind and Fact describe the readiness reason when it supplies those details.
// NamesKnown says that the row's text names no pull request but Behind. It is false where Check copies
// a name that others chose, and in a row that an older build recorded.
type LeftOut struct {
	Number       int
	Head         string
	Rank         mergewindow.DeliveryRank
	Reason       LeftOutReason
	Check        string
	Behind       int
	Fact         string
	OwnReadiness string
	NamesKnown   bool
}

// OwnReadinessReady means Ready found no reason to exclude the layer on its own.
const OwnReadinessReady = "ready"

// LeftOutReason is why a Group leaves out one pull request, a code and never free text: a reason
// in words could carry an issue's key, a rank's text or a result's output, which a reader who may
// not see the issue's project must not read.
type LeftOutReason string

// The reasons a Group leaves out a pull request of the window's admission list.
const (
	// LeftOutNotApproved is a pull request with no approval standing at its head.
	LeftOutNotApproved LeftOutReason = "not_approved"
	// LeftOutCIOKNotPassed is a head at which ci-ok has not passed: it failed, runs, or is missing.
	LeftOutCIOKNotPassed LeftOutReason = "ci_ok_not_passed"
	// LeftOutCheckNotPassed is a head at which a check the repository requires, named in
	// LeftOut.Check, has not passed.
	LeftOutCheckNotPassed LeftOutReason = "check_not_passed"
	// LeftOutNotMergeable is a head that Dispatch's git worker answers conflicts with the head of the
	// default branch. GitHub's own conflict result counts for nothing, and an unknown answer is a
	// fact not read (LeftOutFactNotRead).
	LeftOutNotMergeable LeftOutReason = "not_mergeable"
	// LeftOutHeld is a pull request the merge window holds.
	LeftOutHeld LeftOutReason = "held"
	// LeftOutDraft is a pull request its tree turned back to a draft.
	LeftOutDraft LeftOutReason = "draft"
	// LeftOutFromFork is a pull request whose head branch is in a fork, not in the repository
	// (mergewindow.PullRequest.CrossRepository): the bot stages only code from branches of the
	// repository, so no group of any mode or tester takes it. It stays the reason of a layer of a
	// stack in land mode too, in place of LeftOutStackNotProven, so its departure is recorded.
	LeftOutFromFork = LeftOutReason(mergewindow.BotRefusesFork)
	// LeftOutDispatchClaimUnknownIssue is a pull request whose body declares an issue key that
	// names no issue of the repository (mergewindow.BotRefusesUnknownIssue).
	LeftOutDispatchClaimUnknownIssue = LeftOutReason(mergewindow.BotRefusesUnknownIssue)
	// LeftOutIssueResultsNotPassed is a pull request whose Dispatch issue's before_merge
	// results have not passed at its head.
	LeftOutIssueResultsNotPassed LeftOutReason = "issue_results_not_passed"
	// LeftOutIssueAcceptanceNotPassed is a head whose pull request's own acceptance has not passed
	// or, for a Legion pull request, one of whose planned acceptance:owner steps has not passed;
	// each pass counts at that head or at an earlier head with a proved clean-base-merge-only suffix.
	LeftOutIssueAcceptanceNotPassed LeftOutReason = "issue_acceptance_not_passed"
	// LeftOutDesignGateNotOpen is a stage- or land-mode head of a Legion pull request whose Dispatch
	// issue's design is not ready, whatever checks the base's ruleset requires. An issue whose work
	// runs as tasks is ready once its work has started and any required first approval exists. Any
	// other issue is ready while its design gate reads open, and not while it reads closed, unknown,
	// not published, or published by a daemon older than the verdict. A read that fails leaves the
	// issue's facts not read instead (LeftOutFactNotRead).
	LeftOutDesignGateNotOpen LeftOutReason = "design_gate_not_open"
	// LeftOutBeyondSize is a ready pull request whose unit does not go into the group: past its
	// room under Size, or after a unit that closed the group.
	LeftOutBeyondSize LeftOutReason = "beyond_size"
	// LeftOutWaitsForLayer is a pull request stacked on a lower one, LeftOut.Behind, that the group
	// does not hold.
	LeftOutWaitsForLayer LeftOutReason = "waits_for_layer"
	// LeftOutStackNotProven is a layer of a GitHub stack, its bottom included, in land mode while
	// the repository is not one whose stack route is proven (Stacks).
	LeftOutStackNotProven LeftOutReason = "stack_not_proven"
	// LeftOutWaitsForCap is a pull request the window's queue cap leaves out of the queue.
	LeftOutWaitsForCap LeftOutReason = "waits_for_cap"
	// LeftOutNotJudged is a pull request the window's pass did not judge.
	LeftOutNotJudged LeftOutReason = "not_judged"
	// LeftOutFactNotRead is a pull request one of whose facts, LeftOut.Fact, the window's last read
	// left unread.
	LeftOutFactNotRead LeftOutReason = "fact_not_read"
	// LeftOutLeftStaging is a head that left a staging for its own failure or a conflict.
	LeftOutLeftStaging LeftOutReason = "left_staging"
	// LeftOutCoolingDown is a ready pull request that waits out its retry deadline at its head after
	// a staging that held it ended stalled or thrice cancelled, or in which GitHub refused its merge
	// twice. It takes no place in the group, each
	// layer stacked on it is LeftOutWaitsForLayer, and the bot builds its group again when a wait
	// begins or ends.
	LeftOutCoolingDown LeftOutReason = "cooling_down"
	// LeftOutGitHubSilent is a head that left a landing because GitHub gave no answer for one of its
	// facts, LeftOut.Fact, while it answered for the other members (SilentHead). The bot asks GitHub
	// for that fact once before each group, and the head comes back once GitHub answers it.
	LeftOutGitHubSilent LeftOutReason = "github_silent"
)

// LeftOut.Fact names the unread pull request input, delivery rank or issue gate.
const (
	LeftOutFactState         = mergewindow.UnreadState
	LeftOutFactReviews       = mergewindow.UnreadReviews
	LeftOutFactChecks        = mergewindow.UnreadChecks
	LeftOutFactStack         = mergewindow.UnreadStack
	LeftOutFactQueue         = mergewindow.UnreadQueue
	LeftOutFactApprovalCheck = mergewindow.UnreadApprovalCheck
	LeftOutFactMergeable     = mergewindow.UnreadMergeability
	LeftOutFactDefaultBranch = "default_branch"
	LeftOutFactRank          = "rank"
	LeftOutFactIssueResults  = "issue_results"
	// The facts that the bot reads from GitHub for a landing itself (LeftOutGitHubSilent): the pull
	// request, its changed files, and the head of the layer below as the base of a stack layer.
	LeftOutFactPullRequest  = "pull_request"
	LeftOutFactChangedFiles = "changed_files"
	LeftOutFactLayerBase    = "layer_base"
)

// SilentHead is a pull request head that left a landing because GitHub gave no answer for Fact, one
// of the LeftOutFact codes that the bot reads from GitHub, for LandingWaitLimit while it answered for
// another member. Reason holds the landing's words for the wait, and Since when the landing stored
// it. Later groups leave the head out (LeftOutGitHubSilent) until GitHub answers for it.
type SilentHead struct {
	Number int
	Head   string
	Fact   string
	Reason string
	Since  time.Time
}

// Outcome is how one pull-request head ended, recorded once when it ends: when it merged or left
// the merge queue. A run that was cancelled ends no head, so it records none. Kind is OutcomeLanded,
// OutcomeLeftOwnFailure or OutcomeLeftOther, and At when the head ended. GroupSHA is the head
// commit of GitHub's merge group the head ended in, empty for none. GroupID is the bot's Group that
// held it, uuid.Nil in print mode, where no group of the bot's is built. Run is the GitHub Actions
// run of that merge group that decided the outcome, zero for none, and Test the failed test whose
// cause names this pull request, empty for none: an OutcomeLeftOwnFailure names one.
type Outcome struct {
	Repo     string
	Number   int
	Head     string
	Kind     string
	At       time.Time
	GroupSHA string
	GroupID  uuid.UUID
	Run      int64
	Test     string
}

// RunCause records one failed merge-group run attempt, even when no member's head ended.
// At is when the run ended. Verdict is lands, leaves, splits, runs_again or unknown.
// Unexplained failed jobs or unread member changes make it unknown. Named holds members
// only for leaves or splits; Tests holds the failed targets, and Cancelled marks a
// cancelled sibling job.
type RunCause struct {
	Repo      string
	Run       int64
	Attempt   int
	GroupSHA  string
	At        time.Time
	Verdict   string
	Named     []int
	Tests     []string
	Cancelled bool
	BaseRuns  []BaseRun
}

// QueueRead is one read of Repo's merge queue that the merge window's reconcile made, begun at
// ReadAt, with the entries it found grouped by the merge group GitHub builds for them. It keeps
// which pull requests each merge group held, which neither the window's one record of the queue
// (overwritten at each read) nor its record of merge groups keeps. Each group stands where its
// first entry stands, and the entries with no merge group are one group, so they can stand on
// both sides of a merge group: QueueOrder answers the entries in queue order.
type QueueRead struct {
	Repo   string
	ReadAt time.Time
	Groups []QueueGroup
}

// QueueGroup is the entries of one QueueRead that GitHub's merge group with head commit GroupSHA
// holds, front first; GroupSHA is empty for the entries GitHub builds no merge group for.
type QueueGroup struct {
	GroupSHA string
	Entries  []QueueEntry
}

// QueueEntry is one entry of a merge queue: the pull request it names, at the head it names, and
// its place in the queue as GitHub numbers it.
type QueueEntry struct {
	Number   int
	Head     string
	Position int
}

// Store keeps the group and outcome records the bot's print loop reads and writes.
type Store interface {
	RecordGroup(ctx context.Context, g Group) (bool, error)
	LastGroup(ctx context.Context, repo string) (Group, bool, error)
	RecordOutcomes(ctx context.Context, outcomes []Outcome) error
	OutcomesBetween(ctx context.Context, repo string, from, to time.Time) ([]Outcome, error)
	RecordRunCause(ctx context.Context, cause RunCause) (bool, error)
}

// StagingVerdict is how a staging ended; an empty verdict is still in flight.
type StagingVerdict string

const (
	StagingPassed          StagingVerdict = "passed"
	StagingLands           StagingVerdict = "lands"
	StagingLeaves          StagingVerdict = "leaves"
	StagingSplits          StagingVerdict = "splits"
	StagingCancelledThrice StagingVerdict = "cancelled_three_times"
	StagingConflict        StagingVerdict = "conflict"
	StagingBuildChanged    StagingVerdict = "build_changed"
	StagingUnknown         StagingVerdict = "unknown"
	StagingNotReady        StagingVerdict = "not_ready"
	StagingStalled         StagingVerdict = "stalled"
	StagingRetryUnproven   StagingVerdict = "retry_unproven"
)

// Reasons a member leaves a staging.
const (
	LeftOwnFailure      = "own_failure"
	LeftCancelledThrice = "cancelled_three_times"
	LeftConflict        = "conflict"
	LeftUnknown         = "unknown"
	LeftStalled         = "stalled"
	LeftStaleStack      = "stale_stack"
	// LeftNotReady is a member that was not ready when the bot read it again: at its staging's
	// end, when the window held it or its tree made it a draft again, before its queue entry, or
	// when a half of its split was consumed without it (StagingDrop, a departure of the split).
	// It is also a member that left its landing: GitHub refused its merge twice, or the landing
	// waited for it past LandingWaitLimit.
	// The departure's Test names the fact that held it. It holds no head out of a later group, but
	// for a head that GitHub gave the landing no answer for, which the bot stores (SilentHead).
	LeftNotReady = "not_ready"
	// LeftFailedAlone is a member of a group of one member, or a layer of a group of one stack's
	// unit, whose run failed on readable evidence that is not complete and names no member alone:
	// such a group cannot split, so the failure is its own. The departure's Test names the failed
	// tests, and later groups leave the unit out while each of its layers keeps its departed head.
	LeftFailedAlone = "failed_alone"
	// LeftLayerBelow is a layer of a stack whose layer below left its staging, for any reason: a
	// layer cannot stay in a group without the layer it stands on. The departure's Test names
	// that layer as "#<number>". It holds no head out of a later group.
	LeftLayerBelow = "layer_below_left"
	// LeftCheckNotProven is a member of a landing whose issue lists a check that the staging run
	// did not prove: the check did not run, or it did not pass. The departure's Test names the
	// check ID. The member leaves the landing alone while the others merge from the same staging
	// commit, and later groups leave its head out until the head changes.
	LeftCheckNotProven = "check_not_proven"
	// LeftRefused is a member of a landing whose stack merge GitHub failed: the lowest layer of the
	// stack that did not merge leaves with the layers above it, and the others land. The
	// departure's Test holds GitHub's reason. It holds no head out of a later group.
	LeftRefused = "refused"
	// LeftFromFork is a pull request from a fork that a stage- or land-mode group left out
	// (LeftOutFromFork). No staging held it, so its departure names the group that left it out in
	// StagingLeft.Staging, and it is recorded once for each head.
	LeftFromFork = string(LeftOutFromFork)
)

// Reasons for a staging push.
const (
	PushFirst         = "first"
	PushOutsideCancel = "outside_cancel"
	PushRunsAgain     = "runs_again"
	PushRetry         = "retry"
)

// Staging keeps the built chain, pushes, recovery and verdict of one selected group.
//
// TestRecordedAt is merge_bot_stagings.tested_at as stored: the database time at which the bot
// stored a passed or lands verdict, zero where it stored none. TestedAt is when the run passed:
// TestRecordedAt, or EndedAt for a passing staging that an earlier build ended without it.
type Staging struct {
	Repo                string
	ID                  uuid.UUID
	Group               uuid.UUID
	HalfOf              uuid.UUID
	BaseSHA             string
	Members             []Member
	RequireCurrentGroup bool `json:"-"`
	SHA, Tree           string
	Commits             []string
	Pushes              []StagingPush
	Cancels             map[string]int
	Retried             []string
	Verdict             StagingVerdict
	Halves              [][]int
	ConsumedHalves      []int
	StartedAt           time.Time
	StartedMode         string
	EndedAt             time.Time
	EndedMode           string
	TestedAt            time.Time
	TestRecordedAt      time.Time
	RefsDeletedAt       time.Time
	Tester              string
	LandingFailure      string
	DiscardReason       string
	LandingWait         *LandingHold

	// HeldJudgement is the window's judgment that the bot starting the staging holds, the one whose
	// rules it compared with the rules GitHub applies now. With RequireCurrentGroup, the start needs
	// it to be the current judgment: a bot that holds an older one starts no group that a later
	// judgment, judged under other rules, chose.
	HeldJudgement int64 `json:"-"`

	// HeldRulesRef and HeldRulesVersion are the branch and the Version of the rules that judgment
	// was judged under. The window judges a member only where its GitHub facts were read under
	// those rules (mergewindow.WithBranchRules), so the start needs each member's stored facts of
	// that branch to be of that Version: facts that a readiness read stored again after a ruleset
	// wake, under other rules, are not the facts the judgment chose the group by.
	HeldRulesRef, HeldRulesVersion string `json:"-"`
}

// LandingHold is what the landing in flight waits for since its staging passed or since its last
// merge: the reason, and the pull request where the wait is for one.
type LandingHold struct {
	Reason string    `json:"reason"`
	Member int       `json:"member,omitempty"`
	Since  time.Time `json:"since"`
}

// StagingHold is the bounded history of unknown results for one unit's exact heads.
type StagingHold struct {
	BaseSHA string
	Count   int
}

func (h StagingHold) Holds(base string) bool {
	return h.Count >= 3 || (h.Count > 0 && h.BaseSHA == base)
}

// StagingCooldown is a retry deadline and its database-time eligibility result.
type StagingCooldown struct {
	Until  time.Time
	Active bool
}

// StagingPush is a persisted intent, written before the worker pushes its ref.
type StagingPush struct {
	N            int
	Ref          string
	Reason       string
	IntendedAt   time.Time
	SentAt       time.Time
	CompletedAt  time.Time
	Run          int64
	BuildReadAt  time.Time
	HasRetry     bool
	Retry        []RetryPair
	BaseRuns     []BaseRun
	TimedOut     []string
	Cancelled    []string
	CancelReason string
	// CancelNamed is merge_bot_staging_pushes.cancel_named_pull_requests as stored: nil where it is
	// null (an earlier build stored the lost work), empty where the bot stored no names.
	CancelNamed []int
	// StoredCancelReason is merge_bot_staging_pushes.cancel_reason as stored, nil where an earlier
	// build stored the lost work with no reason; CancelReason reads such lost work as an outside
	// cancel's. Only the reads of a day's stagings fill it.
	StoredCancelReason *string
	// CancelWorks is each lost work stored for the push, ordered by work, with the run it was lost
	// from and when the bot stored it. Only the reads of a day's stagings fill it.
	CancelWorks []StagingCancelWork
}

// StagingCancelWork is one row of merge_bot_staging_cancels: a work the bot stored as lost from
// Run, a run of the push, at ObservedAt, the database time of that store.
type StagingCancelWork struct {
	Work       string
	Run        int64
	ObservedAt time.Time
}

func (p StagingPush) isKeyedRetry() bool {
	return p.Reason == PushRetry || p.HasRetry
}

type RetryPair struct {
	Target string `json:"Target"`
	Key    string `json:"Key"`
}

// StagingLeft is one member's notice. Unknown notices come from staging members,
// not departure rows, and carry Detail rather than a failed Test.
// Named is each other pull request that Test, Log and Detail may name: nil where that is not
// known, and empty where they name none.
type StagingLeft struct {
	Repo         string
	Staging      uuid.UUID
	Number       int
	Head         string
	IssueKey     string
	Reason       string
	Run          int64
	BuildPush    int
	Test         string
	Log          string
	Detail       string
	UnknownCount int
	RetryAfter   time.Time
	Named        []int
}

// StagingLeftTold is a departure with its persisted report state. A tell can have
// no comment when the pull request has no Dispatch issue.
type StagingLeftTold struct {
	StagingLeft
	Told         bool
	CommentID    string
	IssueProject string
}
