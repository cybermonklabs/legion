package mergebotgithub

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// LandWrites supplies the tested-tree check's writes. Every write mints its token from writer and
// is sent through it; the reads it makes beside them go through reads' client.
type LandWrites struct {
	writer *githubapp.Client
	reads  Reads
	pool   *store.Pool
}

var _ mergebot.LandWrites = LandWrites{}

// NewLandWrites is the bot's writes through writer, Dispatch's own App client or the merge bot's
// App client, beside the reads of reads, Dispatch's own App client.
func NewLandWrites(reads, writer *githubapp.Client, pool *store.Pool) LandWrites {
	return LandWrites{writer: writer, pool: pool, reads: New(reads).WrittenBy(writer)}
}
func (w LandWrites) PostCheck(ctx context.Context, repo string, post githubapp.CheckRunPost) (int64, error) {
	ctx, owner, name, token, err := w.checksWrite(ctx, repo)
	if err != nil {
		return 0, err
	}
	return w.writer.CreateCheckRun(ctx, token, owner, name, post)
}
func (w LandWrites) CompleteCheck(ctx context.Context, repo string, id int64, conclusion, title, summary string) error {
	ctx, owner, name, token, err := w.checksWrite(ctx, repo)
	if err != nil {
		return err
	}
	return w.writer.CompleteCheckRun(ctx, token, owner, name, id, conclusion, title, summary)
}
func (w LandWrites) checksWrite(ctx context.Context, repo string) (context.Context, string, string, string, error) {
	ctx, owner, name, err := botRepo(ctx, repo)
	if err != nil {
		return ctx, "", "", "", err
	}
	token, _, err := w.writer.RepositoryChecksToken(ctx, owner, name)
	if err != nil {
		return ctx, "", "", "", err
	}
	id, _, err := mergewindow.ReserveCheckWrite(ctx, w.pool, w.writer.TokenScope(token))
	if err != nil {
		return ctx, "", "", "", err
	}
	if id == 0 {
		return ctx, "", "", "", mergebot.ErrCheckWriteBudget
	}
	return ctx, owner, name, token, nil
}
