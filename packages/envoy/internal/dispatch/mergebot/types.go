// Package mergebot is Dispatch's merge bot: at each pass of the merge window that
// judges a configured repository it chooses the group of ready pull requests it
// would build, in the window's admission order, and it records each queue read's entries by merge
// group, each pull-request head's outcome and each failed run's cause, so the day's groups can be
// read beside GitHub's merge-group runs. Results are rechecked between judgements too, so a
// retracted gate pass changes the next group. mergebotstore keeps these records in Postgres.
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
// holds the mode the bot recorded the group in.
const (
	ModeOff   = "off"
	ModePrint = "print"
	ModeStage = "stage"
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
// (ModePrint).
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
}

// Member is one pull request of a Group: its number, the head the group holds it at, and its
// delivery rank as the window read it at that pass.
type Member struct {
	Number int
	Head   string
	Rank   mergewindow.DeliveryRank
	Lower  int // the member this pull request is stacked on, 0 for none
}

// LeftOut is one pull request of the window's admission list that a Group does not hold: its
// delivery rank as the window read it at that pass, which tells a read whether its caller may see
// the pull request's issue, and why the group leaves it out, as a code (Reason). Check is the name
// of the check that has not passed for LeftOutCheckNotPassed, Behind the lower pull request it
// waits for for LeftOutWaitsForLayer, and Fact the fact not read for LeftOutFactNotRead (one of
// the LeftOutFact names); each is empty, or zero, for every other reason.
type LeftOut struct {
	Number int
	Rank   mergewindow.DeliveryRank
	Reason LeftOutReason
	Check  string
	Behind int
	Fact   string
}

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
	// LeftOutNotMergeable is a head GitHub does not answer MERGEABLE: CONFLICTING, or UNKNOWN.
	LeftOutNotMergeable LeftOutReason = "not_mergeable"
	// LeftOutHeld is a pull request the merge window holds.
	LeftOutHeld LeftOutReason = "held"
	// LeftOutDraft is a pull request its tree turned back to a draft.
	LeftOutDraft LeftOutReason = "draft"
	// LeftOutIssueResultsNotPassed is a pull request whose Dispatch issue's acceptance or
	// before_merge results have not passed at its head.
	LeftOutIssueResultsNotPassed LeftOutReason = "issue_results_not_passed"
	// LeftOutBeyondSize is a ready pull request after the first Size ready ones: the group is full.
	LeftOutBeyondSize LeftOutReason = "beyond_size"
	// LeftOutWaitsForLayer is a pull request stacked on a lower one, LeftOut.Behind, that the group
	// does not hold.
	LeftOutWaitsForLayer LeftOutReason = "waits_for_layer"
	// LeftOutWaitsForCap is a pull request the window's queue cap leaves out of the queue.
	LeftOutWaitsForCap LeftOutReason = "waits_for_cap"
	// LeftOutNotJudged is a pull request the window's pass did not judge.
	LeftOutNotJudged LeftOutReason = "not_judged"
	// LeftOutFactNotRead is a pull request one of whose facts, LeftOut.Fact, the window's last read
	// left unread.
	LeftOutFactNotRead LeftOutReason = "fact_not_read"
	// LeftOutLeftStaging is a head that left a staging for its own failure or a conflict.
	LeftOutLeftStaging LeftOutReason = "left_staging"
)

// The facts a LeftOutFactNotRead names in LeftOut.Fact: each fact of a pull request the merge
// window can leave unread (its Unread names), its delivery rank, or its issue's acceptance and
// before_merge results.
const (
	LeftOutFactState         = mergewindow.UnreadState
	LeftOutFactReviews       = mergewindow.UnreadReviews
	LeftOutFactChecks        = mergewindow.UnreadChecks
	LeftOutFactStack         = mergewindow.UnreadStack
	LeftOutFactQueue         = mergewindow.UnreadQueue
	LeftOutFactApprovalCarry = mergewindow.UnreadCarry
	LeftOutFactApprovalCheck = mergewindow.UnreadApprovalCheck
	LeftOutFactRank          = "rank"
	LeftOutFactIssueResults  = "issue_results"
)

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
}

// QueueRead is one read of Repo's merge queue that the merge window's reconcile made, begun at
// ReadAt, with the entries it found grouped by the merge group GitHub builds for them. It keeps
// which pull requests each merge group held, which neither the window's one record of the queue
// (overwritten at each read) nor its record of merge groups keeps.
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

// Store keeps the bot's records. Each day is a time.Time at the start of a UTC day (truncated to
// the UTC day), and a read of a day answers the records whose time falls in
// [day, day + 24 hours), oldest first.
type Store interface {
	// RecordGroup locks and advances the repository's accepted judgement. Stale
	// judgements are refused; new ones require a nonzero PassAt. Unchanged
	// contents advance the marker without a row. A changed recheck of the
	// held judgement takes fresh database time, ignoring the caller's PassAt.
	RecordGroup(ctx context.Context, g Group) (bool, error)
	// LastGroup answers the newest recorded judgement and its latest recheck.
	LastGroup(ctx context.Context, repo string) (Group, bool, error)
	// GroupAtOrBefore keeps the inclusive upper bound, an optional strict lower bound, and no
	// member left out for an unread queue place, then picks the newest judgement.
	GroupAtOrBefore(ctx context.Context, repo string, at time.Time, after *time.Time, members []int) (Group, bool, error)
	// TestedBases answers GitHub's recorded bases for the requested group heads. A head absent
	// from the map has no tested base; the queue reader's fallback is not evidence.
	TestedBases(ctx context.Context, repo string, heads []string) (map[string]string, error)
	// QueueEntryStart answers the current entry's first read and the end of its previous entry
	// at this head. The second value is nil without a previous entry. The ambiguity result
	// means an unnamed read in this span did not positively name this member at its head.
	QueueEntryStart(ctx context.Context, repo string, number int, head string, at time.Time) (time.Time, *time.Time, bool, bool, error)
	// DayGroups answers that UTC day's groups in judgement/recheck order.
	DayGroups(ctx context.Context, repo string, day time.Time) ([]Group, error)
	// DayStagings answers the stagings that started on that UTC day, oldest first.
	DayStagings(ctx context.Context, repo string, day time.Time) ([]Staging, error)
	// PassedStagingFor returns exact and strict-prefix tested groups applicable to the membership read at at.
	PassedStagingFor(ctx context.Context, repo string, members []Member, at time.Time) (exact, prefix Staging, hasExact, hasPrefix bool, err error)
	// DayTreeChecks answers checks intended on the UTC day, including unfinished checks.
	DayTreeChecks(ctx context.Context, repo string, day time.Time) ([]TreeCheck, error)
	// DayStagingLeft answers departures of the day's stagings with their tell state.
	DayStagingLeft(ctx context.Context, repo string, day time.Time) ([]StagingLeftTold, error)
	// RecordOutcomes records each outcome once on its repository, number and head: an outcome
	// already recorded for them stays as it was.
	RecordOutcomes(ctx context.Context, outcomes []Outcome) error
	// OutcomesBetween answers the outcomes of repo whose At falls in [from, to), in At order,
	// oldest first.
	OutcomesBetween(ctx context.Context, repo string, from, to time.Time) ([]Outcome, error)
	// DayQueueReads answers repo's queue reads whose ReadAt falls in day.
	DayQueueReads(ctx context.Context, repo string, day time.Time) ([]QueueRead, error)
	// RecordRunCause inserts once on repository, run and attempt, answering whether inserted.
	RecordRunCause(ctx context.Context, cause RunCause) (bool, error)
	// RunCausesBetween reads repo's causes in [from, to), oldest first.
	RunCausesBetween(ctx context.Context, repo string, from, to time.Time) ([]RunCause, error)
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
)

// Reasons a member leaves a staging.
const (
	LeftOwnFailure      = "own_failure"
	LeftCancelledThrice = "cancelled_three_times"
	LeftConflict        = "conflict"
	LeftUnknown         = "unknown"
	LeftStalled         = "stalled"
	LeftStaleStack      = "stale_stack"
)

// Reasons for a staging push.
const (
	PushFirst         = "first"
	PushOutsideCancel = "outside_cancel"
	PushRunsAgain     = "runs_again"
	PushRetry         = "retry"
)

// Staging keeps the built chain, pushes, recovery and verdict of one selected group.
type Staging struct {
	Repo           string
	ID             uuid.UUID // UUIDv7, the staging component of each ref
	Group          uuid.UUID
	HalfOf         uuid.UUID // uuid.Nil for none
	BaseSHA        string
	Members        []Member
	SHA, Tree      string         // empty until built
	Commits        []string       // one per member, in order
	Pushes         []StagingPush  // ascending by N
	Cancels        map[string]int // observed cancels by work
	Retried        []string       // targets retried once
	Verdict        StagingVerdict
	Halves         [][]int        // split halves by member number
	ConsumedHalves []int          // one-based half ordinals retired or staged, persisted atomically
	FirstFailure   FailureContext // written once, unchanged across retries
	StartedAt      time.Time      // database time
	EndedAt        time.Time      // database time; zero while in flight
	RefsDeletedAt  time.Time
}

// StagingHold is the bounded history of unknown results for one unit's exact heads.
type StagingHold struct {
	BaseSHA string
	Count   int
}

func (h StagingHold) Holds(base string) bool {
	return h.Count >= 3 || (h.Count > 0 && h.BaseSHA == base)
}

// StagingPush is a persisted intent, written before the worker pushes its ref.
type StagingPush struct {
	N           int
	Ref         string // automation/merge-bot/<ID>/<N>
	Reason      string
	IntendedAt  time.Time // database time
	SentAt      time.Time // database time; zero before the worker answers
	CompletedAt time.Time // database time of the first observed attempt-1 completion
	Run         int64     // zero until found
	Retry       []RetryPair
}

// RetryPair is a failed target confirmed flaky at its complete input key, with its members.
type RetryPair struct {
	Target  string
	Key     string
	Members []int
}

// StagingLeft is one member's notice. Unknown notices come from staging members,
// not departure rows, and carry Detail rather than a failed Test.
type StagingLeft struct {
	Repo         string
	Staging      uuid.UUID
	Number       int
	Head         string
	IssueKey     string // empty for a pull request with no issue
	Reason       string
	Run          int64  // zero for a conflict
	Test         string // failed target, cancelled works or conflicting files
	Detail       string
	UnknownCount int
}

// StagingLeftTold is a departure with its persisted report state. A tell can have
// no comment when the pull request has no Dispatch issue.
type StagingLeftTold struct {
	StagingLeft
	Told      bool
	CommentID string
}

// ExecutedTarget is a test target's status and spawns in an executed-target file.
type ExecutedTarget struct {
	Label  string
	Status string
	Spawns []ExecutedSpawn
}

// ExecutedSpawn is one TestRunner spawn at its complete input key.
type ExecutedSpawn struct {
	Key      string
	CacheHit bool
}
