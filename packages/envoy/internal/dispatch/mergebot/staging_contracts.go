package mergebot

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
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
	ExecutedTargets(context.Context, string, int64) ([]ExecutedTarget, error)
	AttemptStarted(context.Context, string, int64, int) (time.Time, error)
}

// StagingStore is the staging loop's conditional transitions and selection reads.
type StagingStore interface {
	StagingSelectionReader
	// StagingWindowInput is the latest recorded window input, pending first.
	StagingWindowInput(ctx context.Context, repo string) (string, error)
	DesignGate(ctx context.Context, issue string) (open *bool, published, openPresent bool, err error)
	// StartStaging starts s under the repository's chain depth (mergebotstore.Store.StartStaging).
	StartStaging(ctx context.Context, s Staging, depth int) (bool, error)
	// InFlightStaging is the repository's oldest unended staging, the head of its chain.
	InFlightStaging(ctx context.Context, repo string) (s Staging, dbNow time.Time, ok bool, err error)
	// InFlightStagings is every unended staging of the repository in start order.
	InFlightStagings(ctx context.Context, repo string) (chain []Staging, dbNow time.Time, err error)
	// DiscardFollowers discards each unended follower whose group ahead can no longer merge as it
	// was tested, the whole dependent suffix, and answers how many it discarded.
	DiscardFollowers(ctx context.Context, repo string) (int, error)
	// DiscardFollower discards one follower, named for reason.
	DiscardFollower(ctx context.Context, repo string, id uuid.UUID, reason string) (bool, error)
	// EndDiscardedStaging ends a discarded follower once its run ended, with no blame.
	EndDiscardedStaging(ctx context.Context, repo string, id uuid.UUID) (bool, error)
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
	RetireStagingHalf(ctx context.Context, repo string, id uuid.UUID, half []int, facts []StagingPullFact) (bool, error)
	ConsumeStagingHalf(ctx context.Context, repo string, id uuid.UUID, half []int) (bool, error)
	Staging(ctx context.Context, repo string, id uuid.UUID) (Staging, bool, error)
	LastAuthoritativeStaging(ctx context.Context, repo string) (Staging, bool, error)
	UntoldLeft(ctx context.Context, repo string, limit int) ([]StagingLeft, error)
	StagingRefsToDelete(ctx context.Context, repo string, keep time.Duration) ([]Staging, error)
	RecordStagingRefsDeleted(ctx context.Context, repo string, id uuid.UUID) error
	ClaimStagingStep(ctx context.Context, repo string, interval time.Duration) (bool, error)
	RecordFirstFailure(ctx context.Context, repo string, id uuid.UUID, run int64, attempt int, started time.Time) (FailureContext, error)
}

type TreeCheckReads interface {
	PullRequest(context.Context, string, int) (PullRequestState, error)
	RunJobs(context.Context, string, int64) ([]RunJob, error)
	CommitTree(context.Context, string, string) (string, error)
	EventRuns(context.Context, string, string, string) ([]StagingRun, error)
	CheckRunsByExternalID(context.Context, string, string, string) ([]int64, error)
	TreeCheckRuns(context.Context, string, string, string, string) ([]githubapp.CheckRun, error)
}

// TreeCheckStore keeps tested-tree matching, conditional check transitions and reconciliation.
type TreeCheckStore interface {
	ClaimTreeStep(ctx context.Context, repo string, interval time.Duration) (bool, error)
	NewMergeGroups(ctx context.Context, repo string, limit int) ([]MergeGroup, error)
	StartTreeCheck(ctx context.Context, c TreeCheck) (bool, error)
	TreeCheck(ctx context.Context, repo string, id uuid.UUID) (TreeCheck, bool, error)
	UnfinishedTreeChecks(ctx context.Context, repo string, limit int) ([]TreeCheck, time.Time, error)
	AdvanceTreeCheck(ctx context.Context, repo string, id uuid.UUID, from TreeCheckState, to TreeCheck) (bool, error)
	QueueReadHolding(ctx context.Context, repo, groupSHA string) (QueueRead, bool, error)
	PassedStagingFor(ctx context.Context, repo string, members []Member, at time.Time) (exact, prefix Staging, hasExact, hasPrefix bool, err error)
	StagingPushes(ctx context.Context, repo string, id uuid.UUID) (int, error)
	TreeChecksWithRefsToDelete(ctx context.Context, repo string, limit int) ([]TreeCheck, error)
	RecordTreeRefsDeleted(ctx context.Context, repo string, id uuid.UUID) error
	TreeChecksToReconcile(ctx context.Context, repo string, limit int) ([]TreeCheck, time.Time, error)
	RecordTreeReconciled(ctx context.Context, repo string, id uuid.UUID, checks []int64, active bool) error
	RevokeTreeCheck(ctx context.Context, repo string, id uuid.UUID, settled bool) error
}
