package mergebot

import (
	"context"
	"errors"
	"maps"
	"slices"
	"time"
)

func (b *Bot) watchGroups(ctx context.Context, repo string, now time.Time, state *outcomeState, runs map[string]groupRunRead) {
	log := b.log().With("repo", repo)
	// Continue after the last group visited, even across read failures. A prefix
	// larger than the budget therefore cannot starve the groups behind it.
	groups := slices.Sorted(maps.Keys(state.groups))
	start, found := slices.BinarySearch(groups, state.afterGroup)
	if found {
		start++
	}
	for offset := range len(groups) {
		if state.budget.left == 0 || ctx.Err() != nil {
			break
		}
		group := groups[(start+offset)%len(groups)]
		state.afterGroup = group
		watched := state.groups[group]
		_, err := b.groupRuns(ctx, repo, group, watched.members, state, runs)
		active := slices.ContainsFunc(state.read.Groups, func(g QueueGroup) bool { return g.GroupSHA == group })
		waiting := slices.ContainsFunc(state.ended, func(h endedHead) bool { return h.group == group })
		expired := now.Sub(watched.seen) >= OutcomeReach
		if err != nil {
			if active || waiting || !expired {
				if !errors.Is(err, errOutcomeReadBudget) {
					log.Warn("dispatch: merge bot: record the group's failed runs", "group", group, "error", err)
				}
				continue
			}
			log.Warn("dispatch: merge bot: watched group expired unread", "group", group, "waited", now.Sub(watched.seen), "error", err)
		}
		read := runs[group]
		if !active && !waiting && (expired ||
			len(read.runs) > 0 && !slices.ContainsFunc(read.runs, func(r GroupRun) bool { return !r.Completed })) {
			delete(state.groups, group)
			for _, run := range read.runs {
				delete(state.causes, runKey{run.ID, max(run.Attempt, 1)})
				delete(state.failures, runKey{run.ID, max(run.Attempt, 1)})
			}
		}
	}
}
