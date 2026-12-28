package mergestate

import (
	"context"
	"log/slog"
	"time"
)

type loadShared struct{}

func (p *loadProcess) MergeStates(ctx context.Context, pulls []PullRequest) (Read, error) {
	began := time.Now()
	answers, err := p.ask(ctx, pulls)
	return Read{Answers: answers, Sent: true, Took: time.Since(began)}, err
}

func runLoadReader(ctx context.Context, p *loadProcess, _ *loadShared) {
	reader := &Reader{Bucket: func() (Bucket, error) { return p, nil }, GitHub: p, Log: slog.New(slog.DiscardHandler)}
	for {
		started := time.Now()
		next := reader.Pass(ctx)
		if next.Before(started.Add(PassInterval)) {
			next = started.Add(PassInterval)
		}
		if loadWait(ctx, time.Until(next)) != nil {
			return
		}
	}
}
