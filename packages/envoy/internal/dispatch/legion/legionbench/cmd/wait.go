package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/legion/legionbench"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The wait before the drive appends (R8's "Before step 4"): the server's Legion state intake has
// read the stand-in whole once and recorded the read (legion_reads), and, where the server runs
// the Legion facts consumer (this head), the consumer has read the project whole under the running
// build (issue_facts_computed names it), its cursors stand at the heads of its three feeds, and the
// outbox holds nothing to drain.

// pollEvery is how often the wait reads the consumer's state. The consumer is a woken loop: an
// event, an observation or a drained change wakes its next pass as soon as the running one ends,
// so a cursor that stood still for a whole poll had a pass in which to move.
const pollEvery = 5 * time.Second

// consumerState is what one poll read: the feeds' heads, the newest read of the project's daemon,
// and, where the database has the consumer's tables, its cursors by name, the build its record of
// the project's whole read names, and the outbox's rows.
type consumerState struct {
	heads    legionbench.Heads
	readOK   bool
	readAt   *time.Time
	facts    map[string]int64
	computed string
	pending  int64
}

// waitConsumers polls every pollEvery until the server has caught up (caughtUp) on two polls in a
// row (legionbench.AwaitConsumers). Once timeout has passed, the first poll that finds something
// still owed fails the wait with what is owed and the bound (`<what is still owed> after
// <timeout>`), so a server that will not catch up ends the arm rather than holding the Job to its
// deadline; a good poll past it waits for the next to confirm it. facts says whether the server
// runs the facts consumer.
func waitConsumers(ctx context.Context, r *report, pool *store.Pool, project, build string, facts bool, timeout time.Duration) error {
	var state consumerState
	took, err := legionbench.AwaitConsumers(ctx, legionbench.ConsumerWait{Every: pollEvery, Timeout: timeout, OwedOnly: true},
		func(ctx context.Context, lagged *legionbench.Heads, _ time.Time) (legionbench.Poll, error) {
			var err error
			if state, err = readConsumers(ctx, pool, project, facts); err != nil {
				return legionbench.Poll{}, err
			}
			return legionbench.Poll{Heads: state.heads, Owed: state.caughtUp(project, build, facts, lagged), Summary: state.summary()}, nil
		})
	var late *legionbench.LateError
	if errors.As(err, &late) {
		return fmt.Errorf("%s after %s", strings.Join(late.Owed, "; "), late.Timeout)
	}
	if err != nil {
		return err
	}
	r.result("catchup seconds=%.0f %s", took.Seconds(), state.summary())
	return nil
}

// readConsumers reads the feeds' heads, the newest read of the project's daemon and, with facts,
// the consumer's cursors, its record of the whole read and the outbox.
func readConsumers(ctx context.Context, pool *store.Pool, project string, facts bool) (consumerState, error) {
	heads, err := legionbench.ReadHeads(ctx, pool)
	if err != nil {
		return consumerState{}, err
	}
	state := consumerState{heads: heads, facts: map[string]int64{}}
	err = pool.QueryRow(ctx, `select ok, read_at from legion_reads where project = $1 order by read_at desc limit 1`, project).
		Scan(&state.readOK, &state.readAt)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return consumerState{}, fmt.Errorf("read the newest read of %s's daemon: %w", project, err)
	}
	if !facts {
		return state, nil
	}
	// Read after the heads, so a cursor at or past a head read above stands at or past every row
	// committed before that read.
	rows, err := pool.Query(ctx, `select name, position from issue_facts_cursor`)
	if err != nil {
		return consumerState{}, fmt.Errorf("read the Legion facts' cursors: %w", err)
	}
	var name string
	var position int64
	if _, err := pgx.ForEachRow(rows, []any{&name, &position}, func() error {
		state.facts[name] = position
		return nil
	}); err != nil {
		return consumerState{}, fmt.Errorf("read the Legion facts' cursors: %w", err)
	}
	if err := pool.QueryRow(ctx, `
		select coalesce((select computed_build from issue_facts_computed where project_key = $1), ''),
		       (select count(*) from delivery_changes_pending)
	`, project).Scan(&state.computed, &state.pending); err != nil {
		return consumerState{}, fmt.Errorf("read the Legion facts' record and the outbox: %w", err)
	}
	return state, nil
}

// caughtUp is what the server still owes, none once it has caught up: a good read of the
// project's daemon; and with facts the project read whole under build, each of the consumer's
// three cursors at or past previous, where its feed stood legionbench.LagPolls polls before, and
// an empty outbox.
func (s consumerState) caughtUp(project, build string, facts bool, previous *legionbench.Heads) []string {
	var missing []string
	if !s.readOK {
		missing = append(missing, fmt.Sprintf("a good read of %s's daemon (the stand-in)", project))
	}
	if !facts {
		return missing
	}
	if previous == nil {
		missing = append(missing, fmt.Sprintf("%d polls, the heads the cursors are held to", legionbench.LagPolls+1))
	}
	if s.computed != build {
		missing = append(missing, fmt.Sprintf("the Legion facts of %s read whole under %s (marked %q)", project, build, s.computed))
	}
	if previous != nil {
		for _, feed := range []struct {
			name string
			head int64
		}{{"events", previous.Events}, {"legion_observations", previous.Observations}, {"delivery_changes", previous.Changes}} {
			if s.facts[feed.name] < feed.head {
				missing = append(missing, fmt.Sprintf("the %s cursor at %d, behind %d", feed.name, s.facts[feed.name], feed.head))
			}
		}
	}
	if s.pending > 0 {
		missing = append(missing, fmt.Sprintf("%d rows left in the outbox", s.pending))
	}
	return missing
}

// summary is one line of the state.
func (s consumerState) summary() string {
	read := "none"
	if s.readAt != nil {
		read = fmt.Sprintf("%s ok=%t", s.readAt.UTC().Format(time.RFC3339), s.readOK)
	}
	line := fmt.Sprintf("heads events=%d observations=%d changes=%d daemon_read=%s", s.heads.Events, s.heads.Observations,
		s.heads.Changes, read)
	if len(s.facts) > 0 || s.computed != "" {
		line += fmt.Sprintf(" facts_cursors=%v computed_build=%q pending=%d", s.facts, s.computed, s.pending)
	}
	return line
}
