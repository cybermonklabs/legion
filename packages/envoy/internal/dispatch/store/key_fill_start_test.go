package store

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	fillStartSource  = "fill_start_source"
	fillStartChild   = "fill_start_child"
	fillStartEarlier = "fill_start_earlier"
	fillStartEdge    = "p.id = t.source_id"
	giveSourceItsKey = `update fill_start_source set project_key = 'ALPHA' where id = 1`
)

func openRequestThatSawNoMark(t *testing.T, ctx context.Context, database *Store) (pgx.Tx, uint32) {
	t.Helper()
	request, pid := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
	if _, err := request.Exec(ctx, giveSourceItsKey); err != nil {
		t.Fatal(err)
	}
	var passedOver bool
	if err := request.QueryRow(ctx, `select project_key is null from fill_start_child where id = 1`).Scan(&passedOver); err != nil || !passedOver {
		t.Fatalf("the source's first key passed over a child whose fill has not started: %t (%v), want true", passedOver, err)
	}
	return request, pid
}

type runningKeyFill struct {
	pid   uint32
	clock *clocktest.Fake
	done  chan error
	stop  context.CancelFunc
}

func startKeyFill(t *testing.T, ctx context.Context, database *Store, classes RowSecurityList, tables ...string) *runningKeyFill {
	t.Helper()
	one, pid := singleConnection(t, database)
	fake := clocktest.New(time.Unix(0, 0).UTC())
	one.locking.Clock = fake
	fillCtx, stop := context.WithCancel(ctx)
	run := &runningKeyFill{pid: pid, clock: fake, done: make(chan error, 1), stop: stop}
	fills := make([]keyFill, len(tables))
	for index, table := range tables {
		fills[index] = keyFill{table: table}
	}
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		run.done <- one.fillKeys(fillCtx, discardLog, classes, fills)
	}()
	t.Cleanup(func() {
		stop()
		testwait.ReceiveInCleanup(t, "the key fill to stop", stopped)
	})
	return run
}

func (run *runningKeyFill) waits(t *testing.T) bool {
	t.Helper()
	return testwait.Until(t, "the key fill to wait for older transactions, or to end", func() (bool, bool) {
		if len(run.done) != 0 {
			return false, true
		}
		var polls bool
		run.clock.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
			polls = slices.ContainsFunc(armed, now.Add(keyFillXidPoll).Equal)
			return now, false
		})
		return polls, polls
	})
}

func (run *runningKeyFill) step() {
	run.clock.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
		if len(armed) == 0 {
			return now, false
		}
		return armed[0], true
	})
}

func (run *runningKeyFill) finish(t *testing.T) {
	t.Helper()
	if err := testwait.Until(t, "the key fill to end", func() (error, bool) {
		select {
		case err := <-run.done:
			return err, true
		default:
			run.step()
			return nil, false
		}
	}); err != nil {
		t.Fatalf("fill the keys: %v", err)
	}
}

func requireAKeyFillThatOnlyMarked(t *testing.T, database *Store, run *runningKeyFill) {
	t.Helper()
	var marked bool
	var next, filled int64
	testwait.Until(t, "the waiting fill to hold no lock, once PostgreSQL has let its idle connection catch up", func() (int64, bool) {
		var locks int64
		if err := database.Pool.QueryRow(t.Context(), `select started_at is not null, next_block, filled, (select count(*) from pg_locks where pid = $2)
			from key_fills where table_name = $1`, fillStartChild, int32(run.pid)).Scan(&marked, &next, &filled, &locks); err != nil {
			t.Fatalf("read the mark of the waiting fill: %v", err)
		}
		return locks, locks == 0
	})
	if !marked || next != 0 || filled != 0 {
		t.Errorf("the waiting fill has marked=%t block=%d filled=%d, want its mark committed and no block", marked, next, filled)
	}
}

func requireFillStartKey(t *testing.T, database *Store, id int, want string) {
	t.Helper()
	var held string
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(project_key, 'no key') from fill_start_child where id = $1`, id).Scan(&held); err != nil || held != want {
		t.Errorf("child %d ends with %q (%v), want %q", id, held, err, want)
	}
}

// TestEveryStepMarksItsBeginning: a trigger that asks whether a fill has begun leaves rows without keys, or passes none on,
// until the mark is there. A step with a name of its own marks its table's row and its own, and triggers ask for both.
func TestEveryStepMarksItsBeginning(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
		t.Fatal(err)
	}
	var asked, unmarked []string
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(array_agg(distinct named[1]), '{}') from pg_proc, lateral regexp_matches(prosrc, $1, 'g') named
		where pronamespace = 'public'::regnamespace`, `table_name = '(\w+)' and \w+\.started_at is not null`).Scan(&asked); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"messages", "events", "session_titles", "search_records", "message_deliveries"} {
		if !slices.Contains(asked, table) {
			t.Errorf("no trigger asks whether the fill of %s has begun, so this test reads too few: %v", table, asked)
		}
	}
	if err := database.Pool.QueryRow(t.Context(), `select array(select distinct step from unnest($1::text[]) step
		where not exists (select from key_fills where table_name = step and started_at is not null) order by step)`, slices.Concat(asked, keyFillSteps())).Scan(&unmarked); err != nil {
		t.Fatal(err)
	}
	if len(unmarked) != 0 {
		t.Errorf("after a whole fill these have no started_at: %v", unmarked)
	}
	for _, fill := range rowSecurityKeyFills() {
		if fill.progress == "" {
			continue
		}
		changeRow(t, database, `delete from key_fills`)
		if fill.waitsFor != nil {
			endStepsBeforeDirectPosts(t, database)
		}
		if err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, []keyFill{fill}); err != nil {
			t.Fatal(err)
		}
		if marked := countRowSecurityRows(t, database, "key_fills", "t.started_at is not null and t.table_name in ("+QuoteLiteral(fill.table)+", "+QuoteLiteral(fill.progress)+")"); marked != 2 {
			t.Errorf("the step %s alone marks %d of its row and the row of %s", fill.progress, marked, fill.table)
		}
	}
}
