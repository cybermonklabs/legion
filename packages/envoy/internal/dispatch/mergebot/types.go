package mergebot

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

const (
	ModeOff   = "off"
	ModePrint = "print"
	ModeStage = "stage"
	ModeDrain = "drain"
	ModeLand  = "land"
)

const (
	OutcomeLanded         = "landed"
	OutcomeLeftOwnFailure = "left_own_failure"
	OutcomeLeftOther      = "left_other"
)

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

type WindowVerdict struct {
	Number        int
	Head          string
	Line          string
	Fact          string
	Trunk         string
	DefaultBranch string
}

const (
	WindowFactDraft      = "draft"
	WindowFactOtherTrunk = "other_trunk"
	WindowFactUnjudged   = "unjudged"
)

type LandingWait string

const WaitsRulesetNotCutOver LandingWait = "ruleset_not_cut_over"

type Member struct {
	Number int
	Head   string
	Rank   mergewindow.DeliveryRank
	Lower  int
}

type LeftOut struct {
	Number       int
	Head         string
	Rank         mergewindow.DeliveryRank
	Reason       LeftOutReason
	Check        string
	Behind       int
	Fact         string
	OwnReadiness string
}

const OwnReadinessReady = "ready"

type LeftOutReason string

const (
	LeftOutNotApproved               LeftOutReason = "not_approved"
	LeftOutCIOKNotPassed             LeftOutReason = "ci_ok_not_passed"
	LeftOutCheckNotPassed            LeftOutReason = "check_not_passed"
	LeftOutNotMergeable              LeftOutReason = "not_mergeable"
	LeftOutHeld                      LeftOutReason = "held"
	LeftOutDraft                     LeftOutReason = "draft"
	LeftOutDispatchClaimUnknownIssue LeftOutReason = "dispatch_claim_unknown_issue"
	LeftOutIssueResultsNotPassed     LeftOutReason = "issue_results_not_passed"
	LeftOutIssueAcceptanceNotPassed  LeftOutReason = "issue_acceptance_not_passed"
	LeftOutDesignGateNotOpen         LeftOutReason = "design_gate_not_open"
	LeftOutBeyondSize                LeftOutReason = "beyond_size"
	LeftOutWaitsForLayer             LeftOutReason = "waits_for_layer"
	LeftOutStackNotProven            LeftOutReason = "stack_not_proven"
	LeftOutWaitsForCap               LeftOutReason = "waits_for_cap"
	LeftOutNotJudged                 LeftOutReason = "not_judged"
	LeftOutFactNotRead               LeftOutReason = "fact_not_read"
	LeftOutLeftStaging               LeftOutReason = "left_staging"
)

const (
	LeftOutFactState         = mergewindow.UnreadState
	LeftOutFactReviews       = mergewindow.UnreadReviews
	LeftOutFactChecks        = mergewindow.UnreadChecks
	LeftOutFactStack         = mergewindow.UnreadStack
	LeftOutFactQueue         = mergewindow.UnreadQueue
	LeftOutFactApprovalCheck = mergewindow.UnreadApprovalCheck
	LeftOutFactCodeOwners    = mergewindow.UnreadCodeOwners
	LeftOutFactDefaultBranch = "default_branch"
	LeftOutFactRank          = "rank"
	LeftOutFactIssueResults  = "issue_results"
)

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

type QueueRead struct {
	Repo   string
	ReadAt time.Time
	Groups []QueueGroup
}

type QueueGroup struct {
	GroupSHA string
	Entries  []QueueEntry
}

type QueueEntry struct {
	Number   int
	Head     string
	Position int
}

type Store interface {
	RecordGroup(ctx context.Context, g Group) (bool, error)
	LastGroup(ctx context.Context, repo string) (Group, bool, error)
	RecordOutcomes(ctx context.Context, outcomes []Outcome) error
	OutcomesBetween(ctx context.Context, repo string, from, to time.Time) ([]Outcome, error)
	RecordRunCause(ctx context.Context, cause RunCause) (bool, error)
}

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

const (
	LeftOwnFailure      = "own_failure"
	LeftCancelledThrice = "cancelled_three_times"
	LeftConflict        = "conflict"
	LeftUnknown         = "unknown"
	LeftStalled         = "stalled"
	LeftStaleStack      = "stale_stack"
	LeftNotReady        = "not_ready"
	LeftFailedAlone     = "failed_alone"
	LeftLayerBelow      = "layer_below_left"
)

const (
	PushFirst         = "first"
	PushOutsideCancel = "outside_cancel"
	PushRunsAgain     = "runs_again"
	PushRetry         = "retry"
)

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
	RefsDeletedAt       time.Time
}

type StagingHold struct {
	BaseSHA string
	Count   int
}

func (h StagingHold) Holds(base string) bool {
	return h.Count >= 3 || (h.Count > 0 && h.BaseSHA == base)
}

type StagingCooldown struct {
	Until  time.Time
	Active bool
}

type StagingPush struct {
	N           int
	Ref         string
	Reason      string
	IntendedAt  time.Time
	SentAt      time.Time
	CompletedAt time.Time
	Run         int64
	HasRetry    bool
	Retry       []RetryPair
	BaseRuns    []BaseRun
}

func (p StagingPush) isKeyedRetry() bool {
	return p.Reason == PushRetry || p.HasRetry
}

type RetryPair struct {
	Target string `json:"Target"`
	Key    string `json:"Key"`
}

type StagingLeft struct {
	Repo         string
	Staging      uuid.UUID
	Number       int
	Head         string
	IssueKey     string
	Reason       string
	Run          int64
	Test         string
	Log          string
	Detail       string
	UnknownCount int
	RetryAfter   time.Time
}

type StagingLeftTold struct {
	StagingLeft
	Told      bool
	CommentID string
}
