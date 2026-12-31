package mergebotgithub

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// CIWorkflow is the workflow file whose runs the bot reads.
const CIWorkflow = ".github/workflows/ci.yaml"

// StoredRuns reads the stored runs at a head.
type StoredRuns func(ctx context.Context, repo, sha, event string) (cievents.StoredRuns, error)

// WithStoredRuns sets the stored runs reader.
func (r Reads) WithStoredRuns(stored StoredRuns) Reads {
	r.stored = stored
	return r
}

// EventRun reads one run.
func (r Reads) EventRun(ctx context.Context, repo, sha, event string, run int64) ([]mergebot.StagingRun, error) {
	runs, err := r.EventRuns(ctx, repo, sha, event)
	if err != nil {
		return nil, err
	}
	var out []mergebot.StagingRun
	for _, s := range runs {
		if s.ID == run {
			out = append(out, s)
		}
	}
	return out, nil
}
