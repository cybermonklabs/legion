package upkeep_test

import (
	"context"
	_ "embed"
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
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheMigrationStartsWithTheGateOffWhereAnOlderProcessIsRegistered(t *testing.T) {
	const beforeUpkeepMigrations = 20261224025203
	db, err := store.Open(t.Context(), storetest.Empty(t))
	must(t, err)
	t.Cleanup(db.Pool.Close)
	must(t, db.MigrateThrough(t.Context(), beforeUpkeepMigrations))
	f := &fixture{Store: db}
	older := registerOlder(t, f)
	must(t, db.MigrateThrough(t.Context(), beforeUpkeepSwitch))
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
}

func TestSearchUpkeepGate(t *testing.T) {
	t.Run("all live processes support upkeep and the state is activated", func(t *testing.T) {
		f := openFixture(t, false)
		registration, err := processes.Register(t.Context(), f.Pool, processes.Instance{SigningKeys: []string{"key"}}, nil)
		must(t, err)
		t.Cleanup(func() { _ = registration.Deregister(context.Background()) })
		w, _ := f.worker(t)
		must(t, w.Activate(t.Context()))
		gate(t, f, true, false)
	})
	t.Run("an older registration turns marking off in its transaction", func(t *testing.T) {
		f := openBeforeUpkeepSwitch(t)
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
		f := openBeforeUpkeepSwitch(t)
		registerOlder(t, f)
		exec(t, f.Pool, `update search_upkeep_state set activated_at = now() where id`)
		gate(t, f, false, true)
	})
	t.Run("an older process still live keeps the first activation from starting", func(t *testing.T) {
		f := openFixture(t, false)
		registerOlder(t, f)
		exec(t, f.Pool, `update search_upkeep_state set older_seen_at = now() - interval '151 seconds' where id`)
		w, _ := f.worker(t)
		if err := w.Activate(t.Context()); err == nil {
			t.Fatal("activation beside a live older process succeeded")
		}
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
		issue := f.create(t, "Visible to the head", "")
		before := queuedWrite(t, f, issue.Key)
		older := registerOlder(t, f)
		f.title(t, issue.Key, "Written while marking is off")
		olderGone(t, f, older)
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
		older := registerOlder(t, f)
		exec(t, f.Pool, `insert into issues (key, project_key, number, title, created_by, rank)
			values ('UP-10000', 'UP', 10000, '', '{"kind":"user","id":"alice"}', 'A')`)
		olderGone(t, f, older)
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
					w.BeforeWindowsDrop(register)
				} else {
					w.BeforeActivationFill(func(ctx context.Context, _ pgx.Tx) error { return register(ctx) })
				}
				if err := w.Activate(t.Context()); err == nil || older == uuid.Nil {
					t.Fatalf("activation did not stop for the older registration: %v", err)
				}
				gate(t, f, false, true)
				if n := number(t, f, `select count(*) from search_upkeep_state where marking or activated_at is not null`); n != 0 {
					t.Fatal("interrupted activation overwrote the older registration")
				}
				olderGone(t, f, older)
				w.BeforeWindowsDrop(nil)
				w.BeforeActivationFill(nil)
				must(t, w.Activate(t.Context()))
				gate(t, f, true, false)
				drain(t, w, f)
			})
		}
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
	for _, dropped := range []bool{false, true} {
		t.Run(fmt.Sprintf("an older registration after the switch logs but leaves the gate on, dropped=%t", dropped), func(t *testing.T) {
			f := openFixture(t, dropped)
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
	stepLease := func(tx pgx.Tx) {
		if took, err := duty.TryTransactionLease(t.Context(), tx, "search-index-compaction"); err != nil || !took {
			t.Fatalf("take the lease of the compaction steps: %t, %v", took, err)
		}
	}
	clients := []pgx.Tx{
		open("a client"),
		open(store.MaintenanceIndexBuildApplication),
		open("a client with the graph builds' key", graphBuildsKey),
		open(store.SearchIndexStepApplicationName),
	}
	autovacuum := open("an autovacuum worker")
	open(store.MaintenanceIndexBuildApplication, graphBuildsKey)
	open(store.SearchIndexStepApplicationName, stepLease)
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
	must(t, testwait.Receive(t, "the activation to finish beside the open transactions of an autovacuum worker, a graph build and a compaction step", activation))
	waited := testwait.Next(t, "the activation to log its wait's end", output.Stream(), func(line string) bool {
		return strings.Contains(line, "activation waited for")
	})
	if !strings.Contains(waited, fmt.Sprintf(" transactions=%d waited=", len(clients))) {
		t.Fatalf("the activation logged %q, want the end of a wait for %d transactions and its span", waited, len(clients))
	}
	gate(t, f, true, false)
}

const oldRegister = `insert into server_processes (instance, commit, owner_lock_protocol) values ($1, 'earlier', 1)`

func registerOlder(t *testing.T, f *fixture) uuid.UUID {
	t.Helper()
	id := uuid.New()
	exec(t, f.Pool, oldRegister, id)
	return id
}

func olderGone(t *testing.T, f *fixture, id uuid.UUID) {
	t.Helper()
	exec(t, f.Pool, `delete from server_processes where instance = $1`, id)
	exec(t, f.Pool, `update search_upkeep_state set older_seen_at = now() - interval '151 seconds' where id`)
}

func addMarks(t *testing.T, f *fixture, n int) {
	t.Helper()
	exec(t, f.Pool, `insert into search_upkeep_marks(source, kind, items) select 'count', 'result', 1 from generate_series(1, $1)`, n)
}

//go:embed testdata/release_before_admit.sql
var releaseBeforeAdmit string

func TestTheRegistrationTriggerReadsTheRowOfItsOwnStatement(t *testing.T) {
	activated := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	t.Run("active before the switch", func(t *testing.T) {
		registrationTriggerReadsItsOwnRow(t, openBeforeUpkeepSwitch(t), &activated, false)
	})
	t.Run("not yet active", func(t *testing.T) {
		registrationTriggerReadsItsOwnRow(t, openFixture(t, false), nil, false)
	})
	t.Run("switched", func(t *testing.T) {
		registrationTriggerReadsItsOwnRow(t, openFixture(t, false), &activated, true)
	})
}

func registrationTriggerReadsItsOwnRow(t *testing.T, f *fixture, activated *time.Time, switched bool) {
	t.Helper()
	turnOn := func() {
		t.Helper()
		exec(t, f.Pool, `update search_upkeep_state set marking = true, activated_at = $1 where id`, activated)
	}
	state := func(q store.Queryer) (bool, *time.Time) {
		t.Helper()
		var marking bool
		var activatedAt *time.Time
		must(t, q.QueryRow(t.Context(), `select marking, activated_at from search_upkeep_state where id`).Scan(&marking, &activatedAt))
		return marking, activatedAt
	}
	requireOn := func(what string, q store.Queryer) {
		t.Helper()
		marking, at := state(q)
		if !marking || (at == nil) != (activated == nil) || at != nil && !at.Equal(*activated) {
			t.Errorf("%s: marking %t, activated_at %v; want marking on and activated_at %v as it was", what, marking, at, activated)
		}
	}
	requireOffUnlessSwitched := func(what string, q store.Queryer) {
		t.Helper()
		if switched {
			requireOn(what, q)
			return
		}
		if marking, at := state(q); marking || at != nil {
			t.Errorf("%s: marking %t, activated_at %v; want marking off and no activation", what, marking, at)
		}
	}

	turnOn()
	registration, err := processes.Register(t.Context(), f.Pool, processes.Instance{SigningKeys: []string{"key"}}, nil)
	must(t, err)
	t.Cleanup(func() { _ = registration.Deregister(context.Background()) })
	requireOn("(a) this build's registration", f.Pool)

	turnOn()
	earlier := uuid.NewString()
	admitEarlier := func(db executer) {
		t.Helper()
		exec(t, db, releaseBeforeAdmit, earlier, "release-before", "build-release-before", []string{"key"}, 1, 1, "", false,
			store.OwnerLockProtocol, processes.LegionStateIntake, processes.KeywordSpecVectors)
	}
	tx := begin(t, f, pgx.ReadCommitted)
	admitEarlier(tx)
	requireOffUnlessSwitched("(b) the release before's registration, read in its transaction", tx)
	must(t, tx.Commit(t.Context()))

	turnOn()
	exec(t, f.Pool, `update server_processes set heartbeat_at = now() where instance = $1`, earlier)
	requireOn("(c) a heartbeat of the release before's process", f.Pool)
	exec(t, f.Pool, `update server_processes set heartbeat_at = now() - interval '1 hour' where instance = $1`, earlier)
	admitEarlier(f.Pool)
	requireOn("(c) the release before's renewal of its lapsed row", f.Pool)

	turnOn()
	mine := uuid.NewString()
	tx = begin(t, f, pgx.ReadCommitted)
	exec(t, tx, `insert into server_processes (instance, signing_keys, owner_lock_protocol, legion_state_intake) values ($1, '{key}', $2, $3)`,
		mine, store.OwnerLockProtocol, processes.LegionStateIntake)
	exec(t, tx, `insert into server_process_search_upkeep (instance) values ($1)`, mine)
	requireOffUnlessSwitched("(d) this build's two rows in two statements, the process row first", tx)
}

func TestMarksDoNotPileUpWhileTheGateIsOff(t *testing.T) {
	marksDoNotPileUpBesideAnOlderProcess(t, openBeforeUpkeepSwitch(t), true)
}

func TestMarksDoNotPileUpBesideAnOlderProcessOnceSwitched(t *testing.T) {
	marksDoNotPileUpBesideAnOlderProcess(t, openFixture(t, false), false)
}

func TestMarksDoNotPileUpBesideAnOlderProcessWithoutTheKeptTriggers(t *testing.T) {
	marksDoNotPileUpBesideAnOlderProcess(t, openFixture(t, true), false)
}

func marksDoNotPileUpBesideAnOlderProcess(t *testing.T, f *fixture, closes bool) {
	t.Helper()
	f.Store = storetest.WithCoverageClock(t, f.Store)
	f.api(t)
	w, hold := f.worker(t)
	must(t, w.Activate(t.Context()))
	issue := f.create(t, "Title before the older process", "")
	drain(t, w, f)
	requireItemState(t, f, nil)
	requireHeadCounts(t, f)
	requireCoverageRoutes(t, f, "")
	must(t, hold.Release(t.Context()))
	const held = "Title whose write was in flight at registration"
	barrier := holdTitle(t, f, held, false)
	write := f.asyncRequest(t, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"title": held})
	storetest.WaitForLockWaiters(t, barrier, 1)
	older := registerOlder(t, f)
	f.start(t, nil)
	must(t, barrier.Rollback(t.Context()))
	answered(t, testwait.Receive(t, "the in-flight title to commit", write), http.StatusOK)
	testwait.WithinPolling(t, 2*time.Second, 20*time.Millisecond, "the holder to discard or apply the in-flight write's marks", func() bool {
		return number(t, f, `select count(*) from search_upkeep_marks where source = any($1)`, upkeep.OwnSources) == 0
	})
	before := number(t, f, `select count(*) from search_upkeep_enqueues`)
	exec(t, f.Pool, `update server_processes set heartbeat_at = now() where instance = $1`, older)
	for i := range 60 {
		f.title(t, issue.Key, fmt.Sprintf("Title beside the older process %d", i))
	}
	if !closes {
		testwait.Until(t, "the holder to apply the writes it saw no closed gate for", func() (int, bool) {
			n := number(t, f, ownMarks, upkeep.OwnSources)
			return n, n == 0
		})
	}
	requireNoMarkLeft(t, f)
	if closes {
		exec(t, f.Pool, `insert into search_upkeep_marks (source, key) values ('issue_text', $1)`, issue.Key)
		testwait.Eventually(t, "the holder to make a pass after the writes and discard a mark", func() bool {
			return number(t, f, ownMarks, upkeep.OwnSources) == 0
		})
	}
	wrote := number(t, f, `select count(*) from search_upkeep_enqueues`)
	if closes && wrote != before {
		t.Fatalf("the worker applied %d records while the gate was off", wrote-before)
	}
	if !closes && wrote == before {
		t.Fatal("the holder applied none of the writes, as if the release before's process had closed the gate")
	}
	olderGone(t, f, older)
	testwait.Eventually(t, "the gate to be on once the older process is gone", func() bool {
		g, err := upkeep.ReadGate(t.Context(), f.Pool)
		must(t, err)
		return g.On
	})
	if closes {
		must(t, embedqueue.Cover(t.Context(), f.embedding(t, embed.NewDev())))
	}
	requireQueue(t, f, issue.Key, currentText(t, f, issue.Key))
	testwait.Eventually(t, "no marks left with the gate on", func() bool {
		return number(t, f, `select count(*) from search_upkeep_marks where source = any($1)`, upkeep.OwnSources) == 0
	})
	requireNoMarkLeft(t, f)
	requireHeadCounts(t, f)
	for _, path := range coveragePaths {
		data := f.request(t, http.MethodGet, path, nil, http.StatusOK)
		var got model.SearchCoverage
		must(t, json.Unmarshal(data, &got))
		if got.Kinds.Issue.Items != 1 || got.Kinds.Issue.Lacking != 1 {
			t.Fatalf("%s: issue counts = %+v, want one lacking issue", path, got.Kinds.Issue)
		}
	}
	requireItemState(t, f, nil)
	requireCoverageRoutes(t, f, "")
}

// A synthetic count mark stands in for a real write's marks only where GateOff discards it, since a
// batch would apply it and break the counts. The two dispatch-seed runs are in tests of their own so
// that they fall in different shards.
func TestAKeywordMarkSurvivesEveryDeleteOfThisIssue(t *testing.T) {
	keywordMarkSurvivesEveryDelete(t, openFixture(t, false), false)
	keywordMarkSurvivesTheSeed(t, openFixture(t, false))
}

func TestAKeywordMarkSurvivesEveryDeleteOfThisIssueWithoutTheKeptTriggers(t *testing.T) {
	keywordMarkSurvivesEveryDelete(t, openFixture(t, true), false)
	keywordMarkSurvivesTheSeed(t, openFixture(t, true))
}

func TestAKeywordMarkSurvivesEveryDeleteOfThisIssueBeforeTheSwitch(t *testing.T) {
	t.Parallel()
	keywordMarkSurvivesEveryDelete(t, openBeforeUpkeepSwitch(t), true)
}

func keywordMarkSurvivesEveryDelete(t *testing.T, f *fixture, closes bool) {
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
	if closes {
		addMarks(t, f, 1)
	}
	older := registerOlder(t, f)
	if !closes {
		f.title(t, issue.Key, "Written beside the release before's process")
	}
	must(t, w.GateOff(t.Context()))
	if left := number(t, f, ownMarks, upkeep.OwnSources); closes != (left == 0) {
		t.Fatalf("GateOff beside the release before's process left %d own marks; want them kept %t", left, !closes)
	}
	check()
	g, err := upkeep.ReadGate(t.Context(), f.Pool)
	must(t, err)
	if g.On == closes {
		t.Fatalf("after GateOff beside the release before's process the gate is on %t; want %t", g.On, !closes)
	}
	olderGone(t, f, older)
	if closes {
		requireHeadCounts(t, f)
		must(t, w.Activate(t.Context()))
	}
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
