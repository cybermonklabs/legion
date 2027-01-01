//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docspeer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestACompactionThatReadBeforeARefusalDropsItsWrite(t *testing.T) {
	t.Parallel()
	db, p, room, f := storeGuardedHistory(t, true, true)
	ageUpdatesThrough(t, db, room, everyVersion, time.Hour)
	duringCompactionFold(p, room, func() {
		if _, _, err := p.RefuseGuarded(context.Background(), room, []crdt.ID{{Client: f.client, Clock: f.clock}}, errors.New("membership")); err != nil {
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
			var checked, landed atomic.Int64
			s.pageCheckJudged = func(crdt.InsertedItem) { checked.Add(1) }
			if err := s.warmLiveDocument(context.Background(), room); err != nil {
				t.Fatal(err)
			}
			if got, want := s.residentBytes.Load(), int64(len(loaded.Update)+len(loaded.guarded)); got != want {
				t.Errorf("the load counts %d bytes, want %d with the guarded part", got, want)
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

// The guarded frame is answered 0 while it waits unjudged; the predecessor's frame is answered 1,
// and the landing has the room ask the page for its state again, which is answered 1.
func TestAGuardedLandingCarryingACollectedDeletedBlockApplies(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		load bool
	}{
		{name: "live room"},
		{name: "stored history load", load: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			s, room, page, _, logs := pageCheckRoom(t, "Earlier.\n")
			f := withCollectedDeletion(t, makeGuardedHistory(t, false))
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
			page.readUntil("the room's answer to the guarded page update", func() bool { return len(page.statuses) == page.answered })
			guardedFrame := len(page.statuses) - 1
			live := s.srv.GetDoc(room)
			if page.ended != nil || page.statuses[guardedFrame] != 0 || live.PendingStats().Guarded == 0 {
				t.Fatalf("the update was not answered 0 and parked: statuses %v, close %v, pending %+v",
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
			page.readUntil("the room's answer to the predecessor", func() bool { return len(page.statuses) > guardedFrame+1 })
			if page.ended != nil || page.statuses[guardedFrame+1] != 1 || parksOrGuards(live) || !pageHolds(t, live, f.update) {
				t.Fatalf("the room does not hold the landing: statuses %v, close %v, pending %+v, log %s",
					page.statuses, page.ended, live.PendingStats(), logs.Lines("dispatch: refuse"))
			}
			page.requireResyncedTo1(guardedFrame+1, "the predecessor's landing of the guarded update")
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

// Two processes judge one guarded part, and the one whose insert of
// the refusal loses still learns the refusal the winner committed (RefuseGuarded's refused, which
// refuseGuardedLater adds to the room's instance won or not). Its room then refuses a later frame
// of the refused client at once, with the refusal message, rather than take it as guarded, cut it
// at its append and close the page with no message.
func TestTheProcessThatLosesARefusalRefusesALaterFrameOfTheClientAtOnce(t *testing.T) {
	t.Parallel()
	db, _, room, f := storeGuardedHistory(t, true, false)
	_, logger := testLogger(slog.LevelWarn)
	winner := newTestServiceOnTo(t, db, logger)
	loser := newTestServiceOnTo(t, storetest.SecondProcess(t, db), logger)
	loser.settle = time.Hour
	page := dialWritableStatusFramePage(t, newTestServer(t, loser).URL, room)
	page.handshake()
	items := []crdt.ID{{Client: f.client, Clock: f.clock}}
	cause := &crdt.RefusedItemsError{Items: items, Cause: &pageUpdateRefusal{failures: []pageItemRefusal{{id: items[0], typ: "requirement", inserted: "bullet_list", rule: errors.New("membership")}}}}
	type refusal struct {
		won []crdt.ID
		err error
	}
	for _, judge := range []struct {
		name    string
		service *Service
		won     int
	}{
		{"the winning process's refusal", winner, 1},
		{"the losing process's refusal", loser, 0},
	} {
		done := make(chan refusal, 1)
		judge.service.afterGuardedRefusal = func(_ string, won []crdt.ID, err error) { done <- refusal{won, err} }
		judge.service.refuseGuardedLater(room, items, cause)
		if got := testwait.Receive(t, judge.name, done); got.err != nil || len(got.won) != judge.won {
			t.Fatalf("%s won %v (%v), want %d refusals won", judge.name, got.won, got.err, judge.won)
		}
	}
	answered := len(page.statuses)
	page.sendSync(ygsync.EncodeUpdate(f.later))
	if !page.readUntilEndWithin(resyncWait) {
		t.Fatalf("the losing process's page was still open %s after a frame of the refused client (statuses %v)", resyncWait, page.statuses)
	}
	requireRefusedUpdateClose(t, page, answered)
	requireRefusalMessage(t, page, f.client, f.clock)
}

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
	if _, _, err := p.AppendGuardedUpdate(context.Background(), room, f.update); err != nil {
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
