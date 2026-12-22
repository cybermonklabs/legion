package mergebot

import (
	"context"
	"slices"
)

// StagingPullFact carries current observed state and the recorded row version
// against which a retirement must still be valid. Empty Version means no row.
type StagingPullFact struct {
	Number  int
	State   PullRequestState
	Version string
	Known   bool
}

type StagingPullReader func(context.Context, int) (StagingPullFact, error)

// StagingHalfObsolete is whether every member has a known fact that shows it closed, merged or moved.
func StagingHalfObsolete(members []Member, facts []StagingPullFact) bool {
	if len(members) == 0 {
		return false
	}
	for _, m := range members {
		i := slices.IndexFunc(facts, func(f StagingPullFact) bool { return f.Number == m.Number })
		if i < 0 {
			return false
		}
		f := facts[i]
		if !f.Known || (!f.State.Closed && !f.State.Merged && (f.State.Head == "" || f.State.Head == m.Head)) {
			return false
		}
	}
	return true
}

// RetiredStagingHalfDrops is the drop of each member of an obsolete half (StagingHalfObsolete)
// whose fact shows a new head, with its old and new heads. A member that closed or merged left no
// staging of the bot's to tell of (OpenStagingDrops).
func RetiredStagingHalfDrops(members []Member, facts []StagingPullFact) []StagingDrop {
	var drops []StagingDrop
	for _, m := range members {
		i := slices.IndexFunc(facts, func(f StagingPullFact) bool { return f.Number == m.Number })
		if i < 0 {
			continue
		}
		if f := facts[i]; f.Known && !f.State.Closed && !f.State.Merged && f.State.Head != "" && f.State.Head != m.Head {
			drops = append(drops, StagingDrop{Member: m, Cause: movedCause(m.Head, f.State.Head)})
		}
	}
	return drops
}

// The retirement and beyond-size paths share fresh answers within this step,
// without treating a cached recorded row as the mandatory beyond-size read.
func (b *Bot) stagingHalfPullReaders(repo string, budget *outcomeState) (StagingPullReader, StagingPullReader) {
	type answer struct {
		fact  StagingPullFact
		err   error
		fresh bool
	}
	cache := map[int]answer{}
	read := func(ctx context.Context, number int, force bool) (StagingPullFact, error) {
		a, held := cache[number]
		if !held {
			a.fact, a.err = b.Stagings.RecordedStagingPull(ctx, repo, number)
		}
		if a.err == nil && (!a.fact.Known || force) && !a.fresh {
			var state PullRequestState
			state, a.err = readOutcome(ctx, budget, func(ctx context.Context) (PullRequestState, error) {
				return b.StagingGitHub.PullRequest(ctx, repo, number)
			})
			a.fresh = true
			a.fact.State = state
			a.fact.Known = a.err == nil && (state.Closed || state.Merged || state.Head != "")
			if a.err != nil {
				b.log().Warn("dispatch: merge bot: read pending-half member", "repo", repo, "number", number, "error", a.err)
			}
		}
		cache[number] = a
		return a.fact, a.err
	}
	return func(ctx context.Context, n int) (StagingPullFact, error) { return read(ctx, n, false) }, func(ctx context.Context, n int) (StagingPullFact, error) { return read(ctx, n, true) }
}
