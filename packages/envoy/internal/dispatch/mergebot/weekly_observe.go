package mergebot

import (
	"context"
	"errors"
	"fmt"
	"time"
)

func (b *Bot) observeWeekly(ctx context.Context, repo string, now time.Time) {
	gate := b.WeeklyRed[repo]
	seen, known := b.latest[repo]
	if gate == nil || gate.ReadRecords == nil || b.WindowLease == nil || !known || now.Before(gate.observeAfter) {
		return
	}
	_, err := b.WindowLease(ctx, func(ctx context.Context) error {
		gate.observeAfter = now.Add(weeklyReadInterval)
		state, err := gate.Store.WeeklyState(ctx, repo)
		if err != nil {
			gate.report(b, repo, state, err)
			return err
		}
		if err := gate.refresh(ctx, repo, &state, now, false); err != nil {
			return err
		}
		if state.Pending != nil {
			store, reads, _, err := b.landSurfaces()
			if err == nil {
				err = gate.resolve(ctx, store, reads, repo, &state, seen.snapshot.DefaultBranch)
			}
			if err != nil {
				gate.report(b, repo, state, err)
				return nil
			}
		}
		err = state.Current(now, gate.MaxAge)
		summary := "The weekly receipt is current. This head still needs a merge reservation."
		if err != nil {
			b.log().Warn("dispatch: merge bot: weekly evidence could not be verified", "repo", repo, "error", err)
			summary = "Weekly evidence could not be verified. See the admission status in Dispatch's logs."
		} else if len(state.Reds) != 0 {
			err = fmt.Errorf("%d unresolved weekly failures", len(state.Reds))
			summary = err.Error()
		}
		gate.report(b, repo, state, err)
		if !gate.Enforce {
			summary = "Shadow admission. " + summary
		}
		posted := make(map[string]string, len(seen.snapshot.PullRequests))
		defer func() { gate.published = posted }()
		var failures []error
		writesLeft := 8
		for _, pr := range seen.snapshot.PullRequests {
			if pr.Head == "" {
				continue
			}
			if gate.published[pr.Head] != summary {
				if writesLeft == 0 {
					continue
				}
				writesLeft--
				if err := gate.publish(ctx, repo, []string{pr.Head}, summary); err != nil {
					failures = append(failures, err)
					continue
				}
			}
			posted[pr.Head] = summary
		}
		return errors.Join(failures...)
	})
	if err != nil {
		b.log().Warn("dispatch: merge bot: observe weekly failures", "repo", repo, "error", err)
	}
}
