package docs

import (
	"context"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestARefusalKeepsWhatAnotherProcessSavedOfTheMessage(t *testing.T) {
	t.Parallel()
	const started, sibling, unrelated = crdt.ClientID(1221), crdt.ClientID(1222), crdt.ClientID(1223)
	for _, row := range []struct {
		name                              string
		restWaits, compacted, checkpoints bool
	}{
		{name: "the rest is in no row"},
		{name: "the rest waits in a row", restWaits: true},
		{name: "the rest waits in a compacted row", restWaits: true, compacted: true},
		{name: "the rest waits in a row and a prune's checkpoint", restWaits: true, checkpoints: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			db := storetest.Open(t)
			room := createDocument(t, db, "Earlier.")
			state := stateOfText(t, "Earlier.\n")
			appendUpdates(t, NewPgVersioned(db), room, state)

			firstWriter := copyPageDocument(t, state, 1220)
			first := docspeer.Transact(firstWriter, typeParagraph(firstWriter, "first"))
			secondWriter := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(firstWriter, nil), 1224)
			second := docspeer.Transact(secondWriter, typeParagraph(secondWriter, "second"))
			after := crdt.EncodeStateAsUpdateV1(secondWriter, nil)
			typed := func(doc *crdt.Doc, paragraph, text string) []byte {
				run := xmlTextWithPrefix(t, doc.GetXmlFragment(fragmentName), paragraph)
				return docspeer.Transact(doc, func(tx *crdt.Transaction) { run.Insert(tx, 0, text, nil) })
			}
			writer := copyPageDocument(t, after, started)
			start := typed(writer, "first", "ab")
			rest := mergedEdits(t, typed(writer, "second", "c"), typed(copyPageDocument(t, after, sibling), "second", "d"))
			other := typed(copyPageDocument(t, after, unrelated), "second", "u")

			elsewhere := NewPgVersioned(storetest.SecondProcess(t, db))
			appendUpdates(t, elsewhere, room, first, start)
			stored := [][]byte{state, first, start}
			if row.restWaits {
				appendWaitingMessage(t, elsewhere, room, rest, messageSize{})
				stored = append(stored, rest)
			}
			appendWaitingMessage(t, elsewhere, room, other, messageSize{})
			stored = append(stored, other)
			holders := 1
			if row.compacted {
				compactAged(t, elsewhere, db, room)
				if got := len(storedRows(t, db, room)); got != 1 {
					t.Fatalf("the compaction left %d rows, want 1", got)
				}
			}
			if row.checkpoints {
				head, err := elsewhere.Head(ctx, room)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := db.Pool.Exec(ctx, `insert into doc_checkpoints (artifact_id, ceiling, state) values ($1, $2, $3)`,
					room, int64(head), mergedEdits(t, stored...)); err != nil {
					t.Fatal(err)
				}
				holders++
			}

			ranges, err := insertedRanges(mergedEdits(t, start, rest))
			if err != nil {
				t.Fatal(err)
			}
			message := arrivedMessage(ranges, nil, &messageSize{})
			judge := &roomRendering{}
			judge.messages.waiting = []*waitingMessage{message}
			items := []crdt.ID{{Client: started, Clock: 0}}
			decided := newTestServiceOn(t, db).refuseMessages(room, judge, judge.refusedBy(items, message), refusalDecision{
				items: items, cause: &textLimitRefusal{text: 1_047_000, inserted: insertedContent{shown: 4096}},
			})
			if err := testwait.Receive(t, "the stored refusal", decided); err != nil {
				t.Fatal(err)
			}

			refused, _, err := readRefusedSuffixes(ctx, db.Pool, room)
			if want := map[crdt.ClientID]uint64{started: 2, sibling: 0}; err != nil || !maps.Equal(refused, want) {
				t.Fatalf("the refusal of a message whose first two clocks another process saved refuses %v (%v), want %v", refused, err, want)
			}
			if markers := guardedMarkerCount(t, db, room); markers != 1 {
				t.Fatalf("the document has %d markers, want the unrelated message's one", markers)
			}
			if got := requireOnlyStart(t, db, room, started, 2, sibling); got != holders {
				t.Fatalf("%d stored blobs hold the saved start, want %d", got, holders)
			}

			service := newTestServiceOn(t, storetest.SecondProcess(t, db))
			service.settle = time.Hour
			if err := service.warmLiveDocument(ctx, room); err != nil {
				t.Fatal(err)
			}
			live := service.srv.GetDoc(room)
			applyPredecessor(t, live, second)
			waitForLandedAppends(t, service, room)
			if got, want := markdownOf(live), "usecond\n\nabfirst\n\nEarlier.\n"; got != want {
				t.Fatalf("the document reads %q after the refusal, want the saved start and the unrelated message: %q", got, want)
			}
		})
	}
}

func requireOnlyStart(t *testing.T, db *store.Store, room string, client crdt.ClientID, length uint64, gone crdt.ClientID) (holders int) {
	t.Helper()
	rows, err := db.Pool.Query(context.Background(), `
		select update from doc_updates where artifact_id = $1
		union all select state from doc_checkpoints where artifact_id = $1
	`, room)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var blob []byte
		if err := rows.Scan(&blob); err != nil {
			t.Fatal(err)
		}
		requireGuardedClient(t, blob, client, length, false)
		requireGuardedClient(t, blob, gone, 0, false)
		ids, err := crdt.ContentIDsFromUpdateV1(blob)
		if err != nil {
			t.Fatal(err)
		}
		if slices.Equal(ids.Inserts.Ranges(client), []crdt.IDRange{{Clock: 0, Len: length}}) {
			holders++
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return holders
}

// A sequence keeps its value when a transaction rolls back, so only the first write fails.
const failFirstRefusalWrite = `
	create sequence fail_first_refusal_write;
	create function fail_first_refusal_write() returns trigger language plpgsql as $$
	begin
		if nextval('fail_first_refusal_write') = 1 then
			raise exception 'the first write of a refused client fails';
		end if;
		return new;
	end $$;
	create trigger fail_first_refusal_write before insert on doc_refused_clients
		for each row execute function fail_first_refusal_write();`

func failTheFirstRefusalWrite(t *testing.T, r sizeRoom) {
	t.Helper()
	if _, err := r.service.store.Pool.Exec(context.Background(), failFirstRefusalWrite); err != nil {
		t.Fatalf("install the trigger that fails the first write of a refused client: %v", err)
	}
}

func openInRecordingProcess(t *testing.T, r sizeRoom) sizeRoom {
	t.Helper()
	service := newTestServiceOn(t, storetest.SecondProcess(t, r.service.store))
	service.settle, service.recordsMessageFacts = time.Hour, true
	if err := service.warmLiveDocument(context.Background(), r.room); err != nil {
		t.Fatal(err)
	}
	return sizeRoom{service: service, room: r.room, url: newTestServer(t, service).URL}
}

const savedStartText = "mbefore\n\nnEarlier.\n"

func openBeforeRefusedRest(t *testing.T) (fullRoom, sizeRoom) {
	t.Helper()
	full, page := openFullRoomOf(t, fullRoomFixture{firstHidden: 600_000, lastHidden: 600_000,
		stored: func(r sizeRoom) { r.service.recordsMessageFacts = true }})
	full.saveStart(t, page)
	closeWaitingRoom(t, full.sizeRoom)
	r := openInRecordingProcess(t, full.sizeRoom)
	requireSaved(t, r.dial(t, currentPageCapabilities), "the predecessor", full.predecessor)
	waitForLandedAppends(t, r.service, r.room)
	requireText(t, r.service, r.room, savedStartText)
	return full, r
}

// requireEditKept wants a close after which the page sends its edit again. A page deletes the edit on
// a 1 or a refusal message, and it does not connect again by itself after the refused-update close.
func requireEditKept(t *testing.T, page *statusFramePage, answered int) {
	t.Helper()
	if !page.readUntilEndWithin(resyncWait) {
		t.Fatalf("the page whose refusal was not stored stayed open (statuses %v)", page.statuses)
	}
	closed, framed := page.closeFrame()
	if !framed || closed.Code == contracts.DocumentTooLargeCloseCode {
		t.Fatalf("the page whose refusal was not stored ended with %v, want a close after which it sends its edit again", page.ended)
	}
	if slices.Contains(page.statuses[answered:], 1) {
		t.Fatalf("the edit whose refusal was not stored was answered 1 (statuses %v)", page.statuses)
	}
	if slices.ContainsFunc(page.stateless, func(message string) bool {
		return strings.HasPrefix(message, contracts.DocumentUpdateRefusedMessagePrefix)
	}) {
		t.Fatalf("the page read the refusal messages %q, and the database holds no refusal", page.stateless)
	}
}

func requireNoStoredRefusal(t *testing.T, r sizeRoom) {
	t.Helper()
	refused, _, err := readRefusedSuffixes(context.Background(), r.service.store.Pool, r.room)
	if markers := guardedMarkerCount(t, r.service.store, r.room); err != nil || len(refused) != 0 || markers == 0 {
		t.Fatalf("the refusal that failed left the refused clients %v (%v) and %d markers, want none and the rest still its sender's", refused, err, markers)
	}
}

func TestAPageKeepsItsEditWhenItsRefusalIsNotStored(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		fail     func(t *testing.T, r sizeRoom)
		restarts bool
	}{
		{name: "the database fails the write", fail: failTheFirstRefusalWrite},
		{name: "the service is closing", fail: func(_ *testing.T, r sizeRoom) { r.service.stopAccepting() }, restarts: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			full, r := openBeforeRefusedRest(t)
			page := r.dial(t, currentPageCapabilities)
			row.fail(t, r)
			answered := len(page.statuses)
			page.sendOwnEdit(full.last)
			if row.restarts {
				// A closing service does not start the room again, so only a later frame ends the socket.
				page.sendSync(ygsync.EncodeUpdate(full.last))
			}
			requireEditKept(t, page, answered)
			requireNoStoredRefusal(t, r)

			awaitRecovered(t, r.service, r.room)
			if row.restarts {
				r = openInRecordingProcess(t, r)
			}
			requireText(t, r.service, r.room, savedStartText)
			again := r.dial(t, currentPageCapabilities)
			answered = len(again.statuses)
			again.sendOwnEdit(mergedEdits(t, full.predecessor, full.waiting, full.first, full.last))
			requireMessageEnd(t, r, again, answered, false)
			requireText(t, r.service, r.room, savedStartText)
		})
	}
}

func TestALaterFrameIsNotRefusedForGoodByARefusalThatWasNotStored(t *testing.T) {
	t.Parallel()
	full, r := openBeforeRefusedRest(t)
	failTheFirstRefusalWrite(t, r)
	evict := make(chan struct{})
	release := sync.OnceFunc(func() { close(evict) })
	testcleanup.Add(t, release)
	r.service.beforeFailedEviction = func(string) { <-evict }
	writer := r.writer(t, replayClient)
	if err := decodeStoredState(writer, full.last); err != nil {
		t.Fatal(err)
	}
	later := insertedText(t, writer, "z", nil)

	page := r.dial(t, currentPageCapabilities)
	answered := len(page.statuses)
	page.sendOwnEdit(full.last)
	page.sendOwnEdit(later)
	requireEditKept(t, page, answered)
	requireNoStoredRefusal(t, r)
	release()
	awaitRecovered(t, r.service, r.room)
	requireText(t, r.service, r.room, savedStartText)
}
