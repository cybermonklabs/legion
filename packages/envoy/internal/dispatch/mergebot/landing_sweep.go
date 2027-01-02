package mergebot

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/githubrate"
)

func (b *Bot) sweepUnmergedChecks(ctx context.Context, repo string) {
	store, reads, writes, err := b.landSurfaces()
	if err != nil {
		return
	}
	ran, err := b.WindowLease(ctx, func(ctx context.Context) error {
		merges, err := store.UnsettledMerges(ctx, repo)
		if err != nil {
			return err
		}
		current, _, inFlight, err := b.Stagings.InFlightStaging(ctx, repo)
		if err != nil {
			return err
		}
		own := func(a MergeAction) bool { return inFlight && a.Staging == current.ID }
		found, err := b.settleMerges(ctx, store, reads, writes, repo, slices.DeleteFunc(slices.Clone(merges), own), false)
		if err != nil || found.waiting {
			return err
		}
		if !b.swept[repo] {
			landing := slices.DeleteFunc(merges, func(a MergeAction) bool { return !own(a) && !inDoubt(a) })
			if done, err := b.sweepAtStart(ctx, store, reads, writes, repo, landing); err != nil || !done {
				return err
			}
		}
		if b.Modes.Of(repo) == ModeDrain {
			return b.drain(ctx, store, reads, writes, repo)
		}
		return nil
	})
	if err != nil {
		b.log().Warn("dispatch: merge bot: reset merge-bot on unmerged heads", "repo", repo, "error", err)
	}
	b.noteSweepLease(repo, ran)
}

func (b *Bot) noteSweepLease(repo string, ran bool) {
	if ran || b.swept[repo] {
		delete(b.sweepMissed, repo)
		return
	}
	if b.sweepMissed == nil {
		b.sweepMissed = map[string]bool{}
	}
	b.sweepMissed[repo] = true
}

func (b *Bot) sweepAtStart(ctx context.Context, store LandStore, reads LandReads, writes LandWrites, repo string, landing []MergeAction) (bool, error) {
	requests := map[string]bool{}
	protectedHeads := map[string]bool{}
	for _, a := range landing {
		for _, layer := range a.Layers {
			protectedHeads[layer.Head] = true
		}
		if a.Request == "" || a.Refused != "" || requests[a.Request] {
			continue
		}
		requests[a.Request] = true
		state, err := writes.StackMerge(githubrate.WithCaller(ctx, GitHubCaller), repo, a.top().Number, a.Request)
		if err != nil || state.Status == StackMergePending {
			return false, err
		}
	}
	open, err := reads.OpenPullRequests(githubrate.WithCaller(ctx, GitHubCaller), repo)
	if err != nil {
		return false, err
	}
	heads := slices.DeleteFunc(open, func(h HeadCheck) bool { return protectedHeads[h.Head] })
	if done, err := b.sweepHeads(ctx, store, reads, writes, repo, heads, headFailed); err != nil || !done {
		return false, err
	}
	if b.swept == nil {
		b.swept = map[string]bool{}
	}
	b.swept[repo] = true
	return true, nil
}

func (b *Bot) drain(ctx context.Context, store LandStore, reads LandReads, writes LandWrites, repo string) error {
	id := b.Modes.DrainID(repo)
	if id != "" {
		if drained, err := store.Drained(ctx, repo, id); err != nil || drained {
			return err
		}
	}
	unsettled, err := store.UnsettledMerges(ctx, repo)
	if err != nil || len(unsettled) > 0 {
		return err
	}
	named, err := store.JournalHeads(ctx, repo)
	if err != nil {
		return err
	}
	var heads []HeadCheck
	for _, l := range named {
		if l.Commit == "" {
			heads = append(heads, HeadCheck{Number: l.Number, Head: l.Head})
		}
	}
	if done, err := b.sweepHeads(ctx, store, reads, writes, repo, heads, headClear); err != nil || !done {
		return err
	}
	if id == "" {
		return errors.New("the drain names no drain id, so it writes no drained row")
	}
	return store.JournalDrained(ctx, repo, id)
}

type headSweep int

const (
	headClear headSweep = iota + 1
	headFailed
)

const sweepReserve = 10 * time.Second

func (b *Bot) sweepHeads(ctx context.Context, store LandStore, reads LandReads, writes LandWrites, repo string, heads []HeadCheck, want headSweep) (bool, error) {
	if b.sweep == nil {
		b.sweep = map[string]map[string]headSweep{}
	}
	progress := b.sweep[repo]
	if progress == nil {
		progress = map[string]headSweep{}
		b.sweep[repo] = progress
	}
	passed := func(conclusion string) bool { return cievidence.Conclusion(conclusion).Class() == cievidence.ClassPass }
	left := slices.DeleteFunc(slices.Clone(heads), func(h HeadCheck) bool { return progress[h.Head] == headClear || progress[h.Head] == want })
	if len(left) == 0 {
		return true, nil
	}
	candidates := make([]string, len(left))
	for i, h := range left {
		candidates[i] = h.Head
	}
	merged, err := store.MergedHeads(ctx, repo, candidates)
	if err != nil {
		return false, err
	}
	for _, head := range merged {
		progress[head] = headClear
	}
	for i, h := range left {
		if progress[h.Head] == headClear {
			continue
		}
		if h.Read && !passed(h.Check) {
			progress[h.Head] = headClear
			continue
		}
		if !leaseLeft(ctx, sweepReserve) {
			b.log().Info("dispatch: merge bot: the sweep goes on at the next step", "repo", repo, "heads", len(heads), "left", len(left)-i)
			return false, nil
		}
		if !h.Read {
			conclusion, err := reads.MergeBotCheck(githubrate.WithCaller(ctx, GitHubCaller), repo, h.Head)
			if err != nil {
				b.log().Warn("dispatch: merge bot: sweep cannot read merge-bot; it merges nothing until it can", "repo", repo, "pull_request", h.Number, "head", h.Head, "error", err)
				return false, nil
			}
			if !passed(conclusion) {
				progress[h.Head] = headClear
				continue
			}
		}
		pull, err := reads.PullRequest(ctx, repo, h.Number)
		if err != nil {
			return false, err
		}
		if pull.Merged && pull.Head == h.Head {
			progress[h.Head] = headClear
			continue
		}
		if err := store.LeaseStands(ctx); err != nil {
			return false, err
		}
		post := notMergedPost(h.Head, "merge-bot-sweep-"+strconv.Itoa(h.Number), "no merge of the merge bot holds this success")
		if _, err := writes.PostCheck(githubrate.WithCaller(ctx, GitHubCaller), repo, post, nil); err != nil {
			return false, err
		}
		progress[h.Head] = headFailed
	}
	return !slices.ContainsFunc(heads, func(h HeadCheck) bool { return progress[h.Head] != headClear && progress[h.Head] != want }), nil
}
