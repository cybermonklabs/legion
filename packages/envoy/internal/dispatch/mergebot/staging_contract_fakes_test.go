package mergebot

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

func (g *finalReviewReads) StagingRuns(ctx context.Context, repo, sha string) ([]StagingRun, error) {
	return nil, errors.ErrUnsupported
}

func (g *finalReviewReads) RunJobs(ctx context.Context, repo string, run int64) ([]RunJob, error) {
	return nil, errors.ErrUnsupported
}

func (g *finalReviewReads) ExecutedTargets(ctx context.Context, repo string, run int64) ([]ExecutedTarget, error) {
	return nil, errors.ErrUnsupported
}

func (g *finalReviewReads) CommitTree(ctx context.Context, repo, sha string) (string, error) {
	return "", errors.ErrUnsupported
}

func (g *finalReviewReads) AttemptStarted(ctx context.Context, repo string, run int64, attempt int) (time.Time, error) {
	return time.Time{}, errors.ErrUnsupported
}

func (g *finalReviewReads) IntentRuns(ctx context.Context, repo, sha, intent string) ([]StagingRun, error) {
	return nil, errors.ErrUnsupported
}

func (g *finalReviewReads) CheckRunsByExternalID(ctx context.Context, repo, sha, externalID string) ([]int64, error) {
	return nil, errors.ErrUnsupported
}

func (s *finalReviewStore) DayStagings(ctx context.Context, repo string, day time.Time) ([]Staging, error) {
	return nil, errors.ErrUnsupported
}

func (s *finalReviewStore) DayTreeChecks(ctx context.Context, repo string, day time.Time) ([]TreeCheck, error) {
	return nil, errors.ErrUnsupported
}

func (s *finalReviewStore) DayStagingLeft(ctx context.Context, repo string, day time.Time) ([]StagingLeftTold, error) {
	return nil, errors.ErrUnsupported
}

func (s *finalReviewStore) StartStaging(ctx context.Context, staging Staging) (bool, error) {
	return false, errors.ErrUnsupported
}

func (s *finalReviewStore) InFlightStaging(ctx context.Context, repo string) (Staging, time.Time, bool, error) {
	return Staging{}, time.Time{}, false, errors.ErrUnsupported
}

func (s *finalReviewStore) RecordStagingBuild(ctx context.Context, repo string, id uuid.UUID, sha, tree string, commits []string) (bool, error) {
	return false, errors.ErrUnsupported
}

func (s *finalReviewStore) IntendPush(ctx context.Context, repo string, id uuid.UUID, after int, expectRun int64, push StagingPush) (bool, error) {
	return false, errors.ErrUnsupported
}

func (s *finalReviewStore) MarkPushSent(ctx context.Context, repo string, id uuid.UUID, n int) (bool, error) {
	return false, errors.ErrUnsupported
}

func (s *finalReviewStore) RecordStagingRun(ctx context.Context, repo string, id uuid.UUID, n int, run int64) (bool, error) {
	return false, errors.ErrUnsupported
}

func (s *finalReviewStore) ObserveCancels(ctx context.Context, repo string, id uuid.UUID, n int, run int64, works []string) (map[string]int, bool, error) {
	return nil, false, errors.ErrUnsupported
}

func (s *finalReviewStore) EndStaging(ctx context.Context, repo string, id uuid.UUID, expectPush int, expectRun int64, verdict StagingVerdict, left []StagingLeft, halves [][]int) (bool, error) {
	return false, errors.ErrUnsupported
}

func (s *finalReviewStore) NextHalf(ctx context.Context, repo string) (Staging, []int, bool, error) {
	return Staging{}, nil, false, errors.ErrUnsupported
}

func (s *finalReviewStore) LastEndedStaging(ctx context.Context, repo string) (Staging, bool, error) {
	return Staging{}, false, errors.ErrUnsupported
}

func (s *finalReviewStore) ExcludedHeads(ctx context.Context, repo string, candidates []Member) (map[int][]string, error) {
	return nil, errors.ErrUnsupported
}

func (s *finalReviewStore) UntoldLeft(ctx context.Context, repo string, limit int) ([]StagingLeft, error) {
	return nil, errors.ErrUnsupported
}

func (s *finalReviewStore) StagingRefsToDelete(ctx context.Context, repo string, keep time.Duration) ([]Staging, error) {
	return nil, errors.ErrUnsupported
}

func (s *finalReviewStore) RecordStagingRefsDeleted(ctx context.Context, repo string, id uuid.UUID) error {
	return errors.ErrUnsupported
}

func (s *finalReviewStore) ClaimStagingStep(ctx context.Context, repo string, interval time.Duration) (bool, error) {
	return false, errors.ErrUnsupported
}

func (s *finalReviewStore) RecordFirstFailure(ctx context.Context, repo string, id uuid.UUID, run int64, attempt int, started time.Time) (FailureContext, error) {
	return FailureContext{}, errors.ErrUnsupported
}

func (s *finalReviewStore) NewMergeGroups(ctx context.Context, repo string, limit int) ([]MergeGroup, error) {
	return nil, errors.ErrUnsupported
}

func (s *finalReviewStore) StartTreeCheck(ctx context.Context, c TreeCheck) (bool, error) {
	return false, errors.ErrUnsupported
}

func (s *finalReviewStore) UnfinishedTreeChecks(ctx context.Context, repo string, limit int) ([]TreeCheck, time.Time, error) {
	return nil, time.Time{}, errors.ErrUnsupported
}

func (s *finalReviewStore) AdvanceTreeCheck(ctx context.Context, repo string, id uuid.UUID, from TreeCheckState, to TreeCheck) (bool, error) {
	return false, errors.ErrUnsupported
}

func (s *finalReviewStore) QueueReadHolding(ctx context.Context, repo, groupSHA string) (QueueRead, bool, error) {
	return QueueRead{}, false, errors.ErrUnsupported
}

func (s *finalReviewStore) PassedStagingFor(context.Context, string, []Member, time.Time) (Staging, Staging, bool, bool, error) {
	return Staging{}, Staging{}, false, false, errors.ErrUnsupported
}

func (g *finalReviewReads) TreeCheckRuns(context.Context, string, string, string, string) ([]githubapp.CheckRun, error) {
	return nil, errors.ErrUnsupported
}
func (s *finalReviewStore) TreeChecksToReconcile(context.Context, string, int) ([]TreeCheck, time.Time, error) {
	return nil, time.Time{}, errors.ErrUnsupported
}
func (s *finalReviewStore) RecordTreeReconciled(context.Context, string, uuid.UUID, []int64, bool) error {
	return errors.ErrUnsupported
}

func (s *finalReviewStore) ClaimTreeStep(context.Context, string, time.Duration) (bool, error) {
	return false, errors.ErrUnsupported
}
