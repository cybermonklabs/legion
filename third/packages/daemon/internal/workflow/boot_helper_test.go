package workflow

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var bootStates sync.Map

type bootState struct {
	mu     sync.Mutex
	booted bool
	left   map[string]string
}

func bootStateOf(t *testing.T, pool *pgxpool.Pool) *bootState {
	t.Helper()
	state, loaded := bootStates.LoadOrStore(pool, &bootState{})
	if !loaded {
		t.Cleanup(func() { bootStates.Delete(pool) })
	}
	return state.(*bootState)
}

func bootBefore(t *testing.T, pool *pgxpool.Pool, engine *Engine) {
	t.Helper()
	if err := bootPass(t.Context(), pool, engine, bootStateOf(t, pool)); err != nil {
		t.Fatal(err)
	}
}

func bootPass(ctx context.Context, pool *pgxpool.Pool, engine *Engine, state *bootState) error {
	state.mu.Lock()
	defer state.mu.Unlock()
	written, err := issueRows(ctx, pool)
	if err != nil {
		return err
	}
	before, err := startRows(ctx, pool)
	if err != nil {
		return err
	}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		_, err := engine.OpenUncountedRuns(ctx, tx)
		return err
	}); err != nil {
		return fmt.Errorf("open the uncounted runs: %w", err)
	}
	after, err := startRows(ctx, pool)
	if err != nil {
		return err
	}
	booted := state.booted
	state.booted = true
	if !booted {
		return nil
	}
	var unseeded []string
	for place, row := range after {
		issue, _, _ := strings.Cut(place, " ")
		if before[place] == row {
			continue
		}
		if left, ok := state.left[issue]; ok && left == written[issue] {
			unseeded = append(unseeded, place)
		}
	}
	if len(unseeded) > 0 {
		slices.Sort(unseeded)
		return fmt.Errorf("the boot pass before a fact opened %v, of issues that stand as the last fact left them: "+
			"that fact moved them into a step and counted no start, and the daemon, whose boot ran before it, would record nothing of that run", unseeded)
	}
	return nil
}

func factLeft(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	rows, err := issueRows(t.Context(), pool)
	if err != nil {
		t.Fatal(err)
	}
	state := bootStateOf(t, pool)
	state.mu.Lock()
	defer state.mu.Unlock()
	state.left = rows
}

func rebooted(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	state := bootStateOf(t, pool)
	state.mu.Lock()
	defer state.mu.Unlock()
	state.booted = false
}

func issueRows(ctx context.Context, pool *pgxpool.Pool) (map[string]string, error) {
	return keyedRows(ctx, pool, `select key, md5(i::text
		|| coalesce((select string_agg(p::text, ',' order by p::text) from issue_plans p where p.issue = i.key), '')
		|| coalesce((select string_agg(p::text, ',' order by p::text) from plan_tasks p where p.issue = i.key), '')
		|| coalesce((select string_agg(p::text, ',' order by p::text) from retained_roles p where p.issue = i.key), '')) from issues i`)
}

func startRows(ctx context.Context, pool *pgxpool.Pool) (map[string]string, error) {
	return keyedRows(ctx, pool, `select distinct on (issue, task, kind, place) issue || ' ' || task || ' ' || kind || ' ' || place,
		starts || ' ' || run || ' of ' || count(*) over (partition by issue, task, kind, place) || ' runs'
		from retained_runs order by issue, task, kind, place, starts desc`)
}

func keyedRows(ctx context.Context, pool *pgxpool.Pool, query string) (map[string]string, error) {
	rows, err := pool.Query(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("read %q: %w", query, err)
	}
	keyed := map[string]string{}
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return nil, err
		}
		keyed[key] = value
	}
	return keyed, rows.Err()
}
