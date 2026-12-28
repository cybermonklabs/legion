package mergestate

import (
	"context"
	"log/slog"
	"time"
)

type loadShared struct{}

func (p *loadProcess) MergeStates(ctx context.Context, owner, repo string, numbers []string) (map[string]Answer, error) {
	pulls := make([]PullRequest, len(numbers))
	for i, number := range numbers {
		pulls[i] = PullRequest{Owner: owner, Repo: repo, Number: number}
	}
	answers, err := p.ask(ctx, pulls)
	if err != nil {
		return nil, err
	}
	byNumber := make(map[string]Answer, len(answers))
	for pull, answer := range answers {
		byNumber[pull.Number] = answer
	}
	return byNumber, nil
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
