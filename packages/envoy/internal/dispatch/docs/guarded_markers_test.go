package docs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func (p *PgVersioned) RefuseGuarded(ctx context.Context, room string, items []crdt.ID, cause error) (won, refused []crdt.ID, err error) {
	stored, err := p.refuseDecided(ctx, room, refusalDecision{items: items, cause: cause})
	return stored.won, stored.refused, err
}

func (s *Service) refuseGuardedLater(room string, items []crdt.ID, cause error) {
	s.storeRefusal(room, s.liveInstance(room).beginRefusal(items), refusalDecision{items: slices.Clone(items), cause: cause})
}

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

func TestAHistoryWhoseHeldBackPartDoesNotJoinIsUnloadable(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "Earlier.\n")
	history, persist := makeGuardedHistory(t, false), NewPgVersioned(database)
	appendUpdates(t, persist, artifactID, history.base)
	for _, update := range [][]byte{history.update, history.later} {
		if _, _, err := persist.AppendGuardedUpdate(context.Background(), artifactID, BrowserUpdate{Update: update}); err != nil {
			t.Fatalf("append an edit that the server holds back: %v", err)
		}
	}
	if _, err := persist.LoadDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the document while its held-back part joins: %v", err)
	}
	persist.maxPendingItems = 1
	if _, err := persist.LoadDocument(context.Background(), artifactID); !errors.Is(err, ErrDocumentUnloadable) {
		t.Errorf("the read of a document whose held-back part holds more than it may answered %v, want %v", err, ErrDocumentUnloadable)
	}
	service, held, _ := newUnloadableService(t, database)
	held.VersionedStore = brokenHeldBackPart{held.VersionedStore}
	if _, _, err := service.loadTree(context.Background(), artifactID); !errors.Is(err, ErrDocumentUnloadable) {
		t.Errorf("the tree of a document whose held-back part does not decode answered %v, want %v", err, ErrDocumentUnloadable)
	}
	unmerged := &guardedCuts{parts: map[int64]guardedPart{1: {updates: [][]byte{{0xff}}}, 2: {updates: [][]byte{{0xff}}}}}
	if _, err := unmerged.guarded(context.Background()); !errors.Is(err, ErrDocumentUnloadable) {
		t.Errorf("the merge of held-back parts that do not decode answered %v, want %v", err, ErrDocumentUnloadable)
	}
}

type brokenHeldBackPart struct{ VersionedStore }

func (s brokenHeldBackPart) LoadRoom(ctx context.Context, room string) (StoredLoad, error) {
	loaded, err := s.VersionedStore.LoadRoom(ctx, room)
	if part, asked := ctx.Value(guardedLoadKey{}).(*guardedPart); asked {
		*part = guardedPart{updates: [][]byte{{0xff}}}
	}
	return loaded, err
}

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

func storeGuardedHistoryIn(t *testing.T, db *store.Store, invalid, complete bool) (*PgVersioned, string, guardedHistory) {
	t.Helper()
	room := createDocument(t, db, "Earlier.")
	p := NewPgVersioned(db)
	f := makeGuardedHistory(t, invalid)
	appendUpdates(t, p, room, f.base)
	if _, _, err := p.AppendGuardedUpdate(context.Background(), room, BrowserUpdate{Update: f.update}); err != nil {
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
	if err := restoreGuardedScratch(scratch, guardedPart{updates: [][]byte{f.update}}); err != nil {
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
	db := storetest.Open(t)
	room := createDocument(t, db, "Earlier.")
	p := NewPgVersioned(db)
	f := makeGuardedHistory(t, false)
	appendUpdates(t, p, room, f.base)
	ranges, err := insertedRanges(f.update)
	if err != nil {
		t.Fatal(err)
	}
	deletes := []guardedRange{{client: 74, clock: 2, length: 5}}
	message := arrivedMessage(ranges, deletes, &messageSize{growth: -10000, visible: 17, hidden: 23, repeated: 29})
	message.record.marks = &sync.Mutex{}
	if _, _, err := p.AppendGuardedUpdate(context.Background(), room, BrowserUpdate{Update: f.update, message: message.record}); err != nil {
		t.Fatal(err)
	}
	rows := storedRows(t, db, room)
	if len(rows) != 2 || rows[1].contentChanged {
		t.Fatalf("guarded rows = %#v", rows)
	}
	requireGuardedClient(t, rows[1].update, f.client, f.clock, true)
	var version, client, clock, length, growth, visible, hidden, repeated int64
	var waitingDeletes string
	if err := db.Pool.QueryRow(context.Background(), `select version, client, clock, length, text_growth, visible_bytes, hidden_bytes, repeated_bytes, waiting_deletes::text from doc_guarded_ranges where artifact_id = $1`, room).Scan(&version, &client, &clock, &length, &growth, &visible, &hidden, &repeated, &waitingDeletes); err != nil {
		t.Fatal(err)
	}
	if version != rows[1].version || client != int64(f.client) || uint64(clock) != f.clock || length == 0 {
		t.Fatalf("marker = %d %d:%d+%d", version, client, clock, length)
	}
	if growth != -10000 || visible != 17 || hidden != 23 || repeated != 29 || waitingDeletes != "[[74, 2, 5, 0]]" {
		t.Fatalf("stored size facts = %d, %d, %d, %d, %s, want -10000, 17, 23, 29, [[74, 2, 5, 0]]", growth, visible, hidden, repeated, waitingDeletes)
	}
	loaded, err := loadRoomHistory(context.Background(), p, room)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.guarded.messages) != 1 || loaded.guarded.messages[0].version != version ||
		loaded.guarded.messages[0].size == nil || *loaded.guarded.messages[0].size != (messageSize{growth: -10000, visible: 17, hidden: 23, repeated: 29}) ||
		!slices.Equal(loaded.guarded.messages[0].deletes, deletes) {
		t.Fatalf("restored message facts = %+v", loaded.guarded.messages)
	}
}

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
	if err := s.srv.closeRoom(context.Background(), room, true); err != nil {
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
	if _, _, err := p.AppendGuardedUpdate(context.Background(), room, BrowserUpdate{Update: f.update}); err != nil {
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

// If this test fails because it is brittle, delete it.
func TestAGatedCatchUpReadReturnsWhatTheGuardedStatementReturns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	guardedRead := func(t *testing.T, p *PgVersioned, room string, through int64) (int64, int64, []storedRow, bool) {
		t.Helper()
		var markers []byte
		bounds, rows, err := queryCatchUp(ctx, p.pool(), guardedCatchUpStatement, room, through, func(row *storedRow) any { return &row.markers }, &markers)
		if err != nil {
			t.Fatal(err)
		}
		return bounds.low, bounds.high, rows, len(markers) > 0
	}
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
			if won, _, err := p.RefuseGuarded(ctx, room, []crdt.ID{{Client: f.client, Clock: f.clock}}, errors.New("membership")); err != nil || len(won) != 1 {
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
				bounds, rows, err := readCatchUp(ctx, p.pool(), room, through)
				low, high := bounds.low, bounds.high
				if err != nil {
					t.Fatal(err)
				}
				if !same(low, high, rows, wantLow, wantHigh, want, true) {
					t.Errorf("through %d: readCatchUp gave low %d, high %d, rows %s; the guarded statement gave low %d, high %d, rows %s",
						through, low, high, describe(rows), wantLow, wantHigh, describe(want))
				}
				var newest int64
				bounds, rows, err = queryCatchUp(ctx, p.pool(), catchUpStatement, room, through, func(*storedRow) any { return &newest })
				low, high = bounds.low, bounds.high
				if err != nil {
					t.Fatal(err)
				}
				if !same(low, high, rows, wantLow, wantHigh, want, false) {
					t.Errorf("through %d: the catch-up statement gave low %d, high %d, rows %s; the guarded statement gave low %d, high %d, rows %s",
						through, low, high, describe(rows), wantLow, wantHigh, describe(want))
				}
				var holds int64
				for _, r := range ranges {
					holds = max(holds, r.version)
				}
				if newest != holds || guardedHolds != (holds > 0) {
					t.Errorf("through %d: the catch-up statement says that the room's newest guarded range has version %d, the guarded statement says that it holds one: %t; the room holds %d, the newest at %d",
						through, newest, guardedHolds, len(ranges), holds)
				}
				if named, past := markersOf(t, want), namedPast(ranges, stored, through); !slices.Equal(named, past) {
					t.Errorf("through %d: the rows' markers name %v; the room's own guarded ranges that name a row past it are %v", through, named, past)
				}
			}
		})
	}
}

func TestALandedPartLosesItsMarkerInTheTransactionThatStoresIt(t *testing.T) {
	t.Parallel()
	for _, joined := range []bool{false, true} {
		t.Run(fmt.Sprint("joined=", joined), func(t *testing.T) {
			db, p, room, f := storeGuardedHistory(t, false, true)
			u := []BrowserUpdate{{Update: f.update, ContentChanged: true}}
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

func TestALandingTakesWhatItsEditRepeatsOutOfTheRow(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		behind bool
	}{{"the repeated text is stored before the edit that waits", false}, {"the repeated text is stored after it", true}} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ctx, db := t.Context(), storetest.Open(t)
			p, room, f := NewPgVersioned(db), createDocument(t, db, "Earlier."), makeGuardedHistory(t, false)
			const other = crdt.ClientID(73)
			page := copyPageDocument(t, mergedEdits(t, f.base, f.predecessor, f.update), other)
			text := firstPageText(t, elementOfType(t, page.GetXmlFragment(fragmentName), "requirement"))
			beside := docspeer.Transact(page, func(tx *crdt.Transaction) { text.Insert(tx, 0, "beside ", nil) })
			land := mergedEdits(t, f.later, beside)
			held := [][]byte{f.predecessor, f.update}
			appendUpdates(t, p, room, f.base)
			if !test.behind {
				appendUpdates(t, p, room, held...)
			}
			if _, _, err := p.AppendGuardedUpdate(ctx, room, BrowserUpdate{Update: mergedEdits(t, f.update, land)}); err != nil {
				t.Fatal(err)
			}
			waits := len(storedRows(t, db, room)) - 1
			if test.behind {
				appendUpdates(t, p, room, held...)
			}
			if _, err := p.AppendUpdatesWithCredit(ctx, room, []BrowserUpdate{{Update: land, ContentChanged: true}}); err != nil {
				t.Fatal(err)
			}
			if left := guardedMarkerCount(t, db, room); left != 0 {
				t.Errorf("%d marks are left after the landing, want none", left)
			}
			row := storedRows(t, db, room)[waits].update
			requireGuardedClient(t, row, f.client, 0, false)
			requireGuardedClient(t, row, other, 0, false)
		})
	}
}

func mergedEdits(t *testing.T, updates ...[]byte) []byte {
	t.Helper()
	merged, err := mergeUpdates(updates)
	if err != nil {
		t.Fatal(err)
	}
	return merged
}

func TestARefusalRemovesTheRefusedPartFromEveryRowCheckpointAndSnapshot(t *testing.T) {
	t.Parallel()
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
	won, _, err := p.RefuseGuarded(context.Background(), room, []crdt.ID{{Client: f.client, Clock: from}}, errors.New("membership"))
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

func TestARefusalLeavesWhatTheDocumentHolds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repeats := func(t *testing.T, f guardedHistory) []byte {
		t.Helper()
		both, err := mergeUpdates([][]byte{f.update, f.later})
		if err != nil {
			t.Fatal(err)
		}
		return both
	}
	for _, test := range []struct {
		name    string
		waiting func(t *testing.T, f guardedHistory) []byte
		behind  uint64
		pruned  bool
	}{
		{name: "the part that waits starts where the held one ends", waiting: func(_ *testing.T, f guardedHistory) []byte { return f.later }},
		{name: "the part that waits repeats the held one", waiting: repeats},
		{name: "the refusal starts inside the part that waits", waiting: repeats, behind: 5},
		{name: "an unfinished prune takes the held part back", pruned: true, waiting: func(_ *testing.T, f guardedHistory) []byte { return f.later }},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			room := createDocument(t, database, "Earlier.")
			p, f := NewPgVersioned(database), makeGuardedHistory(t, false)
			appendUpdates(t, p, room, f.base, f.predecessor, f.update)
			later, err := insertedRanges(f.later)
			if err != nil {
				t.Fatal(err)
			}
			end := later[0].clock
			if _, _, err := p.AppendGuardedUpdate(ctx, room, BrowserUpdate{Update: test.waiting(t, f)}); err != nil {
				t.Fatalf("store the part that waits: %v", err)
			}
			if test.pruned {
				end = 0
				state, err := mergeUpdates([][]byte{f.base, f.predecessor})
				if err != nil {
					t.Fatal(err)
				}
				ceiling := storedRows(t, database, room)[1].version
				if _, err := database.Pool.Exec(ctx, `insert into doc_checkpoints (artifact_id, ceiling, state) values ($1, $2, $3)`, room, ceiling, state); err != nil {
					t.Fatal(err)
				}
			}
			var from uint64
			if test.behind > 0 {
				from = end + test.behind
			}
			won, refused, err := p.RefuseGuarded(ctx, room, []crdt.ID{{Client: f.client, Clock: from}}, errors.New("membership"))
			if want := []crdt.ID{{Client: f.client, Clock: end}}; err != nil || !slices.Equal(won, want) || !slices.Equal(refused, want) {
				t.Fatalf("the refusal from clock %d answered %v and %v, %v, want %v twice: the document holds the clocks before it", from, won, refused, err, want)
			}
			rows := storedRows(t, database, room)
			if !test.pruned && !bytes.Equal(rows[2].update, f.update) {
				t.Error("the refusal changed the row that the document holds")
			}
			requireGuardedClient(t, rows[len(rows)-1].update, f.client, end, false)
			if left := guardedMarkerCount(t, database, room); left != 0 {
				t.Errorf("%d marks are left after the refusal, want none", left)
			}
		})
	}
}

func TestACompactionKeepsWhatAWaitingPartRepeats(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name           string
		folded, behind int
	}{
		{name: "the row that waits is folded", folded: 1},
		{name: "one of two rows that wait is folded", folded: 1, behind: 1},
		{name: "the row that waits stands behind the fold", behind: 1},
	} {
		for message, size := range map[string]*messageSize{
			"a message with no size": nil,
			"a measured message":     {growth: 7, visible: 8, hidden: 3, repeated: 5},
		} {
			t.Run(test.name+", "+message, func(t *testing.T) {
				t.Parallel()
				requireAFoldKeepsTheRepeat(t, test.folded, test.behind, size)
			})
		}
	}
}

func requireAFoldKeepsTheRepeat(t *testing.T, folded, behind int, size *messageSize) {
	t.Helper()
	ctx := context.Background()
	database := storetest.Open(t)
	room := createDocument(t, database, "Earlier.")
	p, f := NewPgVersioned(database), makeGuardedHistory(t, false)
	appendUpdates(t, p, room, f.base, f.predecessor, f.update)
	held, err := insertedRanges(f.update)
	if err != nil {
		t.Fatal(err)
	}
	both, err := mergeUpdates([][]byte{f.update, f.later})
	if err != nil {
		t.Fatal(err)
	}
	storeWaiting := func(rows int) {
		for range rows {
			if _, _, err := p.AppendGuardedUpdate(ctx, room, BrowserUpdate{Update: both}); err != nil {
				t.Fatalf("store the part that waits: %v", err)
			}
		}
	}
	storeWaiting(folded)
	rows := storedRows(t, database, room)
	storeWaiting(behind)
	if size != nil {
		if _, err := database.Pool.Exec(ctx, `
			update doc_guarded_ranges set text_growth = $2, visible_bytes = $3, hidden_bytes = $4, repeated_bytes = $5 where artifact_id = $1
		`, room, size.growth, size.visible, size.hidden, size.repeated); err != nil {
			t.Fatal(err)
		}
	}
	ageUpdatesThrough(t, database, room, rows[len(rows)-1].version, time.Hour)
	if result := compactUnderTail(t, p, room); result.outcome != compactCompacted {
		t.Fatalf("the compaction while an edit waits answered %+v, want the rows folded", result)
	}
	later, err := insertedRanges(f.later)
	if err != nil {
		t.Fatal(err)
	}
	marksStart := later[0].clock
	if folded == 0 {
		marksStart = held[0].clock
	}
	var first uint64
	if err := database.Pool.QueryRow(ctx, `select min(clock) from doc_guarded_ranges where artifact_id = $1`, room).Scan(&first); err != nil || first != marksStart {
		t.Errorf("after the fold the marks start at clock %d, %v, want %d", first, err, marksStart)
	}
	loaded, err := loadRoomHistory(ctx, p, room)
	if err != nil {
		t.Fatal(err)
	}
	requireGuardedClient(t, loaded.Update, f.client, held[0].clock, true)
	requireGuardedClient(t, loaded.Update, f.client, later[0].clock, false)
	requireGuardedClient(t, waitingUpdate(t, loaded.guarded), f.client, later[0].clock, true)
	wantWaiting := []guardedRange{{client: f.client, clock: marksStart, length: later[0].clock + later[0].length - marksStart}}
	if messages := loaded.guarded.messages; len(messages) != folded+behind || slices.ContainsFunc(messages, func(message waitingMessage) bool {
		return !slices.Equal(message.ranges, wantWaiting) || !sameSize(message.size, size)
	}) {
		t.Errorf("after the fold %+v waits, want %d messages of %v with the size %v", messages, folded+behind, wantWaiting, size)
	}

	service := newTestServiceOn(t, database)
	service.settle = time.Hour
	if err := service.warmLiveDocument(ctx, room); err != nil {
		t.Fatalf("open the document: %v", err)
	}
	waitForLandedAppends(t, service, room)
	if left := guardedMarkerCount(t, database, room); left != 0 {
		t.Errorf("%d marks are left once the opened document took the edit in", left)
	}
}

func TestACompactionNotesAWaitingPartThatItCannotReadOnce(t *testing.T) {
	t.Parallel()
	database, p, room, _ := storeGuardedHistory(t, false, true)
	logs, logger := testLogger(slog.LevelWarn)
	p.logger = logger
	if _, err := database.Pool.Exec(t.Context(), `
		update doc_updates set update = '\xff' where artifact_id = $1
		  and version = (select min(version) from doc_guarded_ranges where artifact_id = $1)
	`, room); err != nil {
		t.Fatal(err)
	}
	ageUpdatesThrough(t, database, room, everyVersion, time.Hour)
	for attempt := range 2 {
		if result := compactUnderTail(t, p, room); result.outcome != compactUnfoldable {
			t.Fatalf("the compaction of a row that does not decode answered %+v, want the rows left as they are", result)
		}
		if noted := strings.Count(logs.String(), "compaction leaves them as stored"); noted != 1 {
			t.Errorf("after %d compactions the log names the document %d times, want once", attempt+1, noted)
		}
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
			requireGuardedClient(t, waitingUpdate(t, loaded.guarded), f.client, f.clock, true)
			requireGuardedRead(t, mustGuardedState(t, loaded.Update, loaded.guarded), true)
		})
	}
}

func TestSmallWaitingPartsAreJoinedInTheOrderOfTheirRows(t *testing.T) {
	t.Parallel()
	typed := func(client crdt.ClientID, letters int) []byte {
		doc := crdt.New(crdt.WithClientID(client))
		text := doc.GetText("text")
		doc.Transact(func(txn *crdt.Transaction) { text.Insert(txn, 0, strings.Repeat("x", letters), nil) })
		return crdt.EncodeStateAsUpdateV1(doc, nil)
	}
	joined, err := joinSmallUpdates([][]byte{typed(1, 1), typed(2, 1), typed(3, maxJoinedBytes), typed(4, 1), typed(5, 1)})
	if err != nil {
		t.Fatal(err)
	}
	got := make([][]crdt.ClientID, len(joined))
	for part, update := range joined {
		ranges, err := insertedRanges(update)
		if err != nil {
			t.Fatal(err)
		}
		for _, inserted := range ranges {
			got[part] = append(got[part], inserted.client)
		}
		slices.Sort(got[part])
	}
	if want := [][]crdt.ClientID{{1, 2}, {3}, {4, 5}}; !slices.EqualFunc(got, want, slices.Equal[[]crdt.ClientID]) {
		t.Errorf("the joined parts hold the rows of %v, want %v", got, want)
	}
}

func TestReadyPartsAreJudgedInOneLanding(t *testing.T) {
	t.Parallel()
	parts := make([][]byte, 3)
	for index := range parts {
		writer := crdt.New(crdt.WithClientID(crdt.ClientID(index + 1)))
		text := writer.GetText("text")
		writer.Transact(func(txn *crdt.Transaction) { text.Insert(txn, 0, "x", nil) })
		parts[index] = crdt.EncodeStateAsUpdateV1(writer, nil)
	}
	doc := newDocumentCopy()
	testcleanup.Add(t, doc.Destroy)
	landings := 0
	doc.SetApplyCheck(func(origin any, _ *crdt.ApplyView) error {
		if isGuardedLanding(origin) {
			landings++
		}
		return nil
	})
	if err := applyGuardedUpdates(doc, parts); err != nil {
		t.Fatal(err)
	}
	if landed := doc.GetText("text").ToString(); landings != 1 || landed != "xxx" {
		t.Errorf("the parts were judged in %d landings and the document reads %q, want one landing and %q", landings, landed, "xxx")
	}
}

func waitingUpdate(t *testing.T, guarded guardedPart) []byte {
	t.Helper()
	update, err := mergeUpdates(guarded.updates)
	if err != nil {
		t.Fatalf("merge the edits that wait: %v", err)
	}
	return update
}

func mustGuardedState(t *testing.T, kept []byte, guarded guardedPart) []byte {
	t.Helper()
	state, err := stateWithGuarded(context.Background(), kept, guarded, maxUpdateItems)
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func TestEveryReaderOfStoredBlobsAppliesTheMarkers(t *testing.T) {
	t.Parallel()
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
			_, rows, err := readCatchUp(context.Background(), p.pool(), r, 0)
			if err != nil {
				t.Fatal(err)
			}
			var keptParts [][]byte
			var guardedParts []guardedPart
			for _, row := range rows {
				kept, guarded, err := splitGuardedBlob(row.update, row.markers)
				if err != nil {
					t.Fatal(err)
				}
				keptParts = append(keptParts, kept)
				guardedParts = append(guardedParts, guarded)
			}
			kept, err := mergeUpdates(keptParts)
			if err != nil {
				t.Fatal(err)
			}
			guarded, err := mergeGuardedParts(guardedParts)
			if err != nil {
				t.Fatal(err)
			}
			return mustGuardedState(t, kept, guarded)
		}},
		{"readCompaction", func(t *testing.T, p *PgVersioned, r string) []byte {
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
			if err := p.pool().QueryRow(context.Background(), `select jsonb_agg(array[client,clock,length,version,text_growth,visible_bytes,hidden_bytes,repeated_bytes]) from doc_guarded_ranges where artifact_id=$1`, r).Scan(&markers); err != nil {
				t.Fatal(err)
			}
			kept, guarded, err := splitGuardedBlob(folded.state, markers)
			if err != nil {
				t.Fatal(err)
			}
			if len(guarded.updates) == 0 {
				t.Fatal("compaction reader discarded guarded bytes")
			}
			return mustGuardedState(t, kept, guarded)
		}},
		{"CheckStoredOrder", func(t *testing.T, p *PgVersioned, r string) []byte {
			if _, err := p.AppendParkedUpdate(context.Background(), r, BrowserUpdate{Update: emptyUpdateV1}); err != nil {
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
	db, _, room, f := storeGuardedHistory(t, false, true)
	if _, err := db.Pool.Exec(context.Background(), `insert into doc_updates (artifact_id, version, update, content_changed) values ($1, 4, $2, true)`, room, f.update); err != nil {
		t.Fatal(err)
	}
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
			if len(cut.updates) == 0 {
				t.Fatal("marked row was not cut")
			}
		} else if !bytes.Equal(kept, row.update) || len(cut.updates) != 0 {
			t.Fatalf("unmarked row %d was cut", row.version)
		}
	}
}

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
				if _, err := p.RebuildTx(context.Background(), tx, room, 2, 0, f.base, judged(t, p, tx, room)); err != nil {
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
	if err != nil || len(cut.updates) != 0 || !bytes.Equal(kept, f.update) {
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
	if _, _, err := NewPgVersioned(storetest.SecondProcess(t, db)).RefuseGuarded(context.Background(), room, []crdt.ID{{Client: f.client, Clock: f.clock}}, errors.New("membership")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := p.AppendGuardedUpdate(context.Background(), room, BrowserUpdate{Update: mixed}); err != nil {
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

func trustedIn(t *testing.T, update []byte, want crdt.ContentIDs) bool {
	t.Helper()
	got, err := crdt.ContentIDsFromUpdateV1(update)
	if err != nil {
		t.Fatal(err)
	}
	return crdt.ExcludeIDSet(want.Inserts, got.Inserts).IsEmpty()
}

func collectedDeletedBlockUpdate(t *testing.T, state []byte, parent string, gc bool) []byte {
	t.Helper()
	writer := newDocumentCopy(crdt.WithClientID(830), crdt.WithGC(gc))
	testcleanup.Add(t, writer.Destroy)
	if err := decodeStoredState(writer, state); err != nil {
		t.Fatal(err)
	}
	roomState := writer.StateVector()
	fragment := writer.GetXmlFragment(fragmentName)
	var element *crdt.YXmlElement
	if parent != "" {
		element = elementOfType(t, fragment, parent)
	}
	docspeer.Transact(writer, func(tx *crdt.Transaction) {
		if element == nil {
			fragment.InsertElement(tx, fragment.Len(), crdt.NewYXmlElement("paragraph"))
		} else {
			element.InsertElement(tx, element.Len(), crdt.NewYXmlElement("paragraph"))
		}
	})
	docspeer.Transact(writer, func(tx *crdt.Transaction) {
		if element == nil {
			fragment.Delete(tx, fragment.Len()-1, 1)
		} else {
			element.Delete(tx, element.Len()-1, 1)
		}
	})
	return crdt.EncodeStateAsUpdateV1(writer, roomState)
}
