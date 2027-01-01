package mergebot

import "context"

func IntendStagingPushForTest(ctx context.Context, b *Bot, s Staging, after int, run int64, reason string) (bool, error) {
	return b.intendStagingPush(ctx, s, after, run, reason)
}
