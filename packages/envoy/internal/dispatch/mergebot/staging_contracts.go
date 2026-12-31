package mergebot

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// CauseReads is the exact run evidence used by both outcome and staging attribution.
type CauseReads interface {
	FailedTargets(context.Context, string, GroupRun) (RunFailures, error)
	Changes(context.Context, string, int, string) (MemberChange, error)
}

type StagingReads interface {
	CauseReads
	PullRequest(context.Context, string, int) (PullRequestState, error)
	EventRuns(context.Context, string, string, string) ([]StagingRun, error)
	RunJobs(context.Context, string, int64) ([]RunJob, error)
	MainRunsAt(context.Context, string, string) ([]GroupRun, error)
	RunState(context.Context, string, string, int64) (GroupRun, error)
	MainRunInputs(context.Context, string, string, int64) (json.RawMessage, error)
}

// StagingRefusedError is the reason why a staging may not start now. It is no failure: a later step
// asks again.
type StagingRefusedError string

const (
	RefusedNotJudged          StagingRefusedError = "the window's last decision is not of the bot's latest judgement"
	RefusedInputAhead         StagingRefusedError = "the window took an input that it has not decided on"
	RefusedNewerGroup         StagingRefusedError = "the group is not the latest one"
	RefusedInFlight           StagingRefusedError = "another staging is in flight"
	RefusedApprovalUnread     StagingRefusedError = "the window has to read the approval of one of the members again"
	RefusedApprovalUnjudged   StagingRefusedError = "the window may have stored an approval of one of the members after it judged the group"
	RefusedApprovalUnanswered StagingRefusedError = "GitHub did not answer for the approvals of each member at its head"
	RefusedHeld               StagingRefusedError = "a hold covers one of the members"
	RefusedTested             StagingRefusedError = "the last staging that ended on a result had the same members at the same base"
	RefusedHalfWasClosed      StagingRefusedError = "another start took the half of the split, or the split is gone"
)

func (e StagingRefusedError) Error() string { return "the staging may not start: " + string(e) }

// StagingStore is the staging loop's conditional transitions and selection reads.
type StagingStore interface {
	StagingSelectionReader
	// StagingWindowInput is the latest recorded window input, pending first.
	StagingWindowInput(ctx context.Context, repo string) (string, error)
	IsLegionPR(ctx context.Context, issue, repo string, number int, headBranch string) (bool, error)
	DesignGate(ctx context.Context, issue string) (open *bool, published, openPresent bool, err error)
	// StagingEvidenceNumbers is the number of each member of every in-flight staging and of every
	// pending (unconsumed) half of repo, in order: the pull requests whose window evidence a group
	// keeps (Input.EvidenceFor).
	StagingEvidenceNumbers(ctx context.Context, repo string) ([]int, error)
	// StartStaging starts s; a half's start (s.HalfOf) consumes the half and records drops as
	// departures of its split in the same transaction (StagingDrop). A start of no half takes none.
	// Where s may not start now, the error is a StagingRefusedError.
	StartStaging(ctx context.Context, s Staging, drops []StagingDrop) (bool, error)
	TryStartStaging(ctx context.Context, s Staging, drops []StagingDrop) error
	StoredApprovals(ctx context.Context, repo string, numbers []int) (map[int][]mergewindow.Approval, error)
	DoubtApprovals(ctx context.Context, repo string, numbers []int) error
	InFlightStaging(ctx context.Context, repo string) (s Staging, dbNow time.Time, ok bool, err error)
	RecordStagingBuild(ctx context.Context, repo string, id uuid.UUID, sha, tree string, commits []string) (bool, error)
	IntendPush(ctx context.Context, repo string, id uuid.UUID, after int, expectRun int64, push StagingPush) (bool, error)
	MarkPushSent(ctx context.Context, repo string, id uuid.UUID, n int) (bool, error)
	RecordStagingRun(ctx context.Context, repo string, id uuid.UUID, n int, run int64) (bool, error)
	RecordStagingCompletion(ctx context.Context, repo string, id uuid.UUID, n int, run int64) (bool, error)
	ObserveCancels(ctx context.Context, repo string, id uuid.UUID, n int, run int64, works []string) (counts map[string]int, ok bool, err error)
	EndStaging(ctx context.Context, repo string, id uuid.UUID, expectPush int, expectRun int64, verdict StagingVerdict, left []StagingLeft, halves [][]int, mode string) (bool, error)
	EndUnknownStaging(ctx context.Context, repo string, id uuid.UUID, expectPush int, expectRun int64, reason, mode string) (bool, error)
	EndStalledStaging(ctx context.Context, repo string, id uuid.UUID, expected StagingProgress, reason, mode string) (bool, error)
	NextHalf(ctx context.Context, repo string, inspect StagingPullReader) (split Staging, members []int, ok bool, err error)
	RecordedStagingPull(ctx context.Context, repo string, number int) (StagingPullFact, error)
	// RetireStagingHalf retires an obsolete half and records, in the same transaction, the drop of
	// each member whose fact shows a new head (RetiredStagingHalfDrops).
	RetireStagingHalf(ctx context.Context, repo string, id uuid.UUID, half []int, facts []StagingPullFact) (bool, error)
	// ConsumeStagingHalf retires a half no staging can start from and records drops as departures
	// of the split in the same transaction.
	ConsumeStagingHalf(ctx context.Context, repo string, id uuid.UUID, half []int, drops []StagingDrop) (bool, error)
	SettleStageEraHalves(ctx context.Context, repo string) error
	Staging(ctx context.Context, repo string, id uuid.UUID) (Staging, bool, error)
	StagingRunsAt(ctx context.Context, repo, sha string) ([]int64, error)
	LastAuthoritativeStaging(ctx context.Context, repo string) (Staging, bool, error)
	UntoldLeft(ctx context.Context, repo string, limit int) ([]StagingLeft, error)
	StagingRefsToDelete(ctx context.Context, repo string, keep time.Duration) ([]Staging, error)
	RecordStagingRefsDeleted(ctx context.Context, repo string, id uuid.UUID) error
	ClaimStagingStep(ctx context.Context, repo string, interval time.Duration) (bool, error)
}
