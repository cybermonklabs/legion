package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const pollEvery = 5 * time.Second

const lagPolls = 3

type heads struct {
	events, observations, changes int64
}

type consumerState struct {
	heads    heads
	readOK   bool
	readAt   *time.Time
	facts    map[string]int64
	computed string
	pending  int64
}

func waitConsumers(ctx context.Context, r *report, pool *store.Pool, project, build string, facts bool, timeout time.Duration) error {
	started := time.Now()
	var seen []heads
	held := false
	for {
		state, err := readConsumers(ctx, pool, project, facts)
		if err != nil {
			return err
		}
		var previous *heads
		if len(seen) >= lagPolls {
			previous = &seen[len(seen)-lagPolls]
		}
		missing := state.caughtUp(project, build, facts, previous)
		fmt.Printf("WAIT %s after %s: %s\n", time.Now().UTC().Format(time.RFC3339), time.Since(started).Round(time.Second), state.summary())
		if len(missing) == 0 && held {
			r.result("catchup seconds=%.0f %s", time.Since(started).Seconds(), state.summary())
			return nil
		}
		held = len(missing) == 0
		if !held {
			fmt.Printf("WAIT still owed: %s\n", strings.Join(missing, "; "))
			if time.Since(started) > timeout {
				return fmt.Errorf("%s after %s", strings.Join(missing, "; "), timeout)
			}
		}
		seen = append(seen, state.heads)
		if err := clock.Real().Sleep(ctx, pollEvery); err != nil {
			return err
		}
	}
}

func readConsumers(ctx context.Context, pool *store.Pool, project string, facts bool) (consumerState, error) {
	state := consumerState{facts: map[string]int64{}}
	if err := pool.QueryRow(ctx, `
		select coalesce((select max(id) from events), 0), coalesce((select max(id) from legion_observations), 0),
		       coalesce((select max(seq) from delivery_changes), 0)
	`).Scan(&state.heads.events, &state.heads.observations, &state.heads.changes); err != nil {
		return consumerState{}, fmt.Errorf("read the feeds' heads: %w", err)
	}
	err := pool.QueryRow(ctx, `select ok, read_at from legion_reads where project = $1 order by read_at desc limit 1`, project).
		Scan(&state.readOK, &state.readAt)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return consumerState{}, fmt.Errorf("read the newest read of %s's daemon: %w", project, err)
	}
	if !facts {
		return state, nil
	}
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

func (s consumerState) caughtUp(project, build string, facts bool, previous *heads) []string {
	var missing []string
	if !s.readOK {
		missing = append(missing, fmt.Sprintf("a good read of %s's daemon (the stand-in)", project))
	}
	if !facts {
		return missing
	}
	if previous == nil {
		missing = append(missing, fmt.Sprintf("%d polls, the heads the cursors are held to", lagPolls+1))
	}
	if s.computed != build {
		missing = append(missing, fmt.Sprintf("the Legion facts of %s read whole under %s (marked %q)", project, build, s.computed))
	}
	if previous != nil {
		for _, feed := range []struct {
			name string
			head int64
		}{{"events", previous.events}, {"legion_observations", previous.observations}, {"delivery_changes", previous.changes}} {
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

func (s consumerState) summary() string {
	read := "none"
	if s.readAt != nil {
		read = fmt.Sprintf("%s ok=%t", s.readAt.UTC().Format(time.RFC3339), s.readOK)
	}
	line := fmt.Sprintf("heads events=%d observations=%d changes=%d daemon_read=%s", s.heads.events, s.heads.observations,
		s.heads.changes, read)
	if len(s.facts) > 0 || s.computed != "" {
		line += fmt.Sprintf(" facts_cursors=%v computed_build=%q pending=%d", s.facts, s.computed, s.pending)
	}
	return line
}
