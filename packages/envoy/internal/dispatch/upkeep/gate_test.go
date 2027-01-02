package upkeep_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	osexec "os/exec"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestSearchUpkeepGate(t *testing.T) {
	t.Run("a new database is active, and an activation turns the gate on again after an offline reset", func(t *testing.T) {
		f := openFixture(t)
		gate(t, f, true)
		f.clearActivation(t)
		gate(t, f, false)
		w, _ := f.worker(t)
		must(t, w.Activate(t.Context()))
		gate(t, f, true)
	})
	t.Run("an activation keeps the writes before it and the writes beside it", func(t *testing.T) {
		f := openFixture(t)
		f.api(t)
		issue := f.create(t, "Visible to the head", "")
		before := queuedWrite(t, f, issue.Key)
		f.clearActivation(t)
		f.title(t, issue.Key, "Written while the gate is off")
		beside := queuedWrite(t, f, issue.Key)
		w, _ := f.worker(t)
		late := f.create(t, "Another existing issue", "")
		lateBefore := queuedWrite(t, f, late.Key)
		var after audit
		w.BeforeActivationFill(func(context.Context, pgx.Tx) error {
			f.title(t, late.Key, "Written while the activation counts")
			after = queuedWrite(t, f, late.Key)
			return nil
		})
		must(t, w.Activate(t.Context()))
		gate(t, f, true)
		drain(t, w, f)
		requireQueue(t, f, issue.Key, currentText(t, f, issue.Key))
		requireQueue(t, f, late.Key, currentText(t, f, late.Key))
		requireAudits(t, f, before, beside, lateBefore, after)
		requireHeadCounts(t, f)
	})
	t.Run("activation waits for a local snapshot without an xid but not a foreign writer", func(t *testing.T) {
		f := openFixture(t)
		f.api(t)
		f.clearActivation(t)
		exec(t, f.Pool, `update search_upkeep_state set marking = false where id`)
		exec(t, f.Pool, `insert into issues (key, project_key, number, title, created_by, rank)
			values ('UP-10000', 'UP', 10000, '', '{"kind":"user","id":"alice"}', 'A')`)
		w, _ := f.worker(t)
		var output logtest.Buffer
		w.Logger = slog.New(slog.NewTextHandler(&output, nil))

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
		testwait.Next(t, "the activation to log its wait", output.Stream(), func(line string) bool {
			return strings.Contains(line, "activation waits for")
		})
		exec(t, local, `update issues set title = 'Written with the pre-activation snapshot' where key = 'UP-10000'`)
		must(t, local.Commit(t.Context()))
		must(t, testwait.Receive(t, "activation to finish without waiting for the foreign transaction", activation))
		gate(t, f, true)
		requireNoMarkLeft(t, f)
		if n := number(t, f, `select count(*) from search_upkeep_issues where key = 'UP-10000' and has_text`); n != 1 {
			t.Fatalf("the activation classed the text written without a mark %d times, want once: it did not wait for its transaction", n)
		}
		requireHeadCounts(t, f)
	})
	const offlineReset = `update search_upkeep_state set holder = null, ages_filled_at = null where id`
	waiting := func(t *testing.T, f *fixture, w *upkeep.TestWorker, meanwhile func()) error {
		t.Helper()
		f.clearActivation(t)
		var output logtest.Buffer
		w.Logger = slog.New(slog.NewTextHandler(&output, nil))
		writer := begin(t, f, pgx.ReadCommitted)
		exec(t, writer, `select pg_current_xact_id()`)
		activation := async(func() error { return w.Activate(t.Context()) })
		testwait.Next(t, "the activation to log its wait", output.Stream(), func(line string) bool {
			return strings.Contains(line, "activation waits for")
		})
		meanwhile()
		must(t, writer.Commit(t.Context()))
		return testwait.Receive(t, "the activation to stop", activation)
	}
	activates := func(t *testing.T, f *fixture, w *upkeep.TestWorker) {
		t.Helper()
		gate(t, f, false)
		must(t, w.Activate(t.Context()))
		gate(t, f, true)
		drain(t, w, f)
		requireHeadCounts(t, f)
	}
	t.Run("an offline reset while an activation waits for open transactions stops it, and the next one goes through", func(t *testing.T) {
		f := openFixture(t)
		f.api(t)
		f.create(t, "A pending issue", "")
		w, _ := f.worker(t)
		err := waiting(t, f, w, func() { exec(t, f.Pool, offlineReset) })
		if !errors.Is(err, upkeep.ErrGateChanged) {
			t.Fatalf("activation beside a reset of its state: %v, want %v", err, upkeep.ErrGateChanged)
		}
		activates(t, f, w)
	})
	t.Run("a hold that is lost while an activation waits for open transactions stops it, and the successor's goes through", func(t *testing.T) {
		f := openFixture(t)
		f.api(t)
		f.create(t, "A pending issue", "")
		w, hold := f.worker(t)
		err := waiting(t, f, w, func() { must(t, hold.Release(t.Context())) })
		if !errors.Is(err, duty.ErrHoldLost) {
			t.Fatalf("activation after its hold was lost: %v, want %v", err, duty.ErrHoldLost)
		}
		w, _ = f.worker(t)
		activates(t, f, w)
	})
	t.Run("an offline reset while an activation counts stops it, and the next one goes through", func(t *testing.T) {
		f := openFixture(t)
		f.api(t)
		f.create(t, "A pending issue", "")
		f.clearActivation(t)
		w, _ := f.worker(t)
		w.BeforeActivationFill(func(context.Context, pgx.Tx) error {
			exec(t, f.Pool, offlineReset)
			return nil
		})
		sqlState(t, w.Activate(t.Context()), pgerrcode.SerializationFailure)
		w.BeforeActivationFill(nil)
		activates(t, f, w)
	})
	t.Run("a worker without its hold activates nothing, and its successor does", func(t *testing.T) {
		f := openFixture(t)
		f.clearActivation(t)
		w, hold := f.worker(t)
		must(t, hold.Release(t.Context()))
		if err := w.Activate(t.Context()); !errors.Is(err, duty.ErrHoldLost) {
			t.Fatalf("activation after hold loss: %v", err)
		}
		gate(t, f, false)
		w, _ = f.worker(t)
		must(t, w.Activate(t.Context()))
		gate(t, f, true)
	})
	t.Run("an activation keeps an item that waits in the queue alone", func(t *testing.T) {
		f := openFixture(t)
		f.api(t)
		issue := f.create(t, "An edit before activation", "")
		want := queuedWrite(t, f, issue.Key)
		exec(t, f.Pool, `select embedding_windows_enqueue('document_block', $1, '[{"suffix":"b1","text":"Waits for a vector","covers":null}]')`, issue.PrimaryArtifactID)
		f.clearActivation(t)
		w, _ := f.worker(t)
		must(t, w.Activate(t.Context()))
		gate(t, f, true)
		requireAudits(t, f)
		if n := number(t, f, `select count(*) from embedding_queue where kind = 'document_block'`); n != 1 {
			t.Fatal("a queue-only window did not survive activation")
		}
		drain(t, w, f)
		requireAudits(t, f, want)
	})
	t.Run("an older process is logged and leaves the gate on", func(t *testing.T) {
		f := openFixture(t)
		registerOlder(t, f)
		gate(t, f, true)
		var output logtest.Buffer
		f.start(t, slog.New(slog.NewTextHandler(&output, nil)))
		logtest.AwaitLogged(t, &output, "the unsupported process warning", "a process of a build from before search upkeep runs")
	})
}

func TestTheActivationWaitsForClientTransactionsAlone(t *testing.T) {
	f := openFixture(t)
	f.clearActivation(t)
	w, _ := f.worker(t)
	var output logtest.Buffer
	w.Logger = slog.New(slog.NewTextHandler(&output, nil))
	open := func(application string, locks ...func(pgx.Tx)) pgx.Tx {
		t.Helper()
		tx := begin(t, f, pgx.ReadCommitted)
		exec(t, tx, `select set_config('application_name', $1, true)`, application)
		for _, lock := range locks {
			lock(tx)
		}
		return tx
	}
	graphBuildsKey := func(tx pgx.Tx) {
		exec(t, tx, `select pg_advisory_xact_lock_shared($1)`, store.MeaningGraphBuildsKey)
	}
	lease := func(name string) func(pgx.Tx) {
		return func(tx pgx.Tx) {
			if took, err := duty.TryTransactionLease(t.Context(), tx, name); err != nil || !took {
				t.Fatalf("take the lease %s: %t, %v", name, took, err)
			}
		}
	}
	clients := []pgx.Tx{
		open("a client"),
		open(store.IndexBuildApplication),
		open(store.EarlierGraphBuildApplication),
		open("a client with the graph builds' key", graphBuildsKey),
		open(store.SearchIndexStepApplicationName),
		open(store.SearchIndexWriteOutApplicationName),
	}
	autovacuum := open("an autovacuum worker")
	open(store.IndexBuildApplication, graphBuildsKey)
	open(store.EarlierGraphBuildApplication, graphBuildsKey)
	open(store.SearchIndexStepApplicationName, lease("search-index-compaction"))
	open(store.SearchIndexWriteOutApplicationName, lease("search-index-write-out"))
	treatAsAutovacuum(t, w, autovacuum)

	activation := async(func() error { return w.Activate(t.Context()) })
	waits := testwait.Next(t, "the activation to log its wait", output.Stream(), func(line string) bool {
		return strings.Contains(line, "activation waits for")
	})
	if !strings.HasSuffix(waits, fmt.Sprintf(" transactions=%d", len(clients))) {
		t.Fatalf("the activation logged %q, want a wait for the %d client transactions that may write a row alone", waits, len(clients))
	}
	for _, client := range clients {
		must(t, client.Commit(t.Context()))
	}
	must(t, testwait.Receive(t, "the activation to finish beside the open transactions of an autovacuum worker, a graph build, a compaction step and a write-out", activation))
	waited := testwait.Next(t, "the activation to log its wait's end", output.Stream(), func(line string) bool {
		return strings.Contains(line, "activation waited for")
	})
	if !strings.Contains(waited, fmt.Sprintf(" transactions=%d waited=", len(clients))) {
		t.Fatalf("the activation logged %q, want the end of a wait for %d transactions and its span", waited, len(clients))
	}
	gate(t, f, true)
}

const oldRegister = `insert into server_processes (instance, commit, owner_lock_protocol) values ($1, 'earlier', 1)`

func registerOlder(t *testing.T, f *fixture) uuid.UUID {
	t.Helper()
	id := uuid.New()
	exec(t, f.Pool, oldRegister, id)
	return id
}

func addMarks(t *testing.T, f *fixture, n int) {
	t.Helper()
	exec(t, f.Pool, `insert into search_upkeep_marks(source, kind, items) select 'count', 'result', 1 from generate_series(1, $1)`, n)
}

func TestMarksThatWaitWhileTheGateIsOffAreAppliedOnceItIsOn(t *testing.T) {
	f := openCoverageFixture(t)
	f.api(t)
	issue := f.create(t, "Title before the offline reset", "")
	registerOlder(t, f)
	f.clearActivation(t)
	for i := range 30 {
		f.title(t, issue.Key, fmt.Sprintf("Title while the gate is off %d", i))
	}
	if n := number(t, f, ownMarks, upkeep.OwnSources); n == 0 {
		t.Fatal("no mark waits while the gate is off, so the test shows nothing")
	}
	f.start(t, nil)
	for i := range 30 {
		f.title(t, issue.Key, fmt.Sprintf("Title beside the activation %d", i))
	}
	testwait.Eventually(t, "the holder to turn the gate on and apply every mark", func() bool {
		g, err := upkeep.ReadGate(f.reading, f.Pool)
		must(t, err)
		return g.On && number(t, f, ownMarks, upkeep.OwnSources) == 0
	})
	requireQueue(t, f, issue.Key, currentText(t, f, issue.Key))
	requireHeadCounts(t, f)
	requireItemState(t, f, nil)
	requireCoverageRoutes(t, f, "")
}

func TestAKeywordMarkSurvivesEveryDeleteOfThisIssue(t *testing.T) {
	f := openCoverageFixture(t)
	f.api(t)
	f.clearActivation(t)
	w, _ := f.worker(t)
	exec(t, f.Pool, `insert into search_upkeep_marks (source, key) values ('keyword', 'sentinel')`)
	check := func(after string) {
		t.Helper()
		if n := number(t, f, `select count(*) from search_upkeep_marks where source = 'keyword' and key = 'sentinel'`); n != 1 {
			t.Fatalf("%s left %d keyword marks, want 1", after, n)
		}
	}
	addMarks(t, f, 1)
	must(t, w.Activate(t.Context()))
	requireNoMarkLeft(t, f)
	check("the activation")
	f.create(t, "Worker batch", "")
	drain(t, w, f)
	check("the worker's batch")
	requireItemState(t, f, nil)
	requireHeadCounts(t, f)
	requireCoverageRoutes(t, f, "")

	bin := cmdtest.BuildCommand(t, cmdtest.Command{Name: "dispatch-seed", Dir: "../../../cmd/dispatch-seed", Flags: []string{"-p=1"}})
	seeded := openFixture(t)
	exec(t, seeded.Pool, `insert into search_upkeep_marks (source, key) values ('keyword', 'sentinel')`)
	cmd := osexec.CommandContext(t.Context(), bin, "--no-migrate", "--scale", "0.0002", "--database-url", seeded.Pool.Config().ConnString())
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("run dispatch-seed: %v\n%s", err, output)
	}
	f = seeded
	requireNoMarkLeft(t, f)
	check("dispatch-seed")
}

func TestTheWorkersReleaseBoundIsTwoSecondsUnlessShorter(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		timeout time.Duration
		want    time.Duration
	}{
		{name: "zero", timeout: 0, want: 2 * time.Second},
		{name: "above two seconds", timeout: 5 * time.Second, want: 2 * time.Second},
		{name: "below two seconds", timeout: 90 * time.Millisecond, want: 90 * time.Millisecond},
	} {
		if got := upkeep.ReleaseBound(upkeep.Config{ReleaseTimeout: row.timeout}); got != row.want {
			t.Errorf("%s: the release bound of Config{ReleaseTimeout: %v} is %v, want %v", row.name, row.timeout, got, row.want)
		}
	}
}
