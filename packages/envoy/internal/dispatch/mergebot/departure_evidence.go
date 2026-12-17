package mergebot

import (
	"context"
	"slices"
)

type removalRead struct {
	event RemovalEvent
	found bool
}

// readRemoval reads the removal of h's merge group for its departure evidence. It journals none:
// who removed one of the bot's entries is the landing's to name (settleEntryRemoval).
func (b *Bot) readRemoval(ctx context.Context, repo string, h *endedHead, state *outcomeState) (removalRead, error) {
	return readOutcome(ctx, state, func(readCtx context.Context) (removalRead, error) {
		event, found, err := b.GitHub.RemovalEvent(readCtx, repo, h.entry.Number, h.group)
		return removalRead{event: event, found: found}, err
	})
}

// associateDeparture freezes the authority and run choice before any cause
// download. A successful missing-evidence read is a decision too, not a retry.
func (b *Bot) associateDeparture(ctx context.Context, repo string, h *endedHead, state *outcomeState, reads map[string]groupRunRead) error {
	if h.decision != nil && h.decision.associated {
		return nil
	}
	if h.decision == nil {
		if h.group == "" {
			h.decision = &departureDecision{associated: true}
			return nil
		}
		removal, err := b.readRemoval(ctx, repo, h, state)
		if err != nil {
			return err
		}
		h.decision = &departureDecision{event: removal.event}
		if !removal.found || removal.event.Reason != "failed_checks" || removal.event.At.IsZero() {
			h.decision.associated = true
			return nil
		}
	}
	read := b.readGroupRuns(ctx, repo, h.group, state, reads)
	if !read.listed {
		return read.err
	}
	h.decision.run = eligibleDepartureRun(read.runs, h.decision.event)
	h.decision.associated = true
	return nil
}

// eligibleDepartureRun compares only GitHub timestamps. The removal itself
// identifies the exact group; exactly one failed run/attempt completed before
// that event is authority. Multiple candidates or missing dates are unbound.
func eligibleDepartureRun(runs []GroupRun, event RemovalEvent) GroupRun {
	var chosen GroupRun
	found := false
	for _, run := range runs {
		if !run.Completed || !FailedConclusion(run.Conclusion) || run.CompletedAt.IsZero() || run.CompletedAt.After(event.At) {
			continue
		}
		if found && (run.ID != chosen.ID || max(1, run.Attempt) != max(1, chosen.Attempt)) {
			return GroupRun{}
		}
		chosen, found = run, true
	}
	return chosen
}

func (b *Bot) readGroupRuns(ctx context.Context, repo, group string, state *outcomeState, reads map[string]groupRunRead) groupRunRead {
	read, held := reads[group]
	if held && (read.listed || read.err != errOutcomeReadBudget) {
		return read
	}
	read.runs, read.err = readOutcome(ctx, state, func(readCtx context.Context) ([]GroupRun, error) {
		return b.GitHub.MergeGroupRuns(readCtx, repo, group)
	})
	read.listed = read.err == nil
	if read.listed {
		slices.SortFunc(read.runs, func(a, b GroupRun) int {
			if a.ID < b.ID {
				return -1
			}
			if a.ID > b.ID {
				return 1
			}
			if a.Attempt < b.Attempt {
				return -1
			}
			if a.Attempt > b.Attempt {
				return 1
			}
			return 0
		})
	}
	reads[group] = read
	return read
}
