package mergebot

import "context"

// TreeStepForTest exercises the dormant loop without enabling the production writer.
func (b *Bot) TreeStepForTest(ctx context.Context, repo string) { b.treeStep(ctx, repo) }
