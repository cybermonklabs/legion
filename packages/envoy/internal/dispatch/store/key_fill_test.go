package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
)

var discardLog = slog.New(slog.DiscardHandler)

type keyFillRecord struct {
	next, filled int64
	done         bool
}

func readKeyFill(t *testing.T, database *Store, table string) keyFillRecord {
	t.Helper()
	var record keyFillRecord
	if err := database.Pool.QueryRow(context.Background(), `select next_block, filled, done_at is not null from key_fills where table_name = $1`, table).
		Scan(&record.next, &record.filled, &record.done); err != nil {
		t.Fatalf("read how far the fill of %s has got: %v", table, err)
	}
	return record
}

func TestAKeyFillFinishesAnEmptyLeafWithoutRunningItsStatement(t *testing.T) {
	t.Parallel()
	for _, restarted := range []bool{false, true} {
		t.Run(fmt.Sprintf("restarted=%t", restarted), func(t *testing.T) {
			database, classes := openKeyedStore(t)
			ctx := context.Background()
			changeRow(t, database, `
				create function reject_empty_key_fill() returns trigger language plpgsql as $$
				begin
					raise exception 'an empty leaf ran its fill statement';
				end $$;
				create trigger reject_empty_key_fill before update on handoffs
					for each statement execute function reject_empty_key_fill()`)
			var blocks int64
			if err := database.Pool.QueryRow(ctx, `select pg_relation_size('public.handoffs')`).Scan(&blocks); err != nil || blocks != 0 {
				t.Fatalf("the empty handoffs heap has %d bytes (%v), want zero", blocks, err)
			}
			var wantFilled int64
			if restarted {
				wantFilled = 7
				changeRow(t, database, `insert into key_fills (table_name, next_block, stale, filled)
					values ('handoffs', 99, 1, 7)`)
			}
			if err := database.fillKeys(ctx, discardLog, classes, []keyFill{{table: "handoffs"}}); err != nil {
				t.Fatalf("finish the empty leaf's fill: %v", err)
			}
			if record := readKeyFill(t, database, "handoffs"); !record.done || record.next != 0 || record.filled != wantFilled {
				t.Errorf("the empty leaf's fill reads %+v, want done at zero with %d previously filled rows", record, wantFilled)
			}
			var stale int64
			if err := database.Pool.QueryRow(ctx, `select stale from key_fills where table_name = 'handoffs'`).Scan(&stale); err != nil || stale != 0 {
				t.Errorf("the empty leaf's completed fill retains stale=%d (%v), want zero", stale, err)
			}
		})
	}
}

func TestABlockWalkReadsChildrenOfAnEmptyParent(t *testing.T) {
	t.Parallel()
	for name, schema := range map[string]string{
		"partitioned": `create table block_parent (id int, touched boolean) partition by list (id);
			create table block_child partition of block_parent for values in (1)`,
		"inherited": `create table block_parent (id int, touched boolean);
			create table block_child () inherits (block_parent)`,
	} {
		t.Run(name, func(t *testing.T) {
			database := openTestStore(t)
			ctx := context.Background()
			changeRow(t, database, schema)
			changeRow(t, database, `insert into block_child values (1, false)`)
			var parentBytes, childBytes int64
			if err := database.Pool.QueryRow(ctx, `select pg_relation_size('public.block_parent'),
				pg_relation_size('public.block_child')`).Scan(&parentBytes, &childBytes); err != nil || parentBytes != 0 || childBytes == 0 {
				t.Fatalf("parent/child heap bytes = %d/%d (%v), want an empty parent and a nonempty child", parentBytes, childBytes, err)
			}
			var place blockPlace
			err := database.walkBlocks(ctx, blockWalk{
				over:      "block_parent",
				load:      func(context.Context, pgx.Tx) (blockPlace, error) { return place, nil },
				committed: func(reached blockPlace) { place = reached },
				run: func(ctx context.Context, tx pgx.Tx, first, past string) (stale int64, err error) {
					err = tx.QueryRow(ctx, `with changed as (
						update public.block_parent set touched = true
						where ctid >= $1::tid and ctid < $2::tid and not touched returning 1
					) select count(*) from changed`, first, past).Scan(&stale)
					return stale, err
				},
			})
			if err != nil {
				t.Fatalf("walk the empty parent's child rows: %v", err)
			}
			var touched bool
			if err := database.Pool.QueryRow(ctx, `select touched from public.block_child where id = 1`).Scan(&touched); err != nil || !touched || !place.done {
				t.Errorf("after the walk child touched=%t, done=%t (%v), want the child filled before done", touched, place.done, err)
			}
		})
	}
}

func TestAKeyFillGoesOnFromTheBatchThatCommittedLast(t *testing.T) {
	t.Parallel()
	database, classes := openKeyedStore(t)
	ctx := context.Background()
	plant(t, database, "projects", map[string]any{"key": "ALPHA"})
	plant(t, database, "issues", map[string]any{"key": "ALPHA-1", "project_key": "ALPHA"})
	const rows = 3000
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica;
			alter table issue_sessions drop constraint issue_sessions_row_security_key_check`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into issue_sessions (issue_key, session_id, first_at)
			select 'ALPHA-1', repeat('s', 400) || n, now() from generate_series(1, $1::int) n`, rows)
		return err
	}); err != nil {
		t.Fatalf("store earlier-build sessions of an issue: %v", err)
	}
	statement, err := classes.fillStatement("issue_sessions")
	if err != nil {
		t.Fatal(err)
	}
	stopping := strings.Replace(statement, "where t.row_place", "where 1 / (case when $1::tid >= '(128,0)'::tid then 0 else 1 end) = 1 and t.row_place", 1)
	if err := database.fillKeys(ctx, discardLog, classes, []keyFill{{table: "issue_sessions", statement: stopping}}); err == nil {
		t.Fatal("the fill ran to its end, want it to stop at its third batch")
	}
	first := readKeyFill(t, database, "issue_sessions")
	if first.done || first.next == 0 || first.filled == 0 || first.filled >= rows {
		t.Fatalf("after 2 batches key_fills holds %+v, want a place past the first block and part of the rows", first)
	}
	if err := database.fillKeys(ctx, discardLog, classes, []keyFill{{table: "issue_sessions"}}); err != nil {
		t.Fatalf("go on with the fill: %v", err)
	}
	second := readKeyFill(t, database, "issue_sessions")
	if !second.done || second.filled != rows {
		t.Errorf("the finished fill reads %+v, want done with %d rows, each filled once", second, rows)
	}
	var unkeyed int
	if err := database.Pool.QueryRow(ctx, `select count(*) from issue_sessions where project_key is distinct from 'ALPHA'`).Scan(&unkeyed); err != nil || unkeyed != 0 {
		t.Errorf("%d rows hold no key after the fill (%v)", unkeyed, err)
	}
}

func TestAKeyFillIsDoneOnlyAfterAWalkThatFindsNothing(t *testing.T) {
	t.Parallel()
	database, classes := openKeyedStore(t)
	ctx := context.Background()
	plant(t, database, "projects", map[string]any{"key": "ALPHA"})
	plant(t, database, "issues", map[string]any{"key": "ALPHA-1", "project_key": "ALPHA"})
	plant(t, database, "handoffs", map[string]any{"issue_key": "ALPHA-1", "phase": "first", "version": 1})
	if err := database.fillKeys(ctx, discardLog, classes, []keyFill{{table: "handoffs"}}); err != nil {
		t.Fatalf("fill the keys: %v", err)
	}
	if record := readKeyFill(t, database, "handoffs"); !record.done || record.filled != 1 {
		t.Fatalf("the fill reads %+v, want done with 1 row", record)
	}
	plant(t, database, "handoffs", map[string]any{"issue_key": "ALPHA-1", "phase": "late", "version": 1})
	changeRow(t, database, `update key_fills set done_at = null, stale = 1, next_block = 99 where table_name = 'handoffs'`)
	if err := database.fillKeys(ctx, discardLog, classes, []keyFill{{table: "handoffs"}}); err != nil {
		t.Fatalf("fill the keys again: %v", err)
	}
	wantBelongings(t, database, classes, map[string]string{"handoffs where phase = 'late'": "ALPHA"})
}

func TestAKeyFillLeavesARowThatNothingPlaces(t *testing.T) {
	t.Parallel()
	database, classes := openKeyedStore(t)
	plant(t, database, "search_coverage_issues", map[string]any{"key": "GONE-1"})
	keyRows(t, database, classes, "search_coverage_issues")
	wantBelongings(t, database, classes, map[string]string{"search_coverage_issues where key = 'GONE-1'": "-"})
	if record := readKeyFill(t, database, "search_coverage_issues"); !record.done || record.filled != 0 {
		t.Errorf("the fill reads %+v, want done with no row", record)
	}
}

func TestAKeyFillTriesABatchThatRanOutOfTimeAgainAtHalfItsSize(t *testing.T) {
	t.Parallel()
	database, classes := openKeyedStore(t)
	clock := clocktest.New(time.Unix(0, 0))
	clock.MoveAtEachArm(t)
	database.locking.Clock = clock
	plant(t, database, "handoffs", map[string]any{"issue_key": "ALPHA-1", "version": 1})
	changeRow(t, database, `
		create function narrow_batch(first tid, past tid) returns bigint language plpgsql as $$
		begin
			if split_part(trim(both '()' from past::text), ',', 1)::bigint - split_part(trim(both '()' from first::text), ',', 1)::bigint > 16 then
				raise exception 'canceling statement due to statement timeout' using errcode = 'query_canceled';
			end if;
			return 0;
		end $$`)
	if err := database.fillKeys(context.Background(), discardLog, classes, []keyFill{{table: "handoffs", statement: `select narrow_batch($1::tid, $2::tid)`}}); err != nil {
		t.Fatalf("fill in batches that only narrow ones finish in time: %v", err)
	}
	if record := readKeyFill(t, database, "handoffs"); !record.done {
		t.Errorf("the fill reads %+v, want done", record)
	}
}

func TestTheSessionFillStoresEachSessionThatWroteBeforeItsRow(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	session := func(id, project string) map[string]any {
		return map[string]any{"kind": "session", "id": id, "project": project}
	}
	stored := func(actor map[string]any) {
		plant(t, database, "events", map[string]any{"type": "issue.updated", "actor": actor, "created_at": "2020-01-01T00:00:00Z"})
	}
	stored(session("worker", "BETA"))
	stored(session("worker", "ALPHA"))
	stored(map[string]any{"kind": "user", "id": "carol", "act": map[string]any{"session": "helper"}})
	stored(map[string]any{"kind": "user", "id": "carol"})
	stored(session("returned", "ALPHA"))
	later := func(id, project, person string) {
		actor := session(id, project)
		if person != "" {
			actor["owner"] = person
		}
		plant(t, database, "events", map[string]any{"type": "issue.updated", "actor": actor})
	}
	later("later", "ALPHA", "Carol")
	later("shared", "", "carol")
	later("shared", "GAMMA", "dave")
	later("unknown", "", "")
	later("missed", "GAMMA", "carol")
	plant(t, database, "events", map[string]any{"type": "issue.updated", "actor": map[string]any{"kind": "user", "id": "dave", "act": map[string]any{"session": "lent"}}})
	changeRow(t, database, `insert into agent_sessions (id, person) select id, 'carol' from unnest('{shared,unknown,lent,tied,tied-to-its-own}'::text[]) id`)
	changeRow(t, database, `insert into session_owners (session_id, login) values ('tied', 'dave'), ('tied-to-its-own', 'Carol')`)
	plant(t, database, "projects", map[string]any{"key": "BETA"})
	changeRow(t, database, `insert into agent_sessions (id, person, target_project_keys) values ('later', 'carol', '{ALPHA}')`)
	changeRow(t, database, `insert into agent_sessions (id, project_key, placed_by_broker, person, target_project_keys) values ('returned', 'BETA', true, 'carol', '{BETA}')`)
	if err := database.FillKeys(ctx, discardLog); err != nil {
		t.Fatalf("fill the sessions: %v", err)
	}
	rows, err := database.Pool.Query(ctx, `select id || ' ' || coalesce(project_key, '-') || ' ' || coalesce(person, '-') || ' ' || target_project_keys::text from agent_sessions order by id collate "C"`)
	if err != nil {
		t.Fatal(err)
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"helper - - {}", "later - carol {ALPHA}", "lent - - {}", "missed - - {GAMMA}", "returned BETA - {ALPHA,BETA}",
		"shared - - {GAMMA}", "tied - - {}", "tied-to-its-own - carol {}", "unknown - - {}", "worker - - {ALPHA,BETA}",
	}
	if fmt.Sprint(held) != fmt.Sprint(want) {
		t.Errorf("agent_sessions holds\n%s\nwant\n%s", strings.Join(held, "\n"), strings.Join(want, "\n"))
	}
	if done, err := database.KeyFillsDone(ctx); err != nil || !done {
		t.Errorf("KeyFillsDone answers %t (%v), want true", done, err)
	}
}

func TestThePassOverLaterSessionEventsGoesOnAfterARestart(t *testing.T) {
	t.Parallel()
	const pass = "agent_sessions_later_events"
	database := openTestStore(t)
	changeRow(t, database, `insert into projects (key, name, default_assignee) values ('PASS', 'Pass', 'alice')`)
	changeRow(t, database, `insert into issues (key, project_key, number, title, created_by, rank) values ('PASS-1', 'PASS', 1, 'Passed', '{"kind":"user","id":"alice"}', 'a')`)
	changeRow(t, database, `insert into agent_sessions (id, person) values ('first', 'carol'), ('last', 'carol')`)
	changeRow(t, database, `insert into events (issue_key, type, actor, payload, notify, seq)
		select 'PASS-1', 'issue.updated', case n when 1 then '{"kind":"session","id":"first","owner":"dave"}'
			when 1000 then '{"kind":"session","id":"last","owner":"dave"}' else '{"kind":"user","id":"alice"}' end::jsonb,
			jsonb_build_object('text', repeat('x', 1000)), false, n from generate_series(1, 1000) n order by n`)
	shared := func() (sessions string) {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), `select coalesce(string_agg(id, ' ' order by id), '') from agent_sessions where person is null`).Scan(&sessions); err != nil {
			t.Fatal(err)
		}
		return sessions
	}
	var reached []int64
	fill := func(ctx context.Context, stop func()) error {
		return database.FillKeysInBackground(ctx, discardLog, clock.Real(), func(time.Duration, int64) time.Duration {
			var next int64
			var done bool
			err := database.Pool.QueryRow(t.Context(), `select next_block, done_at is not null from key_fills where table_name = $1`, pass).Scan(&next, &done)
			if err == nil && !done && next > 0 {
				reached = append(reached, next)
				stop()
			}
			return 0
		})
	}
	stopped, stop := context.WithCancel(t.Context())
	defer stop()
	if err := fill(stopped, stop); !errors.Is(err, context.Canceled) || len(reached) != 1 {
		t.Fatalf("the server that stops in the middle of the pass answers %v after the places %v, want one place", err, reached)
	}
	if got := shared(); got != "first" {
		t.Fatalf("in the middle of the pass the sessions of more than one person are %q, want the first alone", got)
	}
	if err := CheckRowSecurityKeys(t.Context(), database.Pool); !errors.Is(err, ErrKeysNotHeld) {
		t.Errorf("in the middle of the pass the switch check answers %v, want ErrKeysNotHeld", err)
	}
	if err := fill(t.Context(), func() {}); err != nil {
		t.Fatalf("the next server's fill: %v", err)
	}
	if reached = slices.Compact(reached); len(reached) < 2 || reached[1] <= reached[0] {
		t.Errorf("the pass reached the places %v, want it to go on from the first", reached)
	}
	if got := shared(); got != "first last" {
		t.Errorf("after the pass the sessions of more than one person are %q, want both", got)
	}
	if err := CheckRowSecurityKeys(t.Context(), database.Pool); err != nil {
		t.Errorf("after the pass the switch check answers %v", err)
	}
}

func TestABlockWalkKeepsItsPlaceWhenCommitFails(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	clock := clocktest.New(time.Unix(0, 0))
	clock.MoveAtEachArm(t)
	database.locking.Clock = clock
	changeRow(t, database, `
		create table commit_walk (id int primary key, touched boolean not null, padding text);
		alter table commit_walk alter column padding set storage plain;
		insert into commit_walk select n, false, repeat('p', 1000) from generate_series(1, 700) n;
		create sequence commit_walk_attempt;
		create function stop_first_commit() returns trigger language plpgsql as $$
		begin
			if nextval('commit_walk_attempt') = 1 then
				raise exception 'canceling statement due to statement timeout' using errcode = 'query_canceled';
			end if;
			return new;
		end $$;
		create constraint trigger stop_first_commit after update on commit_walk
			deferrable initially deferred for each row execute function stop_first_commit()`)
	var place blockPlace
	var starts []string
	err := database.walkBlocks(ctx, blockWalk{
		over:      "commit_walk",
		load:      func(context.Context, pgx.Tx) (blockPlace, error) { return place, nil },
		committed: func(reached blockPlace) { place = reached },
		run: func(ctx context.Context, tx pgx.Tx, first, past string) (stale int64, err error) {
			starts = append(starts, first)
			err = tx.QueryRow(ctx, `
				with changed as (
					update commit_walk set touched = true
					where ctid >= $1::tid and ctid < $2::tid and not touched returning 1
				)
				select count(*) from changed`, first, past).Scan(&stale)
			return stale, err
		},
	})
	if err != nil {
		t.Fatalf("walk past a failed commit: %v", err)
	}
	var touched bool
	if err := database.Pool.QueryRow(ctx, `select touched from commit_walk where id = 1`).Scan(&touched); err != nil || !touched || !place.done {
		t.Errorf("after the walk touched=%t, done=%t (%v), want the rolled-back row committed before done", touched, place.done, err)
	}
	if len(starts) < 2 || starts[0] != starts[1] {
		t.Errorf("batch starts were %v, want the failed commit retried from the same place", starts)
	}
}
