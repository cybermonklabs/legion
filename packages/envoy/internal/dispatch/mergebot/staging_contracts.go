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
	// ChecksAt reads, at the commit sha of repo, every check run of each of names from each App,
	// of each attempt, and the newest status of each of names: the checks that judge a
	// GitHub-tested staging (spec R21), once the bot keeps a push's own (readPushChecks).
	ChecksAt(ctx context.Context, repo, sha string, names []string) ([]StagingCheck, []mergewindow.CommitStatus, error)
	// ActionsSuiteBranches is the head branch of each GitHub Actions run at the commit sha of repo,
	// by the run's check suite: a later push of a staging judges only the check runs of its own ref
	// (pushChecks).
	ActionsSuiteBranches(ctx context.Context, repo, sha string) (map[int64]string, error)
	// ActionsRunsOfChecks is the GitHub Actions run and attempt behind each check run of checks at
	// the commit sha of repo, each run and attempt once: it lists the jobs of each attempt of each
	// Actions run of the commit whose check suite holds one of checks (of each run where a check has
	// no suite), and keeps the run and attempt of a job whose check_run_url names one of checks. A
	// check run no job names, such as one another App posted, gives none.
	ActionsRunsOfChecks(ctx context.Context, repo, sha string, checks []StagingCheck) ([]GroupRun, error)
}

// StagingStore is the staging loop's conditional transitions and selection reads.
type StagingStore interface {
	StagingSelectionReader
	// StagingWindowInput is the latest recorded window input, pending first.
	StagingWindowInput(ctx context.Context, repo string) (string, error)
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
	ObserveCancels(ctx context.Context, repo string, id uuid.UUID, n int, run int64, works []string, named []int, reason string, checkWait time.Duration) (counts map[string]int, ok bool, err error)
	ObserveUnendedTest(ctx context.Context, repo string, id uuid.UUID, n int, run int64, work, reason string, build *UnendedBuild, checkWait time.Duration) (bool, error)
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
	ClaimStagingStep(ctx context.Context, repo string, interval time.Duration) (bool, error)
}
