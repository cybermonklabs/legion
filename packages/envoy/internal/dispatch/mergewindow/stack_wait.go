package mergewindow

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func unreadStacksSince(s Snapshot, prior map[int]time.Time, now time.Time) map[int]time.Time {
	var stacks map[int]time.Time
	for _, p := range s.PullRequests {
		if stackReadNow(p) {
			continue
		}
		if stacks == nil {
			stacks = map[int]time.Time{}
		}
		stacks[p.Number] = now
		if since, known := prior[p.Number]; known {
			stacks[p.Number] = since
		}
	}
	return stacks
}

func runningStacks(unread, prior map[int]time.Time) map[int]time.Time {
	var running map[int]time.Time
	for n, since := range unread {
		if _, known := prior[n]; known {
			if running == nil {
				running = map[int]time.Time{}
			}
			running[n] = since
		}
	}
	return running
}

type unreadStacks struct {
	Input string            `json:"input"`
	Since map[int]time.Time `json:"since"`
}

func (u unreadStacks) continuing(state passState) map[int]time.Time {
	if u.Input == "" || u.Input != state.pending && u.Input != state.completed {
		return nil
	}
	return u.Since
}

func storedUnreadStacks(ctx context.Context, lease *pgxpool.Conn, repo string) (unreadStacks, error) {
	var stored unreadStacks
	if err := lease.QueryRow(ctx, `select coalesce(unread_stacks, '{}') from merge_window_passes where repo = $1`, repo).Scan(&stored); err != nil &&
		!errors.Is(err, pgx.ErrNoRows) {
		return unreadStacks{}, err
	}
	return stored, nil
}

func endUnreadStacks(s Snapshot, since map[int]time.Time, now time.Time, wait time.Duration) (Snapshot, time.Time) {
	var wake time.Time
	s.PullRequests = slices.Clone(s.PullRequests)
	for k := range s.PullRequests {
		p := &s.PullRequests[k]
		p.StackUnreadEnded = false
		from, unread := since[p.Number]
		if !unread || stackReadNow(*p) {
			continue
		}
		if end := from.Add(wait); now.Before(end) {
			wake = sooner(wake, end)
			continue
		}
		p.StackUnreadEnded = true
	}
	return s, wake
}

func (w *window) staleStackWorlds(i int, inputs []replayFact, worlds []replayWorld, verdictIn func(replayWorld) (judgement, bool)) []replayWorld {
	if len(worlds) == 0 {
		return worlds
	}
	var stale [maxCompletionFacts]bool
	masked := false
	for k, f := range inputs {
		if f.key.kind == replayStack && len(f.members) == 1 && w.prs[f.members[0]].StackUnreadEnded && !w.ownStackLayer(i, f.members[0]) {
			stale[k], masked = true, true
		}
	}
	if !masked {
		return worlds
	}
	atDefault := func(choices [maxCompletionFacts]int) [maxCompletionFacts]int {
		for k, on := range stale {
			if on {
				choices[k] = 0
			}
		}
		return choices
	}
	byChoices := make(map[[maxCompletionFacts]int]replayWorld, len(worlds))
	for _, world := range worlds {
		byChoices[world.choices] = world
	}
	var defaults []replayWorld
	for _, world := range worlds {
		at := atDefault(world.choices)
		if at == world.choices {
			defaults = append(defaults, world)
			continue
		}
		d, found := byChoices[at]
		if !found {
			return worlds
		}
		got, ok := verdictIn(world)
		want, okd := verdictIn(d)
		if !ok || !okd || staleHolds(got, want) {
			return worlds
		}
	}
	return defaults
}

func staleHolds(got, want judgement) bool {
	goesOn := func(k VerdictKind) bool { return k == Free || k == Queued || k == WaitsForCap }
	if !(goesOn(got.kind) && goesOn(want.kind)) &&
		(got.kind != want.kind || got.kind == WaitsForLayer && got.lowerLayer != want.lowerLayer) {
		return true
	}
	more := func(a, b []int) bool {
		return slices.ContainsFunc(a, func(n int) bool { return !slices.Contains(b, n) })
	}
	return more(holderNumbers(got), holderNumbers(want)) || more(namedHolders(got), namedHolders(want))
}

func (w *window) ownStackLayer(i, l int) bool {
	return i == l || w.prs[i].Head == w.prs[l].Head || slices.Contains(w.chain[l], i) || slices.Contains(w.chain[i], l)
}
