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

func xidService(t *testing.T) (*Service, *store.Store, *xidwindowtest.XidTracer) {
	t.Helper()
	return xidServiceOn(t, storetest.Open(t))
}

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

func xidDeps(database *store.Store) Deps {
	return Deps{
		Store:    database,
		Events:   events.NewBroker(),
		Identity: headerIdentity(database),
		Origins:  testOrigins,
		Settle:   time.Hour,
	}
}

const rigInjectedGap = xidwindowtest.XidFaultGap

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

func runRigTransaction(t *testing.T, database *store.Store, gap time.Duration) {
	t.Helper()
	runRigTransactionDoing(t, database, func() { time.Sleep(gap) })
}

func runRigTransactionDoing(t *testing.T, database *store.Store, between func()) {
	t.Helper()
	if err := rigTransactionDoing(database, func() error { between(); return nil }); err != nil {
		t.Fatal(err)
	}
}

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

const settlementTemplateKey = "docs settlement fixture"

var settlementSeeded struct {
	artifactID string
	specBytes  int
}

func settlementTemplate(t *testing.T) storetest.Filled {
	return storetest.Filled{Key: settlementTemplateKey, Fill: func(ctx context.Context, database *store.Store) (err error) {
		service := New(xidDeps(database))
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
	seedServiceText(t, service, document, spec)
	if _, err := database.Pool.Exec(ctx, `
		insert into comments (issue_key, author, body) values ('DOC-1', '{"kind":"user","id":"alice"}', $1)
	`, spec); err != nil {
		t.Fatalf("write the comment: %v", err)
	}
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
