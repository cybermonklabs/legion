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
	EventRuns(context.Context, string, string, string) ([]StagingRun, error)
	EventRun(context.Context, string, string, string, int64) ([]StagingRun, error)
	RunJobs(context.Context, string, int64) ([]RunJob, error)
	// ChecksAt reads, at the commit sha of repo, the newest check run of each of names from each
	// App and the newest status of each of names: the checks that judge a GitHub-tested staging
	// (spec R21).
	ChecksAt(ctx context.Context, repo, sha string, names []string) ([]StagingCheck, []mergewindow.CommitStatus, error)
	// ActionsSuiteBranches is the head branch of each GitHub Actions run at the commit sha of repo,
	// by the run's check suite: a later push of a staging judges only the check runs of its own ref
	// (pushChecks).
	ActionsSuiteBranches(ctx context.Context, repo, sha string) (map[int64]string, error)
	// ActionsRunsOfChecks is the GitHub Actions run and attempt behind each check run of checks at
	// the commit sha of repo, each run and attempt once: it lists the jobs of each attempt of each
	// Actions run of the commit, and keeps the run and attempt of a job whose check_run_url names one
	// of checks. A check run no job names, such as one another App posted, gives none.
	ActionsRunsOfChecks(ctx context.Context, repo, sha string, checks []int64) ([]GroupRun, error)
}

// StagingReruns runs the failed jobs of a GitHub Actions run once more at the same commit, the
// second run of a GitHub-tested group's failed checks (spec R5). It uses no workflow or job name.
type StagingReruns interface {
	// ActionsRun reads run of repo at the newest attempt GitHub holds: its attempt, its commit
	// (HeadSHA), whether that attempt completed, its conclusion and when it completed.
	ActionsRun(ctx context.Context, repo string, run int64) (GroupRun, error)
	// RerunFailedJobs asks GitHub to run the failed jobs of run of repo once more, as its next
	// attempt (POST /repos/{owner}/{repo}/actions/runs/{run_id}/rerun-failed-jobs). GitHub's call
	// names no attempt: it reruns the run's newest one.
	RerunFailedJobs(ctx context.Context, repo string, run int64) error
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
	ObserveCancels(ctx context.Context, repo string, id uuid.UUID, n int, run int64, works []string, named []int, reason string) (counts map[string]int, ok bool, err error)
	// IntendReruns journals runs, the Actions run and attempt behind each failed check of push n,
	// the newest push with run expectRun, at commit, before the bot asks GitHub to run their failed
	// jobs once more (spec R5). A push takes one set of reruns, and none once its lost work is stored.
	IntendReruns(ctx context.Context, repo string, id uuid.UUID, n int, expectRun int64, commit string, runs []GroupRun) (bool, error)
	// MarkRerunRequested stores that GitHub took the bot's rerun of run, a rerun of push n.
	MarkRerunRequested(ctx context.Context, repo string, id uuid.UUID, n int, run int64) (bool, error)
	// MarkRerunAdvanced stores attempt as the newer attempt of run, a rerun of push n that GitHub
	// already held when the bot read run before it asked: the bot reads it and does not rerun run.
	MarkRerunAdvanced(ctx context.Context, repo string, id uuid.UUID, n int, run int64, attempt int) (bool, error)
	// RecordRerunCompletion stores the end of attempt, the newer attempt of run, a rerun of push n,
	// with GitHub's conclusion of it.
	RecordRerunCompletion(ctx context.Context, repo string, id uuid.UUID, n int, run int64, attempt int, conclusion string) (bool, error)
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
