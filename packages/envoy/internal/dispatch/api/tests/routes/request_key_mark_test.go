//go:build testhooks

package routes_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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
		{name: "failed-outer-commit", sqlState: "23503", run: func(ctx context.Context, tx pgx.Tx, id int) error {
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
			var pg *pgconn.PgError
			if row.sqlState == "" && commitErr != nil {
				t.Fatalf("commit: %v", commitErr)
			}
			if row.sqlState != "" && (!errors.As(commitErr, &pg) || pg.Code != row.sqlState) {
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

func TestTheAdmissionOfAConditionalEditMarksNoKey(t *testing.T) {
	t.Parallel()
	const document = "7f3b1c5e-0a2d-4c69-9e47-5d8b6a1f2c30"
	var rig *testserver.KeyedRig
	rig = testserver.NewKeyedRig(t, func(run int32, w http.ResponseWriter, r *http.Request) {
		_, release, err := api.ServerDepsForTest(rig.Server).Docs.LoadBeforeLock(r.Context(), document, true)
		if err != nil {
			t.Errorf("admit a conditional edit: %v", err)
			return
		}
		defer release()
		if queued := apitest.CountRows(t, rig.Database, `select coalesce(sum(queued), 0) from doc_conditional_edit_queue where artifact_id = $1`, document); queued != 1 {
			t.Errorf("the document's queue holds %d edits, want this request's", queued)
		}
		testserver.AnswerRun(run, w, r)
	})
	apitest.SeedExec(t, rig.Database, "a project", `insert into projects (key, name, default_assignee) values ('EDQ', 'Queued edits', 'alice')`)
	apitest.SeedExec(t, rig.Database, "a document", `insert into artifacts (id, project_key, slug, name, kind, created_by)
		values ($1, 'EDQ', 'notes', 'notes.md', 'doc', '{"kind":"user","id":"alice"}')`, document)
	if answer := rig.Send(t, "edit", nil, "alice", "admitted"); answer.Code != http.StatusCreated {
		t.Fatalf("the keyed request: status=%d body=%s", answer.Code, answer.Body.String())
	}
	if apitest.CommittedAt(t, rig.Database, "admitted") {
		t.Error("the admission to the queue marked the key of an edit that nobody made")
	}
}
