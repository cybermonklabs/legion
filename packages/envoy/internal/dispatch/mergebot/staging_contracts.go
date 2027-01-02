package mergebot

import (
	"context"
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
	EventRuns(context.Context, string, string, string, string) ([]StagingRun, error)
	EventRun(context.Context, string, string, string, int64) ([]StagingRun, error)
	RunJobs(context.Context, string, int64) ([]RunJob, error)
}

// StagingStore is the staging loop's conditional transitions and selection reads.
type StagingStore interface {
	StagingSelectionReader
	SilentHeadStore
	// StagingWindowInput is the latest recorded window input, pending first.
	StagingWindowInput(ctx context.Context, repo string) (string, error)
	// WindowDecisions is, by number, what the merge window's decision journal records now of each
	// of numbers, from the last pass of either replica; a number it holds no decision of is absent.
	WindowDecisions(ctx context.Context, repo string, numbers []int) (map[int]mergewindow.JournalDecision, error)
	IsLegionPR(ctx context.Context, issue, repo string, number int, headBranch string) (bool, error)
	TaskDesignReady(ctx context.Context, issue string) (taskForm, ready bool, err error)
	DesignGate(ctx context.Context, issue string) (open *bool, published, openPresent bool, err error)
	// StagingEvidenceNumbers is the number of each member of every in-flight staging and of every
	// pending (unconsumed) half of repo, in order: the pull requests whose window evidence a group
	// keeps (Input.EvidenceFor).
	StagingEvidenceNumbers(ctx context.Context, repo string) ([]int, error)
	// StartStaging starts s; a half's start (s.HalfOf) consumes the half and records drops as
	// departures of its split in the same transaction (StagingDrop). A start of no half takes none.
	StartStaging(ctx context.Context, s Staging, drops []StagingDrop) (bool, error)
	InFlightStaging(ctx context.Context, repo string) (s Staging, dbNow time.Time, ok bool, err error)
	RecordStagingBuild(ctx context.Context, repo string, id uuid.UUID, sha, tree string, commits []string) (bool, error)
	IntendPush(ctx context.Context, repo string, id uuid.UUID, after int, expectRun int64, push StagingPush) (bool, error)
	MarkPushSent(ctx context.Context, repo string, id uuid.UUID, n int) (bool, error)
	RecordStagingRun(ctx context.Context, repo string, id uuid.UUID, n int, run int64) (bool, error)
	RecordStagingCompletion(ctx context.Context, repo string, id uuid.UUID, n int, run int64) (bool, error)
	RecordStagingTimeout(ctx context.Context, repo string, id uuid.UUID, n int, run int64, jobs []string) (bool, error)
	RecordBuildRead(ctx context.Context, repo string, id uuid.UUID, n int) error
	ObserveCancels(ctx context.Context, repo string, id uuid.UUID, n int, run int64, works []string, named []int, reason string) (counts map[string]int, ok bool, err error)
	ObserveUnendedTest(ctx context.Context, repo string, id uuid.UUID, n int, run int64, work, reason string, build *UnendedBuild) (bool, error)
	EndStaging(ctx context.Context, repo string, id uuid.UUID, expectPush int, expectRun int64, verdict StagingVerdict, left []StagingLeft, halves [][]int, mode string) (bool, error)
	EndUnknownStaging(ctx context.Context, repo string, id uuid.UUID, expectPush int, expectRun int64, reason string, namesOnlyMembers bool, mode string, issues map[int]string) (bool, error)
	EndStalledStaging(ctx context.Context, repo string, id uuid.UUID, expected StagingProgress, reason, mode string, issues map[int]string) (bool, error)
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
	LastAuthoritativeStaging(ctx context.Context, repo string) (Staging, bool, error)
	UntoldLeft(ctx context.Context, repo string, limit int) ([]StagingLeft, error)
	StagingRefsToDelete(ctx context.Context, repo string, keep time.Duration) ([]Staging, error)
	RecordStagingRefsDeleted(ctx context.Context, repo string, id uuid.UUID) error
	ClaimStagingStep(ctx context.Context, repo string, interval time.Duration) (StagingClaim, error)
}

// SilentHeadStore keeps the heads that left a landing because GitHub gave no answer for one of their
// facts while it answered for the other members (SilentHead). ForgetSilentHeads deletes each stored
// head that open, the open pull requests at their heads, does not hold, and each that answered holds.
type SilentHeadStore interface {
	RecordSilentHead(ctx context.Context, repo string, head SilentHead) error
	SilentHeads(ctx context.Context, repo string, candidates []Member) ([]SilentHead, error)
	ForgetSilentHeads(ctx context.Context, repo string, open, answered []Member) error
}

// StagingClaim is one claim of a repository's staging step. Won is whether the claim took the step,
// and At the claim time that it wrote (zero where it did not win). Prior is the time of the claim that
// stood when it was made (zero where none stood): the claim that it replaced, or the one that refused it.
type StagingClaim struct {
	Won       bool
	At, Prior time.Time
}
