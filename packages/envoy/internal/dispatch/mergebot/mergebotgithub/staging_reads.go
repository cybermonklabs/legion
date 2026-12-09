package mergebotgithub

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func (r Reads) StagingRuns(ctx context.Context, repo, sha string) ([]mergebot.StagingRun, error) {
	return nil, errors.ErrUnsupported
}

func (r Reads) RunJobs(ctx context.Context, repo string, run int64) ([]mergebot.RunJob, error) {
	return nil, errors.ErrUnsupported
}

func (r Reads) ExecutedTargets(ctx context.Context, repo string, run int64) ([]mergebot.ExecutedTarget, error) {
	return nil, errors.ErrUnsupported
}

func (r Reads) CommitTree(ctx context.Context, repo, sha string) (string, error) {
	return "", errors.ErrUnsupported
}

func (r Reads) AttemptStarted(ctx context.Context, repo string, run int64, attempt int) (time.Time, error) {
	return time.Time{}, errors.ErrUnsupported
}

func (r Reads) IntentRuns(ctx context.Context, repo, sha, intent string) ([]mergebot.StagingRun, error) {
	return nil, errors.ErrUnsupported
}

func (r Reads) CheckRunsByExternalID(ctx context.Context, repo, sha, externalID string) ([]int64, error) {
	return nil, errors.ErrUnsupported
}
