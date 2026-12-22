//go:build !race

package docs

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/xidwindowtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The document service's own write transactions under xidwindowtest's xid rig (INFRA-636, plan test
// T1): settlement's version write, the edit-notice sweep and the task-progress reconciliation run
// no HTTP route, so these tests run them directly under a marked context (xidwindowtest.MarkXid) on
// documents the size of the load harness's large specs, and judge each transaction as the API's
// xid window tests judge a route's.
//
// Two background transactions of the plan's scope have no test here. The block-index backfill's
// owed arms (ReconcileBlockIndex) keep D6 at base on this fixture - their largest gap is about
// 3 ms and their gaps a fraction of their statements, even with hundreds of references - so a
// test of them could not be red now; the tick's window arm, which writes in transactions of its
// own, is judged below. RestoreDecidedWordings does no document work under its xid (only the
// reconciliation of its asks' own references on short questions, planAskReferences), and
// reaching it needs the reworded state an earlier release leaves.
//
// This file and anchor_blocks_xid_window_test.go build without the race detector (`//go:build
// !race`), as the API's and delivery's window tests do. Under it the rig judges no gap
// (xidwindowtest.XidJudgesGaps) and the shape is the same rule in either build, so a race run of
// these tests proved nothing the plain run does not: docs_alone_test (BUILD.bazel) runs them alone
// on its runner, judging shape and gaps both.

// xidService is a document service on a traced pool of a fresh database, settling after an hour so
// only the settlement a test runs itself settles.
func xidService(t *testing.T) (*Service, *store.Store, *xidwindowtest.XidTracer) {
	t.Helper()
	return xidServiceOn(t, storetest.Open(t))
}

// xidServiceOn is xidService on a traced pool of database, a database of the test's own (a clone
// storetest made for it).
func xidServiceOn(t *testing.T, database *store.Store) (*Service, *store.Store, *xidwindowtest.XidTracer) {
	t.Helper()
	tracer := xidwindowtest.NewXidTracer()
	traced := &store.Store{Pool: storetest.Traced(t, database.Pool, tracer, nil)}
	service := New(xidDeps(traced))
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		if err := service.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	return service, traced, tracer
}

// xidDeps is what xidService builds its document service on database from, settling after an
// hour.
func xidDeps(database *store.Store) Deps {
	return Deps{
		Store:    database,
		Events:   events.NewBroker(),
		Identity: headerIdentity(database),
		Origins:  testOrigins,
		Settle:   time.Hour,
	}
}

// The rig is not vacuous: a transaction whose statements run back to back after its first write
// keeps D6 even when it spent long in Go before that write, since a transaction holds no xid until
// a statement gives it one. A run that judges no gap holds the window's shape here and says so
// (AssertXidWindows).
//
//nolint:paralleltest // it measures with the xid window rig (XidTracer.Measure), which sets the whole process's GOMAXPROCS and collector for its operation and fails a test that called t.Parallel (requireMeasuredAlone).
func TestXidWindowRigPassesBackToBackStatementsAfterTheFirstWrite(t *testing.T) {
	_, database, tracer := xidService(t)
	report := tracer.Measure(t, database.Pool, func() {
		runRigTransaction(t, database, 0)
	})
	xidwindowtest.AssertXidWindows(t, report, xidRigWindow)
	if len(report.Windows) != 1 {
		t.Fatalf("windows = %d, want the one transaction", len(report.Windows))
	}
	window := report.Windows[0]
	if !strings.Contains(window.Statements[0].SQL, "insert into projects") {
		t.Fatalf("the window starts at %q, want the insert that gave the transaction its xid:\n%s", window.Statements[0].SQL, window.Detail())
	}
	t.Logf("%s\n%s", window.Summary(), window.Detail())
}

// xidRigWindow is the rig transaction's window: its insert, its two reads and its COMMIT.
var xidRigWindow = xidwindowtest.XidWindowOf(4, "the rig transaction's insert, its two reads and its COMMIT")

// rigInjectedGap is the statement-free gap the deliberate-fault self-tests put inside the window
// (xidwindowtest.XidFaultGap), four times the bound for a window whose statements are as short as
// this transaction's. A sleep cannot run shorter than it asks for, so it is also the floor that
// bound must stay under: were XidMaxGap ever raised to it, these self-tests would report no
// violation and would say so.
const rigInjectedGap = xidwindowtest.XidFaultGap

// The rig's own work on a statement - classifying its text, reading whether it wrote - is done
// inside the statement, between its Start and its End, and none of it in the gaps around it
// (xidwindowtest's XidTracer.begin and XidTracer.end). The statement here carries a comment long
// enough that that work takes many times the bound of CPU: its text lowered to classify it, and
// the two expressions that read whether a statement wrote run over it. Put back in a gap, as
// before this rule, that CPU is the gap's and the window breaks D6; inside the statement, the
// window keeps it. The test first holds that the work did take that long, so a machine that ran it
// in no time cannot pass for one that kept it out of the gaps.
//
//nolint:paralleltest // it measures a window's statement-free gaps in CPU time on this machine, which other tests' work on the same cores would stretch.
func TestXidWindowRigKeepsItsOwnWorkOutOfTheGaps(t *testing.T) {
	xidwindowtest.RequireXidGapJudgment(t)
	_, database, tracer := xidService(t)
	long := "SELECT 1 /* " + strings.Repeat("Rig Work ", 1<<19) + "*/"
	report := tracer.Measure(t, database.Pool, func() {
		ctx := xidwindowtest.MarkXid(context.Background())
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the transaction: %v", err)
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, "select pg_current_xact_id()"); err != nil {
			t.Fatalf("take a transaction id: %v", err)
		}
		if _, err := tx.Exec(ctx, long); err != nil {
			t.Fatalf("run the long statement: %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit the transaction: %v", err)
		}
	})
	if len(report.Problems) > 0 || len(report.Windows) != 1 {
		t.Fatalf("the rig judged %d windows with problems %v, want the one transaction", len(report.Windows), report.Problems)
	}
	window := report.Windows[0]
	if len(window.Statements) != 3 {
		t.Fatalf("the window holds %d statements, want the forced xid, the long statement and the commit:\n%s", len(window.Statements), window.Detail())
	}
	ran := window.Statements[1].Ran()
	if ran <= 4*xidwindowtest.XidMaxGap {
		t.Fatalf("the long statement's thread ran %s of CPU with the rig's work on it, not past %s: the rig's work was too quick to tell where it fell\n%s",
			xidwindowtest.XidMillis(ran), xidwindowtest.XidMillis(4*xidwindowtest.XidMaxGap), window.Detail())
	}
	if err := report.Err(); err != nil {
		t.Fatalf("the rig's own work on a long statement broke D6, so it ran in a gap:\n%v", err)
	}
	t.Logf("%s\n%s", window.Summary(), window.Detail())
}

// The rig sees a gap inside the window: the same transaction with Go work between its write and
// its commit breaks D6, and the report names the statement the gap follows. The gap is four
// times the bound and is spent in Go, so this test is a reading of the bound alone.
//
//nolint:paralleltest // it measures with the xid window rig (XidTracer.Measure), which sets the whole process's GOMAXPROCS and collector for its operation and fails a test that called t.Parallel (requireMeasuredAlone).
func TestXidWindowRigCatchesAGapAfterTheFirstWrite(t *testing.T) {
	xidwindowtest.RequireXidGapJudgment(t)
	_, database, tracer := xidService(t)
	report := tracer.Measure(t, database.Pool, func() {
		runRigTransaction(t, database, rigInjectedGap)
	})
	err := report.Err()
	if err == nil || len(report.Problems) > 0 || !strings.Contains(err.Error(), "XID WINDOW VIOLATION") ||
		!strings.Contains(err.Error(), "follows statement 0: insert into projects") {
		t.Fatalf("a %s gap after the write: verdict %v, want a D6 violation after the insert", rigInjectedGap, err)
	}
	t.Logf("the rig's verdict on a %s gap after the write:\n%v", rigInjectedGap, err)
}

// The control on the bound: the fault this change removed - a document call inside the window -
// still breaks D6. The call is the parse every write route does on the text it writes
// (parseInput), on a document the size of the load harness's large specs, and the sleep it
// replaces is gone: nothing here waits. A build whose bound reached what that parse costs would
// let the real fault through, so this is the test that would go red first were XidMaxGap ever
// widened too far. The parse runs no statement of its own, so the window's shape is the same
// with it as without it and only the bound can see it. A document call that does run a
// statement inside the window is caught by the shape each window test asserts as well.
//
//nolint:paralleltest // it measures with the xid window rig (XidTracer.Measure), which sets the whole process's GOMAXPROCS and collector for its operation and fails a test that called t.Parallel (requireMeasuredAlone).
func TestXidWindowCatchesADocumentCallInsideTheWindow(t *testing.T) {
	xidwindowtest.RequireXidGapJudgment(t)
	_, database, tracer := xidService(t)
	spec, _ := xidwindowtest.XidSpec("DOC", 1)
	report := tracer.Measure(t, database.Pool, func() {
		runRigTransactionDoing(t, database, func() {
			if _, err := parseInput(spec); err != nil {
				t.Errorf("parse the %d-byte spec: %v", len(spec), err)
			}
		})
	})
	err := report.Err()
	if err == nil || len(report.Problems) > 0 || !strings.Contains(err.Error(), "XID WINDOW VIOLATION") ||
		!strings.Contains(err.Error(), "follows statement 0: insert into projects") {
		t.Fatalf("a parse of the %d-byte spec after the write: verdict %v, want a D6 violation after the insert",
			len(spec), err)
	}
	t.Logf("the rig's verdict on a parse of the %d-byte spec after the write:\n%v", len(spec), err)
}

// A write phase that is one batch can hold its xid for less than the poller's interval, which on a
// loaded two-core box reaches tens of milliseconds, so the poller can miss the transaction
// altogether. Such a transaction is still judged, from the window its own statements derive - the
// first one whose result shows it wrote - and never reported as a rig problem; a sleep after that
// write is caught there as it is under a poller that saw the xid.
//
//nolint:paralleltest // it measures with the xid window rig (XidTracer.Measure), which sets the whole process's GOMAXPROCS and collector for its operation and fails a test that called t.Parallel (requireMeasuredAlone).
func TestXidWindowRigJudgesAWriteThePollerNeverSaw(t *testing.T) {
	for _, probe := range []struct {
		name string
		gap  time.Duration
	}{
		{name: "back to back", gap: 0},
		{name: fmt.Sprintf("a %s sleep after the write", rigInjectedGap), gap: rigInjectedGap},
	} {
		t.Run(probe.name, func(t *testing.T) {
			if probe.gap > 0 {
				xidwindowtest.RequireXidGapJudgment(t)
			}
			_, database, tracer := xidService(t)
			// Blind for the whole operation: no poll is sent while the transaction is open, so
			// nothing but its own statements says it held an xid. Measure stops the poller when the
			// operation ends, so the blindness ends on that, bounded only by the test binary's
			// deadline less roomWaitMargin.
			tracer.BlindPoller(testwait.Remaining(t, roomWaitMargin))
			report := tracer.Measure(t, database.Pool, func() {
				runRigTransaction(t, database, probe.gap)
			})
			if len(report.Problems) > 0 {
				t.Fatalf("the rig reported a problem about a transaction no poll saw: %v", report.Problems)
			}
			if len(report.Windows) != 1 {
				t.Fatalf("windows = %d, unsighted = %d, want the one transaction judged",
					len(report.Windows), len(report.Unsighted))
			}
			window := report.Windows[0]
			if !window.Transaction.Sighted.IsZero() {
				t.Fatalf("a poll saw the xid at %s, so this run did not test an unsighted transaction",
					window.Transaction.Sighted)
			}
			if !strings.Contains(window.Statements[0].SQL, "insert into projects") {
				t.Fatalf("the window starts at %q, want the insert that gave the transaction its xid:\n%s",
					window.Statements[0].SQL, window.Detail())
			}
			err := report.Err()
			switch {
			case probe.gap == 0 && err != nil:
				t.Fatalf("a back-to-back transaction the poller never saw broke D6: %v", err)
			case probe.gap > 0 && (err == nil || !strings.Contains(err.Error(), "XID WINDOW VIOLATION") ||
				!strings.Contains(err.Error(), "follows statement 0: insert into projects")):
				t.Fatalf("a %s gap after the write: verdict %v, want a D6 violation after the insert", probe.gap, err)
			}
			t.Logf("%s\n%s", window.Summary(), window.Detail())
		})
	}
}

// runRigTransaction runs, under a marked context, a transaction that reads, spends 20 ms in Go
// before its first write, writes, waits gap, reads twice more and commits.
func runRigTransaction(t *testing.T, database *store.Store, gap time.Duration) {
	t.Helper()
	runRigTransactionDoing(t, database, func() { time.Sleep(gap) })
}

// runRigTransactionDoing is runRigTransaction with between run after the write instead of a
// sleep: what the transaction does in Go while it holds its transaction id.
func runRigTransactionDoing(t *testing.T, database *store.Store, between func()) {
	t.Helper()
	if err := rigTransactionDoing(database, func() error { between(); return nil }); err != nil {
		t.Fatal(err)
	}
}

// rigTransactionDoing is runRigTransactionDoing answering its failure, for a goroutine other than
// the test's, which may not stop the test; between's error fails it too.
func rigTransactionDoing(database *store.Store, between func() error) error {
	ctx := xidwindowtest.MarkXid(context.Background())
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	var count int
	if err := tx.QueryRow(ctx, `select count(*) from projects`).Scan(&count); err != nil {
		return fmt.Errorf("read before the write: %w", err)
	}
	time.Sleep(20 * time.Millisecond)
	if _, err := tx.Exec(ctx, `insert into projects (key, name, default_assignee) values ('RIG', 'Rig', 'alice')`); err != nil {
		return fmt.Errorf("write: %w", err)
	}
	if err := between(); err != nil {
		return err
	}
	for range 2 {
		if err := tx.QueryRow(ctx, `select count(*) from projects`).Scan(&count); err != nil {
			return fmt.Errorf("read after the write: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

// Settlement versions a document a person edited live: it renders the room, refreshes every open
// anchor against the new tree and writes the version, its anchors and its events in one
// transaction (settleRoomWithin).
//
//nolint:paralleltest // it measures with the xid window rig (XidTracer.Measure), which sets the whole process's GOMAXPROCS and collector for its operation and fails a test that called t.Parallel (requireMeasuredAlone).
func TestXidWindowSettlementVersionWrite(t *testing.T) {
	alice := model.Actor{Kind: "user", ID: "alice@example.com"}
	service, database, tracer, artifactID, before, generation := settlementFixture(t, alice)

	report := tracer.Measure(t, database.Pool, func() {
		service.settleRoomWithin(xidwindowtest.MarkXid(context.Background()), artifactID, generation, false)
	})
	if after := latestVersionNumber(t, service, artifactID); after != before+1 {
		t.Fatalf("XID RIG PROBLEM (not a finding about the code): settlement left the document at version %d, want %d", after, before+1)
	}
	xidwindowtest.AssertXidWindows(t, report, xidwindowtest.XidBatchedWindow)
}

// A closed issue's settlement versions what a person's browser stored before the close, and its
// write phase holds the closed path's own writes beside the version and its anchors
// (settlement.commitVersion): the delete of the pending row keeping the editor it credits as the
// document's closed edit source (clearSettlementPending), and the delete of the document's edit
// notice (dropEditNotice), here the held notice a person's version opened before the close. The
// issue closes in the database alone once alice's edit is durable, as a close this process has not
// heard of yet: the room stays resident, and the settlement reads the close off the issue row
// under the owner's lock (lockArtifactOwner).
//
//nolint:paralleltest // it measures with the xid window rig (XidTracer.Measure), which sets the whole process's GOMAXPROCS and collector for its operation and fails a test that called t.Parallel (requireMeasuredAlone).
func TestXidWindowClosedIssueSettlementVersionWrite(t *testing.T) {
	alice := model.Actor{Kind: "user", ID: "alice@example.com"}
	service, database, tracer, artifactID, before, generation := settlementFixture(t, alice)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		insert into document_edit_notices (artifact_id, from_version, to_version, editors, last_editor, due_at)
		values ($1, $2::integer - 1, $2, '["alice@example.com"]', null, null)
	`, artifactID, before); err != nil {
		t.Fatalf("hold the edit notice alice's version opened: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `update issues set closed_at = now() where key = 'DOC-1'`); err != nil {
		t.Fatalf("close the issue: %v", err)
	}

	report := tracer.Measure(t, database.Pool, func() {
		service.settleRoomWithin(xidwindowtest.MarkXid(ctx), artifactID, generation, false)
	})
	if after := latestVersionNumber(t, service, artifactID); after != before+1 {
		t.Fatalf("XID RIG PROBLEM (not a finding about the code): settlement left the document at version %d, want %d", after, before+1)
	}
	if kept := keptClosedEditSource(t, service, artifactID); kept == nil || !kept.SameAs(alice) {
		t.Fatalf("XID RIG PROBLEM (not a finding about the code): the settlement kept %+v as the document's closed edit source, want %s: it did not settle the closed issue's document", kept, alice.ID)
	}
	var notices int
	if err := database.Pool.QueryRow(ctx, `select count(*) from document_edit_notices where artifact_id = $1`, artifactID).Scan(&notices); err != nil {
		t.Fatalf("count the document's edit notices: %v", err)
	}
	if notices != 0 {
		t.Fatalf("XID RIG PROBLEM (not a finding about the code): the closed issue's settlement left the document's edit notice")
	}
	xidwindowtest.AssertXidWindows(t, report, xidwindowtest.XidWindowOf(2,
		"the write phase's one batch - the pending row's delete keeping the closed edit source, the version and its anchors, the edit notice's delete and the version's event - and its COMMIT"))
}

// settlementFixture is the document the settlement window tests settle: one of the load harness's
// large specs on issue DOC-1 with 20 open anchored asks, on a clone of the template that holds
// them (settlementTemplate), live in a room of the test's own document service, where editor's
// browser has bumped the revision token and the room has stored that update durably. It answers
// that service on a traced pool of the clone and the pool's tracer, as xidService does, and the
// document, its latest version and the room generation a settlement of it runs at.
func settlementFixture(t *testing.T, editor model.Actor) (service *Service, database *store.Store, tracer *xidwindowtest.XidTracer, artifactID string, before int, generation uint64) {
	t.Helper()
	service, database, tracer = xidServiceOn(t, storetest.OpenFilled(t, settlementTemplate(t)))
	artifactID = settlementSeeded.artifactID
	editAsConnectedPeer(t, service, artifactID, 1, editor, replaceRun("Revision token r0", "Revision token r1"))
	before = latestVersionNumber(t, service, artifactID)

	generation = roomGeneration(t, service, artifactID)
	t.Logf("xid fixture: document of %d bytes with 20 open anchored asks, cloned from the template %q",
		settlementSeeded.specBytes, settlementTemplateKey)
	return service, database, tracer, artifactID, before, generation
}

// settlementTemplateKey names the template the settlement window tests clone (storetest.Filled).
const settlementTemplateKey = "docs settlement fixture"

// settlementSeeded is what settlementTemplate's Fill wrote: the document's id and the size of its
// text. Every clone holds the template's rows, so it is every clone's; storetest makes the
// template inside a sync.Once, which every caller of OpenFilled passes before it reads this.
var settlementSeeded struct {
	artifactID string
	specBytes  int
}

// settlementTemplate is the template settlementFixture clones: the load harness's large spec on
// issue DOC-1 with 20 open anchored asks, written through a document service of the Fill's own on
// the template (xidDeps, untraced), as each test's own service wrote them before there was a
// template, and left as that service stored them: the document at version 1, its text and the
// asks' marks durable in its history, and the settlement they owe still owed (its
// pending-settlement row). Fill runs on the goroutine of the test that asks first, so the seed
// helpers fail that test, t, on an error.
//
// Before it returns, Fill waits for that service's own work to end and shuts it down: Postgres
// refuses to clone a database another session holds. Shutdown settles each resident room whose
// document owes a settlement, which would leave the template at version 2 and each test's
// settlement only the peer's one-run edit to version, so Fill first closes the room unsettled
// (Quiesce). The pending row stays, and the room each test loads arms its settlement from it
// (onLoadDocument), as the seeding's own edits armed it.
func settlementTemplate(t *testing.T) storetest.Filled {
	return storetest.Filled{Key: settlementTemplateKey, Fill: func(ctx context.Context, database *store.Store) (err error) {
		service := New(xidDeps(database))
		// Deferred, so a seed helper that fails t (t.Fatal) shuts the service down as well. The
		// shutdown is waited for through the shared wait, as every wait of the Fill is.
		defer func() {
			var shutdownErr error
			drainToGiveUp(t, service)
			testwait.Returns(t, "the seeding's document service to shut down", func() { shutdownErr = service.Shutdown(ctx) })
			if shutdownErr != nil && err == nil {
				err = fmt.Errorf("shut down the seeding's document service: %w", shutdownErr)
			}
		}()
		spec, quotes := xidwindowtest.XidSpec("DOC", 1)
		artifactID := createDocument(t, database, "# First")
		seedServiceText(t, service, artifactID, spec)
		step := len(quotes) / 24
		for i := range 20 {
			seedAnchoredAsk(t, service, artifactID, fmt.Sprintf("00000000-0000-4000-8000-%012d", i+1), quotes[i*step], quotes[i*step])
		}
		// The room's updates are durable once roomGeneration has read its generation, which this
		// template keeps no use for; the room then closes unsettled and the service's work ends.
		roomGeneration(t, service, artifactID)
		wait := testwait.Context(t)
		for _, step := range []struct {
			what string
			run  func(context.Context) error
		}{
			{"the seeded document's room to close unsettled", service.Quiesce},
			{"the seeding's document work to end", service.IdleForTest},
		} {
			testwait.Returns(t, step.what, func() { err = step.run(wait) })
			if err != nil {
				return fmt.Errorf("wait for %s: %w", step.what, err)
			}
		}
		settlementSeeded.artifactID, settlementSeeded.specBytes = artifactID, len(spec)
		return nil
	}}
}

// The edit-notice sweep claims a due notice, then reads both versions it names, parses them to
// tell a server-state-only change from a person's edit and diffs them (sendEditNotice).
//
//nolint:paralleltest // it measures with the xid window rig (XidTracer.Measure), which sets the whole process's GOMAXPROCS and collector for its operation and fails a test that called t.Parallel (requireMeasuredAlone).
func TestXidWindowEditNoticeSweep(t *testing.T) {
	service, database, tracer := xidService(t)
	spec, quotes := xidwindowtest.XidSpec("DOC", 1)
	document := createIssueDocument(t, database, 2, spec)
	revised := versionMarkdown(t, database, document, 1)
	revised = strings.Replace(revised, "Revision token r0", "Revision token r1", 1)
	for _, quote := range []string{quotes[10], quotes[len(quotes)/2], quotes[len(quotes)-10]} {
		revised = strings.Replace(revised, quote, strings.Replace(quote, "holds", "stands", 1), 1)
	}
	addPersonsVersion(t, database, document, 2, revised, model.Actor{Kind: "user", ID: "alice@example.com"})
	t.Logf("xid fixture: two versions of %d and %d bytes", len(spec), len(revised))

	var sent int
	report := tracer.Measure(t, database.Pool, func() {
		var err error
		sent, err = service.sendDueEditNotices(xidwindowtest.MarkXid(context.Background()))
		if err != nil {
			t.Errorf("sweep: %v", err)
		}
	})
	if sent != 1 {
		t.Fatalf("XID RIG PROBLEM (not a finding about the code): the sweep sent %d notices, want 1", sent)
	}
	xidwindowtest.AssertXidWindows(t, report, xidwindowtest.XidWindowOf(2, "the notice's claiming delete and its COMMIT"))
}

// The task-progress reconciliation counts the tasks of each issue whose recorded count is not of
// its spec's latest version: twenty issues with large specs, as a deploy whose overlap wrote
// versions through code that records no count leaves them. A batch reads the specs in a
// transaction of its own that writes nothing, counts them with none open, and then writes every
// count and its stamp in one statement of a second transaction, after the owner locks, which then
// reads whether drift remains and commits: that statement, the read and the commit are the window.
//
//nolint:paralleltest // it measures with the xid window rig (XidTracer.Measure), which sets the whole process's GOMAXPROCS and collector for its operation and fails a test that called t.Parallel (requireMeasuredAlone).
func TestXidWindowReconcileTaskProgress(t *testing.T) {
	service, database, tracer := xidService(t)
	// This row judges the reconciliation's xid windows, not its transactions' bounds: a batch a
	// bound cut would retry, and each retry adds transactions to the windows the row counts.
	past := testwait.UntilGiveUp(t)
	service.taskProgressTest = &taskProgressTest{bounds: &taskProgressBounds{transaction: past, statement: past, lock: past, idle: past}}
	spec, _ := xidwindowtest.XidSpec("DOC", 1)
	const issues = 20
	for number := 1; number <= issues; number++ {
		document := createIssueDocument(t, database, number, spec)
		if _, err := database.Pool.Exec(context.Background(), `update artifacts set is_primary = true where id = $1`, document); err != nil {
			t.Fatalf("make document %d its issue's spec: %v", number, err)
		}
	}
	t.Logf("xid fixture: %d issues whose specs of %d bytes have no task count", issues, len(spec))

	report := tracer.Measure(t, database.Pool, func() {
		service.ReconcileTaskProgress(xidwindowtest.MarkXid(context.Background()))
	})
	var drifted int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from issues i where `+TaskProgressDrift).Scan(&drifted); err != nil {
		t.Fatalf("count drifted issues: %v", err)
	}
	if drifted != 0 {
		t.Fatalf("XID RIG PROBLEM (not a finding about the code): %d issues still have no count of their spec's latest version", drifted)
	}
	xidwindowtest.AssertXidWindows(t, report, xidwindowtest.XidWindowOf(3,
		"the one statement that writes the batch's counts and their stamps, the remaining-drift read and its COMMIT"))
}

// The block-index tick's window arm gives windows to the owners whose blocks carry none: a
// document in a transaction of its own, which reads the document the server serves before it
// takes the owner row (windowDocument), and a comment in one of its own, which reads the body
// its blocks were split from under the owner's lock and takes no row lock (windowItem). Either
// way the whole write is the one statement that writes the windows, so the window is that
// statement and the commit after it.
//
//nolint:paralleltest // it measures with the xid window rig (XidTracer.Measure), which sets the whole process's GOMAXPROCS and collector for its operation and fails a test that called t.Parallel (requireMeasuredAlone).
func TestXidWindowBlockIndexWindowArm(t *testing.T) {
	service, database, tracer := xidService(t)
	ctx := context.Background()
	spec, _ := xidwindowtest.XidSpec("DOC", 1)
	document := createIssueDocument(t, database, 1, spec)
	// The live text, which the index and the window arm both read: a document whose room holds
	// none is indexed with no block, and a block index with no block owes no window.
	seedServiceText(t, service, document, spec)
	if _, err := database.Pool.Exec(ctx, `
		insert into comments (issue_key, author, body) values ('DOC-1', '{"kind":"user","id":"alice"}', $1)
	`, spec); err != nil {
		t.Fatalf("write the comment: %v", err)
	}
	// Ticks until nothing is owed index the blocks of both and write their windows. Owedness is
	// the marker the write of the windows cleared (windows_owed_at, INFRA-988), so dropping the
	// window rows and marking each owner again leaves each owed its windows and nothing else,
	// which is what the arm repairs.
	for range 5 {
		tick, err := service.ReconcileBlockIndex(ctx, BlockIndexCursors{}, liveAheadDocuments{})
		if err != nil {
			t.Fatalf("index the blocks of the document and the comment: %v", err)
		}
		if tick.Documents == 0 && tick.ItemBlocks == 0 {
			break
		}
	}
	if _, err := database.Pool.Exec(ctx, `
		delete from embedding_window_states;
		delete from embeddings;
		update document_block_versions set windows_owed_at = now();
		update comment_block_state set windows_owed_at = now();
	`); err != nil {
		t.Fatalf("drop the windows: %v", err)
	}
	owedDocuments, err := refs.DocumentsOwedWindows(ctx, database.Pool, "", 10)
	if err != nil {
		t.Fatalf("list the documents owed their windows: %v", err)
	}
	owedComments, err := refs.ItemsOwedWindows(ctx, database.Pool, refs.ItemComment, "", 10)
	if err != nil {
		t.Fatalf("list the comments owed their windows: %v", err)
	}
	if len(owedDocuments) != 1 || len(owedComments) != 1 {
		t.Fatalf("XID RIG PROBLEM (not a finding about the code): %d documents and %d comments are owed their windows, want one of each",
			len(owedDocuments), len(owedComments))
	}
	t.Logf("xid fixture: a document and a comment of %d bytes whose blocks hold no window", len(spec))

	var tick BlockIndexTick
	report := tracer.Measure(t, database.Pool, func() {
		var err error
		tick, err = service.ReconcileBlockIndex(xidwindowtest.MarkXid(ctx), BlockIndexCursors{}, liveAheadDocuments{})
		if err != nil {
			t.Errorf("window the owners whose blocks hold none: %v", err)
		}
	})
	if tick.Windows != 2 {
		t.Fatalf("XID RIG PROBLEM (not a finding about the code): the tick windowed %d owners, want the document and the comment", tick.Windows)
	}
	var windows int
	if err := database.Pool.QueryRow(ctx,
		`select count(*) from embeddings where split_part(id, '#', 1) = $1`, document).Scan(&windows); err != nil {
		t.Fatalf("count the document's windows: %v", err)
	}
	if windows == 0 {
		t.Fatalf("XID RIG PROBLEM (not a finding about the code): the arm left the document with no window")
	}
	xidwindowtest.AssertXidWindows(t, report, xidwindowtest.XidWindowOf(2,
		"the one statement that writes the owner's windows and its COMMIT"))
}
