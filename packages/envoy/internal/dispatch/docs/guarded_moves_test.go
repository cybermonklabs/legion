package docs

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// waitForGuardMoves waits until no move of a landed guarded part that service started runs
// (moveGuardsLater).
func waitForGuardMoves(t *testing.T, service *Service) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ended := make(chan error, 1)
	go func() { ended <- service.guardMoves.WaitContext(ctx) }()
	if err := testwait.Receive(t, "the moves of the landed guarded parts to end", ended); err != nil {
		t.Fatalf("wait for the moves of the landed guarded parts: %v", err)
	}
}

// guardedRun is a page that keeps typing while the edit it builds on stays missing: base; P, the
// predecessor, which makes a requirement and its text; frames, each what client 72 types at the end
// of that text after the last, each parked on P; and landing, the commit that lands them all once P
// arrives.
type guardedRun struct {
	base, predecessor, landing []byte
	frames                     [][]byte
}

// guardedRunClient is the client of a guardedRun's frames.
const guardedRunClient crdt.ClientID = 72

// makeGuardedRun is a guardedRun of frames of one character each.
func makeGuardedRun(t *testing.T, frames int) guardedRun {
	t.Helper()
	return makeGuardedRunOf(t, frames, 1)
}

// makeGuardedRunOf is a guardedRun of frames of size characters each, letters drawn at random so
// the rows compress no better than typed prose.
func makeGuardedRunOf(t *testing.T, frames, size int) guardedRun {
	t.Helper()
	base := newDocumentCopy(crdt.WithClientID(70))
	testcleanup.Add(t, base.Destroy)
	base.Transact(typeParagraph(base, "Earlier."))
	p := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(base, nil), 71)
	fragment := p.GetXmlFragment(fragmentName)
	requirement := crdt.NewYXmlElement("requirement")
	paragraph := crdt.NewYXmlElement("paragraph")
	run := crdt.NewYXmlText()
	predecessor := docspeer.Transact(p, func(tx *crdt.Transaction) {
		fragment.InsertElement(tx, fragment.Len(), requirement)
		requirement.SetAttribute(tx, pmdoc.BlockIDAttr, "guarded-requirement")
		requirement.InsertElement(tx, 0, paragraph)
		paragraph.InsertText(tx, 0, run)
		run.Insert(tx, 0, "before", nil)
	})
	u := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(p, nil), guardedRunClient)
	text := firstPageText(t, elementOfType(t, u.GetXmlFragment(fragmentName), "requirement"))
	f := guardedRun{base: crdt.EncodeStateAsUpdateV1(base, nil), predecessor: predecessor}
	letters := rand.New(rand.NewPCG(70, 72))
	for range frames {
		typed := make([]byte, size)
		for index := range typed {
			typed[index] = byte('a' + letters.IntN(26))
		}
		f.frames = append(f.frames, docspeer.Transact(u, func(tx *crdt.Transaction) {
			text.Insert(tx, text.Len(), string(typed), nil)
		}))
	}
	landing, err := mergeUpdates(f.frames)
	if err != nil {
		t.Fatal(err)
	}
	f.landing = landing
	return f
}

// storeGuardedRun stores f's base, each frame guarded with its marker, as a room stores what a
// page parks (AppendGuardedUpdate), and P, in a document of its own. It answers the store, the
// document, and the version of each frame's row.
func storeGuardedRun(t *testing.T, f guardedRun) (*store.Store, *PgVersioned, string, []int64) {
	t.Helper()
	db := storetest.Open(t)
	room := createDocument(t, db, "Earlier.")
	p := NewPgVersioned(db)
	appendUpdates(t, p, room, f.base)
	versions := make([]int64, len(f.frames))
	for index, frame := range f.frames {
		version, err := p.AppendGuardedUpdate(context.Background(), room, frame)
		if err != nil {
			t.Fatal(err)
		}
		versions[index] = int64(version)
	}
	appendUpdates(t, p, room, f.predecessor)
	return db, p, room, versions
}

// storeLanding stores update as a landing's commit stores it, an ordinary content change with its
// markers left as they stand, and answers the landing its move takes (moveLandedGuards).
func storeLanding(t *testing.T, p *PgVersioned, room string, update []byte) guardLanding {
	t.Helper()
	ranges, err := insertedRanges(update)
	if err != nil {
		t.Fatal(err)
	}
	version, err := p.AppendUpdatesWithCredit(context.Background(), room, []BrowserUpdate{{Update: update, ContentChanged: true}})
	if err != nil {
		t.Fatal(err)
	}
	return guardLanding{holder: int64(version), ranges: ranges}
}

// rewritesStoredRow matches the statement that rewrites a stored row's bytes.
var rewritesStoredRow = regexp.MustCompile(`(?is)^update\s+doc_updates\s+set\s+update\b`)

// rewritesPerTransaction is how many stored rows each transaction sent rewrites, in order.
func rewritesPerTransaction(sent *storetest.SentStatements) []int {
	var counts []int
	open := false
	for _, statement := range sent.Statements() {
		sql := strings.TrimSpace(statement.SQL)
		switch {
		case strings.EqualFold(sql, "begin"):
			open = true
			counts = append(counts, 0)
		case strings.EqualFold(sql, "commit"), strings.EqualFold(sql, "rollback"):
			open = false
		case open && rewritesStoredRow.MatchString(sql):
			counts[len(counts)-1]++
		}
	}
	return counts
}

// A landing of a run of guarded rows past one batch moves them in more than one transaction, each
// rewriting at most guardMoveRows rows and dropping their markers: once the move has run, no
// marker stands, no frame's row holds the run's client, and a load reads every character typed.
func TestALandingsMoveRewritesItsGuardedRowsInBoundedTransactions(t *testing.T) {
	t.Parallel()
	f := makeGuardedRun(t, guardMoveRows+8)
	db, p, room, frames := storeGuardedRun(t, f)
	landing := storeLanding(t, p, room, f.landing)
	sent := &storetest.SentStatements{}
	if err := NewPgVersioned(storetest.SentStore(t, db, sent)).moveLandedGuards(context.Background(), room, landing); err != nil {
		t.Fatal(err)
	}
	counts := rewritesPerTransaction(sent)
	moved := 0
	for index, count := range counts {
		if count > guardMoveRows {
			t.Errorf("transaction %d of the move rewrote %d rows, past guardMoveRows (%d)", index+1, count, guardMoveRows)
		}
		moved += count
	}
	if len(counts) < 2 {
		t.Errorf("the move rewrote the %d guarded rows in %d transaction, want batches", len(frames), len(counts))
	}
	if moved != len(frames) {
		t.Errorf("the move rewrote %d rows, want the %d guarded rows", moved, len(frames))
	}
	if markers := guardedMarkerCount(t, db, room); markers != 0 {
		t.Errorf("%d markers stand once the move has run", markers)
	}
	for _, row := range storedRows(t, db, room) {
		if slices.Contains(frames, row.version) {
			requireGuardedClient(t, row.update, guardedRunClient, 0, false)
		}
	}
	loaded, err := p.Load(context.Background(), room)
	if err != nil {
		t.Fatal(err)
	}
	if !pageHolds(t, copyPageDocument(t, loaded.Update, 900), f.landing) {
		t.Error("the moved history does not hold the run")
	}
}

// guardedReads is what each reader of a stored history reads, by reader: the document a load and
// a cold read at chosen versions read, each row a single-row read (GetUpdate) reads, and a room's
// load, each as its XML and the ids of its state (describeRead).
func guardedReads(t *testing.T, s *Service, p *PgVersioned, room string, at []int64) map[string]string {
	t.Helper()
	ctx := context.Background()
	reads := make(map[string]string)
	loaded, err := p.Load(ctx, room)
	if err != nil {
		t.Fatal(err)
	}
	reads["load"] = describeRead(t, loaded.Update)
	for _, version := range at {
		state, err := p.MaterializeAt(ctx, room, persistence.Version(version))
		if err != nil {
			t.Fatal(err)
		}
		reads[fmt.Sprint("the cold read at ", version)] = describeRead(t, state)
	}
	for _, row := range storedRows(t, p.store, room) {
		update, _, found, err := p.GetUpdate(ctx, room, persistence.Version(row.version))
		if err != nil || !found {
			t.Fatalf("read row %d alone: found %t, %v", row.version, found, err)
		}
		ids, err := crdt.ContentIDsFromUpdateV1(update)
		if err != nil {
			t.Fatal(err)
		}
		reads[fmt.Sprint("row ", row.version, " alone")] = fmt.Sprint(guardedRangesOf(ids.Inserts), guardedRangesOf(ids.Deletes))
	}
	if err := s.warmLiveDocument(ctx, room); err != nil {
		t.Fatal(err)
	}
	reads["a room's load"] = describeRead(t, crdt.EncodeStateAsUpdateV1(s.srv.GetDoc(room), nil))
	if err := s.srv.CloseRoom(room, true); err != nil {
		t.Fatal(err)
	}
	return reads
}

// describeRead is state's document as XML, and the ids it inserts and deletes, parked ones among
// them.
func describeRead(t *testing.T, state []byte) string {
	t.Helper()
	ids, err := crdt.ContentIDsFromUpdateV1(state)
	if err != nil {
		t.Fatal(err)
	}
	xml := copyPageDocument(t, state, 901).GetXmlFragment(fragmentName).ToXML()
	return fmt.Sprint(xml, " inserts ", guardedRangesOf(ids.Inserts), " deletes ", guardedRangesOf(ids.Deletes))
}

// requireSameReads fails for each reader whose read in got differs from its read in want.
func requireSameReads(t *testing.T, when string, got, want map[string]string) {
	t.Helper()
	for _, reader := range slices.Sorted(maps.Keys(want)) {
		if got[reader] != want[reader] {
			t.Errorf("%s reads, %s:\n%s\nand once the move has run:\n%s", reader, when, got[reader], want[reader])
		}
	}
}

// A landing's row and the guarded rows it restates both hold the landed bytes from the landing's
// commit until a batch of its move rewrites them (moveLandedBatch): every reader of the stored
// history - a load, a cold read at a frame's version and at the head, each row read alone, a
// room's load - cuts a guarded copy out by its marker and judges it, and reads what it reads once
// the move has run, before any batch and between two batches alike.
func TestReadersBetweenALandingAndItsMoveReadWhatItsMoveLeaves(t *testing.T) {
	t.Parallel()
	f := makeGuardedRun(t, guardMoveRows+8)
	db, p, room, frames := storeGuardedRun(t, f)
	landing := storeLanding(t, p, room, f.landing)
	s := newTestServiceOn(t, db)
	s.settle = time.Hour
	// The room's load finds the landed parts and starts their move: it stops before its first
	// batch, so each read below sees the history this test leaves.
	s.persistence.pgVersioned().beforeGuardMoveBatch = func(string) error { return errors.New("the room's move stops here") }
	at := []int64{frames[0], frames[len(frames)/2], frames[len(frames)-1], landing.holder}
	if guardedMarkerCount(t, db, room) != len(frames) {
		t.Fatalf("%d markers stand before the move, want one a frame", guardedMarkerCount(t, db, room))
	}
	before := guardedReads(t, s, p, room, at)
	batches := 0
	p.beforeGuardMoveBatch = func(string) error {
		batches++
		if batches == 2 {
			return errors.New("the move stops after its first batch")
		}
		return nil
	}
	if err := p.moveLandedGuards(context.Background(), room, landing); err == nil {
		t.Fatal("the move ran to its end in one batch")
	}
	if markers := guardedMarkerCount(t, db, room); markers == 0 || markers == len(frames) {
		t.Fatalf("%d of %d markers stand after the first batch, want some", markers, len(frames))
	}
	between := guardedReads(t, s, p, room, at)
	p.beforeGuardMoveBatch = nil
	if err := p.moveLandedGuards(context.Background(), room, landing); err != nil {
		t.Fatal(err)
	}
	if markers := guardedMarkerCount(t, db, room); markers != 0 {
		t.Fatalf("%d markers stand once the move has run", markers)
	}
	after := guardedReads(t, s, p, room, at)
	requireSameReads(t, "between the landing's commit and its move", before, after)
	requireSameReads(t, "between the move's batches", between, after)
}

// A landing whose move stops before its first batch - its process ends, or a batch fails - leaves
// its markers and the guarded rows' copies; the room's next load, on another process, finds the
// landed parts its kept state holds (heldGuardedRanges), finds the row that holds them
// (restatingRows) and moves them: no marker stands, the guarded row holds the part no longer, the
// landing's row does, and the stored order replays clean.
func TestALandingWhoseMoveStoppedIsMovedAtTheRoomsNextLoad(t *testing.T) {
	t.Parallel()
	db, _, room, f := storeGuardedHistory(t, false, false)
	ctx := context.Background()
	s := newTestServiceOn(t, db)
	s.settle = time.Hour
	s.persistence.pgVersioned().beforeGuardMoveBatch = func(string) error { return errors.New("the process stops") }
	if err := s.warmLiveDocument(ctx, room); err != nil {
		t.Fatal(err)
	}
	live := s.srv.GetDoc(room)
	if err := crdt.ApplyUpdateV1(live, f.predecessor, "trusted predecessor"); err != nil {
		t.Fatal(err)
	}
	if parksOrGuards(live) || !pageHolds(t, live, f.update) {
		t.Fatalf("the room did not land the guarded part: %+v", live.PendingStats())
	}
	waitForLandedAppends(t, s, room)
	waitForGuardMoves(t, s)
	rows := storedRows(t, db, room)
	if len(rows) != 4 || guardedMarkerCount(t, db, room) == 0 {
		t.Fatalf("the landing stored %d rows and left %d markers, want base, guarded row, predecessor and landing, with the marker", len(rows), guardedMarkerCount(t, db, room))
	}
	requireGuardedClient(t, rows[1].update, f.client, f.clock, true)
	requireGuardedClient(t, rows[3].update, f.client, f.clock, true)
	if err := s.srv.CloseRoom(room, true); err != nil {
		t.Fatal(err)
	}

	next := newTestServiceOn(t, storetest.SecondProcess(t, db))
	next.settle = time.Hour
	if err := next.warmLiveDocument(ctx, room); err != nil {
		t.Fatal(err)
	}
	waitForLandedAppends(t, next, room)
	waitForGuardMoves(t, next)
	if markers := guardedMarkerCount(t, db, room); markers != 0 {
		t.Fatalf("%d markers stand once the room's next load has run its move", markers)
	}
	rows = storedRows(t, db, room)
	if len(rows) != 4 {
		t.Fatalf("the next load stored %d rows, want the four the landing left", len(rows))
	}
	requireGuardedClient(t, rows[1].update, f.client, f.clock, false)
	requireGuardedClient(t, rows[3].update, f.client, f.clock, true)
	report, err := CheckStoredOrder(ctx, db.Pool, room, time.Time{})
	if err != nil || !report.Clean() {
		t.Fatalf("stored order = %+v, %v", report, err)
	}
	requireGuardedRead(t, crdt.EncodeStateAsUpdateV1(next.srv.GetDoc(room), nil), true)
}

// An earlier build loads guarded rows raw and folds them raw (TestACompactionOfEitherBuildKeepsTheMarkersTrue).
// Its fold between a landing's commit and the landing's move loses nothing: through the landing's
// own row, the fold holds the part once, landed, and the move drops the marker that now names that
// row and cuts nothing out of it; through the predecessor only, the fold holds the guarded copy,
// which the move cuts out, since the landing's row holds it.
func TestAnEarlierBuildsFoldBeforeALandingsMoveLosesNoLandedPart(t *testing.T) {
	t.Parallel()
	for _, through := range []string{"the landing", "the predecessor"} {
		t.Run(through, func(t *testing.T) {
			db, p, room, f := storeGuardedHistory(t, false, true)
			ctx := context.Background()
			landing := storeLanding(t, p, room, f.update)
			rows := storedRows(t, db, room)
			point := rows[len(rows)-1].version
			if through == "the predecessor" {
				point = rows[len(rows)-2].version
			}
			var parts [][]byte
			for _, row := range rows {
				if row.version <= point {
					parts = append(parts, row.update)
				}
			}
			folded, err := mergeUpdates(parts)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.Pool.Exec(ctx, `update doc_updates set update = $3 where artifact_id = $1 and version = $2`, room, point, folded); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Pool.Exec(ctx, `delete from doc_updates where artifact_id = $1 and version < $2`, room, point); err != nil {
				t.Fatal(err)
			}
			if err := p.moveLandedGuards(ctx, room, landing); err != nil {
				t.Fatal(err)
			}
			if markers := guardedMarkerCount(t, db, room); markers != 0 {
				t.Errorf("%d markers stand once the move has run", markers)
			}
			loaded, err := p.Load(ctx, room)
			if err != nil {
				t.Fatal(err)
			}
			requireGuardedRead(t, loaded.Update, true)
			for _, row := range storedRows(t, db, room) {
				if row.version == landing.holder {
					requireGuardedClient(t, row.update, f.client, f.clock, true)
				}
			}
		})
	}
}

// A refusal of a client whose part a page parked a frame at a time rewrites the rows holding it in
// more than one transaction, each rewriting at most guardMoveRows rows and dropping their markers:
// no row holds the client, and no marker stands.
func TestARefusalRewritesItsRowsInBoundedTransactions(t *testing.T) {
	t.Parallel()
	f := makeGuardedRun(t, guardMoveRows+8)
	db, _, room, frames := storeGuardedRun(t, f)
	sent := &storetest.SentStatements{}
	won, err := NewPgVersioned(storetest.SentStore(t, db, sent)).RefuseGuarded(context.Background(), room, []crdt.ID{{Client: guardedRunClient, Clock: 0}}, errors.New("membership"))
	if err != nil || len(won) != 1 {
		t.Fatalf("refusal = %v, %v; want the run's client refused", won, err)
	}
	counts := rewritesPerTransaction(sent)
	rewritten, rewriting := 0, 0
	for index, count := range counts {
		if count > guardMoveRows {
			t.Errorf("transaction %d of the refusal rewrote %d rows, past guardMoveRows (%d)", index+1, count, guardMoveRows)
		}
		if count > 0 {
			rewriting++
		}
		rewritten += count
	}
	if rewriting < 2 {
		t.Errorf("the refusal rewrote %d rows in %d transaction, want batches", rewritten, rewriting)
	}
	if rewritten != len(frames) {
		t.Errorf("the refusal rewrote %d rows, want the %d guarded rows", rewritten, len(frames))
	}
	for _, row := range storedRows(t, db, room) {
		requireGuardedClient(t, row.update, guardedRunClient, 0, false)
	}
	if markers := guardedMarkerCount(t, db, room); markers != 0 {
		t.Errorf("%d markers stand once the refusal has run", markers)
	}
}

// A refusal whose rewrite stops after it recorded its client - its process ends, or a batch fails -
// leaves the refused part in its rows, cut out by its markers, which every reader still judges and
// refuses; the next refusal of that client, which finds it recorded, reports nothing and finishes
// the rewrite.
func TestARefusalWhoseRewriteStoppedIsFinishedByTheNextRefusal(t *testing.T) {
	t.Parallel()
	db, p, room, f := storeGuardedHistory(t, true, true)
	ctx := context.Background()
	items := []crdt.ID{{Client: f.client, Clock: f.clock}}
	p.beforeGuardMoveBatch = func(string) error { return errors.New("the process stops") }
	won, err := p.RefuseGuarded(ctx, room, items, errors.New("membership"))
	if err == nil || len(won) != 1 {
		t.Fatalf("refusal = %v, %v; want the client recorded and the rewrite stopped", won, err)
	}
	if guardedMarkerCount(t, db, room) == 0 {
		t.Fatal("the stopped refusal dropped the markers of rows it did not rewrite")
	}
	loaded, err := p.Load(ctx, room)
	if err != nil {
		t.Fatal(err)
	}
	requireGuardedRead(t, loaded.Update, false)
	p.beforeGuardMoveBatch = nil
	again, err := p.RefuseGuarded(ctx, room, items, errors.New("membership"))
	if err != nil || len(again) != 0 {
		t.Fatalf("second refusal = %v, %v; want nothing reported", again, err)
	}
	for _, row := range storedRows(t, db, room) {
		requireGuardedClient(t, row.update, f.client, f.clock, false)
	}
	if markers := guardedMarkerCount(t, db, room); markers != 0 {
		t.Errorf("%d markers stand once the next refusal has run", markers)
	}
}

// A landing whose move has not run leaves the guarded copy and the landing's row both holding the
// part: the stored-order check names the guarded row as a move pending, folds the part in at the
// landing's row, as that row's class says, and finds no mismatch; once the move has run it names
// none.
func TestTheStoredOrderCheckNamesALandingsPendingMoveAndNoMismatch(t *testing.T) {
	t.Parallel()
	db, p, room, f := storeGuardedHistory(t, false, true)
	ctx := context.Background()
	landing := storeLanding(t, p, room, f.update)
	guarded := storedRows(t, db, room)[1].version
	report, err := CheckStoredOrder(ctx, db.Pool, room, time.Time{})
	if err != nil || !report.Clean() || !slices.Equal(report.GuardMovesPending, []int64{guarded}) {
		t.Fatalf("stored order before the move = %+v, %v; want clean, with row %d's move pending", report, err, guarded)
	}
	if err := p.moveLandedGuards(ctx, room, landing); err != nil {
		t.Fatal(err)
	}
	report, err = CheckStoredOrder(ctx, db.Pool, room, time.Time{})
	if err != nil || !report.Clean() || len(report.GuardMovesPending) != 0 {
		t.Fatalf("stored order once the move has run = %+v, %v; want clean, with no move pending", report, err)
	}
}

// A room has one mover at most: a landing whose move is asked while the room's move runs joins it,
// and runs on the same mover once that move has ended, so the room's markers all go.
func TestALaterLandingJoinsTheRoomsRunningMove(t *testing.T) {
	t.Parallel()
	db, p, room, f := storeGuardedHistory(t, false, true)
	landing := storeLanding(t, p, room, f.update)
	s := newTestServiceOn(t, db)
	started, release := make(chan struct{}), make(chan struct{})
	var first sync.Once
	s.persistence.pgVersioned().beforeGuardMoveBatch = func(string) error {
		first.Do(func() {
			close(started)
			<-release
		})
		return nil
	}
	s.moveLandedLater(room, []guardLanding{landing})
	testwait.Receive(t, "the room's first move to begin its first batch", started)
	s.moveLandedLater(room, []guardLanding{landing})
	s.guardMovesMu.Lock()
	movers, joined := s.movers, len(s.roomMoves[room])
	s.guardMovesMu.Unlock()
	close(release)
	if movers != 1 || joined != 1 {
		t.Errorf("a second landing's move of the room makes %d movers run and %d moves wait on the room, want one of each", movers, joined)
	}
	waitForGuardMoves(t, s)
	if markers := guardedMarkerCount(t, db, room); markers != 0 {
		t.Errorf("%d markers stand once the room's moves have run", markers)
	}
}

// A move gives the room's lock back after each batch, so a writer of the room that arrives while
// the move holds a batch stores its update within the next batch at most, and not once the whole
// move has run. The next batch can come first: the room's in-process lock is a sync.Mutex, which
// hands itself to a waiter in turn only once that waiter has been passed over once.
func TestAWriterArrivingWhileAMoveHoldsABatchWaitsForThatBatchAlone(t *testing.T) {
	t.Parallel()
	f := makeGuardedRun(t, 6*guardMoveRows)
	_, p, room, _ := storeGuardedRun(t, f)
	landing := storeLanding(t, p, room, f.landing)
	w := copyPageDocument(t, f.base, 80)
	written := docspeer.Transact(w, typeParagraph(w, "Written while the move runs."))
	var batches atomic.Int64
	stored := make(chan error, 1)
	var storedAt atomic.Int64
	p.beforeGuardMoveBatch = func(string) error {
		if batches.Add(1) == 2 {
			go func() {
				_, err := p.AppendUpdate(context.Background(), room, written)
				storedAt.Store(batches.Load())
				stored <- err
			}()
		}
		return nil
	}
	if err := p.moveLandedGuards(context.Background(), room, landing); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the writer's append", stored); err != nil {
		t.Fatal(err)
	}
	if total, at := batches.Load(), storedAt.Load(); at > 4 {
		t.Errorf("a writer that arrived as batch 2 of %d began stored its update once batch %d had begun", total-1, at)
	}
}
