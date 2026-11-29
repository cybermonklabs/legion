//go:build !race

package docs

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docwork"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/collabtest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// The document service's own write transactions under storetest's xid rig (INFRA-636, plan test
// T1): settlement's version write, the edit-notice sweep and the task-progress reconciliation run
// no HTTP route, so these tests run them directly under a marked context (storetest.MarkXid) on
// documents the size of the load harness's large specs, and judge each transaction as the API's
// xid window tests judge a route's.
//
// Two background transactions of the plan's scope have no test here. The block-index backfill's
// owed arms (ReconcileBlockIndex) held D6 at base on this fixture - their largest gap was about
// 3 ms and their gaps a fraction of their statements, even with hundreds of references - so a
// test of them could not be red then; the tick's window arm, which writes in transactions of its
// own, is judged below. RestoreDecidedWordings does no document work under its xid (only the
// reconciliation of its asks' own references on short questions, planAskReferences), and
// reaching it needs the reworded state an earlier release leaves.
//
// The rig reads no clock: each row holds its window's shape, and the tracer fails it for document
// work inside the window (storetest.Traced, docwork). This file and
// anchor_blocks_xid_window_test.go build without the race detector (`//go:build !race`), as the
// API's and delivery's window tests do: the rig checks the same in either build, so a race run of
// these tests would prove nothing the plain run does not. envoy-go-alone's step "Test the xid
// window rows, the API's issue-list bound and the auth service's storm, alone" runs them.

// xidService is a document service on a traced pool of a fresh database, settling after an hour so
// only the settlement a test runs itself settles.
func xidService(t *testing.T) (*Service, *store.Store, *storetest.XidTracer) {
	t.Helper()
	tracer := storetest.NewXidTracer()
	database := &store.Store{Pool: storetest.Traced(t, storetest.Open(t).Pool, tracer, nil)}
	service := New(Deps{
		Store:    database,
		Events:   events.NewBroker(),
		Identity: headerIdentity(database),
		Origins:  testOrigins,
		Settle:   time.Hour,
	})
	testcleanup.Add(t, func() {
		if err := service.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	return service, database, tracer
}

// The rig is not vacuous: the window of a transaction that reads before its first write starts at
// that write, since a transaction holds no xid until a statement gives it one, and it holds the
// write, the reads after it and the COMMIT (AssertXidWindows).
func TestXidWindowRigPassesBackToBackStatementsAfterTheFirstWrite(t *testing.T) {
	// Not parallel: it measures with the xid window rig (XidTracer.Measure), which fails a test
	// that called t.Parallel (requireMeasuredAlone).
	_, database, tracer := xidService(t)
	report := tracer.Measure(t, database.Pool, func() {
		runRigTransaction(t, database)
	})
	storetest.AssertXidWindows(t, report, xidRigWindow)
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
var xidRigWindow = storetest.XidWindowOf(4, "the rig transaction's insert, its two reads and its COMMIT")

// The control on the document-work check, in INFRA-636's own shape: document work inside the
// window, once for each entry point that announces its work (docwork.Enter), each in a transaction
// of its own, made after that transaction's first write and before its commit; nothing here
// waits. No entry point runs a statement of its own or calls a collaborator, so the window's shape
// is the same with it as without it; what sees it in every run is the tracer's document-work check
// (docwork), which must name the work's kind and, as the frame that announced it, the entry point
// itself: one whose Enter were deleted would be seen, if at all, through another entry point of
// its kind beneath it, and its case fails by name. The parse is the one every write route does on
// the text it writes (parseInput), on a document the size of the load harness's large specs; the
// rest run on a small document read and written outside the window. Nothing else may fail. The
// pool reports to a recorder rather than to t, so the check firing is what this test asserts.
func TestXidWindowCatchesDocumentWorkInsideTheWindow(t *testing.T) {
	// Not parallel: each row measures with the xid window rig (XidTracer.Measure), which fails a
	// test that called t.Parallel (requireMeasuredAlone).
	spec, _ := storetest.XidSpec("DOC", 1)
	tree, err := pmdoc.Parse("Intro with a quote to find.\n\nOutro.\n")
	if err != nil {
		t.Fatalf("parse the small document: %v", err)
	}
	markdown, _, layout, err := pmdoc.RenderWithLayout(tree)
	if err != nil {
		t.Fatalf("render the small document: %v", err)
	}
	stored := crdt.New()
	storedFragment := stored.GetXmlFragment(fragmentName)
	var stores error
	stored.Transact(func(txn *crdt.Transaction) { stores = pmdoc.Update(txn, storedFragment, tree) }, nil)
	if stores != nil {
		t.Fatalf("write the small document into a fragment: %v", stores)
	}
	for _, entry := range []struct {
		// kind is the work the entry point announces, and enteredBy the frame that calls
		// docwork.Enter for it: the entry point, as the stack names it.
		name, kind, enteredBy string
		work                  func() error
	}{
		{"a parse of the large spec", docwork.Parse, "pmdoc.readContext(", func() error {
			_, err := parseInput(spec)
			return err
		}},
		// ParseInline reads with a parser context of its own, not through readContext, so it
		// reaches the Enter of pmdoc.readInline alone, as an inline replacement's text
		// (inlineReplacement) and the renderer's read-backs (parseInlineWithDefinitions,
		// altReadsBack) do.
		{"an inline parse", docwork.Parse, "pmdoc.readInline(", func() error {
			_, err := pmdoc.ParseInline("**x**", nil)
			return err
		}},
		{"a render", docwork.Render, "pmdoc.renderDocument(", func() error {
			_, err := pmdoc.Render(tree)
			return err
		}},
		{"a layout's splice", docwork.Render, "pmdoc.(*Layout).Splice(", func() error {
			if _, _, ok := layout.Splice(markdown, []int{0}, func(index int) (*pmdoc.Node, error) { return tree.Children[index], nil }); !ok {
				return fmt.Errorf("the splice of block 0 was refused")
			}
			return nil
		}},
		{"a read of a fragment", docwork.Read, "pmdoc.readDocument(", func() error {
			_, err := pmdoc.Read(storedFragment)
			return err
		}},
		{"a write into a fragment", docwork.Encode, "pmdoc.updateShape(", func() error {
			written := crdt.New()
			fragment := written.GetXmlFragment(fragmentName)
			var err error
			written.Transact(func(txn *crdt.Transaction) { err = pmdoc.Update(txn, fragment, tree) }, nil)
			return err
		}},
		{"a quote's walk", docwork.AnchorWalk, "pmdoc.(*QuoteFinder).matches(", func() error {
			_, err := pmdoc.NewQuoteFinder(tree).Find("a quote to find", nil, nil)
			return err
		}},
		{"a walk for marks", docwork.AnchorWalk, "pmdoc.FindMarks(", func() error {
			pmdoc.FindMarks(tree, []pmdoc.MarkRef{{Type: string(MarkComment), ID: "c1"}})
			return nil
		}},
		{"a reference extraction", docwork.References, "text.ExtractAt(", func() error {
			text.ExtractAt("See dispatch://DOC-1 for it.", testOrigins)
			return nil
		}},
		{"the mentions of a text", docwork.References, "text.Mentions(", func() error {
			_, err := text.Mentions("See DOC-1 for it.", testOrigins, noReferences{})
			return err
		}},
	} {
		t.Run(entry.name, func(t *testing.T) {
			tracer := storetest.NewXidTracer()
			caught := &collabtest.RecordedFailures{TB: t}
			database := &store.Store{Pool: storetest.Traced(caught, storetest.Open(t).Pool, tracer, nil)}
			report := tracer.Measure(t, database.Pool, func() {
				runRigTransactionDoing(t, database, func() {
					if err := entry.work(); err != nil {
						t.Errorf("%s: %v", entry.name, err)
					}
				})
			})
			storetest.AssertXidWindows(t, report, xidRigWindow)
			failures := caught.Reported()
			prefix := "document work (" + entry.kind + ") ran inside a transaction's xid window"
			named := slices.IndexFunc(failures, func(failure string) bool { return strings.HasPrefix(failure, prefix) })
			switch {
			case named < 0:
				t.Fatalf("%s after the write: the document-work check reported %q, want its work, %s, named", entry.name, failures, entry.kind)
			case !strings.Contains(enteredBy(failures[named]), entry.enteredBy):
				t.Fatalf("%s after the write: the document-work check named its %s as entered by %q, want %s, the entry point itself:\n%s",
					entry.name, entry.kind, enteredBy(failures[named]), entry.enteredBy, failures[named])
			}
			for _, failure := range failures {
				if !strings.HasPrefix(failure, "document work (") {
					t.Errorf("the rig reported a failure that is not the document work it was shown:\n%s", failure)
				}
			}
			t.Logf("the document-work check on %s after the write:\n%s", entry.name, failures[named])
		})
	}
}

// enteredBy is the frame below docwork.Enter in a document-work failure's stack: the function that
// announced the work. A stack names each frame's function on one line and its file on the next.
func enteredBy(failure string) string {
	lines := strings.Split(failure, "\n")
	for index, line := range lines {
		if strings.Contains(line, "/docwork.Enter(") && index+2 < len(lines) {
			return lines[index+2]
		}
	}
	return ""
}

// noReferences is a text.Resolver that resolves nothing: no issue exists, the text belongs to no
// document, and no short id names an item.
type noReferences struct{}

func (noReferences) Issues([]string) (map[string]bool, error)    { return nil, nil }
func (noReferences) Questions() (map[string]text.Ref, error)     { return nil, nil }
func (noReferences) Items([]text.Prefix) (map[int]string, error) { return nil, nil }

// A write phase that is one batch can hold its xid for less than the poller's interval, which on a
// loaded two-core box reaches tens of milliseconds, so the poller can miss the transaction
// altogether. Such a transaction is still judged, from the window its own statements derive - the
// first one whose result shows it wrote - and never reported as a rig problem.
func TestXidWindowRigJudgesAWriteThePollerNeverSaw(t *testing.T) {
	// Not parallel: it measures with the xid window rig (XidTracer.Measure), which fails a test
	// that called t.Parallel (requireMeasuredAlone).
	_, database, tracer := xidService(t)
	// Blind for longer than the whole operation: no poll is sent while the transaction is open, so
	// nothing but its own statements says it held an xid.
	tracer.BlindPoller(time.Minute)
	report := tracer.Measure(t, database.Pool, func() {
		runRigTransaction(t, database)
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
	storetest.AssertXidWindows(t, report, xidRigWindow)
	t.Logf("%s\n%s", window.Summary(), window.Detail())
}

// runRigTransaction runs, under a marked context, a transaction that reads, writes, reads twice
// more and commits.
func runRigTransaction(t *testing.T, database *store.Store) {
	t.Helper()
	runRigTransactionDoing(t, database, func() {})
}

// runRigTransactionDoing is runRigTransaction with between run after the write: what the
// transaction does in Go while it holds its transaction id.
func runRigTransactionDoing(t *testing.T, database *store.Store, between func()) {
	t.Helper()
	if err := rigTransactionDoing(database, func() error { between(); return nil }); err != nil {
		t.Fatal(err)
	}
}

// rigTransactionDoing is runRigTransactionDoing answering its failure, for a goroutine other than
// the test's, which may not stop the test; between's error fails it too.
func rigTransactionDoing(database *store.Store, between func() error) error {
	ctx := storetest.MarkXid(context.Background())
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	var count int
	if err := tx.QueryRow(ctx, `select count(*) from projects`).Scan(&count); err != nil {
		return fmt.Errorf("read before the write: %w", err)
	}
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
func TestXidWindowSettlementVersionWrite(t *testing.T) {
	// Not parallel: it measures with the xid window rig (XidTracer.Measure), which fails a test
	// that called t.Parallel (requireMeasuredAlone).
	service, database, tracer := xidService(t)
	alice := model.Actor{Kind: "user", ID: "alice@example.com"}
	artifactID, before, generation := settlementFixture(t, service, database, alice)

	report := tracer.Measure(t, database.Pool, func() {
		service.settleRoomWithin(storetest.MarkXid(context.Background()), artifactID, generation, false)
	})
	if after := latestVersionNumber(t, service, artifactID); after != before+1 {
		t.Fatalf("XID RIG PROBLEM (not a finding about the code): settlement left the document at version %d, want %d", after, before+1)
	}
	storetest.AssertXidWindows(t, report, storetest.XidBatchedWindow)
}

// A closed issue's settlement versions what a person's browser stored before the close, and its
// write phase holds the closed path's own writes beside the version and its anchors
// (settlement.commitVersion): the delete of the pending row keeping the editor it credits as the
// document's closed edit source (clearSettlementPending), and the delete of the document's edit
// notice (dropEditNotice), here the held notice a person's version opened before the close. The
// issue closes in the database alone once alice's edit is durable, as a close this process has not
// heard of yet: the room stays resident, and the settlement reads the close off the issue row
// under the owner's lock (lockArtifactOwner).
func TestXidWindowClosedIssueSettlementVersionWrite(t *testing.T) {
	// Not parallel: it measures with the xid window rig (XidTracer.Measure), which fails a test
	// that called t.Parallel (requireMeasuredAlone).
	service, database, tracer := xidService(t)
	alice := model.Actor{Kind: "user", ID: "alice@example.com"}
	artifactID, before, generation := settlementFixture(t, service, database, alice)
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
		service.settleRoomWithin(storetest.MarkXid(ctx), artifactID, generation, false)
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
	storetest.AssertXidWindows(t, report, storetest.XidWindowOf(2,
		"the write phase's one batch - the pending row's delete keeping the closed edit source, the version and its anchors, the edit notice's delete and the version's event - and its COMMIT"))
}

// settlementFixture is the document the settlement window tests settle: one of the load harness's
// large specs on issue DOC-1 with 20 open anchored asks, live in its room, where editor's browser
// has bumped the revision token and the room has stored that update durably. It answers the
// document, its latest version and the room generation a settlement of it runs at.
func settlementFixture(t *testing.T, service *Service, database *store.Store, editor model.Actor) (string, int, uint64) {
	t.Helper()
	spec, quotes := storetest.XidSpec("DOC", 1)
	artifactID := createDocument(t, database, "# First")
	seedServiceText(t, service, artifactID, spec)
	step := len(quotes) / 24
	for i := range 20 {
		seedAnchoredAsk(t, service, artifactID, fmt.Sprintf("00000000-0000-4000-8000-%012d", i+1), quotes[i*step], quotes[i*step])
	}
	editAsConnectedPeer(t, service, artifactID, 1, editor, replaceRun("Revision token r0", "Revision token r1"))
	before := latestVersionNumber(t, service, artifactID)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := service.waitForPendingUpdates(ctx, artifactID); err != nil {
		t.Fatalf("wait for live updates to reach persistence: %v", err)
	}
	if err := service.waitForDurableAppends(ctx, artifactID); err != nil {
		t.Fatalf("wait for live updates to become durable: %v", err)
	}
	state := service.room(artifactID)
	state.mu.Lock()
	generation := state.roomGeneration
	state.mu.Unlock()
	t.Logf("xid fixture: document of %d bytes with 20 open anchored asks", len(spec))
	return artifactID, before, generation
}

// The edit-notice sweep claims a due notice, then reads both versions it names, parses them to
// tell a server-state-only change from a person's edit and diffs them (sendEditNotice).
func TestXidWindowEditNoticeSweep(t *testing.T) {
	// Not parallel: it measures with the xid window rig (XidTracer.Measure), which fails a test
	// that called t.Parallel (requireMeasuredAlone).
	service, database, tracer := xidService(t)
	spec, quotes := storetest.XidSpec("DOC", 1)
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
		sent, err = service.sendDueEditNotices(storetest.MarkXid(context.Background()))
		if err != nil {
			t.Errorf("sweep: %v", err)
		}
	})
	if sent != 1 {
		t.Fatalf("XID RIG PROBLEM (not a finding about the code): the sweep sent %d notices, want 1", sent)
	}
	storetest.AssertXidWindows(t, report, storetest.XidWindowOf(2, "the notice's claiming delete and its COMMIT"))
}

// The task-progress reconciliation counts the tasks of each issue whose recorded count is not of
// its spec's latest version, one batch of issues per transaction, holding their rows: twenty issues
// with large specs, as a deploy whose overlap wrote versions through code that records no count
// leaves them.
func TestXidWindowReconcileTaskProgress(t *testing.T) {
	// Not parallel: it measures with the xid window rig (XidTracer.Measure), which fails a test
	// that called t.Parallel (requireMeasuredAlone).
	service, database, tracer := xidService(t)
	spec, _ := storetest.XidSpec("DOC", 1)
	const issues = 20
	for number := 1; number <= issues; number++ {
		document := createIssueDocument(t, database, number, spec)
		if _, err := database.Pool.Exec(context.Background(), `update artifacts set is_primary = true where id = $1`, document); err != nil {
			t.Fatalf("make document %d its issue's spec: %v", number, err)
		}
	}
	t.Logf("xid fixture: %d issues whose specs of %d bytes have no task count", issues, len(spec))

	report := tracer.Measure(t, database.Pool, func() {
		service.ReconcileTaskProgress(storetest.MarkXid(context.Background()))
	})
	var drifted int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from issues i where `+TaskProgressDrift).Scan(&drifted); err != nil {
		t.Fatalf("count drifted issues: %v", err)
	}
	if drifted != 0 {
		t.Fatalf("XID RIG PROBLEM (not a finding about the code): %d issues still have no count of their spec's latest version", drifted)
	}
	storetest.AssertXidWindows(t, report, storetest.XidWindowOf(issues+1,
		"one task-count update per issue of the batch and its COMMIT"))
}

// The block-index tick's window arm gives windows to the owners whose blocks carry none: a
// document in a transaction of its own, which reads the document the server serves before it
// takes the owner row (windowDocument), and a comment in one of its own, which reads the body
// its blocks were split from under the owner's lock and takes no row lock (windowItem). Either
// way the whole write is the one statement that writes the windows, so the window is that
// statement and the commit after it.
func TestXidWindowBlockIndexWindowArm(t *testing.T) {
	// Not parallel: it measures with the xid window rig (XidTracer.Measure), which fails a test
	// that called t.Parallel (requireMeasuredAlone).
	service, database, tracer := xidService(t)
	ctx := context.Background()
	spec, _ := storetest.XidSpec("DOC", 1)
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
		tick, err = service.ReconcileBlockIndex(storetest.MarkXid(ctx), BlockIndexCursors{}, liveAheadDocuments{})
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
	storetest.AssertXidWindows(t, report, storetest.XidWindowOf(2,
		"the one statement that writes the owner's windows and its COMMIT"))
}
