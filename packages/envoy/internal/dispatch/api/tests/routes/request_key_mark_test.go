//go:build testhooks

package routes_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestTheMarkReadsTheTransactionsRecord(t *testing.T) {
	t.Parallel()
	const insert = `insert into mark_items (id) values ($1)`
	const lock = `select id from mark_items where id = 0 for update`
	const zeroRows = `update mark_items set payload = 1 where false`
	type operation func(context.Context, pgx.Tx, int) error
	exec := func(sql string) operation {
		return func(ctx context.Context, tx pgx.Tx, _ int) error {
			_, err := tx.Exec(ctx, sql)
			return err
		}
	}
	write := func(ctx context.Context, tx pgx.Tx, id int) error {
		_, err := tx.Exec(ctx, insert, id)
		return err
	}
	cases := []struct {
		name     string
		run      operation
		marked   bool
		inserted bool
		aside    bool
		sqlState string
	}{
		{name: "returning", marked: true, inserted: true, run: func(ctx context.Context, tx pgx.Tx, id int) error {
			return tx.QueryRow(ctx, insert+` returning id`, id).Scan(new(int))
		}},
		{name: "batch", marked: true, inserted: true, run: func(ctx context.Context, tx pgx.Tx, id int) error {
			var batch pgx.Batch
			batch.Queue(`select 1`)
			batch.Queue(insert, id)
			return tx.SendBatch(ctx, &batch).Close()
		}},
		{name: "copy", marked: true, inserted: true, run: func(ctx context.Context, tx pgx.Tx, id int) error {
			_, err := tx.CopyFrom(ctx, pgx.Identifier{"mark_items"}, []string{"id"}, pgx.CopyFromRows([][]any{{id}}))
			return err
		}},
		{name: "tagged-function", marked: true, inserted: true, run: func(ctx context.Context, tx pgx.Tx, id int) error {
			_, err := tx.Exec(ctx, `select mark_fixture.user_threads_record($1)`, id)
			return err
		}},
		{name: "trigger", marked: true, run: exec(`update mark_items set payload = 1 where id = 0`)},
		{name: "select-into", marked: true, run: exec(`select 1 as id into mark_made`)},
		{name: "zero-rows-with-id", marked: true, run: func(ctx context.Context, tx pgx.Tx, id int) error {
			if err := exec(lock)(ctx, tx, id); err != nil {
				return err
			}
			return exec(zeroRows)(ctx, tx, id)
		}},
		{name: "read", run: exec(`select 1`)},
		{name: "lock", run: exec(lock)},
		{name: "bookkeeping", run: func(ctx context.Context, tx pgx.Tx, _ int) error {
			tag, err := tx.Exec(ctx, `update request_keys set leased_at = leased_at where idempotency_key = 'bookkeeping'`)
			if err == nil && tag.RowsAffected() != 1 {
				return fmt.Errorf("bookkeeping update touched %d rows", tag.RowsAffected())
			}
			return err
		}},
		{name: "rolled-back-savepoint", run: func(ctx context.Context, tx pgx.Tx, id int) error {
			savepoint, err := tx.Begin(ctx)
			if err != nil {
				return err
			}
			return errors.Join(write(ctx, savepoint, id), savepoint.Rollback(ctx))
		}},
		{name: "zero-rows-without-id", run: exec(zeroRows)},
		{name: "aside", inserted: true, aside: true, run: write},
		{name: "failed-outer-commit", sqlState: pgerrcode.ForeignKeyViolation, run: func(ctx context.Context, tx pgx.Tx, id int) error {
			if err := write(ctx, tx, id); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `insert into mark_deferred (item) values ($1)`, -id)
			return err
		}},
	}

	ctx := t.Context()
	source := storetest.Open(t)
	sent := new(storetest.SentStatements)
	database := storetest.SentStore(t, source, sent)
	var run operation
	var id int
	var aside bool
	var commitErr, operationErr error
	var commitSQL []string
	rig := testserver.NewKeyedRigWith(t, testserver.TestServerOptions{Store: database}, apitest.KeyedRigPattern,
		func(requestRun int32, w http.ResponseWriter, r *http.Request) {
			defer testserver.AnswerRun(requestRun, w, r)
			begin := r.Context()
			if aside {
				begin = store.AsideFromRequest(begin)
			}
			begun := sent.RoundTripCount()
			tx, err := database.Pool.Begin(begin)
			if err != nil {
				operationErr = err
				return
			}
			defer tx.Rollback(r.Context())
			if operationErr = run(r.Context(), tx, id); operationErr != nil {
				return
			}
			if id == 1 {
				written, from := sent.RoundTripsSince(begun), sent.RoundTripCount()
				commitErr = tx.Commit(r.Context())
				writes := func(trip storetest.RoundTrip) bool {
					return slices.ContainsFunc(trip.Statements, func(statement storetest.SentStatement) bool { return strings.HasPrefix(statement.SQL, insert) })
				}
				writer := slices.IndexFunc(written, writes)
				if writer < 0 {
					operationErr = fmt.Errorf("no exchange of the transaction sent %q: %+v", insert, written)
					return
				}
				for _, trip := range sent.RoundTripsSince(from) {
					if trip.Connection != written[writer].Connection {
						continue
					}
					for _, statement := range trip.Statements {
						commitSQL = append(commitSQL, statement.SQL)
					}
				}
				return
			}
			commitErr = tx.Commit(r.Context())
		})
	(*api.ServerRequestKeyRenewalForTest(rig.Server)) = apitest.PastTheRun
	if _, err := database.Pool.Exec(ctx, `
		create schema mark_fixture;
		create table mark_items (id integer primary key, payload integer not null default 0);
		insert into mark_items (id) values (0);
		create table mark_effects (id integer primary key);
		create table mark_deferred (item integer references mark_items deferrable initially deferred);
		create function mark_fixture.user_threads_record(item integer) returns void language sql as $mark_body$
			insert into mark_items (id) values (item)
		$mark_body$;
		create function mark_fixture.write_on_update() returns trigger language plpgsql as $trigger_body$
		begin
			insert into mark_effects (id) values (old.id);
			return null;
		end
		$trigger_body$;
		create trigger mark_effect before update on mark_items for each row execute function mark_fixture.write_on_update();
	`); err != nil {
		t.Fatalf("prepare the write shapes: %v", err)
	}

	var wantItems []int32
	for i, row := range cases {
		t.Run(row.name, func(t *testing.T) {
			run, id, aside = row.run, i+1, row.aside
			commitErr, operationErr = nil, nil
			answer := rig.Send(t, "mark", nil, "alice", row.name)
			if answer.Code != http.StatusCreated || operationErr != nil {
				t.Fatalf("run keyed transaction: %v; answer %d %s", operationErr, answer.Code, answer.Body.String())
			}
			if row.sqlState == "" && commitErr != nil {
				t.Fatalf("commit: %v", commitErr)
			}
			if row.sqlState != "" && !store.ReadSQLState(commitErr).Is(row.sqlState) {
				t.Fatalf("commit = %v, want SQLSTATE %s", commitErr, row.sqlState)
			}
			if got := apitest.CommittedAt(t, database, row.name); got != row.marked {
				t.Errorf("key marked = %t, want %t", got, row.marked)
			}
			if row.inserted {
				wantItems = append(wantItems, int32(id))
			}
		})
	}
	var items []int32
	if err := database.Pool.QueryRow(ctx, `select array(select id from mark_items where id <> 0 order by id)`).Scan(&items); err != nil || !slices.Equal(items, wantItems) {
		t.Errorf("stored items = %v, %v; want %v", items, err, wantItems)
	}
	var payload, effects int
	if err := database.Pool.QueryRow(ctx, `select payload, (select count(*) from mark_effects where id = 0) from mark_items where id = 0`).Scan(&payload, &effects); err != nil || payload != 0 || effects != 1 {
		t.Errorf("trigger left payload %d and %d effects, %v; want original payload and one effect", payload, effects, err)
	}
	if blind := sent.Blind(); len(blind) != 0 {
		t.Fatalf("could not record all statements: %v", blind)
	}
	if len(commitSQL) != 2 || !strings.EqualFold(commitSQL[1], "commit") {
		t.Fatalf("returning-only write's commit sent %q, want one mark statement then COMMIT", commitSQL)
	}
	for _, statement := range sent.Statements() {
		if apitest.NamesPGLocks.MatchString(statement.SQL) {
			t.Errorf("a keyed write sent a statement that reads pg_locks: %s", statement.SQL)
		}
	}
}

func TestAWriteInItsTurnMarksItsKeyOnceItIsStored(t *testing.T) {
	t.Parallel()
	source := storetest.Open(t)
	sent := new(storetest.SentStatements)
	database := storetest.SentStore(t, source, sent)
	issue := store.IssueOwner("MRK-1")
	refused := errors.New("the opening refuses the write")
	var openings atomic.Int32
	var rig *testserver.KeyedRig
	rig = testserver.NewKeyedRigWith(t, testserver.TestServerOptions{Store: database}, apitest.KeyedRigPattern,
		func(run int32, w http.ResponseWriter, r *http.Request) {
			tx, err := rig.Server.BeginInTurn(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
				openings.Add(1)
				if _, err := tx.Exec(ctx, `insert into turn_items (run) values ($1)`, run); err != nil {
					return err
				}
				if run == 1 {
					return refused
				}
				return store.LockOwner(ctx, tx, issue)
			})
			if err == nil {
				err = tx.Commit(r.Context())
			}
			if err != nil {
				if !errors.Is(err, refused) {
					t.Errorf("run %d: %v", run, err)
				}
				core.WriteJSON(w, http.StatusInternalServerError, core.ErrorBodyForTest{Code: "REFUSED", Error: err.Error()})
				return
			}
			testserver.AnswerRun(run, w, r)
		})
	apitest.SeedExec(t, database, "the written table", `create table turn_items (run integer primary key)`)
	marks := func() (count int) {
		for _, statement := range sent.Statements() {
			if strings.Contains(statement.SQL, "update request_keys set committed_at") {
				count++
			}
		}
		return count
	}

	if first := rig.Send(t, "turn", nil, "alice", "turn"); first.Code != http.StatusInternalServerError {
		t.Fatalf("the write whose opening fails: status=%d body=%s", first.Code, first.Body.String())
	}
	if sentMarks, rows := marks(), rig.Rows(t); sentMarks != 0 || rows != 0 {
		t.Fatalf("the write whose opening failed sent %d marks and left %d keys, want none of either", sentMarks, rows)
	}

	holder, err := storetest.SecondProcess(t, source).Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if err := store.LockOwner(t.Context(), holder, issue); err != nil {
		t.Fatal(err)
	}
	openings.Store(0)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.Send(t, "turn", nil, "alice", "turn") }()
	testwait.Eventually(t, "the write to stand in line behind the other process", func() bool {
		inLine, _ := database.Pool.WritersWaitingForTest()
		return inLine == 1
	})
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	again := testwait.Receive(t, "the write that waited", answered)
	if again.Code != http.StatusCreated || apitest.Replayed(again) || rig.Runs.Load() != 2 {
		t.Fatalf("the repeat: status=%d body=%s runs=%d, want the request run again", again.Code, again.Body.String(), rig.Runs.Load())
	}
	if ran := openings.Load(); ran < 2 {
		t.Errorf("the opening of the write that waited ran %d times, want it to run again after the wait", ran)
	}
	if sentMarks := marks(); sentMarks != 1 || !apitest.CommittedAt(t, database, "turn") {
		t.Errorf("the write that waited sent %d marks, want its key marked once", sentMarks)
	}
	var stored []int32
	if err := database.Pool.QueryRow(t.Context(), `select array(select run from turn_items)`).Scan(&stored); err != nil || !slices.Equal(stored, []int32{2}) {
		t.Errorf("turn_items holds the runs %v (%v), want [2]", stored, err)
	}
}
