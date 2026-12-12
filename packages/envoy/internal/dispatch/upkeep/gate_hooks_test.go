//go:build testhooks

package upkeep_test

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestSearchUpkeepGate(t *testing.T) {
	t.Run("all live processes support upkeep and the state is activated", func(t *testing.T) {
		f := openFixture(t, false)
		registration, err := processes.Register(t.Context(), f.Pool, processes.Instance{SigningKeys: []string{"key"}})
		must(t, err)
		t.Cleanup(func() { _ = registration.Deregister(context.Background()) })
		w, _ := f.worker(t)
		must(t, w.Activate(t.Context()))
		gate(t, f, true, true)
	})
	t.Run("the migration starts with an older process already registered", func(t *testing.T) {
		const beforeUpkeepMigrations = 20261201075933
		db, err := store.Open(t.Context(), storetest.Empty(t))
		must(t, err)
		t.Cleanup(db.Pool.Close)
		must(t, db.MigrateThrough(t.Context(), beforeUpkeepMigrations))
		f := &fixture{Store: db}
		older := registerOlder(t, f)
		must(t, db.Migrate(t.Context()))
		exec(t, f.Pool, `update server_processes set heartbeat_at = now() where instance = $1`, older)
		exec(t, f.Pool, `update search_upkeep_state set activated_at = now() where id`)
		addMarks(t, f, 1)
		gate(t, f, false, true)
		f.start(t, nil)
		testwait.Eventually(t, "the holder to see the process and discard the mark", func() bool {
			return number(t, f, `select count(*) from search_upkeep_state where not marking and activated_at is null and older_seen_at is not null`) == 1 &&
				number(t, f, `select count(*) from search_upkeep_marks where source = any($1)`, upkeep.OwnSources) == 0
		})
		requireNoMarkLeft(t, f)
	})
	t.Run("an older registration turns marking off in its transaction", func(t *testing.T) {
		f := openFixture(t, false)
		w, _ := f.worker(t)
		must(t, w.Activate(t.Context()))
		tx := begin(t, f, pgx.ReadCommitted)
		exec(t, tx, oldRegister, uuid.New())
		var off bool
		must(t, tx.QueryRow(t.Context(), `select not marking and activated_at is null and older_seen_at is not null from search_upkeep_state where id`).Scan(&off))
		if !off {
			t.Fatal("the registration did not disable marking in its transaction")
		}
		gate(t, f, true, true)
		must(t, tx.Commit(t.Context()))
		gate(t, f, false, true)
	})
	t.Run("an older process still live keeps the gate off", func(t *testing.T) {
		f := openFixture(t, false)
		registerOlder(t, f)
		// Even if an earlier migration/repair left an activation time, Live wins.
		exec(t, f.Pool, `update search_upkeep_state set activated_at = now() where id`)
		gate(t, f, false, true)
	})
	t.Run("last older process gone less than 150 seconds", func(t *testing.T) {
		f := openFixture(t, false)
		older := registerOlder(t, f)
		exec(t, f.Pool, `delete from server_processes where instance = $1`, older)
		w, _ := f.worker(t)
		if err := w.Activate(t.Context()); err == nil {
			t.Fatal("activation before the old claim window ended succeeded")
		}
		gate(t, f, false, true)
	})
	t.Run("last older process gone long enough to run all three steps", func(t *testing.T) {
		f := openFixture(t, false)
		f.api(t)
		// A marked title is waiting when the older process takes over. It edits it
		// again without a mark. Replay must record the first edit and repair to the last.
		issue := f.create(t, "Visible to the head", "")
		before := queuedWrite(t, f, issue.Key)
		older := registerOlder(t, f)
		f.title(t, issue.Key, "Written while marking is off")
		olderGone(t, f, older)
		w, _ := f.worker(t)
		late := f.create(t, "Another existing issue", "")
		var after audit
		w.BeforeActivationFill(func(context.Context) error {
			f.title(t, late.Key, "Written between steps one and three")
			after = queuedWrite(t, f, late.Key)
			return nil
		})
		must(t, w.Activate(t.Context()))
		gate(t, f, true, true)
		drain(t, w, f)
		last := currentText(t, f, issue.Key)
		requireQueue(t, f, issue.Key, last)
		requireQueue(t, f, late.Key, currentText(t, f, late.Key))
		requireAudits(t, f, before, audit{key: issue.Key, hash: hash(last), outcome: "repair"}, after)
	})
	t.Run("activation waits for a local snapshot without an xid but not a foreign writer", func(t *testing.T) {
		f := openFixture(t, false)
		f.api(t)
		older := registerOlder(t, f)
		issue := f.create(t, "Last title before activation", "")
		olderGone(t, f, older)
		w, _ := f.worker(t)

		foreign, err := pgx.Connect(t.Context(), storetest.Empty(t))
		must(t, err)
		defer foreign.Close(context.Background())
		foreignTx, err := foreign.Begin(t.Context())
		must(t, err)
		defer foreignTx.Rollback(context.Background())
		exec(t, foreignTx, `select pg_current_xact_id()`)

		local := begin(t, f, pgx.RepeatableRead)
		var unmarked, noXid bool
		must(t, local.QueryRow(t.Context(), `select not marking, pg_current_xact_id_if_assigned() is null
			from search_upkeep_state where id`).Scan(&unmarked, &noXid))
		if !unmarked || !noXid {
			t.Fatal("the local writer did not take its snapshot with marking off and no xid")
		}

		activation := async(func() error { return w.Activate(t.Context()) })
		testwait.Eventually(t, "activation to reach the transaction wait", func() bool {
			return number(t, f, `select count(*) from pg_stat_activity
				where datname = current_database() and pid <> pg_backend_pid()
				  and query like '%virtualxid = any($1)%'`) == 1
		})
		const title = "Written with the pre-activation snapshot"
		exec(t, local, `update issues set title = $1 where key = $2`, title, issue.Key)
		must(t, local.Commit(t.Context()))
		must(t, testwait.Receive(t, "activation to finish without waiting for the foreign transaction", activation))
		gate(t, f, true, true)
		requireQueue(t, f, issue.Key, title)
	})
	t.Run("an older process registers during activation", func(t *testing.T) {
		for _, during := range []string{"step two", "before step three commits"} {
			t.Run(during, func(t *testing.T) {
				f := openFixture(t, false)
				f.api(t)
				f.create(t, "A pending issue", "")
				w, _ := f.worker(t)
				var older uuid.UUID
				register := func(context.Context) error {
					older = registerOlder(t, f)
					return nil
				}
				if during == "step two" {
					w.BeforeReconcileWrite(register)
				} else {
					w.BeforeActivationFill(register)
				}
				if err := w.Activate(t.Context()); err == nil || older == uuid.Nil {
					t.Fatalf("activation did not stop for the older registration: %v", err)
				}
				gate(t, f, false, true)
				if n := number(t, f, `select count(*) from search_upkeep_state where marking or activated_at is not null`); n != 0 {
					t.Fatal("interrupted activation overwrote the older registration")
				}
				olderGone(t, f, older)
				w.BeforeReconcileWrite(nil)
				w.BeforeActivationFill(nil)
				must(t, w.Activate(t.Context()))
				gate(t, f, true, true)
				drain(t, w, f)
			})
		}
	})
	t.Run("a lost hold stops activation and its successor reconciles the old shape", func(t *testing.T) {
		f := openFixture(t, false)
		f.api(t)
		older := registerOlder(t, f)
		a, b := f.create(t, "Waiting to embed", ""), f.create(t, "Dead letter", "")
		exec(t, f.Pool, `update embeddings set dead = true, dead_model = 'test-model' where kind = 'issue' and id = $1`, b.Key)
		olderGone(t, f, older)
		w, hold := f.worker(t)
		w.BeforeReconcileWrite(func(ctx context.Context) error { return hold.Release(ctx) })
		if err := w.Activate(t.Context()); !errors.Is(err, duty.ErrHoldLost) {
			t.Fatalf("activation after hold loss: %v", err)
		}
		gate(t, f, false, true)
		if n := number(t, f, `select count(*) from embedding_queue`); n != 0 {
			t.Fatalf("the former holder committed %d queue rows", n)
		}
		w, _ = f.worker(t)
		must(t, w.Activate(t.Context()))
		drain(t, w, f)
		requireQueue(t, f, a.Key, "Waiting to embed")
		requireQueue(t, f, b.Key, "Dead letter")
		if n := number(t, f, `select count(*) from embedding_queue where id = $1 and dead and dead_model = 'test-model'`, b.Key); n != 1 {
			t.Fatal("the old shape's dead item was not reconciled")
		}
	})
	t.Run("cold start without the kept triggers preserves a queue-only item", func(t *testing.T) {
		f := openFixture(t, true)
		f.api(t)
		issue := f.create(t, "An edit before activation", "")
		want := queuedWrite(t, f, issue.Key)
		exec(t, f.Pool, `select embedding_windows_enqueue('document_block', $1, '[{"suffix":"b1","text":"Waits for a vector","covers":null}]')`, issue.PrimaryArtifactID)
		w, _ := f.worker(t)
		must(t, w.Activate(t.Context()))
		gate(t, f, true, false)
		requireAudits(t, f)
		if n := number(t, f, `select count(*) from embedding_queue where kind = 'document_block'`); n != 1 {
			t.Fatal("a queue-only window did not survive activation")
		}
		drain(t, w, f)
		requireAudits(t, f, want)
	})
	t.Run("marking off discards at most 500 owned marks at a time", func(t *testing.T) {
		f := openFixture(t, false)
		registerOlder(t, f)
		addMarks(t, f, 501)
		exec(t, f.Pool, `insert into search_upkeep_marks(source) values ('keyword')`)
		w, _ := f.worker(t)
		must(t, w.GateOff(t.Context()))
		if n := number(t, f, `select count(*) from search_upkeep_marks where source = any($1)`, upkeep.OwnSources); n != 1 {
			t.Fatalf("%d owned marks remain, want 1", n)
		}
		must(t, w.GateOff(t.Context()))
		requireNoMarkLeft(t, f)
		if n := number(t, f, `select (select count(*) from search_upkeep_marks where source = 'keyword') -
			(select count(*) from search_upkeep_counts)`); n != 1 {
			t.Fatal("discard removed a keyword mark or applied a count")
		}
	})
	t.Run("an older registration after the trigger drop logs but leaves the gate on", func(t *testing.T) {
		f := openFixture(t, true)
		w, hold := f.worker(t)
		must(t, w.Activate(t.Context()))
		must(t, hold.Release(t.Context()))
		registerOlder(t, f)
		gate(t, f, true, false)
		var output logtest.Buffer
		f.start(t, slog.New(slog.NewTextHandler(&output, nil)))
		logtest.AwaitLogged(t, &output, "the unsupported process warning",
			"an older process registered without the kept triggers")
	})
}

// The activation waits for each client transaction open when marking began, and for no backend of
// another type. Two transactions are open as it starts, and the activity its wait set reads
// (TestWorker.ReadActivityFrom) shows their two backends alone, the second relabelled an
// autovacuum worker, a backend that holds its virtual xid through the whole run of a table and
// writes no source row. The activation logs that it waits for one transaction, finishes once the
// client commits while the other transaction stays open, and logs that it waited for one.
func TestTheActivationWaitsForClientTransactionsAlone(t *testing.T) {
	f := openFixture(t, false)
	w, _ := f.worker(t)
	var output logtest.Buffer
	w.Logger = slog.New(slog.NewTextHandler(&output, nil))
	client, autovacuum := begin(t, f, pgx.ReadCommitted), begin(t, f, pgx.ReadCommitted)
	exec(t, client, `select 1`)
	exec(t, autovacuum, `select 1`)
	w.ReadActivityFrom(fmt.Sprintf(`(select pid, datname, usesysid,
			case when pid = %[2]d then 'autovacuum worker' else backend_type end as backend_type
		from pg_catalog.pg_stat_activity where pid in (%[1]d, %[2]d))`, txPID(t, client), txPID(t, autovacuum)))

	activation := async(func() error { return w.Activate(t.Context()) })
	waits := testwait.Next(t, "the activation to log its wait", output.Stream(), func(line string) bool {
		return strings.Contains(line, "activation waits for")
	})
	if !strings.HasSuffix(waits, " transactions=1") {
		t.Fatalf("the activation logged %q, want a wait for the client transaction alone", waits)
	}
	must(t, client.Commit(t.Context()))
	must(t, testwait.Receive(t, "the activation to finish beside the autovacuum worker's open transaction", activation))
	waited := testwait.Next(t, "the activation to log its wait's end", output.Stream(), func(line string) bool {
		return strings.Contains(line, "activation waited for")
	})
	if !strings.Contains(waited, " transactions=1 waited=") {
		t.Fatalf("the activation logged %q, want the end of a wait for one transaction and its span", waited)
	}
	gate(t, f, true, true)
}
