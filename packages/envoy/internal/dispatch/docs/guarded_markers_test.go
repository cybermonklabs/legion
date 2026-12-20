package docs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"weak"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// guardedHistory has two writers: P creates a requirement, and U edits its content. A room
// holding base but not P cannot place U. The invalid U inserts a list in that requirement.
type guardedHistory struct {
	base, predecessor, update, later []byte
	client                           crdt.ClientID
	clock                            uint64
}

func makeGuardedHistory(t *testing.T, invalid bool) guardedHistory {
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
	u := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(p, nil), 72)
	req := elementOfType(t, u.GetXmlFragment(fragmentName), "requirement")
	update := docspeer.Transact(u, func(tx *crdt.Transaction) {
		if invalid {
			req.InsertElement(tx, req.Len(), crdt.NewYXmlElement("bullet_list"))
		} else {
			text := firstPageText(t, req)
			text.Insert(tx, text.Len(), " landed", nil)
		}
	})
	ids, err := insertedRanges(update)
	if err != nil || len(ids) == 0 {
		t.Fatalf("fixture has no inserted clocks: %v", err)
	}
	laterText := firstPageText(t, req)
	later := docspeer.Transact(u, func(tx *crdt.Transaction) { laterText.Insert(tx, 0, "later suffix ", nil) })
	return guardedHistory{crdt.EncodeStateAsUpdateV1(base, nil), predecessor, update, later, 72, ids[0].clock}
}

// withCollectedDeletion adds to f's update a paragraph that a collecting client added to the
// requirement and then deleted, so U also carries it as collected content (crdt.ContentDeleted),
// which parks with U until P arrives.
func withCollectedDeletion(t *testing.T, f guardedHistory) guardedHistory {
	t.Helper()
	state, err := mergeUpdates([][]byte{f.base, f.predecessor, f.update})
	if err != nil {
		t.Fatal(err)
	}
	deleted := collectedDeletedBlockUpdate(t, state, "requirement", true)
	if f.update, err = mergeUpdates([][]byte{f.update, deleted}); err != nil {
		t.Fatal(err)
	}
	return f
}

func storeGuardedHistory(t *testing.T, invalid, complete bool) (*store.Store, *PgVersioned, string, guardedHistory) {
	t.Helper()
	db := storetest.Open(t)
	p, room, f := storeGuardedHistoryIn(t, db, invalid, complete)
	return db, p, room, f
}

// storeGuardedHistoryIn stores in db a new document whose history holds a pending guarded range:
// f's base, then its update U with U's markers, then, when complete, its predecessor P.
func storeGuardedHistoryIn(t *testing.T, db *store.Store, invalid, complete bool) (*PgVersioned, string, guardedHistory) {
	t.Helper()
	room := createDocument(t, db, "Earlier.")
	p := NewPgVersioned(db)
	f := makeGuardedHistory(t, invalid)
	appendUpdates(t, p, room, f.base)
	if _, err := p.AppendGuardedUpdate(context.Background(), room, f.update); err != nil {
		t.Fatal(err)
	}
	if complete {
		appendUpdates(t, p, room, f.predecessor)
	}
	return p, room, f
}

func TestAnAppendGateDoesNotTrustHistoryWithAGuardedGap(t *testing.T) {
	t.Parallel()
	_, p, room, f := storeGuardedHistory(t, false, false)
	ctx := context.Background()
	scratch := copyPageDocument(t, f.base, 73)
	if err := restoreGuardedScratch(scratch, f.update); err != nil {
		t.Fatal(err)
	}
	if scratch.PendingStats().Guarded == 0 {
		t.Fatal("the stored successor does not wait for its missing predecessor")
	}
	holds := func() bool {
		t.Helper()
		head, err := p.Head(ctx, room)
		if err != nil {
			t.Fatal(err)
		}
		held, err := storedHistoryHolds(ctx, p.logger, p.pool(), room, int64(head),
			[]BrowserUpdate{{Update: emptyUpdateV1}}, p.maxPendingItems)
		if err != nil {
			t.Fatal(err)
		}
		return held
	}
	if holds() {
		t.Fatal("the append gate treated history with a guarded gap as complete")
	}
	appendUpdates(t, p, room, f.predecessor)
	if !holds() {
		t.Fatal("the append gate rejected complete history after its predecessor arrived")
	}
}

func guardedMarkerCount(t *testing.T, db *store.Store, room string) int {
	t.Helper()
	var count int
	if err := db.Pool.QueryRow(context.Background(), `select count(*) from doc_guarded_ranges where artifact_id = $1`, room).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func requireGuardedClient(t *testing.T, update []byte, client crdt.ClientID, from uint64, want bool) {
	t.Helper()
	ids, err := crdt.ContentIDsFromUpdateV1(update)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, span := range ids.Inserts.Ranges(client) {
		found = found || span.Clock+span.Len > from
	}
	if found != want {
		t.Fatalf("stored client %d at or past clock %d = %t, want %t", client, from, found, want)
	}
}

// requireGuardedRead reads U's client, not only its text: the invalid U holds no text, and a
// refusal must leave neither its list nor any other struct of that client in the read.
func requireGuardedRead(t *testing.T, state []byte, landed bool) {
	t.Helper()
	requireGuardedClient(t, state, 72, 0, landed)
	doc := copyPageDocument(t, state, 900)
	if _, err := renderDocument(doc); err != nil {
		t.Fatalf("read guarded history: %v", err)
	}
}

func TestAGuardedPartIsStoredWithItsMarker(t *testing.T) {
	t.Parallel()
	db, _, room, f := storeGuardedHistory(t, false, false)
	rows := storedRows(t, db, room)
	if len(rows) != 2 || rows[1].contentChanged {
		t.Fatalf("guarded rows = %#v", rows)
	}
	requireGuardedClient(t, rows[1].update, f.client, f.clock, true)
	var version, client, clock, length int64
	if err := db.Pool.QueryRow(context.Background(), `select version, client, clock, length from doc_guarded_ranges where artifact_id = $1`, room).Scan(&version, &client, &clock, &length); err != nil {
		t.Fatal(err)
	}
	if version != rows[1].version || client != int64(f.client) || uint64(clock) != f.clock || length == 0 {
		t.Fatalf("marker = %d %d:%d+%d", version, client, clock, length)
	}
}

func TestALoadDivertsAGuardedPartAndLandsItOnlyThroughTheJudgedLanding(t *testing.T) {
	t.Parallel()
	for _, invalid := range []bool{false, true} {
		t.Run(fmt.Sprint("invalid=", invalid), func(t *testing.T) {
			db, p, room, f := storeGuardedHistory(t, invalid, false)
			loaded, err := loadRoomHistory(context.Background(), p, room)
			if err != nil {
				t.Fatal(err)
			}
			requireGuardedClient(t, loaded.Update, f.client, f.clock, false)
			requireGuardedClient(t, loaded.guarded, f.client, f.clock, true)
			s := newTestServiceOn(t, db)
			s.settle = time.Hour
			// The room reads its check's test seam once, as it installs the check after load.
			var checked, landed atomic.Int64
			s.pageCheckJudged = func(crdt.InsertedItem) { checked.Add(1) }
			if err := s.warmLiveDocument(context.Background(), room); err != nil {
				t.Fatal(err)
			}
			live := s.srv.GetDoc(room)
			if live.PendingStats().Guarded == 0 || checked.Load() != 0 {
				t.Fatalf("load guarded %d structs and judged %d items, want an incomplete group, unjudged",
					live.PendingStats().Guarded, checked.Load())
			}
			live.OnUpdate(func(_ []byte, origin any) {
				if _, ok := origin.(*crdt.GuardedLanding); ok {
					landed.Add(1)
				}
			})
			if err := crdt.ApplyUpdateV1(live, f.predecessor, "trusted predecessor"); err != nil {
				t.Fatal(err)
			}
			if checked.Load() == 0 {
				t.Fatal("the landing was not judged")
			}
			if invalid && landed.Load() != 0 || !invalid && landed.Load() != 1 {
				t.Fatalf("landing commits = %d, invalid=%t", landed.Load(), invalid)
			}
			if _, err := renderDocument(live); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// A page's collected deleted paragraph parks with its missing parent, then inserts nothing when
// the predecessor lets it land. A stored-history load must make the same decision as the live room.
func TestAGuardedLandingCarryingACollectedDeletedBlockApplies(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		load bool
	}{
		// The live room judges the parked page structs only after their predecessor arrives.
		{name: "live room"},
		// LoadDocument restores the parked structs through restoreGuardedScratch before they land.
		{name: "stored history load", load: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			s, room, page, _, logs := pageCheckRoom(t, "Earlier.\n")
			f := withCollectedDeletion(t, makeGuardedHistory(t, false))
			// The room has its own seed; the predecessor brings this history's base with it.
			predecessor, err := mergeUpdates([][]byte{f.base, f.predecessor})
			if err != nil {
				t.Fatal(err)
			}
			collected := false
			for _, content := range insertedUnder(t, predecessor, f.update, "requirement") {
				if _, ok := content.(*crdt.ContentDeleted); ok {
					collected = true
				}
			}
			if !collected {
				t.Fatal("the guarded fixture carries no collected deleted paragraph")
			}
			page.sendSync(ygsync.EncodeUpdate(f.update))
			page.readTheAnswers("the room's answer to the guarded page update")
			live := s.srv.GetDoc(room)
			if page.ended != nil || page.statuses[len(page.statuses)-1] != 1 || live.PendingStats().Guarded == 0 {
				t.Fatalf("the update did not park: statuses %v, close %v, pending %+v",
					page.statuses, page.ended, live.PendingStats())
			}
			waitForLandedAppends(t, s, room)
			if guardedMarkerCount(t, s.store, room) == 0 {
				t.Fatal("the parked page structs have no stored markers")
			}
			if row.load {
				loaded, err := s.persistence.pgVersioned().LoadDocument(context.Background(), room)
				if err != nil {
					t.Fatal(err)
				}
				testcleanup.Add(t, loaded.Doc.Destroy)
				if loaded.Doc.PendingStats().Guarded == 0 {
					t.Fatal("the stored history load did not restore the guarded structs")
				}
				if err := decodeStoredState(loaded.Doc, predecessor); err != nil {
					t.Fatal(err)
				}
				if parksOrGuards(loaded.Doc) || !pageHolds(t, loaded.Doc, f.update) {
					t.Fatalf("the loaded document does not hold the landing: pending %+v", loaded.Doc.PendingStats())
				}
			}
			page.sendSync(ygsync.EncodeUpdate(predecessor))
			page.readTheAnswers("the room's answer to the predecessor")
			if page.ended != nil || page.statuses[len(page.statuses)-1] != 1 || parksOrGuards(live) || !pageHolds(t, live, f.update) {
				t.Fatalf("the room does not hold the landing: statuses %v, close %v, pending %+v, log %s",
					page.statuses, page.ended, live.PendingStats(), logs.Lines("dispatch: refuse"))
			}
			waitForLandedAppends(t, s, room)
			if guardedMarkerCount(t, s.store, room) != 0 {
				t.Fatal("the accepted landing left guarded markers")
			}
			if lines := logs.Lines("dispatch: refuse"); lines != "" {
				t.Fatalf("refusal logged: %s", lines)
			}
		})
	}
}

// The landing changes content in its own stored row. Replaying its earlier parked copy must
// not move that change to the predecessor's row and turn the landing into a duplicate.
func TestALoadWhoseHistoryHoldsThePredecessorLandsTheGroupAndStoresIt(t *testing.T) {
	t.Parallel()
	db, p, room, _ := storeGuardedHistory(t, false, true)
	s := newTestServiceOn(t, db)
	s.settle = time.Hour
	if err := s.warmLiveDocument(context.Background(), room); err != nil {
		t.Fatal(err)
	}
	waitForLandedAppends(t, s, room)
	if guardedMarkerCount(t, db, room) != 0 {
		t.Fatal("stored landing left pending markers")
	}
	rows := storedRows(t, db, room)
	if len(rows) != 4 || !rows[3].contentChanged {
		t.Fatalf("want base, guarded row, predecessor and content-changing landing, got %#v", rows)
	}
	report, err := CheckStoredOrder(context.Background(), db.Pool, room, time.Time{})
	if err != nil || !report.Clean() {
		t.Fatalf("stored-order landing replay: report=%+v error=%v", report, err)
	}
	loaded, err := p.Load(context.Background(), room)
	if err != nil {
		t.Fatal(err)
	}
	requireGuardedRead(t, loaded.Update, true)
	at, err := p.MaterializeAt(context.Background(), room, loaded.Version)
	if err != nil {
		t.Fatal(err)
	}
	requireGuardedRead(t, at, true)
	if err := s.srv.CloseRoom(room, true); err != nil {
		t.Fatal(err)
	}
	state := s.lockExistingState(room)
	if state != nil {
		defer s.unlockState(room, state)
		if len(state.updateClasses) != 0 {
			t.Fatalf("unload left %d update classes", len(state.updateClasses))
		}
	}
}

func TestAColdReadShowsAValidCompleteGuardedGroupAndOmitsARefusedOne(t *testing.T) {
	t.Parallel()
	for _, invalid := range []bool{false, true} {
		t.Run(fmt.Sprint("invalid=", invalid), func(t *testing.T) {
			db, p, room, _ := storeGuardedHistory(t, invalid, true)
			before := storedRows(t, db, room)
			loaded, err := p.LoadDocument(context.Background(), room)
			if err != nil {
				t.Fatal(err)
			}
			testcleanup.Add(t, loaded.Doc.Destroy)
			if _, err := renderDocument(loaded.Doc); err != nil {
				t.Fatalf("cold read: %v", err)
			}
			requireGuardedRead(t, crdt.EncodeStateAsUpdateV1(loaded.Doc, nil), !invalid)
			requireRowsAsStored(t, db, room, before)
			if guardedMarkerCount(t, db, room) == 0 {
				t.Fatal("cold read wrote a landing")
			}
		})
	}
}

func TestACatchUpDivertsAGuardedPartThatAnotherProcessStored(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	room := createDocument(t, database, "Earlier.")
	p := NewPgVersioned(database)
	f := makeGuardedHistory(t, false)
	appendUpdates(t, p, room, f.base)
	s := newTestServiceOn(t, storetest.SecondProcess(t, database))
	s.settle = time.Hour
	if err := s.warmLiveDocument(context.Background(), room); err != nil {
		t.Fatal(err)
	}
	// The other process stores both rows after this room loaded: the catch-up reads the marked
	// row, applies its kept bytes as a remote batch, and hands its guarded bytes to the landing.
	if _, err := p.AppendGuardedUpdate(context.Background(), room, f.update); err != nil {
		t.Fatal(err)
	}
	appendUpdates(t, p, room, f.predecessor)
	var landed atomic.Int64
	live := s.srv.GetDoc(room)
	live.OnUpdate(func(update []byte, origin any) {
		if _, ok := origin.(*remoteUpdateOrigin); ok {
			requireGuardedClient(t, update, f.client, f.clock, false)
		}
		if _, ok := origin.(*crdt.GuardedLanding); ok {
			landed.Add(1)
		}
	})
	if _, err := s.catchUpRoom(context.Background(), s.store.Pool, room, live); err != nil {
		t.Fatal(err)
	}
	if landed.Load() != 1 {
		t.Fatalf("the catch-up made %d landing commits, want one", landed.Load())
	}
	waitForLandedAppends(t, s, room)
	requireGuardedRead(t, crdt.EncodeStateAsUpdateV1(live, nil), true)
	if guardedMarkerCount(t, database, room) != 0 {
		t.Fatal("catch-up landing left its marker")
	}
}

// readCatchUp reads the rows' guarded markers only when its first statement, catchUpStatement,
// reports a guarded range of the room, or when an earlier read found one, and the two statements
// read the same bounds and rows, the guarded one with each row's markers. For each history, from
// cursor 0, from each stored version, from each guarded range's version and from one past the
// head: readCatchUp returns what guardedCatchUpStatement alone returns, first through the probe
// and then through the record of rooms found holding a range; catchUpStatement reads the same
// bounds and rows; the fifth column of catchUpStatement and the sixth of guardedCatchUpStatement
// each say whether this room holds a guarded range; and the rows' markers name each of the room's
// own ranges that names a stored row past the cursor, once, and no other range (no history here
// holds a range under a prune's checkpoint). Each history's database also holds a neighbour
// document with a pending guarded range at a version the room's history has too, so a statement
// that read another document's ranges would report a range of a room that holds none, or put the
// neighbour's markers on the room's row of that version.
func TestAGatedCatchUpReadReturnsWhatTheGuardedStatementReturns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	guardedRead := func(t *testing.T, p *PgVersioned, room string, through int64) (int64, int64, []storedRow, bool) {
		t.Helper()
		var holds bool
		low, high, rows, err := queryCatchUp(ctx, p.pool(), guardedCatchUpStatement, room, through, func(row *storedRow) any { return &row.markers }, &holds)
		if err != nil {
			t.Fatal(err)
		}
		return low, high, rows, holds
	}
	// same reports whether two reads gave the same bounds and the same rows, version for version
	// and byte for byte, and, with markers, the same markers.
	same := func(low, high int64, rows []storedRow, wantLow, wantHigh int64, want []storedRow, markers bool) bool {
		equal := low == wantLow && high == wantHigh && len(rows) == len(want)
		for i := 0; equal && i < len(rows); i++ {
			equal = rows[i].version == want[i].version && bytes.Equal(rows[i].update, want[i].update) &&
				(!markers || bytes.Equal(rows[i].markers, want[i].markers))
		}
		return equal
	}
	describe := func(rows []storedRow) string {
		var b strings.Builder
		for _, row := range rows {
			fmt.Fprintf(&b, "[version %d, update %x, markers %q]", row.version, row.update, row.markers)
		}
		return b.String()
	}
	byRange := func(a, b [3]int64) int { return slices.Compare(a[:], b[:]) }
	// markersOf is every [client, clock, length] triple the markers of rows name, in order.
	markersOf := func(t *testing.T, rows []storedRow) [][3]int64 {
		t.Helper()
		var triples [][3]int64
		for _, row := range rows {
			var named [][3]int64
			if row.markers != nil {
				if err := json.Unmarshal(row.markers, &named); err != nil {
					t.Fatalf("decode the markers of version %d: %v", row.version, err)
				}
			}
			triples = append(triples, named...)
		}
		slices.SortFunc(triples, byRange)
		return triples
	}
	type guardedRange struct {
		version int64
		triple  [3]int64
	}
	// rangesOf is every guarded range of room: the version that stored it, and its
	// [client, clock, length].
	rangesOf := func(t *testing.T, db *store.Store, room string) []guardedRange {
		t.Helper()
		result, err := db.Pool.Query(ctx, `select version, client, clock, length from doc_guarded_ranges where artifact_id = $1`, room)
		if err != nil {
			t.Fatal(err)
		}
		ranges, err := pgx.CollectRows(result, func(row pgx.CollectableRow) (guardedRange, error) {
			var r guardedRange
			err := row.Scan(&r.version, &r.triple[0], &r.triple[1], &r.triple[2])
			return r, err
		})
		if err != nil {
			t.Fatal(err)
		}
		return ranges
	}
	// namedPast is the [client, clock, length] of each of ranges that names a row of stored past
	// through, in order: a range names the smallest stored row at or above its version.
	namedPast := func(ranges []guardedRange, stored []updateRow, through int64) [][3]int64 {
		var triples [][3]int64
		for _, r := range ranges {
			for _, row := range stored {
				if row.version >= r.version {
					if row.version > through {
						triples = append(triples, r.triple)
					}
					break
				}
			}
		}
		slices.SortFunc(triples, byRange)
		return triples
	}
	ordinary := func(t *testing.T) (*store.Store, *PgVersioned, string) {
		t.Helper()
		db := storetest.Open(t)
		room := createDocument(t, db, "Earlier.")
		p := NewPgVersioned(db)
		f := makeGuardedHistory(t, false)
		appendUpdates(t, p, room, f.base, f.predecessor, f.update)
		if guardedMarkerCount(t, db, room) != 0 {
			t.Fatal("ordinary appends stored a guarded marker")
		}
		return db, p, room
	}
	pending := func(t *testing.T) (*store.Store, *PgVersioned, string) {
		t.Helper()
		db, p, room, _ := storeGuardedHistory(t, false, true)
		if guardedMarkerCount(t, db, room) == 0 {
			t.Fatal("the guarded append stored no marker")
		}
		return db, p, room
	}
	cases := []struct {
		name  string
		build func(t *testing.T) (*store.Store, *PgVersioned, string)
	}{
		{"no stored row", func(t *testing.T) (*store.Store, *PgVersioned, string) {
			db := storetest.Open(t)
			return db, NewPgVersioned(db), createDocument(t, db, "Earlier.")
		}},
		{"no guarded range", ordinary},
		{"a prune's checkpoint standing", func(t *testing.T) (*store.Store, *PgVersioned, string) {
			db, p, room := ordinary(t)
			strandPruneCheckpoint(t, db, room, 2)
			return db, p, room
		}},
		{"a pending guarded range", pending},
		{"a pending guarded range compacted", func(t *testing.T) (*store.Store, *PgVersioned, string) {
			db, p, room := pending(t)
			if compactAged(t, p, db, room).outcome != compactCompacted {
				t.Fatal("the compaction folded nothing")
			}
			return db, p, room
		}},
		{"a landed range", func(t *testing.T) (*store.Store, *PgVersioned, string) {
			db, p, room, _ := storeGuardedHistory(t, false, true)
			s := newTestServiceOn(t, db)
			s.settle = time.Hour
			if err := s.warmLiveDocument(ctx, room); err != nil {
				t.Fatal(err)
			}
			waitForLandedAppends(t, s, room)
			if guardedMarkerCount(t, db, room) != 0 {
				t.Fatal("stored landing left pending markers")
			}
			return db, p, room
		}},
		{"a refused range", func(t *testing.T) (*store.Store, *PgVersioned, string) {
			db, p, room, f := storeGuardedHistory(t, true, true)
			if won, err := p.RefuseGuarded(ctx, room, []crdt.ID{{Client: f.client, Clock: f.clock}}, errors.New("membership")); err != nil || len(won) != 1 {
				t.Fatalf("refusal = %v, %v", won, err)
			}
			return db, p, room
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			db, p, room := c.build(t)
			_, neighbour, _ := storeGuardedHistoryIn(t, db, false, false)
			if guardedMarkerCount(t, db, neighbour) == 0 {
				t.Fatal("the neighbour document holds no guarded marker")
			}
			ranges := rangesOf(t, db, room)
			stored := storedRows(t, db, room)
			throughs := []int64{0}
			for _, row := range stored {
				throughs = append(throughs, row.version)
			}
			// A range's own version, which a compaction can leave below the row that holds it, is a
			// cursor at which that row is past the cursor while the range's version is not.
			for _, r := range ranges {
				throughs = append(throughs, r.version)
			}
			if len(stored) > 0 {
				throughs = append(throughs, stored[len(stored)-1].version+1)
			}
			slices.Sort(throughs)
			throughs = slices.Compact(throughs)
			for _, through := range throughs {
				wantLow, wantHigh, want, guardedHolds := guardedRead(t, p, room, through)
				low, high, rows, err := readCatchUp(ctx, p.pool(), room, through)
				if err != nil {
					t.Fatal(err)
				}
				if !same(low, high, rows, wantLow, wantHigh, want, true) {
					t.Errorf("through %d: readCatchUp gave low %d, high %d, rows %s; the guarded statement gave low %d, high %d, rows %s",
						through, low, high, describe(rows), wantLow, wantHigh, describe(want))
				}
				var guarded bool
				low, high, rows, err = queryCatchUp(ctx, p.pool(), catchUpStatement, room, through, func(*storedRow) any { return &guarded })
				if err != nil {
					t.Fatal(err)
				}
				if !same(low, high, rows, wantLow, wantHigh, want, false) {
					t.Errorf("through %d: the catch-up statement gave low %d, high %d, rows %s; the guarded statement gave low %d, high %d, rows %s",
						through, low, high, describe(rows), wantLow, wantHigh, describe(want))
				}
				if holds := len(ranges) > 0; guarded != holds || guardedHolds != holds {
					t.Errorf("through %d: the catch-up statement says the room holds a guarded range: %t, the guarded statement %t; the room holds %d",
						through, guarded, guardedHolds, len(ranges))
				}
				if named, past := markersOf(t, want), namedPast(ranges, stored, through); !slices.Equal(named, past) {
					t.Errorf("through %d: the rows' markers name %v; the room's own guarded ranges that name a row past it are %v", through, named, past)
				}
			}
		})
	}
}

// statementRecorder is a store.Queryer that names each catch-up statement sent through it.
type statementRecorder struct {
	store.Queryer
	sent []string
}

func (r *statementRecorder) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	name := "another statement"
	switch sql {
	case catchUpStatement:
		name = "catchUpStatement"
	case guardedCatchUpStatement:
		name = "guardedCatchUpStatement"
	}
	r.sent = append(r.sent, name)
	return r.Queryer.Query(ctx, sql, args...)
}

// A catch-up of a room that holds a guarded range reads it in one statement once a read found the
// range, as a catch-up of any other room does, and the room goes back to the ordinary statement
// once a read finds it holds none. The first read of such a room runs catchUpStatement, which
// reports the range, then guardedCatchUpStatement; every read after it runs
// guardedCatchUpStatement alone, until one finds no range of the room left.
func TestACatchUpOfARoomKnownToHoldAGuardedRangeReadsInOneStatement(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, p, room, f := storeGuardedHistory(t, true, true)
	if guardedMarkerCount(t, db, room) == 0 {
		t.Fatal("the guarded append stored no marker")
	}
	read := func(step string, want ...string) {
		t.Helper()
		recorder := &statementRecorder{Queryer: p.pool()}
		low, high, rows, err := readCatchUp(ctx, recorder, room, 0)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(recorder.sent, want) {
			t.Errorf("%s: readCatchUp sent %v, want %v", step, recorder.sent, want)
		}
		var holds bool
		wantLow, wantHigh, wantRows, err := queryCatchUp(ctx, p.pool(), guardedCatchUpStatement, room, 0, func(row *storedRow) any { return &row.markers }, &holds)
		if err != nil {
			t.Fatal(err)
		}
		equal := low == wantLow && high == wantHigh && len(rows) == len(wantRows)
		for i := 0; equal && i < len(rows); i++ {
			equal = rows[i].version == wantRows[i].version && bytes.Equal(rows[i].update, wantRows[i].update) &&
				bytes.Equal(rows[i].markers, wantRows[i].markers)
		}
		if !equal {
			t.Errorf("%s: readCatchUp gave low %d, high %d and %d rows; the guarded statement gave low %d, high %d and %d rows",
				step, low, high, len(rows), wantLow, wantHigh, len(wantRows))
		}
	}
	read("the first read of a room holding a guarded range", "catchUpStatement", "guardedCatchUpStatement")
	read("a later read of that room", "guardedCatchUpStatement")
	if won, err := p.RefuseGuarded(ctx, room, []crdt.ID{{Client: f.client, Clock: f.clock}}, errors.New("membership")); err != nil || len(won) != 1 {
		t.Fatalf("refusal = %v, %v", won, err)
	}
	if guardedMarkerCount(t, db, room) != 0 {
		t.Fatal("the refusal left a guarded marker")
	}
	read("the first read after the room's last range went", "guardedCatchUpStatement")
	read("a read of a room that holds no guarded range", "catchUpStatement")
}

// guardedRooms names a room by its document's id, and the process keeps the record, so a room
// loaded again after its eviction would read its first catch-up as a room known to hold a guarded
// range, and the entry of a document deleted while it held one would stay for as long as the
// process does. The entry goes with the room's document, in the cleanup that takes the room's load
// record (keepInstance): the room loaded again reads its first catch-up through catchUpStatement,
// as the first catch-up of any room does.
func TestARoomLoadedAgainAfterItsEvictionReadsItsFirstCatchUpAsAnyRoomDoes(t *testing.T) {
	// Not parallel: it forces collections of the whole process (runtime.GC, in its wait for the
	// evicted room's document to be collected).
	db, _, room, _ := storeGuardedHistory(t, true, false)
	s := newTestServiceOn(t, db)
	s.settle = time.Hour
	ctx := context.Background()
	catchUp := func(step string, want ...string) {
		t.Helper()
		recorder := &statementRecorder{Queryer: s.store.Pool}
		if _, err := s.catchUpRoom(ctx, recorder, room, s.srv.GetDoc(room)); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(recorder.sent, want) {
			t.Errorf("%s: the catch-up sent %v, want %v", step, recorder.sent, want)
		}
	}
	if err := s.warmLiveDocument(ctx, room); err != nil {
		t.Fatal(err)
	}
	catchUp("the first catch-up of the room", "catchUpStatement", "guardedCatchUpStatement")
	catchUp("a later catch-up of the room", "guardedCatchUpStatement")
	key := weak.Make(s.srv.GetDoc(room))

	if err := s.Evict(ctx, room); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 30*time.Second, "the evicted room's document to be collected", func() bool {
		runtime.GC()
		return key.Value() == nil
	})
	waitFor(t, 30*time.Second, "the cleanup of the evicted room's document to take its load record", func() bool {
		_, recorded := s.roomLoads.Load(room)
		return !recorded
	})
	if err := s.warmLiveDocument(ctx, room); err != nil {
		t.Fatal(err)
	}
	catchUp("the first catch-up of the room loaded again", "catchUpStatement", "guardedCatchUpStatement")
}

func TestALandedPartLosesItsMarkerInTheTransactionThatStoresIt(t *testing.T) {
	t.Parallel()
	for _, joined := range []bool{false, true} {
		t.Run(fmt.Sprint("joined=", joined), func(t *testing.T) {
			db, p, room, f := storeGuardedHistory(t, false, true)
			ranges, err := insertedRanges(f.update)
			if err != nil {
				t.Fatal(err)
			}
			u := []BrowserUpdate{{Update: f.update, ContentChanged: true, landed: ranges}}
			if joined {
				tx, err := db.Pool.Begin(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(context.Background())
				if err := lockDocumentRoom(context.Background(), tx, room); err != nil {
					t.Fatal(err)
				}
				if _, _, err := p.AppendRoomUpdatesTx(context.Background(), tx, room, nil, u); err != nil {
					t.Fatal(err)
				}
				// The pending marker remains visible to another reader until this append commits.
				if guardedMarkerCount(t, db, room) == 0 {
					t.Fatal("uncommitted append exposed its marker deletion")
				}
				if err := tx.Commit(context.Background()); err != nil {
					t.Fatal(err)
				}
			} else if _, err := p.AppendUpdatesWithCredit(context.Background(), room, u); err != nil {
				t.Fatal(err)
			}
			if guardedMarkerCount(t, db, room) != 0 {
				t.Fatal("landing left its marker")
			}
			rows := storedRows(t, db, room)
			requireGuardedClient(t, rows[1].update, f.client, f.clock, false)
			requireGuardedClient(t, rows[len(rows)-1].update, f.client, f.clock, true)
			report, err := CheckStoredOrder(context.Background(), db.Pool, room, time.Time{})
			if err != nil || !report.Clean() {
				t.Fatalf("landing order = %+v, %v", report, err)
			}
		})
	}
}

func TestARefusalRemovesTheRefusedPartFromEveryRowCheckpointAndSnapshot(t *testing.T) {
	t.Parallel()
	// U is the refused client's valid prefix. Its later struct is the refused suffix, in its
	// own row and in a checkpoint and a snapshot beside the other clients' content.
	db, p, room, f := storeGuardedHistory(t, false, true)
	spans, err := insertedRanges(f.later)
	if err != nil {
		t.Fatal(err)
	}
	from := spans[0].clock
	appendUpdates(t, p, room, f.later)
	blob, err := mergeUpdates([][]byte{f.base, f.predecessor, f.update, f.later})
	if err != nil {
		t.Fatal(err)
	}
	head, err := p.Head(context.Background(), room)
	if err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{
		`insert into doc_checkpoints (artifact_id, ceiling, state) values ($1,$2,$3)`,
		`insert into doc_snapshots (artifact_id, version, state, name) values ($1,$2,$3,'guarded')`,
	} {
		if _, err := db.Pool.Exec(context.Background(), sql, room, int64(head), blob); err != nil {
			t.Fatal(err)
		}
	}
	before := storedRows(t, db, room)
	won, err := p.RefuseGuarded(context.Background(), room, []crdt.ID{{Client: f.client, Clock: from}}, errors.New("membership"))
	if err != nil || len(won) != 1 {
		t.Fatalf("refusal = %v, %v", won, err)
	}
	after := storedRows(t, db, room)
	if len(before) != len(after) {
		t.Fatal("refusal changed row count")
	}
	prefix, err := crdt.ContentIDsFromUpdateV1(f.update)
	if err != nil {
		t.Fatal(err)
	}
	for i, row := range after {
		if row.version != before[i].version {
			t.Fatal("refusal changed versions")
		}
		requireGuardedClient(t, row.update, f.client, from, false)
		if bytes.Equal(row.update, before[i].update) != (i != len(after)-1) {
			t.Fatalf("row %d: only the suffix's row changes", row.version)
		}
	}
	if !bytes.Equal(after[1].update, f.update) {
		t.Fatal("refusal changed the valid prefix's row")
	}
	blobs, err := db.Pool.Query(context.Background(), `select state from doc_checkpoints where artifact_id=$1 union all select state from doc_snapshots where artifact_id=$1`, room)
	if err != nil {
		t.Fatal(err)
	}
	defer blobs.Close()
	count := 0
	for blobs.Next() {
		var kept []byte
		if err := blobs.Scan(&kept); err != nil {
			t.Fatal(err)
		}
		ids, err := crdt.ContentIDsFromUpdateV1(kept)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(ids.Inserts.Ranges(f.client), prefix.Inserts.Ranges(f.client)) {
			t.Fatalf("refused client's ranges = %v, want the valid prefix %v", ids.Inserts.Ranges(f.client), prefix.Inserts.Ranges(f.client))
		}
		requireGuardedClient(t, kept, 70, 0, true)
		requireGuardedClient(t, kept, 71, 0, true)
		count++
	}
	if err := blobs.Err(); err != nil || count != 2 {
		t.Fatalf("rewritten checkpoint and snapshot blobs=%d, %v", count, err)
	}
}

func TestTwoProcessesRefusingOnePartLogOnce(t *testing.T) {
	t.Parallel()
	db, _, room, f := storeGuardedHistory(t, true, true)
	logs, logger := testLogger(slog.LevelWarn)
	a, b := newTestServiceOnTo(t, db, logger), newTestServiceOnTo(t, storetest.SecondProcess(t, db), logger)
	items := []crdt.ID{{Client: f.client, Clock: f.clock}}
	cause := &crdt.RefusedItemsError{Items: items, Cause: &pageUpdateRefusal{failures: []pageItemRefusal{{id: items[0], typ: "requirement", inserted: "bullet_list", rule: errors.New("membership")}}}}
	done := make(chan error, 2)
	for _, s := range []*Service{a, b} {
		s.afterGuardedRefusal = func(_ string, _ []crdt.ID, err error) { done <- err }
		s.refuseGuardedLater(room, items, cause)
	}
	for _, what := range []string{"first durable refusal", "second durable refusal"} {
		if err := testwait.Receive(t, what, done); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	lines := logs.Lines("dispatch: refuse a parked part")
	if strings.Count(lines, "dispatch: refuse a parked part") != 1 || !strings.Contains(lines, room) || !strings.Contains(lines, "client=72") {
		t.Fatalf("refusal logs: %s", lines)
	}
}

func TestACompactionOfEitherBuildKeepsTheMarkersTrue(t *testing.T) {
	t.Parallel()
	for _, old := range []bool{false, true} {
		t.Run(fmt.Sprint("old-fold=", old), func(t *testing.T) {
			db, p, room, f := storeGuardedHistory(t, false, true)
			if old {
				rows := storedRows(t, db, room)
				parts := make([][]byte, len(rows))
				for i := range rows {
					parts[i] = rows[i].update
				}
				merged, err := mergeUpdates(parts)
				if err != nil {
					t.Fatal(err)
				}
				last := rows[len(rows)-1].version
				if _, err := db.Pool.Exec(context.Background(), `update doc_updates set update=$3 where artifact_id=$1 and version=$2`, room, last, merged); err != nil {
					t.Fatal(err)
				}
				if _, err := db.Pool.Exec(context.Background(), `delete from doc_updates where artifact_id=$1 and version<$2`, room, last); err != nil {
					t.Fatal(err)
				}
			} else {
				compactAged(t, p, db, room)
			}
			rows := storedRows(t, db, room)
			if len(rows) != 1 || guardedMarkerCount(t, db, room) == 0 {
				t.Fatal("compaction lost marker or did not fold")
			}
			requireGuardedClient(t, rows[0].update, f.client, f.clock, true)
			loaded, err := loadRoomHistory(context.Background(), p, room)
			if err != nil {
				t.Fatal(err)
			}
			requireGuardedClient(t, loaded.Update, f.client, f.clock, false)
			requireGuardedClient(t, loaded.guarded, f.client, f.clock, true)
			requireGuardedRead(t, mustGuardedState(t, loaded.Update, loaded.guarded), true)
		})
	}
}

func mustGuardedState(t *testing.T, kept, guarded []byte) []byte {
	t.Helper()
	state, err := stateWithGuarded(kept, guarded, maxUpdateItems)
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func TestACompactionThatReadBeforeARefusalDropsItsWrite(t *testing.T) {
	t.Parallel()
	db, p, room, f := storeGuardedHistory(t, true, true)
	ageUpdatesThrough(t, db, room, everyVersion, time.Hour)
	duringCompactionFold(p, room, func() {
		if _, err := p.RefuseGuarded(context.Background(), room, []crdt.ID{{Client: f.client, Clock: f.clock}}, errors.New("membership")); err != nil {
			t.Fatal(err)
		}
	})
	compactUnderTail(t, p, room)
	rows := storedRows(t, db, room)
	if len(rows) != 3 {
		t.Fatalf("stale compaction wrote %d rows, want original 3", len(rows))
	}
	for _, row := range rows {
		requireGuardedClient(t, row.update, f.client, f.clock, false)
	}
}

func TestEveryReaderOfStoredBlobsAppliesTheMarkers(t *testing.T) {
	t.Parallel()
	// The single-row readers receive a complete compacted row; a selected incremental row
	// without its predecessor cannot be materialized into a complete group.
	readers := []struct {
		name string
		read func(*testing.T, *PgVersioned, string) []byte
	}{
		{"Load", func(t *testing.T, p *PgVersioned, r string) []byte {
			v, e := p.Load(context.Background(), r)
			if e != nil {
				t.Fatal(e)
			}
			return v.Update
		}},
		{"LoadDocument", func(t *testing.T, p *PgVersioned, r string) []byte {
			v, e := p.LoadDocument(context.Background(), r)
			if e != nil {
				t.Fatal(e)
			}
			testcleanup.Add(t, v.Doc.Destroy)
			return crdt.EncodeStateAsUpdateV1(v.Doc, nil)
		}},
		{"MaterializeAt", func(t *testing.T, p *PgVersioned, r string) []byte {
			h, e := p.Head(context.Background(), r)
			if e != nil {
				t.Fatal(e)
			}
			v, e := p.MaterializeAt(context.Background(), r, h)
			if e != nil {
				t.Fatal(e)
			}
			return v
		}},
		{"GetUpdate", func(t *testing.T, p *PgVersioned, r string) []byte {
			h, e := p.Head(context.Background(), r)
			if e != nil {
				t.Fatal(e)
			}
			v, _, ok, e := p.GetUpdate(context.Background(), r, h)
			if e != nil || !ok {
				t.Fatalf("GetUpdate: %t %v", ok, e)
			}
			return v
		}},
		{"RestoreSnapshot", func(t *testing.T, p *PgVersioned, r string) []byte {
			v, _, ok, e := p.RestoreSnapshot(context.Background(), r, "guarded")
			if e != nil || !ok {
				t.Fatalf("RestoreSnapshot: %t %v", ok, e)
			}
			return v
		}},
		{"catch-up", func(t *testing.T, p *PgVersioned, r string) []byte {
			_, _, rows, err := readCatchUp(context.Background(), p.pool(), r, 0)
			if err != nil {
				t.Fatal(err)
			}
			var keptParts, guardedParts [][]byte
			for _, row := range rows {
				kept, guarded, err := splitGuardedBlob(row.update, row.markers)
				if err != nil {
					t.Fatal(err)
				}
				keptParts = append(keptParts, kept)
				if len(guarded) > 0 {
					guardedParts = append(guardedParts, guarded)
				}
			}
			kept, err := mergeUpdates(keptParts)
			if err != nil {
				t.Fatal(err)
			}
			guarded, err := mergeUpdates(guardedParts)
			if err != nil {
				t.Fatal(err)
			}
			return mustGuardedState(t, kept, guarded)
		}},
		{"readCompaction", func(t *testing.T, p *PgVersioned, r string) []byte {
			// Compaction is deliberately the raw reader. Force another old row so it has
			// two rows to fold, then require the resulting state to retain the guarded IDs.
			appendUpdates(t, p, r, emptyUpdateV1)
			ageUpdatesThrough(t, p.store, r, everyVersion, time.Hour)
			pool, err := p.store.Pool.Compaction()
			if err != nil {
				t.Fatal(err)
			}
			folded, _, err := p.readCompaction(context.Background(), pool, r, tailRule)
			if err != nil {
				t.Fatal(err)
			}
			if len(folded.state) == 0 {
				t.Fatal("compaction reader returned no folded state")
			}
			var markers []byte
			if err := p.pool().QueryRow(context.Background(), `select jsonb_agg(array[client,clock,length]) from doc_guarded_ranges where artifact_id=$1`, r).Scan(&markers); err != nil {
				t.Fatal(err)
			}
			kept, guarded, err := splitGuardedBlob(folded.state, markers)
			if err != nil {
				t.Fatal(err)
			}
			if len(guarded) == 0 {
				t.Fatal("compaction reader discarded guarded bytes")
			}
			return mustGuardedState(t, kept, guarded)
		}},
		{"CheckStoredOrder", func(t *testing.T, p *PgVersioned, r string) []byte {
			// The compacted base is deliberately not checked. A following no-op makes
			// this exercise the marker-aware fold instead of returning an unchecked report.
			if _, err := p.AppendParkedUpdate(context.Background(), r, emptyUpdateV1); err != nil {
				t.Fatal(err)
			}
			report, e := CheckStoredOrder(context.Background(), p.pool(), r, time.Time{})
			if e != nil || !report.Clean() {
				t.Fatalf("stored order: %+v %v", report, e)
			}
			v, e := p.Load(context.Background(), r)
			if e != nil {
				t.Fatal(e)
			}
			return v.Update
		}},
	}
	for _, reader := range readers {
		t.Run(reader.name, func(t *testing.T) {
			for _, invalid := range []bool{false, true} {
				db, p, room, _ := storeGuardedHistory(t, invalid, true)
				compactAged(t, p, db, room)
				rows := storedRows(t, db, room)
				if _, err := db.Pool.Exec(context.Background(), `insert into doc_snapshots (artifact_id,name,version,state) values ($1,'guarded',$2,$3)`, room, rows[0].version, rows[0].update); err != nil {
					t.Fatal(err)
				}
				requireGuardedRead(t, reader.read(t, p, room), !invalid)
			}
		})
	}
}

func TestAReaderCutsOnlyTheRowsItsMarkersName(t *testing.T) {
	t.Parallel()
	db, p, room, f := storeGuardedHistory(t, false, true)
	// The same IDs in an unmarked row remain durable and unjudged. A global per-client cut
	// would wrongly take them out as well.
	appendUpdates(t, p, room, f.update)
	tx, err := db.Pool.BeginTx(context.Background(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	cuts, err := readGuardedCuts(context.Background(), tx, room, 4)
	if err != nil {
		t.Fatal(err)
	}
	rows := storedRows(t, db, room)
	for _, row := range rows {
		kept, cut, err := cuts.split(row.version, row.update)
		if err != nil {
			t.Fatal(err)
		}
		if row.version == 2 {
			if len(cut) == 0 {
				t.Fatal("marked row was not cut")
			}
		} else if !bytes.Equal(kept, row.update) || cut != nil {
			t.Fatalf("unmarked row %d was cut", row.version)
		}
	}
}

// A history replacement clears the markers of the rows it removes. The artifact removal's
// clear is the API route's row (TestRemovingADocumentClearsGuardedMarkersAndRefusedClients).
func TestARebuildADeletionAndARemovalClearTheMarkers(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"rebuild", "delete", "prune"} {
		t.Run(mode, func(t *testing.T) {
			db, p, room, f := storeGuardedHistory(t, false, false)
			if guardedMarkerCount(t, db, room) == 0 {
				t.Fatal("fixture stored no marker")
			}
			switch mode {
			case "rebuild":
				tx, err := db.Pool.Begin(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(context.Background())
				if _, err := p.RebuildTx(context.Background(), tx, room, 2, f.base); err != nil {
					t.Fatal(err)
				}
				if err := tx.Commit(context.Background()); err != nil {
					t.Fatal(err)
				}
			case "delete":
				if err := p.Delete(context.Background(), room); err != nil {
					t.Fatal(err)
				}
			case "prune":
				// The prune's later appends reuse the guarded row's version.
				if err := p.PruneAfter(context.Background(), room, 1, nil); err != nil {
					t.Fatal(err)
				}
			}
			if guardedMarkerCount(t, db, room) != 0 {
				t.Fatal("history clear left guarded markers")
			}
		})
	}
}

func TestAReadWithNoMarkersCutsNothing(t *testing.T) {
	t.Parallel()
	var cuts *guardedCuts
	f := makeGuardedHistory(t, false)
	kept, cut, err := cuts.split(1, f.update)
	if err != nil || cut != nil || !bytes.Equal(kept, f.update) {
		t.Fatalf("unmarked split changed bytes: %v", err)
	}
	db, p, room, _ := storeGuardedHistory(t, false, true)
	if _, err := db.Pool.Exec(context.Background(), `delete from doc_guarded_ranges where artifact_id=$1`, room); err != nil {
		t.Fatal(err)
	}
	loaded, err := p.Load(context.Background(), room)
	if err != nil {
		t.Fatal(err)
	}
	requireGuardedRead(t, loaded.Update, true)
}

// An append ordered after a committed refusal stores neither the refused item nor that
// client's later structs, while keeping another client's valid structs from the same update.
func TestAGuardedAppendOrderedAfterARefusalStoresNoRefusedSuffix(t *testing.T) {
	t.Parallel()
	db, p, room, f := storeGuardedHistory(t, true, false)
	writer := copyPageDocument(t, f.base, 73)
	writer.Transact(typeParagraph(writer, "valid other client"))
	other := crdt.EncodeStateAsUpdateV1(writer, nil)
	mixed, err := mergeUpdates([][]byte{f.update, f.later, other})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewPgVersioned(storetest.SecondProcess(t, db)).RefuseGuarded(context.Background(), room, []crdt.ID{{Client: f.client, Clock: f.clock}}, errors.New("membership")); err != nil {
		t.Fatal(err)
	}
	if _, err := p.AppendGuardedUpdate(context.Background(), room, mixed); err != nil {
		t.Fatal(err)
	}
	rows := storedRows(t, db, room)
	for _, row := range rows {
		requireGuardedClient(t, row.update, f.client, f.clock, false)
	}
	requireGuardedClient(t, rows[len(rows)-1].update, 73, 0, true)
	loaded, err := p.Load(context.Background(), room)
	if err != nil {
		t.Fatal(err)
	}
	requireGuardedClient(t, loaded.Update, f.client, f.clock, false)
	// A raw fold sees the same absence, without consulting either new table.
	var parts [][]byte
	for _, row := range rows {
		parts = append(parts, row.update)
	}
	legacy, err := mergeUpdates(parts)
	if err != nil {
		t.Fatal(err)
	}
	requireGuardedClient(t, legacy, f.client, f.clock, false)
}

// A trusted struct Q that another process stored builds on the guarded U, so it parks in the
// ordinary queue. The landing of U supplies Q's predecessor and drains Q in its own commit, as
// any ordinary drain runs inside the commit that supplies its predecessor. The drained Q is never
// judged, and the landing's one stored row restates it, as any commit that drains parked structs does.
func TestALandingThatSuppliesATrustedParkedStructsPredecessorStoresBoth(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	room := createDocument(t, database, "Earlier.")
	p := NewPgVersioned(database)
	f := makeGuardedHistory(t, false)
	appendUpdates(t, p, room, f.base)
	writer := copyPageDocument(t, f.base, 75)
	for _, update := range [][]byte{f.predecessor, f.update} {
		if err := decodeStoredState(writer, update); err != nil {
			t.Fatal(err)
		}
	}
	text := firstPageText(t, elementOfType(t, writer.GetXmlFragment(fragmentName), "requirement"))
	trusted := docspeer.Transact(writer, func(tx *crdt.Transaction) { text.Insert(tx, text.Len(), " trusted", nil) })
	trustedIDs, err := crdt.ContentIDsFromUpdateV1(trusted)
	if err != nil {
		t.Fatal(err)
	}
	s := newTestServiceOn(t, storetest.SecondProcess(t, database))
	s.settle = time.Hour
	var judgedTrusted atomic.Int64
	s.pageCheckJudged = func(item crdt.InsertedItem) {
		if item.ID.Client == 75 {
			judgedTrusted.Add(1)
		}
	}
	if err := s.warmLiveDocument(context.Background(), room); err != nil {
		t.Fatal(err)
	}
	if _, err := p.AppendGuardedUpdate(context.Background(), room, f.update); err != nil {
		t.Fatal(err)
	}
	if _, err := p.AppendParkedUpdate(context.Background(), room, trusted); err != nil {
		t.Fatal(err)
	}
	appendUpdates(t, p, room, f.predecessor)
	live := s.srv.GetDoc(room)
	var landings, others atomic.Int64
	live.OnUpdate(func(_ []byte, origin any) {
		switch origin.(type) {
		case *crdt.GuardedLanding:
			landings.Add(1)
		case *remoteUpdateOrigin, nil:
		default:
			others.Add(1)
		}
	})
	before := len(storedRows(t, database, room))
	if _, err := s.catchUpRoom(context.Background(), s.store.Pool, room, live); err != nil {
		t.Fatal(err)
	}
	if landings.Load() != 1 || others.Load() != 0 || judgedTrusted.Load() != 0 {
		t.Fatalf("landing commits=%d other commits=%d judged trusted items=%d, want 1, 0 and 0", landings.Load(), others.Load(), judgedTrusted.Load())
	}
	if parksOrGuards(live) {
		t.Fatalf("the room still waits after the landing: %+v", live.PendingStats())
	}
	for _, update := range [][]byte{f.update, trusted} {
		if !pageHolds(t, live, update) {
			t.Fatal("the room does not hold the landed and the drained structs")
		}
	}
	waitForLandedAppends(t, s, room)
	loaded, err := p.Load(context.Background(), room)
	if err != nil {
		t.Fatal(err)
	}
	stored := copyPageDocument(t, loaded.Update, 76)
	for _, update := range [][]byte{f.update, trusted} {
		if !pageHolds(t, stored, update) {
			t.Fatal("the store does not hold the landed and the drained structs")
		}
	}
	rows := storedRows(t, database, room)
	if len(rows) != before+1 {
		t.Fatalf("the room stored %d rows for the landing, want its one row", len(rows)-before)
	}
	landedIDs, err := crdt.ContentIDsFromUpdateV1(f.update)
	if err != nil {
		t.Fatal(err)
	}
	last := rows[len(rows)-1]
	if !last.contentChanged || !trustedIn(t, last.update, landedIDs) || !trustedIn(t, last.update, trustedIDs) {
		t.Fatal("the landing's row does not hold both the guarded structs and the drained trusted struct as a content change")
	}
	if guardedMarkerCount(t, database, room) != 0 {
		t.Fatal("the landing left its marker")
	}
	report, err := CheckStoredOrder(context.Background(), database.Pool, room, time.Time{})
	if err != nil || !report.Clean() || report.UpdatesAwaitingPredecessor != 0 {
		t.Fatalf("stored order = %+v, %v; want clean with nothing awaiting", report, err)
	}
}

// trustedIn reports whether update holds every inserted clock of want.
func trustedIn(t *testing.T, update []byte, want crdt.ContentIDs) bool {
	t.Helper()
	got, err := crdt.ContentIDsFromUpdateV1(update)
	if err != nil {
		t.Fatal(err)
	}
	return crdt.ExcludeIDSet(want.Inserts, got.Inserts).IsEmpty()
}

// A page admitted writable at 19 sends an insert into a paragraph another page added, which parks
// for that missing predecessor; a commit then puts a list into the requirement, which revokes the
// page at 19; and a page at 20 supplies the predecessor, whose guarded landing commits the parked
// insert. A guarded landing has no page to hold to the room's required version, so the stale page's
// edit of what it saw lands: the requirement, its text and its list stay, and the parked insert is
// in the room.
func TestAStalePagesParkedStructLandsAfterTheWideningWithoutLoss(t *testing.T) {
	t.Parallel()
	s, room, serverURL, _ := gateRoom(t, pageCheckSeed, slog.LevelWarn, nil)
	stale := dialPageAt(t, serverURL, room, belowList, true)
	requireAdmitted(t, stale, true)
	current := dialPageAt(t, serverURL, room, listVersion, true)
	requireAdmitted(t, current, true)
	writer := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(stale.doc, nil), 856)
	fragment := writer.GetXmlFragment(fragmentName)
	paragraph, run := crdt.NewYXmlElement("paragraph"), crdt.NewYXmlText()
	predecessor := docspeer.Transact(writer, func(tx *crdt.Transaction) {
		fragment.InsertElement(tx, fragment.Len(), paragraph)
		paragraph.InsertText(tx, 0, run)
		run.Insert(tx, 0, "Added by another page.", nil)
	})
	parkedWriter := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(writer, nil), 857)
	added := parkedWriter.GetXmlFragment(fragmentName).Children()
	last, ok := added[len(added)-1].(*crdt.YXmlElement)
	if !ok || last.NodeName != "paragraph" {
		t.Fatal("the other page's paragraph is not the document's last block")
	}
	text := firstPageText(t, last)
	parked := docspeer.Transact(parkedWriter, func(tx *crdt.Transaction) { text.Insert(tx, 0, "Parked by the page at 19. ", nil) })
	stale.sendSync(ygsync.EncodeUpdate(parked))
	stale.readUntil("the room's answer to the parked insert", func() bool { return len(stale.statuses) == 3 })
	if stale.statuses[2] != 1 || s.srv.GetDoc(room).PendingStats().Guarded == 0 {
		t.Fatalf("the insert into a paragraph the room lacks was answered %v and parks nothing", stale.statuses)
	}
	if err := commitListInRoom(s, room, "requirement", "Listed after the page at 19 parked its insert."); err != nil {
		t.Fatalf("commit the list: %v", err)
	}
	if answered := stale.barrier("the page at 19's barrier after the list"); answered ||
		!closedWith(stale, contracts.DocumentAdmissionRevokedCloseCode, contracts.DocumentAdmissionRevokedCloseReason) {
		t.Errorf("the page at %d was answered %t and ended with %v after the list, want it closed with %d", belowList, answered, stale.ended, contracts.DocumentAdmissionRevokedCloseCode)
	}
	current.sendSync(ygsync.EncodeUpdate(predecessor))
	requireAdmitted(t, current, true)
	live := s.srv.GetDoc(room)
	requireRequirementWithItsList(t, "the room", copyPageDocument(t, crdt.EncodeStateAsUpdateV1(live, nil), 859))
	if !pageHolds(t, live, parked) {
		t.Fatal("the room does not hold the parked insert of the page at 19 once its predecessor landed")
	}
}
