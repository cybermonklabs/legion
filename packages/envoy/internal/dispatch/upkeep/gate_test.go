package upkeep_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	osexec "os/exec"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestSearchUpkeepGate(t *testing.T) {
	t.Run("a registration that states no search upkeep leaves the gate on", func(t *testing.T) {
		f := openBeforeUpkeepSwitch(t)
		w, _ := f.worker(t)
		must(t, w.Activate(t.Context()))
		gate(t, f, true, true)
		exec(t, f.Pool, `insert into server_processes (instance, commit, owner_lock_protocol, schema_version) values ($1, 'later', 1, 25)`, uuid.New())
		gate(t, f, true, true)
		if n := number(t, f, `select count(*) from search_upkeep_state where marking and activated_at is not null`); n != 1 {
			t.Fatal("the registration turned marking off")
		}
	})
	t.Run("an activation runs all three steps", func(t *testing.T) {
		f := openFixture(t, false)
		f.api(t)
		issue := f.create(t, "Visible to the head", "")
		before := queuedWrite(t, f, issue.Key)
		markingOff(t, f)
		f.title(t, issue.Key, "Written while marking is off")
		w, _ := f.worker(t)
		late := f.create(t, "Another existing issue", "")
		var after audit
		w.BeforeActivationFill(func(context.Context, pgx.Tx) error {
			f.title(t, late.Key, "Written between steps one and three")
			after = queuedWrite(t, f, late.Key)
			return nil
		})
		must(t, w.Activate(t.Context()))
		gate(t, f, true, false)
		drain(t, w, f)
		last := currentText(t, f, issue.Key)
		requireQueue(t, f, issue.Key, last)
		requireQueue(t, f, late.Key, currentText(t, f, late.Key))
		requireAudits(t, f, before, audit{key: issue.Key, hash: hash(last), outcome: "repair"}, after)
	})
	t.Run("activation waits for a local snapshot without an xid but not a foreign writer", func(t *testing.T) {
		f := openFixture(t, false)
		f.api(t)
		markingOff(t, f)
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
		gate(t, f, true, false)
		requireNoMarkLeft(t, f)
		if n := number(t, f, `select count(*) from search_upkeep_issues where key = 'UP-10000' and has_text`); n != 1 {
			t.Fatalf("the activation classed the text written without a mark %d times, want once: it did not wait for its transaction", n)
		}
		requireHeadCounts(t, f)
	})
	t.Run("a lost hold stops activation and its successor starts it over", func(t *testing.T) {
		f := openFixture(t, false)
		f.api(t)
		window := queueRemovedWindow(t, f, f.create(t, "The owner of a removed window", "").PrimaryArtifactID)
		w, hold := f.worker(t)
		w.BeforeWindowsDrop(func(ctx context.Context) error { return hold.Release(ctx) })
		if err := w.Activate(t.Context()); !errors.Is(err, duty.ErrHoldLost) {
			t.Fatalf("activation after hold loss: %v", err)
		}
		gate(t, f, false, true)
		const queued = `select count(*) from embedding_queue where kind = 'document_block' and id = $1`
		if n := number(t, f, queued, window); n != 1 {
			t.Fatalf("the queue holds %d rows of the removed window after the former holder stopped, want its 1: the holder committed its drop", n)
		}
		w, _ = f.worker(t)
		must(t, w.Activate(t.Context()))
		gate(t, f, true, false)
		if n := number(t, f, queued, window); n != 0 {
			t.Fatalf("the successor's activation left %d rows of the removed window, want none", n)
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
		markingOff(t, f)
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
}

func TestTheActivationWaitsForClientTransactionsAlone(t *testing.T) {
	f := openFixture(t, false)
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
	gate(t, f, true, false)
}

func addMarks(t *testing.T, f *fixture, n int) {
	t.Helper()
	exec(t, f.Pool, `insert into search_upkeep_marks(source, kind, items) select 'count', 'result', 1 from generate_series(1, $1)`, n)
}

func TestTheHolderAppliesTheMarksOfEveryWrite(t *testing.T) {
	theHolderAppliesTheMarksOfEveryWrite(t, openFixture(t, false))
}

func TestTheHolderAppliesTheMarksOfEveryWriteWithoutTheKeptTriggers(t *testing.T) {
	theHolderAppliesTheMarksOfEveryWrite(t, openFixture(t, true))
}

func theHolderAppliesTheMarksOfEveryWrite(t *testing.T, f *fixture) {
	t.Helper()
	f.Store = storetest.WithCoverageClock(t, f.Store)
	f.api(t)
	w, hold := f.worker(t)
	must(t, w.Activate(t.Context()))
	issue := f.create(t, "Title before the worker starts", "")
	drain(t, w, f)
	requireItemState(t, f, nil)
	requireHeadCounts(t, f)
	requireCoverageRoutes(t, f, "")
	must(t, hold.Release(t.Context()))
	const held = "Title whose write was in flight when the worker started"
	barrier := holdTitle(t, f, held, false)
	write := f.asyncRequest(t, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"title": held})
	storetest.WaitForLockWaiters(t, barrier, 1)
	f.start(t, nil)
	must(t, barrier.Rollback(t.Context()))
	answered(t, testwait.Receive(t, "the in-flight title to commit", write), http.StatusOK)
	testwait.WithinPolling(t, 2*time.Second, 20*time.Millisecond, "the holder to apply the in-flight write's marks", func() bool {
		return number(t, f, `select count(*) from search_upkeep_marks where source = any($1)`, upkeep.OwnSources) == 0
	})
	before := number(t, f, `select count(*) from enqueues`)
	for i := range 60 {
		f.title(t, issue.Key, fmt.Sprintf("Title beside the worker %d", i))
	}
	testwait.Until(t, "the holder to apply the writes", func() (int, bool) {
		n := number(t, f, ownMarks, upkeep.OwnSources)
		return n, n == 0
	})
	requireNoMarkLeft(t, f)
	if number(t, f, `select count(*) from enqueues`) == before {
		t.Fatal("the holder applied none of the writes")
	}
	requireQueue(t, f, issue.Key, currentText(t, f, issue.Key))
	requireHeadCounts(t, f)
	data := f.request(t, http.MethodGet, coveragePath, nil, http.StatusOK)
	var got model.SearchCoverage
	must(t, json.Unmarshal(data, &got))
	if got.Kinds.Issue.Items != 1 || got.Kinds.Issue.Lacking != 1 {
		t.Fatalf("%s: issue counts = %+v, want one lacking issue", coveragePath, got.Kinds.Issue)
	}
	requireItemState(t, f, nil)
	requireCoverageRoutes(t, f, "")
}

// A synthetic count mark stands in for a real write's marks only where GateOff discards it, since a
// batch would apply it and break the counts. The two dispatch-seed runs are in tests of their own so
// that they fall in different shards.
func TestAKeywordMarkSurvivesEveryDeleteOfThisIssue(t *testing.T) {
	keywordMarkSurvivesEveryDelete(t, openFixture(t, false))
	keywordMarkSurvivesTheSeed(t, openFixture(t, false))
}

func TestAKeywordMarkSurvivesEveryDeleteOfThisIssueWithoutTheKeptTriggers(t *testing.T) {
	keywordMarkSurvivesEveryDelete(t, openFixture(t, true))
	keywordMarkSurvivesTheSeed(t, openFixture(t, true))
}

func keywordMarkSurvivesEveryDelete(t *testing.T, f *fixture) {
	t.Helper()
	f.Store = storetest.WithCoverageClock(t, f.Store)
	f.api(t)
	w, _ := f.worker(t)
	exec(t, f.Pool, `insert into search_upkeep_marks(source) values ('keyword')`)
	check := func() {
		t.Helper()
		if n := number(t, f, `select count(*) from search_upkeep_marks where source = 'keyword'`); n != 1 {
			t.Fatalf("%d keyword marks, want 1", n)
		}
	}
	addMarks(t, f, 1)
	must(t, w.Activate(t.Context()))
	requireNoMarkLeft(t, f)
	check()
	issue := f.create(t, "Worker batch", "")
	drain(t, w, f)
	check()
	requireItemState(t, f, nil)
	requireHeadCounts(t, f)
	requireCoverageRoutes(t, f, "")
	f.title(t, issue.Key, "Written while the gate is on")
	must(t, w.GateOff(t.Context()))
	if number(t, f, ownMarks, upkeep.OwnSources) == 0 {
		t.Fatal("GateOff deleted the marks of a write while the gate was on")
	}
	check()
	drain(t, w, f)
	check()
	requireItemState(t, f, nil)
	requireHeadCounts(t, f)
	requireCoverageRoutes(t, f, "")
	requireNoMarkLeft(t, f)
}

func keywordMarkSurvivesTheSeed(t *testing.T, f *fixture) {
	t.Helper()
	exec(t, f.Pool, `insert into search_upkeep_marks (source, key) values ('keyword', 'seed sentinel')`)
	bin := cmdtest.BuildCommand(t, cmdtest.Command{Name: "dispatch-seed", Dir: "../../../cmd/dispatch-seed", Flags: []string{"-p=1"}})
	cmd := osexec.CommandContext(t.Context(), bin, "--no-migrate", "--scale", "0.0002", "--database-url", f.Pool.Config().ConnString())
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("run dispatch-seed: %v\n%s", err, output)
	}
	requireNoMarkLeft(t, f)
	if n := number(t, f, `select count(*) from search_upkeep_marks where source='keyword' and key='seed sentinel'`); n != 1 {
		t.Fatalf("dispatch-seed left %d keyword sentinel marks, want 1", n)
	}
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
