//go:build !race

// This file holds BenchmarkAgentEdit, which measures the memory and the work one agent edit
// costs. The race build must not compile it: the detector's shadow memory and its instrumented
// allocations change the bytes an operation reports, so the measurement would say nothing about
// the edit, and nothing here exercises concurrency for the detector to catch
// (docs/upload_memory_test.go gives the same reason for its own build tag).

package docs

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// agentEditActor is who each measured edit is made by: an agent's session, as the edits route's
// caller is.
var agentEditActor = model.Actor{Kind: "session", ID: "session-0123456789abcdef"}

// agentEditCommenter is who the anchored rows' comments are written by, as the comment route's
// caller is.
var agentEditCommenter = model.Actor{Kind: "user", ID: "alice"}

// agentEditAnchors is how many open anchored comments the anchored rows' document holds: the
// largest count BenchmarkAnchoredWrite measures.
const agentEditAnchors = 80

// agentEditPeerLogin is the browser the warm rows' read-only peer signs in as.
const agentEditPeerLogin = "alice"

// agentEditMismatchedSchema is the schema version the warm rows' socket presents, which the live
// fleet does not admit, so the peer is admitted read-only on an open issue
// (TestSchemaVersionAdmissionAuthorizesMismatchAndVersionlessClientsReadOnly).
const agentEditMismatchedSchema = "0"

// agentEditSettleBound bounds each wait settleForBench makes. A settlement of a 1 MiB document
// takes seconds even on a loaded machine; a row that passes this bound is stuck rather than slow,
// and the row says which wait it stuck in rather than running to the binary's timeout.
const agentEditSettleBound = 2 * time.Minute

// agentEditRoom is what room the measured edit of a row meets.
type agentEditRoom int

const (
	// coldRoom: no room holds the document, so the write forks the store (coldFork).
	coldRoom agentEditRoom = iota
	// warmRoom: a read-only peer in a child process holds the room, so the write forks it.
	warmRoom
	// behindRoom: the peer's room stands one stored row behind the head, the other process's
	// append, and the row's catch-up brings it to the head before the write.
	behindRoom
)

// agentEditRow is one row of BenchmarkAgentEdit: the room the edit meets, how many open anchored
// comments the document holds, and whether the row measures the edit or a pass the edit leaves
// for later.
type agentEditRow struct {
	room    agentEditRoom
	anchors int
	// settle measures the settlement instead of the edit: the edit is made in the iteration's
	// setup, outside the timer, and settleForBench runs its settlement to its end.
	settle bool
	// owed leaves the document's rendering with no stored totals, so the edit owes its version's
	// block index and measures every block once (measureOwedIndexTotals), as the first agent edit
	// of a version written before totals were stored does: its setup drops the totals the
	// document's creation stored with its version's index (IndexDocumentReferences). Every other
	// row edits the rendering creation stored them of. The block-index reconciliation that pays
	// what such an edit leaves owed - at 1 MiB, more blocks than a write indexes in its own
	// request - runs after it outside the timer and is reported as reconcile-B/op.
	owed bool
	// deferred measures the block-index reconciliation instead of the edit: the iteration's setup
	// leaves the document's index owed past an edit of more blocks than a write indexes in its own
	// request (leaveIndexOwed) and makes that edit, outside the timer, and the timed pass pays the
	// index the edit left owed.
	deferred bool
}

// BenchmarkAgentEdit measures one committed agent edit of one paragraph in the middle of a
// document of 100 KiB and of 1 MiB of prose (proseMarkdown), through the sequence the edits route
// runs: Service.Join, ApplyOps with one replace and no summary, SnapshotVersion, Ledger.Commit
// (api/artifacts.go's applyEdits). An edit whose cost grows with the document, rather than
// with what it changes, is what these rows measure.
//
// Each iteration's setup runs outside the timer on a fresh document of the same shape and
// history, seeded and versioned once. warm's room is held through the edit by a read-only peer
// running in a child copy of this test binary, so the document that peer decodes lands in that
// process's heap and not in the one measured here; cold's document has no room, as
// TestAColdWriteLoadsNoRoom checks. load and render are the two halves of what a cold edit pays
// before it changes anything, measured on a stored history the row never writes to: load the
// stored history's read and decode, render the one render the cold edit's load makes of what it
// decoded (renderLoaded). The anchored rows hold agentEditAnchors open anchored comments, none of
// them on the edited paragraph, so what they measure beyond the plain rows is the refresh of every
// open anchor. behind is the warm edit on a room one stored row behind the head, after the
// catch-up that brings it to the head. settle is the settlement each of those edits arms, run to
// its end, and owed-deferred the block-index reconciliation that pays the index an edit left owed.
//
// Every row reports the fixture's markdown length beside B/op and the rise in text_trees rows
// across the measured iterations. Document writes rely on display reads to fill missing trees,
// so these edits and loads store none.
// After each edit, both services quiesce and the finished document is compacted with the timer
// stopped. compact-B/op reports that later pass separately; no earlier document's queued
// compaction can allocate inside the next edit's timed window.
func BenchmarkAgentEdit(b *testing.B) {
	for _, size := range []struct {
		name  string
		bytes int
	}{
		{"size=100KiB", 100 << 10},
		{"size=1MiB", 1 << 20},
	} {
		b.Run(size.name, func(b *testing.B) {
			fixture := newAgentEditFixture(b, proseMarkdown(b, size.bytes))
			b.Run("warm", func(b *testing.B) { fixture.runEdit(b, agentEditRow{room: warmRoom}) })
			b.Run("warm-owed", func(b *testing.B) { fixture.runEdit(b, agentEditRow{room: warmRoom, owed: true}) })
			b.Run("cold", func(b *testing.B) { fixture.runEdit(b, agentEditRow{room: coldRoom}) })
			b.Run("load", func(b *testing.B) { fixture.runRead(b, 0, false) })
			b.Run("render", func(b *testing.B) { fixture.runRead(b, 0, true) })
			b.Run("warm-anchored", func(b *testing.B) {
				fixture.runEdit(b, agentEditRow{room: warmRoom, anchors: agentEditAnchors})
			})
			b.Run("cold-anchored", func(b *testing.B) {
				fixture.runEdit(b, agentEditRow{room: coldRoom, anchors: agentEditAnchors})
			})
			// The anchored load and render rows are rows of their own rather than rows under
			// cold-anchored, since a row that calls b.Run is not measured itself, and -bench reads a
			// slash as a level: selecting a row named cold-anchored/load would first run cold-anchored
			// once in the same process, and job.sh measures each bounded row and each row its bound
			// subtracts in a process of its own.
			b.Run("cold-anchored-load", func(b *testing.B) { fixture.runRead(b, agentEditAnchors, false) })
			b.Run("cold-anchored-render", func(b *testing.B) { fixture.runRead(b, agentEditAnchors, true) })
			b.Run("behind", func(b *testing.B) { fixture.runEdit(b, agentEditRow{room: behindRoom}) })
			b.Run("settle/warm", func(b *testing.B) { fixture.runEdit(b, agentEditRow{room: warmRoom, settle: true}) })
			b.Run("settle/cold", func(b *testing.B) { fixture.runEdit(b, agentEditRow{room: coldRoom, settle: true}) })
			b.Run("owed-deferred", func(b *testing.B) { fixture.runEdit(b, agentEditRow{room: coldRoom, deferred: true}) })
			// The same warm edit on a document holding one block the writer rule marks
			// (pmdoc.VerbatimTextCause), right after the edited paragraph or in the first section,
			// far from it: a splice that must decide a kept marked block again reads that block
			// (layout_splice.go's splicer.decide), so the edit's cost depends on where such a block
			// stands, and both cases are rows.
			beside := newAgentEditFixture(b, markedProseMarkdown(b, size.bytes, true))
			apart := newAgentEditFixture(b, markedProseMarkdown(b, size.bytes, false))
			b.Run("warm-marked-beside", func(b *testing.B) { beside.runEdit(b, agentEditRow{room: warmRoom}) })
			b.Run("warm-marked-apart", func(b *testing.B) { apart.runEdit(b, agentEditRow{room: warmRoom}) })
			// The same warm edit on a document that ends in asks and checks, the blocks whose
			// carry units every render records (the census), which the plain prose holds none of.
			checks := newAgentEditFixture(b, asksChecksProseMarkdown(b, size.bytes))
			b.Run("warm-asks-checks", func(b *testing.B) { checks.runEdit(b, agentEditRow{room: warmRoom}) })
		})
	}
}

// agentEditMarkedBlock is the block markedProseMarkdown adds: a paragraph holding an inline HTML
// node, text the renderer writes as it stands, which the writer rule marks
// (pmdoc.VerbatimTextCause).
const agentEditMarkedBlock = "A paragraph the writer rule marks holds <span>inline HTML</span>.\n\n"

// markedProseMarkdown is proseMarkdown of size with agentEditMarkedBlock after one section's
// paragraph: the paragraph BenchmarkAgentEdit edits (agentEditFixture.editedSection) where beside,
// and the first section's otherwise.
func markedProseMarkdown(tb testing.TB, size int, beside bool) string {
	tb.Helper()
	markdown := proseMarkdown(tb, size)
	section := 0
	if beside {
		section = strings.Count(markdown, "## Section ") / 2
	}
	at := strings.Index(markdown, fmt.Sprintf("Paragraph %d holds", section))
	if at < 0 || !strings.Contains(markdown[at:], "\n\n") {
		tb.Fatalf("the prose holds no paragraph of section %d", section)
	}
	end := at + strings.Index(markdown[at:], "\n\n") + len("\n\n")
	return markdown[:end] + agentEditMarkedBlock + markdown[end:]
}

// asksChecksProseMarkdown is proseMarkdown followed by 100 asks and 100 checks, one after the
// other, the prose cut so the document stays under size bytes as stored: as many of each as the
// 1 MiB prose, near a document's element limit, can hold beside it. The prose leaves 8 KiB for
// what the render adds, each ask's defaulted attributes and the prose's last whole section.
func asksChecksProseMarkdown(tb testing.TB, size int) string {
	tb.Helper()
	var blocks strings.Builder
	for block := range 100 {
		fmt.Fprintf(&blocks, "\n\n:::ask{#q%d urgency=\"low\"}\nShip part %d now?\n\n- Yes: Now.\n- No: Later.\n:::", block, block)
		fmt.Fprintf(&blocks, "\n\n:::check{#k%d subject=\"code\" program=\"worker\"}\nPart %d passes its check.\n:::", block, block)
	}
	return strings.TrimRight(proseMarkdown(tb, size-blocks.Len()-8<<10), "\n") + blocks.String() + "\n"
}

// agentEditSettlePasses bounds the settlements settleForBench runs one after another: a
// settlement that still leaves one armed after this many is stuck re-arming, and the row's
// requireSettlementEnded says so.
const agentEditSettlePasses = 4

// settleForBench runs, as one pass, what the edit leaves for later through its settlement: the
// drain of artifactID's live appends to persistence, which arm the settlement as they land, then
// the settlement the edit armed, an hour out, taken as its timer's firing takes it and run
// (settleNow), then each settlement that one leaves armed - a retry, or the one a room its load
// opened arms for a document that owed one - taken and run the same way. Like
// settleCurrentGeneration it waits for persistence before settlement, but accepts a benchmark
// handle. A settlement that never returns fails the row rather than hanging it. It answers how
// many settlements it ran.
func (f *agentEditFixture) settleForBench(b *testing.B, artifactID string) int {
	b.Helper()
	f.drainRoomAppends(b, artifactID)
	f.takeArmedSettlement(artifactID)
	for passes := 1; ; passes++ {
		testwait.Returns(b, "the settlement of "+artifactID+" to end", func() { settleNow(f.service, artifactID) })
		if passes == agentEditSettlePasses || !f.takeArmedSettlement(artifactID) {
			return passes
		}
	}
}

// takeArmedSettlement stops the settlement timer artifactID's room holds armed, as that timer's
// firing takes it, and reports whether one was armed: the settlement it would have run is then the
// caller's to run, and no second one runs beside it.
func (f *agentEditFixture) takeArmedSettlement(artifactID string) bool {
	state := f.service.lockExistingState(artifactID)
	if state == nil {
		return false
	}
	defer f.service.unlockState(artifactID, state)
	return f.service.stopSettleTimer(state.settle)
}

// requireSettlementEnded fails a settle row whose settlement did not run to its end: the
// document still owes one, or its room still settles, failed, or holds a settlement armed
// (cold_edit_test.go waits for the same two).
func (f *agentEditFixture) requireSettlementEnded(b *testing.B, artifactID string) {
	b.Helper()
	owed, err := settlementPending(context.Background(), f.database.Pool, artifactID)
	if err != nil {
		b.Fatalf("read whether %s owes a settlement: %v", artifactID, err)
	}
	if underway := settlementUnderway(f.service, artifactID); owed || underway {
		b.Fatalf("the settlement of %s did not run to its end: settlement owed %t, underway %t", artifactID, owed, underway)
	}
}

// coldLoadRendering is the one render the head's cold edit makes of the document its load
// decoded, the edit's own call (Service.ColdLoadRenderingForTest), read in ctx's joined
// transaction. agent_edit_bench_hooks_test.go installs it. job.sh lists that file in copySkipped,
// so in the base tree it stays nil and renderLoaded makes the calls that tree has.
var coldLoadRendering func(ctx context.Context, service *Service, artifactID string, fork *crdt.Doc) (string, error)

// leaveIndexOwed marks artifactID's block index owed and lowers the bound of the blocks a write
// indexes in its own request below the document's, so the edit that follows leaves the index to
// the reconciliation; restore puts the bound back. agent_edit_bench_hooks_test.go installs it. In
// the base tree, whose edit pays an owed index whatever its size, it stays nil, and the
// owed-deferred row measures nothing there.
var leaveIndexOwed func(tb testing.TB, service *Service, artifactID string) (restore func())

// renderLoaded is the render arm: the one render the cold edit's load makes of fork, the document
// it decoded of artifactID (coldLoadRendering), answering its markdown. The base's cold edit
// renders no layout, so in that tree the arm is the comparison measurement made by the calls the
// head's cold edit makes that the base has, treeOfUnshared and layoutRenderingOf.
func (f *agentEditFixture) renderLoaded(ctx context.Context, artifactID string, fork *crdt.Doc) (string, error) {
	if coldLoadRendering != nil {
		return coldLoadRendering(ctx, f.service, artifactID, fork)
	}
	valid, err := treeOfUnshared(fork, pmdoc.CurrentSchemaContext())
	if err != nil {
		return "", err
	}
	rendering, err := layoutRenderingOf(valid.Node())
	if err != nil {
		return "", err
	}
	return rendering.markdown, nil
}

// joinedRead opens a transaction joined with Service.Join, as commitAgentEdit opens the edit's,
// for the render arm to read in; end rolls it back, since the arm writes nothing.
func (f *agentEditFixture) joinedRead(b *testing.B) (joined context.Context, end func()) {
	b.Helper()
	ctx := context.Background()
	tx, err := f.database.Pool.Begin(ctx)
	if err != nil {
		b.Fatalf("begin the render arm's transaction: %v", err)
	}
	joined, ledger := f.service.Join(ctx, tx)
	return joined, func() {
		ledger.Discard()
		_ = tx.Rollback(ctx)
	}
}

// reconcileBlockIndex runs the block-index reconciliation a deployment runs every
// BlockIndexReconcileInterval, a tick at a time until one finds no document owing an index, as
// index_test.go's owed rows run it.
func (f *agentEditFixture) reconcileBlockIndex(b *testing.B) {
	b.Helper()
	for range 4 {
		tick, err := f.service.ReconcileBlockIndex(context.Background(), BlockIndexCursors{}, nil)
		if err != nil {
			b.Fatalf("reconcile the block index: %v", err)
		}
		if tick.Documents == 0 {
			return
		}
	}
}

// indexOwed reports whether artifactID's block index is owed (index_test.go's owed rows read the
// same).
func (f *agentEditFixture) indexOwed(b *testing.B, artifactID string) bool {
	b.Helper()
	var owed bool
	if err := f.database.Pool.QueryRow(context.Background(), `
		select version is null or store_owed_at is not null
		from document_block_versions where artifact_id = $1
	`, artifactID).Scan(&owed); err != nil {
		b.Fatalf("read whether the block index of %s is owed: %v", artifactID, err)
	}
	return owed
}

// agentEditFixture is one document service on a database of its own, with the websocket the warm
// rows' peer connects to, and the prose every document it makes holds.
type agentEditFixture struct {
	database *store.Store
	service  *Service
	// server serves service's document websocket with every socket's schema version rewritten to
	// one the fleet does not admit, so the peer it admits is read-only on an open issue.
	server   *httptest.Server
	markdown string
	// sections is how many numbered sections the prose holds, one paragraph each.
	sections int
	// other is the second envoy-dispatch task on the same database, whose append leaves this
	// process's room behind the head. It lives as long as the fixture: a row's own b runs its
	// cleanups after each of its runs, so a task made on it would be shut down under the next run.
	other *Service
	// documents numbers the issues, artifacts and comments the fixture makes, so each iteration's
	// document is its own.
	documents atomic.Int64
	comments  atomic.Int64
}

// newAgentEditFixture builds the service every row of one size measures on, holding its rooms
// resident (as holdRoomsResident does) so a row's room goes only where the row evicts it, and
// settling nothing on a timer, so each row runs the settlement it measures and no other.
func newAgentEditFixture(b *testing.B, markdown string) *agentEditFixture {
	b.Helper()
	database := storetest.Open(b)
	fixture := &agentEditFixture{
		database: database,
		service:  newAgentEditService(b, database),
		other:    newAgentEditService(b, storetest.SecondProcess(b, database)),
		markdown: markdown,
		sections: strings.Count(markdown, "## Section "),
	}
	if fixture.sections < 3 {
		b.Fatalf("the prose holds %d sections, too few to edit one in the middle", fixture.sections)
	}
	fixture.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The socket presents a schema version the live fleet does not admit, so its admission is
		// read-only whatever the page is (Service.authorize), and
		// the Hocuspocus token the peer sends is answered from that same admission
		// (authorizeSchemaVersion), so the peer is granted the readonly scope.
		query := r.URL.Query()
		query.Set("schema_version", agentEditMismatchedSchema)
		query.Del("schema_creatable")
		r.URL.RawQuery = query.Encode()
		fixture.service.ServeHTTP(w, r)
	}))
	testcleanup.Add(b, fixture.server.Close)
	return fixture
}

// newAgentEditService is one document service on database, shut down when the benchmark ends.
func newAgentEditService(b *testing.B, database *store.Store) *Service {
	b.Helper()
	deps := testServiceDeps(database)
	// Nothing settles on a timer: a row measures the settlement it runs itself (settleForBench),
	// and a settlement firing under another row would load a room the row measures without one.
	deps.Settle = time.Hour
	service := New(deps)
	// ygo's idle sweeper reads its timeout from the first room the service loads, so this is set
	// before any room of it loads (holdRoomsResident).
	service.srv.RoomIdleTimeout = heldRoomIdleTimeout
	testcleanup.Add(b, func() {
		if err := docstest.Shutdown(b, context.Background(), service); err != nil {
			b.Errorf("shutdown the agent edit benchmark's service: %v", err)
		}
	})
	return service
}

// editedSection is the section the measured edit rewrites: the one in the middle of the document,
// so the anchored rows' anchors lie on both sides of it.
func (f *agentEditFixture) editedSection() int { return f.sections / 2 }

// editedPhrase is the phrase the edit replaces, the opening of the edited section's paragraph,
// which stands once in the document and which no anchor covers.
func (f *agentEditFixture) editedPhrase() string {
	return fmt.Sprintf("Paragraph %d holds", f.editedSection())
}

// runEdit measures one committed agent edit of the row's kind per iteration, or, for a settle or
// deferred row, the pass that edit leaves for later. Every iteration builds its own document,
// holds or refuses its room, and lets the room go again, all outside the timer.
func (f *agentEditFixture) runEdit(b *testing.B, row agentEditRow) {
	if row.deferred && leaveIndexOwed == nil {
		b.Skip("this tree's edit pays an owed block index whatever the document's size, so it leaves the reconciliation none")
	}
	var storedTrees, caughtUp int64
	var compactBytes, reconcileBytes uint64
	var settlePasses int
	b.ReportAllocs()
	b.ResetTimer()
	for iteration := range b.N {
		b.StopTimer()
		artifactID := f.newDocument(b, row.anchors)
		if row.owed && dropTreeTotals != nil {
			if err := dropTreeTotals(b, f.database.Pool, artifactID); err != nil {
				b.Fatalf("drop the stored totals of %s: %v", artifactID, err)
			}
		}
		var peer *benchPeer
		if row.room == coldRoom {
			f.refuseResidentRoom(b, artifactID, "before the cold edit")
		} else {
			peer = f.holdRoom(b, artifactID)
		}
		if row.room == behindRoom {
			f.appendOnTheOtherProcess(b, artifactID)
		}
		// The replacement names the document, so no two iterations of the benchmark write one
		// markdown: a version whose display tree another row's version already stored would add
		// no row of its own (storedTreeRows).
		replacement := fmt.Sprintf("Paragraph %d keeps edit %d of %s", f.editedSection(), iteration, artifactID)
		switch {
		case row.settle:
			// The edit the measured settlement is armed by is the row's own edit, made outside
			// the timer.
			f.commitAgentEdit(b, artifactID, f.editedPhrase(), replacement)
			if row.room == coldRoom {
				f.refuseResidentRoom(b, artifactID, "after the cold edit and before its settlement")
			}
		case row.deferred:
			func() {
				restore := leaveIndexOwed(b, f.service, artifactID)
				defer restore()
				f.commitAgentEdit(b, artifactID, f.editedPhrase(), replacement)
			}()
			if !f.indexOwed(b, artifactID) {
				b.Fatalf("the edit of %s paid its owed block index, want it left to the reconciliation", artifactID)
			}
		}
		before := f.storedTreeRows(b)
		b.StartTimer()
		switch {
		case row.settle:
			settlePasses += f.settleForBench(b, artifactID)
		case row.deferred:
			f.reconcileBlockIndex(b)
		case row.room == behindRoom:
			caughtUp += f.catchUpToHead(b, artifactID)
			f.commitAgentEdit(b, artifactID, f.editedPhrase(), replacement)
		default:
			f.commitAgentEdit(b, artifactID, f.editedPhrase(), replacement)
		}
		b.StopTimer()
		storedTrees += f.storedTreeRows(b) - before
		switch {
		case row.settle:
			f.requireSettlementEnded(b, artifactID)
		case row.deferred && f.indexOwed(b, artifactID):
			b.Fatalf("the block index of %s is still owed after the reconciliation", artifactID)
		}
		f.checkEdit(b, row, artifactID, replacement)
		f.releaseDocument(b, peer, artifactID)
		for _, service := range []*Service{f.service, f.other} {
			if err := service.Quiesce(context.Background()); err != nil {
				b.Fatalf("quiesce after the edit of %s: %v", artifactID, err)
			}
		}
		if row.owed {
			var reconcileBefore, reconcileAfter runtime.MemStats
			runtime.ReadMemStats(&reconcileBefore)
			f.reconcileBlockIndex(b)
			runtime.ReadMemStats(&reconcileAfter)
			reconcileBytes += reconcileAfter.TotalAlloc - reconcileBefore.TotalAlloc
			if f.indexOwed(b, artifactID) {
				b.Fatalf("the block index of %s is still owed after the reconciliation", artifactID)
			}
		}
		var compactBefore, compactAfter runtime.MemStats
		runtime.ReadMemStats(&compactBefore)
		deleted, err := NewPgVersioned(f.database).Compact(context.Background(), artifactID, 1)
		runtime.ReadMemStats(&compactAfter)
		compactBytes += compactAfter.TotalAlloc - compactBefore.TotalAlloc
		if err != nil {
			b.Fatalf("compact after the edit of %s: %v", artifactID, err)
		}
		if row.anchors > 0 && deleted == 0 {
			b.Fatalf("the anchored document %s compacted no update rows", artifactID)
		}
		b.StartTimer()
	}
	b.StopTimer()
	b.ReportMetric(float64(compactBytes)/float64(b.N), "compact-B/op")
	if row.owed {
		b.ReportMetric(float64(reconcileBytes)/float64(b.N), "reconcile-B/op")
	}
	if row.settle {
		b.ReportMetric(float64(settlePasses)/float64(b.N), "settle-passes")
	}
	b.ReportMetric(float64(len(f.markdown)), "markdown-bytes")
	b.ReportMetric(float64(storedTrees)/float64(b.N), "store-version-trees")
	if row.room == behindRoom {
		b.ReportMetric(float64(caughtUp)/float64(b.N), "catch-up-wait-ns")
	}
}

// checkEdit fails the row unless its iteration changed the document, and unless the room stood
// where the row says: a cold edit loads none (TestAColdWriteLoadsNoRoom's check after the
// publish), a warm one keeps the room it was made in, and a cold edit's settlement loads the room
// it settles.
func (f *agentEditFixture) checkEdit(b *testing.B, row agentEditRow, artifactID, replacement string) {
	b.Helper()
	switch {
	case row.room == coldRoom && !row.settle:
		if f.service.roomHeld(artifactID) {
			b.Fatalf("the cold edit of %s loaded a room", artifactID)
		}
	case row.room == coldRoom && row.settle:
		if f.service.srv.GetDoc(artifactID) == nil {
			b.Fatalf("the cold edit's settlement of %s loaded no room", artifactID)
		}
	default:
		if f.service.srv.GetDoc(artifactID) == nil {
			b.Fatalf("the room of %s did not stay resident across the edit", artifactID)
		}
	}
	f.drainRoomAppends(b, artifactID)
	if markdown := f.storedRendering(b, artifactID); !strings.Contains(markdown, replacement) {
		b.Fatalf("the document %s does not hold %q after the edit", artifactID, replacement)
	}
}

// runRead measures, on a stored history it never writes to, what a cold edit pays before it
// changes anything: load, the s.persistence.Load and buildFork that coldFork makes, and render,
// the one render the cold edit's load makes of the document that load decoded (renderLoaded), in
// a transaction joined as the edit's is. Each iteration runs the row's calls on the same history,
// and the check outside the timer is that they answered the document the store holds.
func (f *agentEditFixture) runRead(b *testing.B, anchors int, render bool) {
	artifactID := f.newDocument(b, anchors)
	f.refuseResidentRoom(b, artifactID, "before the reads")
	want := f.storedRendering(b, artifactID)
	var storedTrees int64
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		rows := f.storedTreeRows(b)
		var fork *crdt.Doc
		ctx, end := context.Background(), func() {}
		if render {
			fork = f.loadFork(b, artifactID)
			ctx, end = f.joinedRead(b)
		}
		b.StartTimer()
		var markdown string
		if render {
			var err error
			if markdown, err = f.renderLoaded(ctx, artifactID, fork); err != nil {
				b.Fatalf("render the stored document of %s: %v", artifactID, err)
			}
		} else {
			fork = f.loadFork(b, artifactID)
		}
		b.StopTimer()
		end()
		storedTrees += f.storedTreeRows(b) - rows
		if !render {
			markdown = forkMarkdown(b, artifactID, fork)
		}
		if markdown != want {
			b.Fatalf("the row read %d bytes of %s, want the stored document's %d", len(markdown), artifactID, len(want))
		}
		b.StartTimer()
	}
	b.StopTimer()
	for _, service := range []*Service{f.service, f.other} {
		if err := service.Quiesce(context.Background()); err != nil {
			b.Fatalf("quiesce after reading %s: %v", artifactID, err)
		}
	}
	b.ReportMetric(float64(len(f.markdown)), "markdown-bytes")
	b.ReportMetric(float64(storedTrees)/float64(b.N), "store-version-trees")
}

// commitAgentEdit is one committed agent edit through the sequence the edits route runs: the
// transaction, Service.Join, ApplyOps with one replace and no summary, SnapshotVersion for the
// edit that changed the document, and Ledger.Commit, which publishes (api/artifacts.go's
// applyEdits).
func (f *agentEditFixture) commitAgentEdit(b *testing.B, artifactID, find, with string) {
	b.Helper()
	ctx := context.Background()
	tx, err := f.database.Pool.Begin(ctx)
	if err != nil {
		b.Fatalf("begin the edit's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }() // After the commit the rollback does nothing; before it, it undoes the edit.
	joined, ledger := f.service.Join(ctx, tx)
	defer ledger.Discard()
	outcome, err := f.service.ApplyOps(joined, artifactID, []model.EditOp{{Op: "replace", Find: find, With: with}}, agentEditActor, nil)
	if err != nil {
		b.Fatalf("the agent's edit of %s: %v", artifactID, err)
	}
	if !outcome.Changed {
		b.Fatalf("the agent's edit of %s changed nothing", artifactID)
	}
	if _, err := f.service.SnapshotVersion(joined, artifactID, agentEditActor); err != nil {
		b.Fatalf("version the agent's edit of %s: %v", artifactID, err)
	}
	if err := ledger.Commit(ctx); err != nil {
		b.Fatalf("commit the agent's edit of %s: %v", artifactID, err)
	}
}

// newDocument stores one more document of the fixture's prose, on an issue of its own, as artifact
// creation does: CreateDocument, which writes the document's row and its node (QueueNewArtifact),
// seeds its text and writes and indexes its version 1 (WriteDocumentText), in one transaction.
// The fixture records no creation event, so what the node write and the index stated is appended at
// none (graphstore.NoEvent). A version past the write's bound (deferBlockIndexBlocks) leaves its
// blocks owed to the block-index reconciliation, which a deployment runs every
// BlockIndexReconcileInterval; it runs here once the create has committed, so every document a row
// edits holds the index of its version 1, as a document an agent edits has by then. With anchors
// above zero it then opens that many anchored comments over it, each on a phrase of a text block
// of its own and none on the edited paragraph (anchorSites), each written as the comment route
// writes one: MarkQuote, then the comment row carrying the anchor it returned. The marks of one
// document are written in one transaction, which each iteration of an anchored row pays before its
// timer starts; the comment route's one transaction each leaves the same document behind.
func (f *agentEditFixture) newDocument(b *testing.B, anchors int) string {
	b.Helper()
	number := int(f.documents.Add(1))
	issueKey := fmt.Sprintf("BENCH-%d", number)
	project := "BENCH"
	var artifactID string
	f.commit(b, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			insert into projects (key, name, default_assignee) values ('BENCH', 'Benchmark', 'alice')
			on conflict (key) do nothing
		`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			insert into issues (key, project_key, number, title, created_by, rank)
			values ($1, 'BENCH', $2, 'Benchmark', '{"kind":"user","id":"alice"}', 'U')
		`, issueKey, number); err != nil {
			return err
		}
		artifact, written, err := CreateDocument(ctx, f.service, NewArtifact{
			IssueKey: &issueKey, Project: &project, RefPrefix: issueKey,
			Slug: fmt.Sprintf("benchmark-%d", number), Name: "benchmark.md", CreatedBy: agentEditCommenter,
		}, f.markdown)
		if err != nil {
			return err
		}
		artifactID = artifact.ID
		if err := causeInWritePhase(ctx, tx, written.Node, graphstore.NoEvent); err != nil {
			return err
		}
		return causeInWritePhase(ctx, tx, written.Blocks, graphstore.NoEvent)
	})
	for range 4 {
		tick, err := f.service.ReconcileBlockIndex(context.Background(), BlockIndexCursors{}, nil)
		if err != nil {
			b.Fatalf("index the fixture's document: %v", err)
		}
		if tick.Documents == 0 {
			break
		}
	}
	if anchors == 0 {
		return artifactID
	}
	sites := f.anchorSites(b, anchors)
	f.commit(b, func(ctx context.Context, tx pgx.Tx) error {
		for _, site := range sites {
			id := fmt.Sprintf("00000000-0000-4000-8000-%012d", f.comments.Add(1))
			anchored, err := f.service.MarkQuote(ctx, artifactID, MarkSpec{Kind: MarkComment, ID: id, By: agentEditCommenter}, site.quote, site.occurrence)
			if err != nil {
				return fmt.Errorf("anchor a comment on %q: %w", site.quote, err)
			}
			if anchored.Quote != site.quote {
				return fmt.Errorf("the comment on %q anchored %q", site.quote, anchored.Quote)
			}
			anchor := model.Anchor{ArtifactID: artifactID, MarkID: id, Version: 1, Quote: anchored.Quote}
			if anchored.BlockID != "" {
				anchor.BlockID = &anchored.BlockID
			}
			encoded, err := json.Marshal(anchor)
			if err != nil {
				return err
			}
			// The comment's owner is the document's issue: a row names one owner
			// (comments_one_owner).
			if _, err := tx.Exec(ctx, `
				insert into comments (id, issue_key, author, body, anchor)
				values ($1, $2, '{"kind":"user","id":"alice"}', 'Anchored comment', $3)
			`, id, issueKey, encoded); err != nil {
				return err
			}
		}
		return nil
	})
	return artifactID
}

// anchorSite is one quote an anchored comment covers, with the occurrence that tells it from the
// same text elsewhere in the document (pmdoc.FindQuote's zero-based occurrence), nil where the
// quote stands once.
type anchorSite struct {
	quote      string
	occurrence *int
}

// anchorSites spreads anchors evenly over the document's sections, never over the edited one.
// A section's paragraph opening stands once in the document, so it needs no occurrence; where
// there are fewer sections than anchors - 58 sections at 100 KiB - a section carries a second
// anchor on a list item of its own, a block of its own, found by the occurrence its section
// number is, since every section holds the same item text.
func (f *agentEditFixture) anchorSites(b *testing.B, anchors int) []anchorSite {
	b.Helper()
	usable := make([]int, 0, f.sections)
	for section := range f.sections {
		if section != f.editedSection() {
			usable = append(usable, section)
		}
	}
	if anchors > 3*len(usable) {
		b.Fatalf("%d anchors over %d sections: a section holds three anchorable blocks", anchors, len(usable))
	}
	sites := make([]anchorSite, 0, anchors)
	taken := make(map[int]int, len(usable))
	for index := range anchors {
		section := usable[index*len(usable)/anchors]
		occurrence := section
		switch taken[section] {
		case 0:
			sites = append(sites, anchorSite{quote: fmt.Sprintf("Paragraph %d holds", section)})
		case 1:
			sites = append(sites, anchorSite{quote: "the first item", occurrence: &occurrence})
		default:
			sites = append(sites, anchorSite{quote: "the third item", occurrence: &occurrence})
		}
		taken[section]++
	}
	return sites
}

// commit runs write inside a transaction joined with Service.Join and commits it.
func (f *agentEditFixture) commit(b *testing.B, write func(ctx context.Context, tx pgx.Tx) error) {
	b.Helper()
	ctx := context.Background()
	tx, err := f.database.Pool.Begin(ctx)
	if err != nil {
		b.Fatalf("begin the fixture's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }() // After the commit the rollback does nothing; before it, it undoes the write.
	joined, ledger := f.service.Join(ctx, tx)
	defer ledger.Discard()
	if err := write(joined, tx); err != nil {
		b.Fatalf("write the fixture's document: %v", err)
	}
	if err := ledger.Commit(ctx); err != nil {
		b.Fatalf("commit the fixture's document: %v", err)
	}
}

// holdRoom opens the document's room and keeps it resident for the iteration: a read-only peer,
// running in a child copy of this test binary, admitted by a schema version the fleet does not
// admit.
func (f *agentEditFixture) holdRoom(b *testing.B, artifactID string) *benchPeer {
	b.Helper()
	peer := startBenchPeer(b, f.server.URL, artifactID, agentEditPeerLogin)
	peer.connect(b, "readonly", writeCorpusSha256(f.storedRendering(b, artifactID)))
	if f.service.srv.GetDoc(artifactID) == nil {
		b.Fatalf("no room of %s is resident after its read-only peer connected", artifactID)
	}
	return peer
}

// refuseResidentRoom fails the row where a room of the document is resident, which is what makes
// a cold row's write a cold one (TestAColdWriteLoadsNoRoom).
func (f *agentEditFixture) refuseResidentRoom(b *testing.B, artifactID, when string) {
	b.Helper()
	if f.service.srv.GetDoc(artifactID) != nil || f.service.roomHeld(artifactID) {
		b.Fatalf("a room of %s is resident %s; nothing here is measured cold", artifactID, when)
	}
}

// releaseDocument ends the iteration's hold on the document: the peer leaves, and the room, held
// resident by this service, is evicted, so the next iteration's document is the only one the
// service holds.
func (f *agentEditFixture) releaseDocument(b *testing.B, peer *benchPeer, artifactID string) {
	b.Helper()
	if peer != nil {
		peer.leave(b)
	}
	if f.service.srv.GetDoc(artifactID) == nil {
		return
	}
	if err := f.service.Evict(context.Background(), artifactID); err != nil {
		b.Fatalf("evict the room of %s: %v", artifactID, err)
	}
	testwait.Until(b, "the room of "+artifactID+" to close", func() (string, bool) {
		live := f.service.srv.GetDoc(artifactID) != nil
		return fmt.Sprintf("live document %t", live), !live
	})
}

// drainRoomAppends waits for every live update of the room to reach its persistence and land, so
// the store holds what the edit published before the row reads it back; a document no room holds
// has nothing to wait for.
func (f *agentEditFixture) drainRoomAppends(b *testing.B, artifactID string) {
	b.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), agentEditSettleBound)
	defer cancel()
	if err := f.service.waitForPendingUpdates(ctx, artifactID); err != nil {
		b.Fatalf("wait for %s's live updates to reach persistence: %v", artifactID, err)
	}
	if err := f.service.waitForDurableAppends(ctx, artifactID); err != nil {
		b.Fatalf("wait for %s's appends to become durable: %v", artifactID, err)
	}
}

// loadFork is the load half of a cold write: the stored history read and decoded under a client
// of its own, the calls coldFork makes (s.persistence.Load, buildFork).
func (f *agentEditFixture) loadFork(b *testing.B, artifactID string) *crdt.Doc {
	b.Helper()
	loaded, err := f.service.persistence.Load(context.Background(), artifactID)
	if err != nil {
		b.Fatalf("load the stored history of %s: %v", artifactID, err)
	}
	fork, err := buildFork(crdt.NewClientID(), loaded.Update)
	if err != nil {
		b.Fatalf("decode the stored history of %s: %v", artifactID, err)
	}
	return fork
}

// storedRendering is the document the store holds, rendered as a peer renders what it syncs
// (peerMarkdown): the text a row checks its edit changed, and the text the warm row's peer waits
// for before it says it is connected.
func (f *agentEditFixture) storedRendering(b *testing.B, artifactID string) string {
	b.Helper()
	return forkMarkdown(b, artifactID, f.loadFork(b, artifactID))
}

// forkMarkdown is the document fork holds of artifactID, rendered as a peer renders what it syncs.
func forkMarkdown(b *testing.B, artifactID string, fork *crdt.Doc) string {
	b.Helper()
	tree, err := treeOf(fork)
	if err != nil {
		b.Fatalf("read the stored document of %s: %v", artifactID, err)
	}
	markdown, err := pmdoc.Render(tree)
	if err != nil {
		b.Fatalf("render the stored document of %s: %v", artifactID, err)
	}
	return markdown
}

// storedTreeRows is how many display trees the database holds. The rise across a measured
// iteration reports any display-tree cache writes that iteration made. Each replacement names
// its own document, so a cache store cannot hide behind another iteration's identical markdown.
func (f *agentEditFixture) storedTreeRows(b *testing.B) int64 {
	b.Helper()
	var rows int64
	if err := f.database.Pool.QueryRow(context.Background(), `select count(*) from text_trees`).Scan(&rows); err != nil {
		b.Fatalf("count the stored display trees: %v", err)
	}
	return rows
}

// otherProcess is the second envoy-dispatch task serving the same database, on a pool of its own
// as a second task has (storetest.SecondProcess, process_pair_test.go's newProcessPair). It runs
// no room sync, so a room of this process takes what it appends only where a row catches that
// room up.
func (f *agentEditFixture) otherProcess() *Service {
	return f.other
}

// appendOnTheOtherProcess has the other task edit the document's last paragraph, which it writes
// from the store, holding no room of its own: one stored row this process's room does not hold,
// which leaves that room behind the durable head until its catch-up takes the row in.
func (f *agentEditFixture) appendOnTheOtherProcess(b *testing.B, artifactID string) {
	b.Helper()
	last := f.sections - 1
	ops := []model.EditOp{{
		Op:   "replace",
		Find: fmt.Sprintf("Paragraph %d holds", last),
		With: fmt.Sprintf("Paragraph %d was written by the other task and holds", last),
	}}
	if _, err := joinedApplyOps(f.otherProcess(), artifactID, ops, agentEditActor, nil); err != nil {
		b.Fatalf("the other task's edit of %s: %v", artifactID, err)
	}
	if !f.roomStandsBehind(b, artifactID) {
		b.Fatalf("the room of %s stands at the head after the other task's append; nothing here is measured behind", artifactID)
	}
}

// roomStandsBehind reports whether this process's room for the document stands behind the
// document's durable head (room_behind_head_test.go's roomBehind).
func (f *agentEditFixture) roomStandsBehind(b *testing.B, artifactID string) bool {
	b.Helper()
	live := f.service.srv.GetDoc(artifactID)
	if live == nil {
		b.Fatalf("no room of %s is resident", artifactID)
	}
	cursor := f.service.cursorOf(live)
	if cursor == nil {
		b.Fatalf("the resident room of %s lists no cursor", artifactID)
	}
	var head int64
	if err := f.database.Pool.QueryRow(context.Background(), `
		select coalesce(max(version), 0) from doc_updates where artifact_id = $1
	`, artifactID).Scan(&head); err != nil {
		b.Fatalf("read the durable head of %s: %v", artifactID, err)
	}
	return cursor.heldThrough() != head
}

// catchUpToHead brings the room to the durable head and returns elapsed nanoseconds.
// The fixture schedules no roomCatchUps, so it runs the catch-up explicitly and then measures
// a warm edit. readFork would otherwise use coldFork for a room still behind.
func (f *agentEditFixture) catchUpToHead(b *testing.B, artifactID string) int64 {
	b.Helper()
	live := f.service.srv.GetDoc(artifactID)
	if live == nil {
		b.Fatalf("no room of %s is resident to catch up", artifactID)
	}
	started := time.Now()
	outcome, err := f.service.catchUpRoom(context.Background(), f.database.Pool, artifactID, live)
	waited := time.Since(started)
	if err != nil {
		b.Fatalf("catch the room of %s up to the head: %v", artifactID, err)
	}
	if outcome != catchUpApplied {
		b.Fatalf("the catch-up of %s took in nothing (outcome %d), want the other task's row applied", artifactID, outcome)
	}
	return waited.Nanoseconds()
}

// benchPeer is a browser holding a room open in a child copy of this test binary, so the document
// it decodes lands in that process's heap and not in the one the benchmark measures. It is
// room_heap_test.go's heapPeerProcess driven from a benchmark: that one's every method takes a
// *testing.T, which a benchmark has none of, and it speaks the same commands to the same child
// (TestMain's runHeapPeerChild).
type benchPeer struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout *bufio.Reader
	stderr *storetest.LockedLog
	done   bool
}

// startBenchPeer starts the child and leaves it waiting for its first command.
func startBenchPeer(tb testing.TB, serverURL, artifactID, login string) *benchPeer {
	tb.Helper()
	// The copy is this test binary, which TestMain runs as the peer where heapPeerChildEnv is 1. In
	// a build without that TestMain this process, which runs the benchmark, would itself be such a
	// copy, and the copy it starts would run the benchmark again.
	if os.Getenv(heapPeerChildEnv) == "1" {
		tb.Fatalf("this process has %s=1 and runs the benchmark: this build of the tests has no TestMain that runs the peer", heapPeerChildEnv)
	}
	cmd := exec.Command(os.Args[0])
	// exec takes the last value of a key, so these replace any value this process's environment
	// holds.
	cmd.Env = append(os.Environ(),
		heapPeerChildEnv+"=1",
		heapPeerURLEnv+"="+serverURL,
		heapPeerRoomEnv+"="+artifactID,
		heapPeerUserEnv+"="+login,
	)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		tb.Fatalf("open the peer's stdin: %v", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		tb.Fatalf("open the peer's stdout: %v", err)
	}
	stderr := &storetest.LockedLog{}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		tb.Fatalf("start the peer's child process: %v", err)
	}
	peer := &benchPeer{cmd: cmd, stdin: stdin, stdout: bufio.NewReader(stdout), stderr: stderr}
	testcleanup.Add(tb, peer.stop)
	return peer
}

// connect has the peer open the room's socket and wait until it holds the document whose
// rendering hashes to wantSHA256, granted scope and no other.
func (p *benchPeer) connect(tb testing.TB, scope, wantSHA256 string) {
	tb.Helper()
	p.send(tb, heapPeerCommand{Op: "connect", Scope: scope, WantSHA256: wantSHA256})
}

// leave closes the peer's socket and waits for the child to exit.
func (p *benchPeer) leave(tb testing.TB) {
	tb.Helper()
	p.send(tb, heapPeerCommand{Op: "leave"})
	_ = p.stdin.Close()
	err := p.cmd.Wait()
	logged := p.stderr.String()
	p.done = true
	p.cmd, p.stdin, p.stdout, p.stderr = nil, nil, nil, nil
	if err != nil {
		tb.Fatalf("the peer's child exited with an error after it left: %v\nstderr: %s", err, logged)
	}
}

// stop kills a child that is still running, for a row that failed before its peer left.
func (p *benchPeer) stop() {
	if p.done || p.cmd == nil {
		return
	}
	p.done = true
	if p.stdin != nil {
		_ = p.stdin.Close()
	}
	if p.cmd.Process != nil {
		_ = p.cmd.Process.Kill()
	}
	_ = p.cmd.Wait()
	p.cmd, p.stdin, p.stdout, p.stderr = nil, nil, nil, nil
}

// send writes one command to the child and waits for its reply, failing on a refusal with what
// the child wrote to its stderr.
func (p *benchPeer) send(tb testing.TB, cmd heapPeerCommand) {
	tb.Helper()
	encoded, err := json.Marshal(cmd)
	if err != nil {
		tb.Fatalf("encode the peer's command %q: %v", cmd.Op, err)
	}
	if _, err := p.stdin.Write(append(encoded, '\n')); err != nil {
		tb.Fatalf("write the peer's command %q: %v\nstderr: %s", cmd.Op, err, p.stderr.String())
	}
	type readResult struct {
		line []byte
		err  error
	}
	replies := make(chan readResult, 1)
	go func() {
		line, readErr := p.stdout.ReadBytes('\n')
		replies <- readResult{line: line, err: readErr}
	}()
	result := testwait.Receive(tb, fmt.Sprintf("the peer's reply to %q", cmd.Op), replies)
	if result.err != nil {
		tb.Fatalf("read the peer's reply to %q: %v\nstderr: %s", cmd.Op, result.err, p.stderr.String())
	}
	var reply heapPeerReply
	if err := json.Unmarshal(bytes.TrimSpace(result.line), &reply); err != nil {
		tb.Fatalf("decode the peer's reply %q: %v\nstderr: %s", result.line, err, p.stderr.String())
	}
	if !reply.OK {
		tb.Fatalf("the peer's command %q failed: %s\nstderr: %s", cmd.Op, reply.Error, p.stderr.String())
	}
}
