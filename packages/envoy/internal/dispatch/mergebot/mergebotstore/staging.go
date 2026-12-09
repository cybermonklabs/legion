package mergebotstore

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

var errStagingNotBuilt = errors.New("merge bot staging is not built")

func (s *Store) DayStagings(ctx context.Context, repo string, day time.Time) ([]mergebot.Staging, error) {
	return nil, errStagingNotBuilt
}

func (s *Store) StartStaging(ctx context.Context, staging mergebot.Staging) (bool, error) {
	return false, errStagingNotBuilt
}

func (s *Store) InFlightStaging(ctx context.Context, repo string) (mergebot.Staging, time.Time, bool, error) {
	return mergebot.Staging{}, time.Time{}, false, errStagingNotBuilt
}

func (s *Store) RecordStagingBuild(ctx context.Context, repo string, id uuid.UUID, sha, tree string, commits []string) (bool, error) {
	return false, errStagingNotBuilt
}

func (s *Store) IntendPush(ctx context.Context, repo string, id uuid.UUID, after int, expectRun int64, push mergebot.StagingPush) (bool, error) {
	return false, errStagingNotBuilt
}

func (s *Store) MarkPushSent(ctx context.Context, repo string, id uuid.UUID, n int) (bool, error) {
	return false, errStagingNotBuilt
}

func (s *Store) RecordStagingRun(ctx context.Context, repo string, id uuid.UUID, n int, run int64) (bool, error) {
	return false, errStagingNotBuilt
}

func (s *Store) ObserveCancels(ctx context.Context, repo string, id uuid.UUID, n int, run int64, works []string) (map[string]int, bool, error) {
	return nil, false, errStagingNotBuilt
}

func (s *Store) EndStaging(ctx context.Context, repo string, id uuid.UUID, expectPush int, expectRun int64, verdict mergebot.StagingVerdict, left []mergebot.StagingLeft, halves [][]int) (bool, error) {
	return false, errStagingNotBuilt
}

func (s *Store) NextHalf(ctx context.Context, repo string) (mergebot.Staging, []int, bool, error) {
	return mergebot.Staging{}, nil, false, errStagingNotBuilt
}

func (s *Store) LastEndedStaging(ctx context.Context, repo string) (mergebot.Staging, bool, error) {
	return mergebot.Staging{}, false, errStagingNotBuilt
}

func (s *Store) ExcludedHeads(ctx context.Context, repo string) (map[int][]string, error) {
	return nil, errStagingNotBuilt
}

func (s *Store) UntoldLeft(ctx context.Context, repo string, limit int) ([]mergebot.StagingLeft, error) {
	return nil, errStagingNotBuilt
}

func (s *Store) StagingRefsToDelete(ctx context.Context, repo string, keep time.Duration) ([]mergebot.Staging, error) {
	return nil, errStagingNotBuilt
}

func (s *Store) RecordStagingRefsDeleted(ctx context.Context, repo string, id uuid.UUID) error {
	return errStagingNotBuilt
}

func (s *Store) ClaimStagingStep(ctx context.Context, repo string, interval time.Duration) (bool, error) {
	return false, errStagingNotBuilt
}

func (s *Store) RecordFirstFailure(ctx context.Context, repo string, id uuid.UUID, run int64, attempt int, started time.Time) (mergebot.FailureContext, error) {
	return mergebot.FailureContext{}, errStagingNotBuilt
}

func (s *Store) NewMergeGroups(ctx context.Context, repo string, limit int) ([]mergebot.MergeGroup, error) {
	return nil, errStagingNotBuilt
}

func (s *Store) StartTreeCheck(ctx context.Context, c mergebot.TreeCheck) (bool, error) {
	return false, errStagingNotBuilt
}

func (s *Store) UnfinishedTreeChecks(ctx context.Context, repo string, limit int) ([]mergebot.TreeCheck, time.Time, error) {
	return nil, time.Time{}, errStagingNotBuilt
}

func (s *Store) AdvanceTreeCheck(ctx context.Context, repo string, id uuid.UUID, from mergebot.TreeCheckState, to mergebot.TreeCheck) (bool, error) {
	return false, errStagingNotBuilt
}

func (s *Store) QueueReadHolding(ctx context.Context, repo, groupSHA string) (mergebot.QueueRead, bool, error) {
	return mergebot.QueueRead{}, false, errStagingNotBuilt
}
