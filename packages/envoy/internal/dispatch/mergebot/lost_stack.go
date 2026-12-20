package mergebot

import (
	"context"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/githubrate"
)

// watchLostStack reads each watched layer of journal row a, a stack's unit whose merge-async
// request id the bot did not record (spec "A merge found done"), and records what it finds. A
// layer's watch ends when a newer row journals that layer and head, when GitHub shows it merged at
// its tested head (its squash commit and merged_at go on the row), or when GitHub shows it closed
// or at a new head; for those two the bot posts merge-bot failure on the tested head, since no
// merge of the bot's holds that success any more. The layers until then keep their successes. The
// row is confirmed as found done once every layer merged, each squash commit one commit on the
// layer below's and the first on the commit the row read (chainedOn).
func watchLostStack(ctx context.Context, store LandStore, reads LandReads, writes LandWrites, repo string, a MergeAction) error {
	newer, err := store.NewerMergeHeads(ctx, repo, a.ID)
	if err != nil {
		return err
	}
	layers := slices.Clone(a.Layers)
	ended := make([]bool, len(layers))
	changed := false
	for i, layer := range layers {
		if !layer.WatchEndedAt.IsZero() {
			continue
		}
		if slices.ContainsFunc(newer, func(n MergeLayer) bool { return n.Number == layer.Number && n.Head == layer.Head }) {
			ended[i], changed = true, true
			continue
		}
		pull, err := reads.PullRequest(ctx, repo, layer.Number)
		if err != nil {
			return err
		}
		switch {
		case pull.Merged && pull.Head == layer.Head:
			if pull.MergeCommit == "" {
				return fmt.Errorf("#%d merged without a squash commit", layer.Number)
			}
			layers[i].Commit, layers[i].LandedAt = pull.MergeCommit, pull.MergedAt
			ended[i], changed = true, true
		case pull.Closed || pull.Head != layer.Head:
			layers[i].WatchClearPending = true
			ended[i], changed = true, true
		}
	}
	run := 0
	for run < len(layers) && layers[run].Commit != "" {
		run++
	}
	confirm := run == len(layers)
	if run > 0 {
		onMain, _, err := chainedOn(ctx, reads, repo, a.Main, layers[:run])
		if err != nil {
			return err
		}
		confirm = confirm && onMain
	}
	if changed {
		if err := store.SaveStackWatch(ctx, a.ID, layers, ended, confirm); err != nil {
			return err
		}
	}
	if confirm {
		return nil
	}
	cleared := false
	for i, layer := range layers {
		if !layer.WatchClearPending {
			continue
		}
		if _, err := writes.PostCheck(githubrate.WithCaller(ctx, GitHubCaller), repo, mergeBotPost(a.ID, layer.Head, false, "the lost stack request no longer holds this head")); err != nil {
			return err
		}
		layers[i].WatchClearPending, cleared = false, true
	}
	if cleared {
		return store.SaveStackWatch(ctx, a.ID, layers, make([]bool, len(layers)), false)
	}
	return nil
}
