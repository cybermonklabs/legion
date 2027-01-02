//go:build testhooks

package conversations_test

import (
	"context"
	"errors"
	"regexp"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	apigoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func installInteractionWriteProbes(t *testing.T, database *store.Store) {
	t.Helper()
	for _, statement := range []string{
		`create table interaction_write_plan (tbl text not null, moment text not null, act text not null, primary key (tbl, moment))`,
		`create function interaction_write_probe() returns trigger language plpgsql as $$
		declare
			plan text;
			run text;
			frame_sequence integer;
		begin
			select act into plan from interaction_write_plan where tbl = tg_table_name and moment = lower(tg_when);
			if plan is null then
				return new;
			end if;
			if tg_table_name = 'going_requests' then
				run := new.id::text;
			else
				run := new.from_id;
				frame_sequence := (new.to_id::jsonb ->> 'sequence')::integer;
			end if;
			if plan = 'hold' then
				perform pg_advisory_xact_lock(` + interactionWriteHold + `);
				return new;
			end if;
			raise exception 'the probe fails the write % its % row of run %: node=% authored_by=% frame=% row=%',
				lower(tg_when), tg_table_name, run,
				exists (select 1 from graph_nodes where kind = 'interaction' and id = run),
				exists (select 1 from graph_tuples where from_kind = 'interaction' and from_id = run and kind = 'authored_by' and asserted),
				exists (select 1 from graph_tuples where from_kind = 'interaction' and from_id = run and kind = 'frame'
					and to_kind = 'value' and (to_id::jsonb ->> 'sequence')::integer = frame_sequence),
				exists (select 1 from going_requests where id::text = run);
		end $$`,
		`create trigger interaction_write_probe_before before insert on going_requests for each row execute function interaction_write_probe()`,
		`create trigger interaction_write_probe_after after insert on going_requests for each row execute function interaction_write_probe()`,
		`create trigger interaction_write_probe_before before insert on graph_tuples for each row
			when (new.from_kind = 'interaction' and new.kind = 'frame') execute function interaction_write_probe()`,
		`create trigger interaction_write_probe_after after insert on graph_tuples for each row
			when (new.from_kind = 'interaction' and new.kind = 'frame') execute function interaction_write_probe()`,
	} {
		if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("install the probes of a run's writes: %v\n%s", err, statement)
		}
	}
}

const interactionWriteHold = "19500601"

func planInteractionWrite(t *testing.T, database *store.Store, table, moment, act string) {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `delete from interaction_write_plan`); err != nil {
		t.Fatalf("clear the probe's plan: %v", err)
	}
	if act == "" {
		return
	}
	if _, err := database.Pool.Exec(ctx, `insert into interaction_write_plan (tbl, moment, act) values ($1, $2, $3)`, table, moment, act); err != nil {
		t.Fatalf("plan %s %s the %s insert: %v", act, moment, table, err)
	}
}

var probeFailure = regexp.MustCompile(`the probe fails the write (before|after) its (going_requests|graph_tuples) row of run ([0-9a-f-]{36}): ` +
	`node=(t|f) authored_by=(t|f) frame=(t|f) row=(t|f)`)

type runHeld struct {
	node                        bool
	authoredBy, frames, request int
}

func (held runHeld) Empty() bool { return held == runHeld{} }

func readRunHeld(t *testing.T, q store.Queryer, run string) runHeld {
	t.Helper()
	var held runHeld
	if err := q.QueryRow(context.Background(), `
		select exists (select 1 from graph_nodes where kind = $1 and id = $2),
		       (select count(*) from graph_tuples where from_kind = $1 and from_id = $2 and kind = $3),
		       (select count(*) from graph_tuples where from_kind = $1 and from_id = $2 and kind = $4 and to_kind = $5),
		       (select count(*) from going_requests where id = $2::uuid)
	`, graphstore.KindInteraction, run, graphstore.TupleAuthoredBy, graphstore.AttributeFrame, graphstore.KindValue).Scan(
		&held.node, &held.authoredBy, &held.frames, &held.request); err != nil {
		t.Fatalf("read what the store holds of run %s: %v", run, err)
	}
	return held
}

func failedByProbe(t *testing.T, database *store.Store, table, moment string, write func() error) (string, map[string]bool) {
	t.Helper()
	planInteractionWrite(t, database, table, moment, "fail")
	err := write()
	planInteractionWrite(t, database, table, moment, "")
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		t.Fatalf("the write failed %s its %s row answers %v, want the probe's error", moment, table, err)
	}
	match := probeFailure.FindStringSubmatch(pgErr.Message)
	if match == nil || match[1] != moment || match[2] != table {
		t.Fatalf("the write failed %s its %s row answers %q, want the probe's error at that moment", moment, table, pgErr.Message)
	}
	t.Logf("the write failed %s its %s row: %s", moment, table, pgErr.Message)
	return match[3], map[string]bool{"node": match[4] == "t", "authored_by": match[5] == "t", "frame": match[6] == "t", "row": match[7] == "t"}
}

func heldOpen(t *testing.T, database *store.Store, table string, write func() error, read func()) error {
	t.Helper()
	ctx := context.Background()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the write open: %v", err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock(`+interactionWriteHold+`)`); err != nil {
		t.Fatalf("take the lock that holds the write open: %v", err)
	}
	planInteractionWrite(t, database, table, "after", "hold")
	done := make(chan error, 1)
	go func() { done <- write() }()
	storetest.WaitForLockWaiters(t, holder, 1)
	read()
	planInteractionWrite(t, database, table, "after", "")
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("let the write commit: %v", err)
	}
	return testwait.Receive(t, "the write held open to commit", done)
}

func requireAProjectedRowIsWrittenInItsNodesTransaction(t *testing.T, server *api.ServerForTest, database *store.Store) {
	ctx := context.Background()
	pool := database.Pool
	installInteractionWriteProbes(t, database)
	asker := model.Actor{Kind: "user", ID: "alice"}
	record := func(words string) (apigoing.GoingRequestForTest, error) {
		return api.ServerRecordGoingRequestForTest(server, ctx, asker, "TEST", words)
	}

	for _, moment := range []string{"before", "after"} {
		run, stood := failedByProbe(t, database, "going_requests", moment, func() error {
			_, err := record("Which run did the probe fail " + moment + " its row?")
			return err
		})
		if !stood["node"] || !stood["authored_by"] || stood["row"] != (moment == "after") {
			t.Errorf("the record failed %s its row stood with %v: the node and its authored_by come before the row, in its transaction", moment, stood)
		}
		if held := readRunHeld(t, pool, run); !held.Empty() {
			t.Errorf("the record of run %s failed %s its row left %+v, want neither side", run, moment, held)
		}
	}

	run, err := record("Which transaction wrote this run?")
	if err != nil {
		t.Fatalf("record a run: %v", err)
	}
	for _, moment := range []string{"before", "after"} {
		failed, stood := failedByProbe(t, database, "graph_tuples", moment, func() error {
			_, err := apigoing.AppendGoingEventForTest(ctx, pool, run.ID, going.Text("A frame the probe fails "+moment+" its value."))
			return err
		})
		if failed != run.ID || stood["frame"] != (moment == "after") {
			t.Errorf("the frame of run %s failed %s its value stood with %v in run %s", run.ID, moment, stood, failed)
		}
		if held := readRunHeld(t, pool, run.ID); held.frames != 0 {
			t.Errorf("the frame of run %s failed %s its value left %+v, want no value", run.ID, moment, held)
		}
	}
	if sequence, err := apigoing.AppendGoingEventForTest(ctx, pool, run.ID, going.Text("The frame one transaction writes.")); err != nil || sequence != 1 {
		t.Fatalf("append a frame of run %s: sequence %d, %v", run.ID, sequence, err)
	}

	var sequence int
	err = heldOpen(t, database, "graph_tuples", func() error {
		var err error
		sequence, err = apigoing.AppendGoingEventForTest(ctx, pool, run.ID, going.Text("A frame held open."))
		return err
	}, func() {
		second, err := pool.Acquire(ctx)
		if err != nil {
			t.Fatalf("acquire a second connection: %v", err)
		}
		defer second.Release()
		if held := readRunHeld(t, second, run.ID); held.frames != 1 {
			t.Errorf("a second connection reads %+v of run %s while its second frame's transaction is open, want its first frame value alone", held, run.ID)
		}
	})
	if err != nil || sequence != 2 {
		t.Fatalf("append the held frame of run %s: sequence %d, %v", run.ID, sequence, err)
	}
	if after := readRunHeld(t, pool, run.ID); after.frames != 2 {
		t.Errorf("one select reads %+v of run %s after its second frame committed, want both frame values", after, run.ID)
	}

	count := func(q store.Queryer) [3]int {
		t.Helper()
		var counts [3]int
		if err := q.QueryRow(ctx, `
			select (select count(*) from graph_nodes where kind = $1),
			       (select count(*) from graph_tuples where from_kind = $1 and kind = $2),
			       (select count(*) from going_requests)
		`, graphstore.KindInteraction, graphstore.TupleAuthoredBy).Scan(&counts[0], &counts[1], &counts[2]); err != nil {
			t.Fatalf("count the runs: %v", err)
		}
		return counts
	}
	before := count(pool)
	var recorded apigoing.GoingRequestForTest
	err = heldOpen(t, database, "going_requests", func() error {
		var err error
		recorded, err = record("Which run is held open?")
		return err
	}, func() {
		second, err := pool.Acquire(ctx)
		if err != nil {
			t.Fatalf("acquire a second connection: %v", err)
		}
		defer second.Release()
		during := count(second)
		t.Logf("a second connection counts interaction nodes, their authored_by and going_requests rows %v before the record and %v while it is open",
			before, during)
		if during != before {
			t.Errorf("a second connection counts %v while the record is open, and %v before it: want no part of the run", during, before)
		}
	})
	if err != nil {
		t.Fatalf("record the run held open: %v", err)
	}
	if held := readRunHeld(t, pool, recorded.ID); !held.node || held.authoredBy != 1 || held.request != 1 {
		t.Errorf("one select reads %+v of run %s after its record committed, want its node, its authored_by and its row", held, recorded.ID)
	}
}

func requireTwoFrameWritersQueueAtTheRunsNode(t *testing.T, server *api.ServerForTest, database *store.Store) {
	ctx := context.Background()
	run, err := api.ServerRecordGoingRequestForTest(server, ctx, model.Actor{Kind: "user", ID: "alice"}, "TEST", "Which writer takes which frame?")
	if err != nil {
		t.Fatalf("record the run two writers append to: %v", err)
	}
	var first, second int
	secondDone := make(chan error, 1)
	err = heldOpen(t, database, "graph_tuples", func() error {
		var err error
		first, err = apigoing.AppendGoingEventForTest(ctx, database.Pool, run.ID, going.Text("The first writer's frame. "))
		return err
	}, func() {
		go func() {
			var err error
			second, err = apigoing.AppendGoingEventForTest(ctx, database.Pool, run.ID, going.Text("The second writer's frame."))
			secondDone <- err
		}()
		apitest.WaitUntil(t, "the second writer waiting on the run's interaction row while the first held it", func() bool {
			waiting, err := storetest.CountLockWaits(ctx, database, graphstore.NodeRowLockSQL)
			if err != nil {
				t.Fatalf("count the writers waiting on the run's node: %v", err)
			}
			return waiting == 1
		})
		t.Logf("the second writer waits on the run's interaction row: %s", graphstore.NodeRowLockSQL)
	})
	if err != nil {
		t.Fatalf("append the first writer's frame: %v", err)
	}
	if err := testwait.Receive(t, "the second writer to append its frame", secondDone); err != nil {
		t.Fatalf("append the second writer's frame: %v", err)
	}
	t.Logf("the two writers took sequences %d and %d", first, second)
	if first != 1 || second != 2 {
		t.Fatalf("the two writers took sequences %d and %d, want 1 and then 2, with no gap", first, second)
	}
	apitest.RequireFramesHeldAsValues(t, database, run.ID, 2)
}
