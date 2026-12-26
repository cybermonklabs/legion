package docs

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

type heardHead struct {
	V int64
	G int64
	P string
}

func headsAnnouncedBefore(t *testing.T, heard <-chan documentHeadNotification, fence *announcementFence, artifactID, what string) []heardHead {
	t.Helper()
	if _, err := fence.persist.AppendUpdate(testwait.Context(t), fence.artifactID, paragraphUpdate()); err != nil {
		t.Fatalf("%s: append the fence's change: %v", what, err)
	}
	var heads []heardHead
	deadline := time.After(roomWait(t))
	for {
		select {
		case got := <-heard:
			if got.channel != documentHeadChannel {
				continue
			}
			var announced documentHead
			if err := json.Unmarshal([]byte(got.payload), &announced); err != nil {
				t.Fatalf("%s: decode the head announcement %q: %v", what, got.payload, err)
			}
			switch announced.R {
			case fence.artifactID:
				return heads
			case artifactID:
				if announced.G == nil {
					t.Fatalf("%s: the head announcement %q carries no generation", what, got.payload)
				}
				heads = append(heads, heardHead{V: announced.V, G: *announced.G, P: announced.P})
			}
		case <-deadline:
			t.Fatalf("%s: the fence's announcement was not heard within %v", what, roomWait(t))
		}
	}
}

func roomStateOf(t *testing.T, database *store.Store, artifactID string) (generation, head int64, removed bool) {
	t.Helper()
	if err := database.Pool.QueryRow(testwait.Context(t), `
		select generation, head, removed from doc_room_state where artifact_id = $1
	`, artifactID).Scan(&generation, &head, &removed); err != nil {
		t.Fatalf("read the document's room state row: %v", err)
	}
	return generation, head, removed
}

// TestAJoinedTransactionThatAppendsAndRebuildsLeavesTheRowItsHistoryStandsAt: a transaction a
// caller joined that appends to a document and rebuilds it, in either order, commits the history
// the two leave and the room state row that records it - the generation the rebuild raised once
// and the head that history stands at - and every head payload it sends for the document names a
// row that history stood at, in the order it stood there. Appended then rebuilt, that is the
// rebuild's seed alone: the appended version went with the history the rebuild replaced, so the
// commit neither writes nor announces it (Ledger.replacedHistory). Rebuilt then appended past the
// seed, it is the seed and then the append's version. Both ledgers a transaction joins with run
// each order: Join, which queues the transaction's writes for its commit, and joinAtOnce, which
// runs each at once.
func TestAJoinedTransactionThatAppendsAndRebuildsLeavesTheRowItsHistoryStandsAt(t *testing.T) {
	t.Parallel()
	ledgers := []struct {
		name              string
		join              func(*Service, context.Context, pgx.Tx) (context.Context, *Ledger)
		loadedAfterAppend persistence.Version
	}{
		{name: "Join", join: (*Service).Join, loadedAfterAppend: 1},
		{name: "joinAtOnce", join: (*Service).joinAtOnce, loadedAfterAppend: 2},
	}
	orders := []struct {
		name        string
		appendFirst bool
		appendAt    int64
		seedAt      int64
		appendKept  bool
		head        int64
		heads       []heardHead
		unowed      bool
	}{
		{
			name:        "append then rebuild",
			appendFirst: true,
			appendAt:    2,
			seedAt:      3,
			appendKept:  false,
			head:        3,
			heads:       []heardHead{{V: 3, G: 1}},
		},
		{
			name:        "rebuild then append past the seed",
			appendFirst: false,
			appendAt:    3,
			seedAt:      2,
			appendKept:  true,
			head:        3,
			heads:       []heardHead{{V: 2, G: 1}, {V: 3, G: 1}},
		},
		{
			name:       "rebuild then unowed append past the seed",
			appendAt:   3,
			seedAt:     2,
			appendKept: true,
			head:       3,
			heads:      []heardHead{{V: 2, G: 1}, {V: 3, G: 1}},
			unowed:     true,
		},
	}
	for _, ledger := range ledgers {
		for _, order := range orders {
			t.Run(ledger.name+"/"+order.name, func(t *testing.T) {
				t.Parallel()
				service, artifactID := newTestService(t)
				service.settle = time.Hour
				seedServiceText(t, service, artifactID, "Before.\n")
				if generation, head, removed := roomStateOf(t, service.store, artifactID); generation != 0 || head != 1 || removed {
					t.Fatalf("the text's row is (generation %d, head %d, removed %t), want (0, 1, false)", generation, head, removed)
				}
				fence := newAnnouncementFence(t, service.store)
				heard := listenForDocumentChanges(t, service.store)
				requireNoAnnouncement(t, service.store, heard, "before the joined transaction")

				seedTree, err := parseInput("Rebuilt.\n")
				if err != nil {
					t.Fatalf("parse the rebuilt document: %v", err)
				}
				seed, err := encodeDocumentTree(seedTree)
				if err != nil {
					t.Fatalf("encode the rebuilt document: %v", err)
				}
				update := paragraphUpdate()
				versioned := service.persistence.(*PgVersioned)
				ctx := testwait.Context(t)
				tx, err := service.store.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin the joined transaction: %v", err)
				}
				defer func() { _ = tx.Rollback(ctx) }()
				joined, joinedLedger := ledger.join(service, ctx, tx)
				defer joinedLedger.Discard()
				appendUpdate := func() {
					t.Helper()
					appendContext := joined
					if order.unowed {
						appendContext = withUnowedAppend(joined)
					}
					version, err := versioned.AppendUpdateTx(appendContext, tx, artifactID, update, true)
					if err != nil {
						t.Fatalf("append in the joined transaction: %v", err)
					}
					if int64(version) != order.appendAt {
						t.Fatalf("the append stored version %d, want %d", version, order.appendAt)
					}
				}
				rebuild := func(loaded persistence.Version) {
					t.Helper()
					report, err := versioned.RebuildTx(joined, tx, artifactID, loaded, 0, seed)
					if err != nil {
						t.Fatalf("rebuild in the joined transaction: %v", err)
					}
					if report.Head != order.seedAt {
						t.Fatalf("the rebuild seeded version %d, want %d", report.Head, order.seedAt)
					}
				}
				if order.appendFirst {
					appendUpdate()
					rebuild(ledger.loadedAfterAppend)
				} else {
					rebuild(1)
					appendUpdate()
				}
				if err := joinedLedger.Commit(ctx); err != nil {
					t.Fatalf("commit the joined transaction: %v", err)
				}

				wantHistory := []historyRow{{version: order.seedAt, update: seed, contentChanged: true}}
				if order.appendKept {
					wantHistory = append(wantHistory, historyRow{version: order.appendAt, update: update, contentChanged: true})
				}
				if history := storedHistory(t, service.store, artifactID); !slices.EqualFunc(history, wantHistory, historyRow.equal) {
					t.Errorf("the stored history is %s, want %s", historyText(history, seed, update), historyText(wantHistory, seed, update))
				}
				if generation, head, removed := roomStateOf(t, service.store, artifactID); generation != 1 || head != order.head || removed {
					t.Errorf("the room state row is (generation %d, head %d, removed %t), want (1, %d, false)", generation, head, removed, order.head)
				}
				if roomHead, err := ReadRoomHead(ctx, service.store.Pool, artifactID); err != nil {
					t.Errorf("ReadRoomHead: %v", err)
				} else if want := (RoomHead{Generation: 1, Head: order.head, Recorded: true}); roomHead != want {
					t.Errorf("ReadRoomHead = %+v, want %+v", roomHead, want)
				}
				wantHeads := slices.Clone(order.heads)
				for index := range wantHeads {
					wantHeads[index].P = service.ProcessID()
				}
				if heads := headsAnnouncedBefore(t, heard, fence, artifactID, "the joined transaction's commit"); !slices.Equal(heads, wantHeads) {
					t.Errorf("the transaction announced %+v for the document, want %+v", heads, wantHeads)
				}
			})
		}
	}
}

func historyText(history []historyRow, seed, update []byte) string {
	text := "["
	for index, row := range history {
		if index > 0 {
			text += " "
		}
		stores := "other bytes"
		switch string(row.update) {
		case string(seed):
			stores = "the seed"
		case string(update):
			stores = "the append"
		}
		text += fmt.Sprintf("{version %d: %s, content changed %t}", row.version, stores, row.contentChanged)
	}
	return text + "]"
}
