package mergebot_test

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func (r *fakeReads) StagingRuns(ctx context.Context, repo, sha string) ([]mergebot.StagingRun, error) {
	return nil, errors.ErrUnsupported
}

func (r *fakeReads) RunJobs(ctx context.Context, repo string, run int64) ([]mergebot.RunJob, error) {
	return nil, errors.ErrUnsupported
}

func (r *fakeReads) ExecutedTargets(ctx context.Context, repo string, run int64) ([]mergebot.ExecutedTarget, error) {
	return nil, errors.ErrUnsupported
}

func (r *fakeReads) CommitTree(ctx context.Context, repo, sha string) (string, error) {
	return "", errors.ErrUnsupported
}

func (r *fakeReads) AttemptStarted(ctx context.Context, repo string, run int64, attempt int) (time.Time, error) {
	return time.Time{}, errors.ErrUnsupported
}

func (r *fakeReads) IntentRuns(ctx context.Context, repo, sha, intent string) ([]mergebot.StagingRun, error) {
	return nil, errors.ErrUnsupported
}

func (r *fakeReads) CheckRunsByExternalID(ctx context.Context, repo, sha, externalID string) ([]int64, error) {
	return nil, errors.ErrUnsupported
}

func (r artifactReadFailure) StagingRuns(ctx context.Context, repo, sha string) ([]mergebot.StagingRun, error) {
	return nil, errors.ErrUnsupported
}

func (r artifactReadFailure) RunJobs(ctx context.Context, repo string, run int64) ([]mergebot.RunJob, error) {
	return nil, errors.ErrUnsupported
}

func (r artifactReadFailure) ExecutedTargets(ctx context.Context, repo string, run int64) ([]mergebot.ExecutedTarget, error) {
	return nil, errors.ErrUnsupported
}

func (r artifactReadFailure) CommitTree(ctx context.Context, repo, sha string) (string, error) {
	return "", errors.ErrUnsupported
}

func (r artifactReadFailure) AttemptStarted(ctx context.Context, repo string, run int64, attempt int) (time.Time, error) {
	return time.Time{}, errors.ErrUnsupported
}

func (r artifactReadFailure) IntentRuns(ctx context.Context, repo, sha, intent string) ([]mergebot.StagingRun, error) {
	return nil, errors.ErrUnsupported
}

func (r artifactReadFailure) CheckRunsByExternalID(ctx context.Context, repo, sha, externalID string) ([]int64, error) {
	return nil, errors.ErrUnsupported
}

func (r attemptFailures) StagingRuns(ctx context.Context, repo, sha string) ([]mergebot.StagingRun, error) {
	return nil, errors.ErrUnsupported
}

func (r attemptFailures) RunJobs(ctx context.Context, repo string, run int64) ([]mergebot.RunJob, error) {
	return nil, errors.ErrUnsupported
}

func (r attemptFailures) ExecutedTargets(ctx context.Context, repo string, run int64) ([]mergebot.ExecutedTarget, error) {
	return nil, errors.ErrUnsupported
}

func (r attemptFailures) CommitTree(ctx context.Context, repo, sha string) (string, error) {
	return "", errors.ErrUnsupported
}

func (r attemptFailures) AttemptStarted(ctx context.Context, repo string, run int64, attempt int) (time.Time, error) {
	return time.Time{}, errors.ErrUnsupported
}

func (r attemptFailures) IntentRuns(ctx context.Context, repo, sha, intent string) ([]mergebot.StagingRun, error) {
	return nil, errors.ErrUnsupported
}

func (r attemptFailures) CheckRunsByExternalID(ctx context.Context, repo, sha, externalID string) ([]int64, error) {
	return nil, errors.ErrUnsupported
}

func (r *deferredDepartureCause) StagingRuns(ctx context.Context, repo, sha string) ([]mergebot.StagingRun, error) {
	return nil, errors.ErrUnsupported
}

func (r *deferredDepartureCause) RunJobs(ctx context.Context, repo string, run int64) ([]mergebot.RunJob, error) {
	return nil, errors.ErrUnsupported
}

func (r *deferredDepartureCause) ExecutedTargets(ctx context.Context, repo string, run int64) ([]mergebot.ExecutedTarget, error) {
	return nil, errors.ErrUnsupported
}

func (r *deferredDepartureCause) CommitTree(ctx context.Context, repo, sha string) (string, error) {
	return "", errors.ErrUnsupported
}

func (r *deferredDepartureCause) AttemptStarted(ctx context.Context, repo string, run int64, attempt int) (time.Time, error) {
	return time.Time{}, errors.ErrUnsupported
}

func (r *deferredDepartureCause) IntentRuns(ctx context.Context, repo, sha, intent string) ([]mergebot.StagingRun, error) {
	return nil, errors.ErrUnsupported
}

func (r *deferredDepartureCause) CheckRunsByExternalID(ctx context.Context, repo, sha, externalID string) ([]int64, error) {
	return nil, errors.ErrUnsupported
}

func (r causeReads) StagingRuns(ctx context.Context, repo, sha string) ([]mergebot.StagingRun, error) {
	return nil, errors.ErrUnsupported
}

func (r causeReads) RunJobs(ctx context.Context, repo string, run int64) ([]mergebot.RunJob, error) {
	return nil, errors.ErrUnsupported
}

func (r causeReads) ExecutedTargets(ctx context.Context, repo string, run int64) ([]mergebot.ExecutedTarget, error) {
	return nil, errors.ErrUnsupported
}

func (r causeReads) CommitTree(ctx context.Context, repo, sha string) (string, error) {
	return "", errors.ErrUnsupported
}

func (r causeReads) AttemptStarted(ctx context.Context, repo string, run int64, attempt int) (time.Time, error) {
	return time.Time{}, errors.ErrUnsupported
}

func (r causeReads) IntentRuns(ctx context.Context, repo, sha, intent string) ([]mergebot.StagingRun, error) {
	return nil, errors.ErrUnsupported
}

func (r causeReads) CheckRunsByExternalID(ctx context.Context, repo, sha, externalID string) ([]int64, error) {
	return nil, errors.ErrUnsupported
}
func (s *failGroupOnce) DayStagings(ctx context.Context, repo string, day time.Time) ([]mergebot.Staging, error) {
	return nil, errors.ErrUnsupported
}

func (s *failGroupOnce) DayTreeChecks(ctx context.Context, repo string, day time.Time) ([]mergebot.TreeCheck, error) {
	return nil, errors.ErrUnsupported
}

func (s *failGroupOnce) DayStagingLeft(ctx context.Context, repo string, day time.Time) ([]mergebot.StagingLeftTold, error) {
	return nil, errors.ErrUnsupported
}

func (s *failGroupOnce) StartStaging(ctx context.Context, staging mergebot.Staging) (bool, error) {
	return false, errors.ErrUnsupported
}

func (s *failGroupOnce) InFlightStaging(ctx context.Context, repo string) (mergebot.Staging, time.Time, bool, error) {
	return mergebot.Staging{}, time.Time{}, false, errors.ErrUnsupported
}

func (s *failGroupOnce) RecordStagingBuild(ctx context.Context, repo string, id uuid.UUID, sha, tree string, commits []string) (bool, error) {
	return false, errors.ErrUnsupported
}

func (s *failGroupOnce) IntendPush(ctx context.Context, repo string, id uuid.UUID, after int, expectRun int64, push mergebot.StagingPush) (bool, error) {
	return false, errors.ErrUnsupported
}

func (s *failGroupOnce) MarkPushSent(ctx context.Context, repo string, id uuid.UUID, n int) (bool, error) {
	return false, errors.ErrUnsupported
}

func (s *failGroupOnce) RecordStagingRun(ctx context.Context, repo string, id uuid.UUID, n int, run int64) (bool, error) {
	return false, errors.ErrUnsupported
}

func (s *failGroupOnce) ObserveCancels(ctx context.Context, repo string, id uuid.UUID, n int, run int64, works []string) (map[string]int, bool, error) {
	return nil, false, errors.ErrUnsupported
}

func (s *failGroupOnce) EndStaging(ctx context.Context, repo string, id uuid.UUID, expectPush int, expectRun int64, verdict mergebot.StagingVerdict, left []mergebot.StagingLeft, halves [][]int) (bool, error) {
	return false, errors.ErrUnsupported
}

func (s *failGroupOnce) NextHalf(ctx context.Context, repo string) (mergebot.Staging, []int, bool, error) {
	return mergebot.Staging{}, nil, false, errors.ErrUnsupported
}

func (s *failGroupOnce) LastEndedStaging(ctx context.Context, repo string) (mergebot.Staging, bool, error) {
	return mergebot.Staging{}, false, errors.ErrUnsupported
}

func (s *failGroupOnce) ExcludedHeads(ctx context.Context, repo string, candidates []mergebot.Member) (map[int][]string, error) {
	return nil, errors.ErrUnsupported
}

func (s *failGroupOnce) UntoldLeft(ctx context.Context, repo string, limit int) ([]mergebot.StagingLeft, error) {
	return nil, errors.ErrUnsupported
}

func (s *failGroupOnce) StagingRefsToDelete(ctx context.Context, repo string, keep time.Duration) ([]mergebot.Staging, error) {
	return nil, errors.ErrUnsupported
}

func (s *failGroupOnce) RecordStagingRefsDeleted(ctx context.Context, repo string, id uuid.UUID) error {
	return errors.ErrUnsupported
}

func (s *failGroupOnce) ClaimStagingStep(ctx context.Context, repo string, interval time.Duration) (bool, error) {
	return false, errors.ErrUnsupported
}

func (s *failGroupOnce) RecordFirstFailure(ctx context.Context, repo string, id uuid.UUID, run int64, attempt int, started time.Time) (mergebot.FailureContext, error) {
	return mergebot.FailureContext{}, errors.ErrUnsupported
}

func (s *failGroupOnce) NewMergeGroups(ctx context.Context, repo string, limit int) ([]mergebot.MergeGroup, error) {
	return nil, errors.ErrUnsupported
}

func (s *failGroupOnce) StartTreeCheck(ctx context.Context, c mergebot.TreeCheck) (bool, error) {
	return false, errors.ErrUnsupported
}

func (s *failGroupOnce) UnfinishedTreeChecks(ctx context.Context, repo string, limit int) ([]mergebot.TreeCheck, time.Time, error) {
	return nil, time.Time{}, errors.ErrUnsupported
}

func (s *failGroupOnce) AdvanceTreeCheck(ctx context.Context, repo string, id uuid.UUID, from mergebot.TreeCheckState, to mergebot.TreeCheck) (bool, error) {
	return false, errors.ErrUnsupported
}

func (s *failGroupOnce) QueueReadHolding(ctx context.Context, repo, groupSHA string) (mergebot.QueueRead, bool, error) {
	return mergebot.QueueRead{}, false, errors.ErrUnsupported
}

func (s *outcomeWriteFailure) DayStagings(ctx context.Context, repo string, day time.Time) ([]mergebot.Staging, error) {
	return nil, errors.ErrUnsupported
}

func (s *outcomeWriteFailure) DayTreeChecks(ctx context.Context, repo string, day time.Time) ([]mergebot.TreeCheck, error) {
	return nil, errors.ErrUnsupported
}

func (s *outcomeWriteFailure) DayStagingLeft(ctx context.Context, repo string, day time.Time) ([]mergebot.StagingLeftTold, error) {
	return nil, errors.ErrUnsupported
}

func (s *outcomeWriteFailure) StartStaging(ctx context.Context, staging mergebot.Staging) (bool, error) {
	return false, errors.ErrUnsupported
}

func (s *outcomeWriteFailure) InFlightStaging(ctx context.Context, repo string) (mergebot.Staging, time.Time, bool, error) {
	return mergebot.Staging{}, time.Time{}, false, errors.ErrUnsupported
}

func (s *outcomeWriteFailure) RecordStagingBuild(ctx context.Context, repo string, id uuid.UUID, sha, tree string, commits []string) (bool, error) {
	return false, errors.ErrUnsupported
}

func (s *outcomeWriteFailure) IntendPush(ctx context.Context, repo string, id uuid.UUID, after int, expectRun int64, push mergebot.StagingPush) (bool, error) {
	return false, errors.ErrUnsupported
}

func (s *outcomeWriteFailure) MarkPushSent(ctx context.Context, repo string, id uuid.UUID, n int) (bool, error) {
	return false, errors.ErrUnsupported
}

func (s *outcomeWriteFailure) RecordStagingRun(ctx context.Context, repo string, id uuid.UUID, n int, run int64) (bool, error) {
	return false, errors.ErrUnsupported
}

func (s *outcomeWriteFailure) ObserveCancels(ctx context.Context, repo string, id uuid.UUID, n int, run int64, works []string) (map[string]int, bool, error) {
	return nil, false, errors.ErrUnsupported
}

func (s *outcomeWriteFailure) EndStaging(ctx context.Context, repo string, id uuid.UUID, expectPush int, expectRun int64, verdict mergebot.StagingVerdict, left []mergebot.StagingLeft, halves [][]int) (bool, error) {
	return false, errors.ErrUnsupported
}

func (s *outcomeWriteFailure) NextHalf(ctx context.Context, repo string) (mergebot.Staging, []int, bool, error) {
	return mergebot.Staging{}, nil, false, errors.ErrUnsupported
}

func (s *outcomeWriteFailure) LastEndedStaging(ctx context.Context, repo string) (mergebot.Staging, bool, error) {
	return mergebot.Staging{}, false, errors.ErrUnsupported
}

func (s *outcomeWriteFailure) ExcludedHeads(ctx context.Context, repo string, candidates []mergebot.Member) (map[int][]string, error) {
	return nil, errors.ErrUnsupported
}

func (s *outcomeWriteFailure) UntoldLeft(ctx context.Context, repo string, limit int) ([]mergebot.StagingLeft, error) {
	return nil, errors.ErrUnsupported
}

func (s *outcomeWriteFailure) StagingRefsToDelete(ctx context.Context, repo string, keep time.Duration) ([]mergebot.Staging, error) {
	return nil, errors.ErrUnsupported
}

func (s *outcomeWriteFailure) RecordStagingRefsDeleted(ctx context.Context, repo string, id uuid.UUID) error {
	return errors.ErrUnsupported
}

func (s *outcomeWriteFailure) ClaimStagingStep(ctx context.Context, repo string, interval time.Duration) (bool, error) {
	return false, errors.ErrUnsupported
}

func (s *outcomeWriteFailure) RecordFirstFailure(ctx context.Context, repo string, id uuid.UUID, run int64, attempt int, started time.Time) (mergebot.FailureContext, error) {
	return mergebot.FailureContext{}, errors.ErrUnsupported
}

func (s *outcomeWriteFailure) NewMergeGroups(ctx context.Context, repo string, limit int) ([]mergebot.MergeGroup, error) {
	return nil, errors.ErrUnsupported
}

func (s *outcomeWriteFailure) StartTreeCheck(ctx context.Context, c mergebot.TreeCheck) (bool, error) {
	return false, errors.ErrUnsupported
}

func (s *outcomeWriteFailure) UnfinishedTreeChecks(ctx context.Context, repo string, limit int) ([]mergebot.TreeCheck, time.Time, error) {
	return nil, time.Time{}, errors.ErrUnsupported
}

func (s *outcomeWriteFailure) AdvanceTreeCheck(ctx context.Context, repo string, id uuid.UUID, from mergebot.TreeCheckState, to mergebot.TreeCheck) (bool, error) {
	return false, errors.ErrUnsupported
}

func (s *outcomeWriteFailure) QueueReadHolding(ctx context.Context, repo, groupSHA string) (mergebot.QueueRead, bool, error) {
	return mergebot.QueueRead{}, false, errors.ErrUnsupported
}

func (s failGroupRecords) DayStagings(ctx context.Context, repo string, day time.Time) ([]mergebot.Staging, error) {
	return nil, errors.ErrUnsupported
}

func (s failGroupRecords) DayTreeChecks(ctx context.Context, repo string, day time.Time) ([]mergebot.TreeCheck, error) {
	return nil, errors.ErrUnsupported
}

func (s failGroupRecords) DayStagingLeft(ctx context.Context, repo string, day time.Time) ([]mergebot.StagingLeftTold, error) {
	return nil, errors.ErrUnsupported
}

func (s failGroupRecords) StartStaging(ctx context.Context, staging mergebot.Staging) (bool, error) {
	return false, errors.ErrUnsupported
}

func (s failGroupRecords) InFlightStaging(ctx context.Context, repo string) (mergebot.Staging, time.Time, bool, error) {
	return mergebot.Staging{}, time.Time{}, false, errors.ErrUnsupported
}

func (s failGroupRecords) RecordStagingBuild(ctx context.Context, repo string, id uuid.UUID, sha, tree string, commits []string) (bool, error) {
	return false, errors.ErrUnsupported
}

func (s failGroupRecords) IntendPush(ctx context.Context, repo string, id uuid.UUID, after int, expectRun int64, push mergebot.StagingPush) (bool, error) {
	return false, errors.ErrUnsupported
}

func (s failGroupRecords) MarkPushSent(ctx context.Context, repo string, id uuid.UUID, n int) (bool, error) {
	return false, errors.ErrUnsupported
}

func (s failGroupRecords) RecordStagingRun(ctx context.Context, repo string, id uuid.UUID, n int, run int64) (bool, error) {
	return false, errors.ErrUnsupported
}

func (s failGroupRecords) ObserveCancels(ctx context.Context, repo string, id uuid.UUID, n int, run int64, works []string) (map[string]int, bool, error) {
	return nil, false, errors.ErrUnsupported
}

func (s failGroupRecords) EndStaging(ctx context.Context, repo string, id uuid.UUID, expectPush int, expectRun int64, verdict mergebot.StagingVerdict, left []mergebot.StagingLeft, halves [][]int) (bool, error) {
	return false, errors.ErrUnsupported
}

func (s failGroupRecords) NextHalf(ctx context.Context, repo string) (mergebot.Staging, []int, bool, error) {
	return mergebot.Staging{}, nil, false, errors.ErrUnsupported
}

func (s failGroupRecords) LastEndedStaging(ctx context.Context, repo string) (mergebot.Staging, bool, error) {
	return mergebot.Staging{}, false, errors.ErrUnsupported
}

func (s failGroupRecords) ExcludedHeads(ctx context.Context, repo string, candidates []mergebot.Member) (map[int][]string, error) {
	return nil, errors.ErrUnsupported
}

func (s failGroupRecords) UntoldLeft(ctx context.Context, repo string, limit int) ([]mergebot.StagingLeft, error) {
	return nil, errors.ErrUnsupported
}

func (s failGroupRecords) StagingRefsToDelete(ctx context.Context, repo string, keep time.Duration) ([]mergebot.Staging, error) {
	return nil, errors.ErrUnsupported
}

func (s failGroupRecords) RecordStagingRefsDeleted(ctx context.Context, repo string, id uuid.UUID) error {
	return errors.ErrUnsupported
}

func (s failGroupRecords) ClaimStagingStep(ctx context.Context, repo string, interval time.Duration) (bool, error) {
	return false, errors.ErrUnsupported
}

func (s failGroupRecords) RecordFirstFailure(ctx context.Context, repo string, id uuid.UUID, run int64, attempt int, started time.Time) (mergebot.FailureContext, error) {
	return mergebot.FailureContext{}, errors.ErrUnsupported
}

func (s failGroupRecords) NewMergeGroups(ctx context.Context, repo string, limit int) ([]mergebot.MergeGroup, error) {
	return nil, errors.ErrUnsupported
}

func (s failGroupRecords) StartTreeCheck(ctx context.Context, c mergebot.TreeCheck) (bool, error) {
	return false, errors.ErrUnsupported
}

func (s failGroupRecords) UnfinishedTreeChecks(ctx context.Context, repo string, limit int) ([]mergebot.TreeCheck, time.Time, error) {
	return nil, time.Time{}, errors.ErrUnsupported
}

func (s failGroupRecords) AdvanceTreeCheck(ctx context.Context, repo string, id uuid.UUID, from mergebot.TreeCheckState, to mergebot.TreeCheck) (bool, error) {
	return false, errors.ErrUnsupported
}

func (s failGroupRecords) QueueReadHolding(ctx context.Context, repo, groupSHA string) (mergebot.QueueRead, bool, error) {
	return mergebot.QueueRead{}, false, errors.ErrUnsupported
}

func (s *failCauseOnce) DayStagings(ctx context.Context, repo string, day time.Time) ([]mergebot.Staging, error) {
	return nil, errors.ErrUnsupported
}

func (s *failCauseOnce) DayTreeChecks(ctx context.Context, repo string, day time.Time) ([]mergebot.TreeCheck, error) {
	return nil, errors.ErrUnsupported
}

func (s *failCauseOnce) DayStagingLeft(ctx context.Context, repo string, day time.Time) ([]mergebot.StagingLeftTold, error) {
	return nil, errors.ErrUnsupported
}

func (s *failCauseOnce) StartStaging(ctx context.Context, staging mergebot.Staging) (bool, error) {
	return false, errors.ErrUnsupported
}

func (s *failCauseOnce) InFlightStaging(ctx context.Context, repo string) (mergebot.Staging, time.Time, bool, error) {
	return mergebot.Staging{}, time.Time{}, false, errors.ErrUnsupported
}

func (s *failCauseOnce) RecordStagingBuild(ctx context.Context, repo string, id uuid.UUID, sha, tree string, commits []string) (bool, error) {
	return false, errors.ErrUnsupported
}

func (s *failCauseOnce) IntendPush(ctx context.Context, repo string, id uuid.UUID, after int, expectRun int64, push mergebot.StagingPush) (bool, error) {
	return false, errors.ErrUnsupported
}

func (s *failCauseOnce) MarkPushSent(ctx context.Context, repo string, id uuid.UUID, n int) (bool, error) {
	return false, errors.ErrUnsupported
}

func (s *failCauseOnce) RecordStagingRun(ctx context.Context, repo string, id uuid.UUID, n int, run int64) (bool, error) {
	return false, errors.ErrUnsupported
}

func (s *failCauseOnce) ObserveCancels(ctx context.Context, repo string, id uuid.UUID, n int, run int64, works []string) (map[string]int, bool, error) {
	return nil, false, errors.ErrUnsupported
}

func (s *failCauseOnce) EndStaging(ctx context.Context, repo string, id uuid.UUID, expectPush int, expectRun int64, verdict mergebot.StagingVerdict, left []mergebot.StagingLeft, halves [][]int) (bool, error) {
	return false, errors.ErrUnsupported
}

func (s *failCauseOnce) NextHalf(ctx context.Context, repo string) (mergebot.Staging, []int, bool, error) {
	return mergebot.Staging{}, nil, false, errors.ErrUnsupported
}

func (s *failCauseOnce) LastEndedStaging(ctx context.Context, repo string) (mergebot.Staging, bool, error) {
	return mergebot.Staging{}, false, errors.ErrUnsupported
}

func (s *failCauseOnce) ExcludedHeads(ctx context.Context, repo string, candidates []mergebot.Member) (map[int][]string, error) {
	return nil, errors.ErrUnsupported
}

func (s *failCauseOnce) UntoldLeft(ctx context.Context, repo string, limit int) ([]mergebot.StagingLeft, error) {
	return nil, errors.ErrUnsupported
}

func (s *failCauseOnce) StagingRefsToDelete(ctx context.Context, repo string, keep time.Duration) ([]mergebot.Staging, error) {
	return nil, errors.ErrUnsupported
}

func (s *failCauseOnce) RecordStagingRefsDeleted(ctx context.Context, repo string, id uuid.UUID) error {
	return errors.ErrUnsupported
}

func (s *failCauseOnce) ClaimStagingStep(ctx context.Context, repo string, interval time.Duration) (bool, error) {
	return false, errors.ErrUnsupported
}

func (s *failCauseOnce) RecordFirstFailure(ctx context.Context, repo string, id uuid.UUID, run int64, attempt int, started time.Time) (mergebot.FailureContext, error) {
	return mergebot.FailureContext{}, errors.ErrUnsupported
}

func (s *failCauseOnce) NewMergeGroups(ctx context.Context, repo string, limit int) ([]mergebot.MergeGroup, error) {
	return nil, errors.ErrUnsupported
}

func (s *failCauseOnce) StartTreeCheck(ctx context.Context, c mergebot.TreeCheck) (bool, error) {
	return false, errors.ErrUnsupported
}

func (s *failCauseOnce) UnfinishedTreeChecks(ctx context.Context, repo string, limit int) ([]mergebot.TreeCheck, time.Time, error) {
	return nil, time.Time{}, errors.ErrUnsupported
}

func (s *failCauseOnce) AdvanceTreeCheck(ctx context.Context, repo string, id uuid.UUID, from mergebot.TreeCheckState, to mergebot.TreeCheck) (bool, error) {
	return false, errors.ErrUnsupported
}

func (s *failCauseOnce) QueueReadHolding(ctx context.Context, repo, groupSHA string) (mergebot.QueueRead, bool, error) {
	return mergebot.QueueRead{}, false, errors.ErrUnsupported
}

func (s *failGroupOnce) PassedStagingFor(context.Context, string, []mergebot.Member, time.Time) (mergebot.Staging, mergebot.Staging, bool, bool, error) {
	return mergebot.Staging{}, mergebot.Staging{}, false, false, errors.ErrUnsupported
}
func (s *outcomeWriteFailure) PassedStagingFor(context.Context, string, []mergebot.Member, time.Time) (mergebot.Staging, mergebot.Staging, bool, bool, error) {
	return mergebot.Staging{}, mergebot.Staging{}, false, false, errors.ErrUnsupported
}
func (s failGroupRecords) PassedStagingFor(context.Context, string, []mergebot.Member, time.Time) (mergebot.Staging, mergebot.Staging, bool, bool, error) {
	return mergebot.Staging{}, mergebot.Staging{}, false, false, errors.ErrUnsupported
}
func (s *failCauseOnce) PassedStagingFor(context.Context, string, []mergebot.Member, time.Time) (mergebot.Staging, mergebot.Staging, bool, bool, error) {
	return mergebot.Staging{}, mergebot.Staging{}, false, false, errors.ErrUnsupported
}

func (r *fakeReads) TreeCheckRuns(context.Context, string, string, string, string) ([]githubapp.CheckRun, error) {
	return nil, errors.ErrUnsupported
}
func (r artifactReadFailure) TreeCheckRuns(context.Context, string, string, string, string) ([]githubapp.CheckRun, error) {
	return nil, errors.ErrUnsupported
}
func (r attemptFailures) TreeCheckRuns(context.Context, string, string, string, string) ([]githubapp.CheckRun, error) {
	return nil, errors.ErrUnsupported
}
func (r *deferredDepartureCause) TreeCheckRuns(context.Context, string, string, string, string) ([]githubapp.CheckRun, error) {
	return nil, errors.ErrUnsupported
}
func (r causeReads) TreeCheckRuns(context.Context, string, string, string, string) ([]githubapp.CheckRun, error) {
	return nil, errors.ErrUnsupported
}
func (s *failGroupOnce) TreeChecksToReconcile(context.Context, string, int) ([]mergebot.TreeCheck, time.Time, error) {
	return nil, time.Time{}, errors.ErrUnsupported
}
func (s *failGroupOnce) RecordTreeReconciled(context.Context, string, uuid.UUID, []int64, bool) error {
	return errors.ErrUnsupported
}
func (s *outcomeWriteFailure) TreeChecksToReconcile(context.Context, string, int) ([]mergebot.TreeCheck, time.Time, error) {
	return nil, time.Time{}, errors.ErrUnsupported
}
func (s *outcomeWriteFailure) RecordTreeReconciled(context.Context, string, uuid.UUID, []int64, bool) error {
	return errors.ErrUnsupported
}
func (s failGroupRecords) TreeChecksToReconcile(context.Context, string, int) ([]mergebot.TreeCheck, time.Time, error) {
	return nil, time.Time{}, errors.ErrUnsupported
}
func (s failGroupRecords) RecordTreeReconciled(context.Context, string, uuid.UUID, []int64, bool) error {
	return errors.ErrUnsupported
}
func (s *failCauseOnce) TreeChecksToReconcile(context.Context, string, int) ([]mergebot.TreeCheck, time.Time, error) {
	return nil, time.Time{}, errors.ErrUnsupported
}
func (s *failCauseOnce) RecordTreeReconciled(context.Context, string, uuid.UUID, []int64, bool) error {
	return errors.ErrUnsupported
}

func (s *failGroupOnce) ClaimTreeStep(context.Context, string, time.Duration) (bool, error) {
	return false, errors.ErrUnsupported
}
func (s *outcomeWriteFailure) ClaimTreeStep(context.Context, string, time.Duration) (bool, error) {
	return false, errors.ErrUnsupported
}
func (s failGroupRecords) ClaimTreeStep(context.Context, string, time.Duration) (bool, error) {
	return false, errors.ErrUnsupported
}
func (s *failCauseOnce) ClaimTreeStep(context.Context, string, time.Duration) (bool, error) {
	return false, errors.ErrUnsupported
}
