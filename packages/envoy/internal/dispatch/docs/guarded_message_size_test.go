package docs

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func storeWaitingBase(t *testing.T) (*store.Store, *PgVersioned, string, guardedHistory) {
	t.Helper()
	db := storetest.Open(t)
	room := createDocument(t, db, "Earlier.")
	p := NewPgVersioned(db)
	f := makeGuardedHistory(t, false)
	appendUpdates(t, p, room, f.base)
	return db, p, room, f
}

func insertedByAnotherClient(t *testing.T, f guardedHistory, client crdt.ClientID, text string) []byte {
	t.Helper()
	doc := copyPageDocument(t, mergedEdits(t, f.base, f.predecessor), client)
	run := firstPageText(t, elementOfType(t, doc.GetXmlFragment(fragmentName), "requirement"))
	return docspeer.Transact(doc, func(tx *crdt.Transaction) { run.Insert(tx, run.Len(), text, nil) })
}

func appendWaitingMessage(t *testing.T, p *PgVersioned, room string, update []byte, size messageSize, deletes ...guardedRange) waitingMessage {
	t.Helper()
	ranges, err := insertedRanges(update)
	if err != nil {
		t.Fatal(err)
	}
	message := arrivedMessage(ranges, deletes, &size)
	version, cut, err := p.AppendGuardedUpdate(context.Background(), room, update, message.record)
	if err != nil || len(cut) > 0 {
		t.Fatalf("store a waiting message: cut %v, %v", cut, err)
	}
	return waitingMessage{version: int64(version), ranges: ranges, deletes: deletes, size: &size}
}

func factsAfter(stored waitingMessage, arrived []guardedRange, size messageSize) waitingMessage {
	return waitingMessage{
		version: stored.version,
		ranges:  withoutRanges(stored.ranges, arrived),
		deletes: withoutRanges(stored.deletes, arrived),
		size:    &size,
		record:  storedRecord(stored),
		before:  &stored,
	}
}

func landFirstClocks(t *testing.T, p *PgVersioned, room string, f guardedHistory, length uint64, partial ...waitingMessage) error {
	t.Helper()
	_, piece, err := cutRanges(f.update, map[crdt.ClientID][]crdt.ClockRange{f.client: {{Clock: f.clock, Len: length}}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.AppendUpdatesWithCredit(context.Background(), room, []BrowserUpdate{{Update: piece, ContentChanged: true, partial: partial}})
	return err
}

func describedMessages(messages []waitingMessage) []string {
	sorted := func(ranges []guardedRange) []guardedRange {
		return slices.SortedFunc(slices.Values(ranges), func(a, b guardedRange) int {
			return cmp.Or(cmp.Compare(a.client, b.client), cmp.Compare(a.clock, b.clock))
		})
	}
	described := make([]string, len(messages))
	for index, message := range messages {
		described[index] = fmt.Sprintf("version %d waits for %v, deletes %v, %+v", message.version, sorted(message.ranges), sorted(message.deletes), message.size)
	}
	return described
}

func requireStoredMessages(t *testing.T, p *PgVersioned, room, when string, want ...waitingMessage) {
	t.Helper()
	ctx := context.Background()
	loaded, err := loadRoomHistory(ctx, p, room)
	if err != nil {
		t.Fatal(err)
	}
	_, rows, err := readCatchUp(ctx, p.pool(), room, 0)
	if err != nil {
		t.Fatal(err)
	}
	var parts []guardedPart
	for _, row := range rows {
		_, guarded, err := splitGuardedBlob(row.update, row.markers)
		if err != nil {
			t.Fatal(err)
		}
		parts = append(parts, guarded)
	}
	caughtUp, err := mergeGuardedParts(parts)
	if err != nil {
		t.Fatal(err)
	}
	for reader, messages := range map[string][]waitingMessage{"a load": loaded.guarded.messages, "a catch-up": caughtUp.messages} {
		if got := describedMessages(messages); !slices.Equal(got, describedMessages(want)) {
			t.Fatalf("%s %s reads the waiting messages %q, want %q", when, reader, got, describedMessages(want))
		}
	}
}

func TestAMessagesFactsSurviveASplitAndACompaction(t *testing.T) {
	t.Parallel()
	db, p, room, f := storeWaitingBase(t)
	first := appendWaitingMessage(t, p, room, f.update, messageSize{growth: -10_000, visible: 17, hidden: 23},
		guardedRange{client: 74, clock: 2, length: 5}, guardedRange{client: 75, clock: 0, length: 1})
	second := appendWaitingMessage(t, p, room, f.later, messageSize{growth: 5, visible: 29, hidden: 31})
	appendUpdates(t, p, room, f.predecessor)
	left := factsAfter(first, []guardedRange{{client: f.client, clock: f.clock, length: 3}}, messageSize{growth: -9_997, visible: 20, hidden: 23})
	if err := landFirstClocks(t, p, room, f, 3, left); err != nil {
		t.Fatal(err)
	}
	requireStoredMessages(t, p, room, "after a landing split the first message,", left, second)

	compactAged(t, p, db, room)
	if rows := storedRows(t, db, room); len(rows) != 1 {
		t.Fatalf("the compaction left %d rows, want one", len(rows))
	}
	requireStoredMessages(t, p, room, "after the compaction,", left, second)
}

func TestALandingIsStoredOnlyWithTheFactsOfEachMessageItTouches(t *testing.T) {
	t.Parallel()
	after := messageSize{growth: -9_997, visible: 3, hidden: 5}
	for _, row := range []struct {
		name    string
		entries func(piece []guardedRange, start, whole waitingMessage) []waitingMessage
		stored  bool
	}{
		{
			name: "the facts of both messages",
			entries: func(piece []guardedRange, start, whole waitingMessage) []waitingMessage {
				return []waitingMessage{factsAfter(start, piece, after), factsAfter(whole, piece, after)}
			},
			stored: true,
		},
		{
			name: "the facts of one message",
			entries: func(piece []guardedRange, start, _ waitingMessage) []waitingMessage {
				return []waitingMessage{factsAfter(start, piece, after)}
			},
		},
		{
			name: "facts that another process has changed",
			entries: func(piece []guardedRange, start, whole waitingMessage) []waitingMessage {
				start.size = &messageSize{growth: -9_000}
				return []waitingMessage{factsAfter(start, piece, after), factsAfter(whole, piece, after)}
			},
		},
		{
			name: "facts that still wait for a stored clock",
			entries: func(piece []guardedRange, start, whole waitingMessage) []waitingMessage {
				short := []guardedRange{{client: piece[0].client, clock: piece[0].clock, length: piece[0].length - 1}}
				return []waitingMessage{factsAfter(start, short, after), factsAfter(whole, piece, after)}
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			db, p, room, f := storeWaitingBase(t)
			before := messageSize{growth: -10_000}
			start := appendWaitingMessage(t, p, room, f.update, before)
			whole := appendWaitingMessage(t, p, room, mergedEdits(t, f.update, f.later), before)
			rest := appendWaitingMessage(t, p, room, f.later, before)
			other := appendWaitingMessage(t, p, room, insertedByAnotherClient(t, f, 73, " again"), before)
			rows := len(storedRows(t, db, room))

			piece := []guardedRange{{client: f.client, clock: f.clock, length: 3}}
			err := landFirstClocks(t, p, room, f, 3, row.entries(piece, start, whole)...)
			if row.stored {
				if err != nil {
					t.Fatal(err)
				}
				requireStoredMessages(t, p, room, "after the landing,", factsAfter(start, piece, after), factsAfter(whole, piece, after), rest, other)
				return
			}
			if !errors.Is(err, ErrRoomBehindHead) {
				t.Fatalf("the landing's append answered %v, want ErrRoomBehindHead", err)
			}
			if got := len(storedRows(t, db, room)); got != rows {
				t.Fatalf("the refused landing left %d rows, want %d", got, rows)
			}
			requireStoredMessages(t, p, room, "after the refused landing,", start, whole, rest, other)
		})
	}
}

func TestTextAWaitingMessageDeletesIsStoredOnlyWithItsFacts(t *testing.T) {
	t.Parallel()
	for _, credited := range []bool{true, false} {
		t.Run(fmt.Sprintf("the facts are given %t", credited), func(t *testing.T) {
			t.Parallel()
			_, p, room, f := storeWaitingBase(t)
			text := insertedByAnotherClient(t, f, 73, " again")
			targets, err := insertedRanges(text)
			if err != nil {
				t.Fatal(err)
			}
			message := appendWaitingMessage(t, p, room, f.update, messageSize{growth: -10_000}, targets...)
			credit := factsAfter(message, targets, messageSize{growth: -10_006})
			update := BrowserUpdate{Update: text, ContentChanged: true}
			if credited {
				update.partial = []waitingMessage{credit}
			}
			_, err = p.AppendUpdatesWithCredit(context.Background(), room, []BrowserUpdate{update})
			if !credited {
				if !errors.Is(err, ErrRoomBehindHead) {
					t.Fatalf("the text's append answered %v, want ErrRoomBehindHead", err)
				}
				requireStoredMessages(t, p, room, "after the refused text,", message)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			requireStoredMessages(t, p, room, "after the text the message deletes was stored,", credit)
		})
	}
}

func typedIntoBase(t *testing.T, f guardedHistory, client crdt.ClientID, text string) ([]byte, []guardedRange) {
	t.Helper()
	doc := copyPageDocument(t, f.base, client)
	run := firstPageText(t, elementOfType(t, doc.GetXmlFragment(fragmentName), "paragraph"))
	update := docspeer.Transact(doc, func(tx *crdt.Transaction) { run.Insert(tx, run.Len(), text, nil) })
	ranges, err := insertedRanges(update)
	if err != nil {
		t.Fatal(err)
	}
	return update, ranges
}

const heldText = " again"

func storeHeldDeletion(t *testing.T) (*store.Store, *PgVersioned, string, waitingMessage, []guardedRange) {
	t.Helper()
	db, p, room, f := storeWaitingBase(t)
	text, targets := typedIntoBase(t, f, 73, heldText)
	appendUpdates(t, p, room, deletionsUpdate(targets))
	message := appendWaitingMessage(t, p, room, f.update, messageSize{growth: -10}, targets...)
	requireHeldDeletions(t, p, room, "before the text arrived,", nil, false)
	arrival := BrowserUpdate{Update: text, ContentChanged: true, partial: []waitingMessage{factsAfter(message, nil, *message.size)}}
	if _, err := p.AppendUpdatesWithCredit(context.Background(), room, []BrowserUpdate{arrival}); err != nil {
		t.Fatal(err)
	}
	return db, p, room, message, targets
}

func requireHeldDeletions(t *testing.T, p *PgVersioned, room, when string, held []guardedRange, shown bool) {
	t.Helper()
	loaded, err := loadRoomHistory(context.Background(), p, room)
	if err != nil {
		t.Fatal(err)
	}
	if messages := loaded.guarded.messages; len(messages) != 1 || !slices.Equal(messages[0].held, held) {
		t.Fatalf("%s the stored messages are %+v, want one that holds the deletions %v", when, messages, held)
	}
	markdown, err := renderDocument(copyPageDocument(t, loaded.Update, 76))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(markdown, heldText) != shown {
		t.Fatalf("%s the loaded document is %q, want it to show the text the message deletes %t", when, markdown, shown)
	}
}

func TestADeletionThatWaitsAfterItsTextArrivedIsHeldUntilItIsCredited(t *testing.T) {
	t.Parallel()
	db, p, room, message, targets := storeHeldDeletion(t)
	for _, compacted := range []bool{false, true} {
		if compacted {
			compactAged(t, p, db, room)
		}
		when := fmt.Sprintf("after the text arrived, compacted %t,", compacted)
		requireStoredMessages(t, p, room, when, message)
		requireHeldDeletions(t, p, room, when, targets, true)
	}

	credit := factsAfter(message, targets, messageSize{growth: -10 - int64(len(heldText))})
	applied := BrowserUpdate{Update: deletionsUpdate(targets), ContentChanged: true, partial: []waitingMessage{credit}}
	if _, err := p.AppendUpdatesWithCredit(context.Background(), room, []BrowserUpdate{applied}); err != nil {
		t.Fatal(err)
	}
	for _, compacted := range []bool{false, true} {
		if compacted {
			compactAged(t, p, db, room)
		}
		when := fmt.Sprintf("after the deletion was credited, compacted %t,", compacted)
		requireStoredMessages(t, p, room, when, credit)
		requireHeldDeletions(t, p, room, when, nil, false)
	}
}

func TestALoadAppliesAHeldDeletionAndCreditsItsMessageOnce(t *testing.T) {
	t.Parallel()
	for _, compacted := range []bool{false, true} {
		t.Run(fmt.Sprintf("the history is compacted %t", compacted), func(t *testing.T) {
			t.Parallel()
			db, p, room, message, targets := storeHeldDeletion(t)
			if compacted {
				compactAged(t, p, db, room)
			}
			credit := factsAfter(message, targets, messageSize{growth: -10 - int64(len(heldText))})
			for _, load := range []string{"the first load", "the next load"} {
				service := newTestServiceOn(t, storetest.SecondProcess(t, db))
				service.settle = time.Hour
				if err := service.warmLiveDocument(context.Background(), room); err != nil {
					t.Fatal(err)
				}
				if markdown := currentLiveMarkdown(t, service, room); strings.Contains(markdown, heldText) {
					t.Fatalf("%s left the text that the message deletes: %q", load, markdown)
				}
				waitForLandedAppends(t, service, room)
				requireStoredMessages(t, p, room, "after "+load+",", credit)
				requireHeldDeletions(t, p, room, "after "+load+",", nil, false)
			}
		})
	}
}

func TestContradictoryFactsMakeADocumentUnloadable(t *testing.T) {
	t.Parallel()
	const noSizes = `text_growth = null, visible_bytes = null, hidden_bytes = null`
	piece := func(f guardedHistory) []guardedRange {
		return []guardedRange{{client: f.client, clock: f.clock, length: 3}}
	}
	storeTwoRows := func(t *testing.T, change string) (*store.Store, *PgVersioned, string, guardedHistory, waitingMessage) {
		t.Helper()
		db, p, room, f := storeWaitingBase(t)
		message := appendWaitingMessage(t, p, room, mergedEdits(t, f.update, insertedByAnotherClient(t, f, 73, " again")),
			messageSize{growth: -10, visible: 3, hidden: 5}, guardedRange{client: 74, clock: 2, length: 5})
		if result, err := db.Pool.Exec(context.Background(), `update doc_guarded_ranges set `+change, room); err != nil || result.RowsAffected() == 0 {
			t.Fatalf("change the stored facts: %d rows, %v", result.RowsAffected(), err)
		}
		return db, p, room, f, message
	}
	for _, row := range []struct{ name, change string }{
		{"rows that disagree on a size", `text_growth = text_growth + 1 where artifact_id = $1 and client = 72`},
		{"rows that disagree on the deletions", `waiting_deletes = '[[74, 2, 6, 0]]' where artifact_id = $1 and client = 72`},
		{"facts in one row only", noSizes + `, waiting_deletes = null where artifact_id = $1 and client = 72`},
		{"a part of the sizes", `hidden_bytes = null where artifact_id = $1`},
		{"deletions without sizes", noSizes + ` where artifact_id = $1`},
		{"a deletion of three numbers", `waiting_deletes = '[[74, 2, 5]]' where artifact_id = $1`},
		{"a deletion with a null", `waiting_deletes = '[[74, null, 5, 0]]' where artifact_id = $1`},
		{"a deletion with text for a number", `waiting_deletes = '[["74", 2, 5, 0]]' where artifact_id = $1`},
		{"a deletion before the first clock", `waiting_deletes = '[[74, -1, 5, 0]]' where artifact_id = $1`},
		{"a deletion of no clocks", `waiting_deletes = '[[74, 2, 0, 0]]' where artifact_id = $1`},
		{"a deletion past the last clock", `waiting_deletes = '[[74, 9007199254740991, 2, 0]]' where artifact_id = $1`},
		{"a deletion in no known state", `waiting_deletes = '[[74, 2, 5, 3]]' where artifact_id = $1`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			db, p, room, f, message := storeTwoRows(t, row.change)
			rows := len(storedRows(t, db, room))
			if _, err := loadRoomHistory(ctx, p, room); !errors.Is(err, ErrDocumentUnloadable) {
				t.Errorf("a load answered %v, want ErrDocumentUnloadable", err)
			}
			bounds, _, err := readCatchUp(ctx, p.pool(), room, 0)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := markedCuts(bounds.markers); !errors.Is(err, ErrDocumentUnloadable) {
				t.Errorf("a catch-up answered %v, want ErrDocumentUnloadable", err)
			}
			landing := factsAfter(message, piece(f), messageSize{growth: -7, visible: 6, hidden: 5})
			if err := landFirstClocks(t, p, room, f, 3, landing); !errors.Is(err, ErrDocumentUnloadable) {
				t.Errorf("a landing's append answered %v, want ErrDocumentUnloadable", err)
			}
			if got := len(storedRows(t, db, room)); got != rows {
				t.Errorf("the refused landing left %d rows, want %d", got, rows)
			}
		})
	}
	t.Run("no facts in any row", func(t *testing.T) {
		t.Parallel()
		_, p, room, f, message := storeTwoRows(t, noSizes+`, waiting_deletes = null where artifact_id = $1`)
		message.size, message.deletes = nil, nil
		requireStoredMessages(t, p, room, "without facts,", message)
		if err := landFirstClocks(t, p, room, f, 3); err != nil {
			t.Fatal(err)
		}
		message.ranges = withoutRanges(message.ranges, piece(f))
		requireStoredMessages(t, p, room, "after a part of it landed,", message)
	})
}

func TestAMessageIsNotStoredBesideClocksItsRoomHasNotRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		unread  func(f guardedHistory, text []byte) []byte
		deletes bool
		refused bool
	}{
		{name: "text the message deletes", unread: func(_ guardedHistory, text []byte) []byte { return text }, deletes: true, refused: true},
		{name: "clocks the message waits for", unread: func(f guardedHistory, _ []byte) []byte { return f.update }, refused: true},
		{name: "other text", unread: func(_ guardedHistory, text []byte) []byte { return text }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			db, p, room, f := storeWaitingBase(t)
			read, err := readAppendGate(ctx, p.pool(), room, nil)
			if err != nil {
				t.Fatal(err)
			}
			cursor := &roomCursor{through: read.latest, generation: read.generation, deletes: read.deletes}
			text := insertedByAnotherClient(t, f, 73, " again")
			appendUpdates(t, p, room, row.unread(f, text))
			ranges, err := insertedRanges(f.update)
			if err != nil {
				t.Fatal(err)
			}
			var deletes []guardedRange
			if row.deletes {
				if deletes, err = insertedRanges(text); err != nil {
					t.Fatal(err)
				}
			}
			message := arrivedMessage(ranges, deletes, &messageSize{})
			_, _, err = p.AppendGuardedUpdate(withRoomCursor(ctx, cursor), room, f.update, message.record)
			if errors.Is(err, ErrRoomBehindHead) != row.refused || !row.refused && err != nil {
				t.Fatalf("the message's append answered %v, want ErrRoomBehindHead %t", err, row.refused)
			}
			if stored := guardedMarkerCount(t, db, room) > 0; stored == row.refused {
				t.Fatalf("the message is stored %t, want %t", stored, !row.refused)
			}
		})
	}
}

func TestACatchUpTakesTheStoredFactsThatTheRoomLacks(t *testing.T) {
	t.Parallel()
	f := makeGuardedHistory(t, false)
	arrived, err := insertedRanges(f.base)
	if err != nil {
		t.Fatal(err)
	}
	facts := func(clock uint64, growth int64) waitingMessage {
		return waitingMessage{version: 5, ranges: []guardedRange{{client: 73, clock: clock, length: 14 - clock}}, size: &messageSize{growth: growth}}
	}
	owing := func(growth int64, deletes []guardedRange) waitingMessage {
		message := facts(0, growth)
		message.deletes = deletes
		return message
	}
	for _, row := range []struct {
		name                string
		known, room, stored waitingMessage
		batch               []byte
		want                waitingMessage
		behind              bool
	}{
		{name: "a read from before the room's landing was stored", known: facts(4, 4), room: facts(4, 4), stored: facts(0, 0), want: facts(4, 4)},
		{name: "a landing of the room that is not stored yet", known: facts(0, 0), room: facts(4, 4), stored: facts(0, 0), want: facts(4, 4)},
		{name: "a landing of another process", known: facts(0, 0), room: facts(0, 0), stored: facts(4, 4), want: facts(4, 4)},
		{name: "a landing that both made", known: facts(0, 0), room: facts(4, 5), stored: facts(4, 4), want: facts(4, 4)},
		{name: "a landing of each", known: facts(0, 0), room: facts(9, 9), stored: facts(4, 4), behind: true},
		{name: "other facts for the clocks the room began from", known: facts(4, 4), room: facts(9, 9), stored: facts(4, 0), behind: true},
		{name: "text that the stored message still deletes", known: owing(0, arrived), room: owing(0, arrived), stored: owing(0, arrived), batch: f.base, behind: true},
		{name: "text whose deletion the stored message was credited with", known: owing(0, arrived), room: owing(0, arrived), stored: owing(-9, nil), batch: f.base, want: owing(-9, nil)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			waiting := row.room
			waiting.record = storedRecord(row.known)
			rendering := &roomRendering{}
			rendering.messages.waiting = []*waitingMessage{&waiting}
			batch := row.batch
			if batch == nil {
				batch = emptyUpdateV1
			}
			origin := &remoteUpdateOrigin{head: 8, batch: batch, stored: []waitingMessage{row.stored}}
			rendering.refreshMessages(origin)
			if origin.behind != row.behind {
				t.Fatalf("the room is behind %t, want %t", origin.behind, row.behind)
			}
			if got, want := describedMessages([]waitingMessage{waiting}), describedMessages([]waitingMessage{row.want}); !row.behind && !slices.Equal(got, want) {
				t.Fatalf("the room holds %q, want %q", got, want)
			}
		})
	}
}

func TestACatchUpThatBringsAMessagesClocksEndsItOrTheRoom(t *testing.T) {
	t.Parallel()
	f := makeGuardedHistory(t, false)
	ranges, err := insertedRanges(f.update)
	if err != nil {
		t.Fatal(err)
	}
	for _, version := range []int64{0, 5} {
		t.Run(fmt.Sprintf("the message is stored %t", version != 0), func(t *testing.T) {
			t.Parallel()
			message := waitingMessage{version: version, ranges: ranges, size: &messageSize{}}
			message.record = storedRecord(message)
			rendering := &roomRendering{}
			rendering.messages.waiting = []*waitingMessage{&message}
			origin := &remoteUpdateOrigin{head: 8, batch: f.update}
			rendering.refreshMessages(origin)
			if unstored := version == 0; origin.behind != unstored {
				t.Fatalf("the room is behind %t, want %t", origin.behind, unstored)
			}
			if len(rendering.messages.waiting) != 0 {
				t.Fatalf("the room still waits for %q", describedMessages([]waitingMessage{message}))
			}
		})
	}
}

const previousReleaseMarkerInsert = `
	insert into doc_guarded_ranges (artifact_id, version, client, clock, length)
	select $1::uuid, $2::bigint, client, clock, length
	from unnest($3::bigint[], $4::bigint[], $5::bigint[]) as ranges(client, clock, length)
	on conflict do nothing`

const previousReleaseMarkerSplit = `
	with landed as (
		select client, range_agg(int8range(clock, clock + length, '[)')) as spans
		from unnest($2::bigint[], $3::bigint[], $4::bigint[]) as ranges(client, clock, length)
		group by client
	), removed as (
		delete from doc_guarded_ranges g using landed l
		where g.artifact_id = $1::uuid and g.client = l.client
		  and int8range(g.clock, g.clock + g.length, '[)') && l.spans
		returning g.*
	)
	insert into doc_guarded_ranges (artifact_id, version, client, clock, length)
	select r.artifact_id, r.version, r.client, lower(piece), upper(piece) - lower(piece)
	from removed r join landed l on l.client = r.client
	cross join lateral unnest(int8multirange(int8range(r.clock, r.clock + r.length, '[)')) - l.spans) piece`

func TestTheReleaseWithoutSizeFactsWritesBesideThisOne(t *testing.T) {
	t.Parallel()
	t.Run("a message it stores", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		db, p, room, f := storeWaitingBase(t)
		version, err := p.AppendParkedUpdate(ctx, room, f.update)
		if err != nil {
			t.Fatal(err)
		}
		ranges, err := insertedRanges(f.update)
		if err != nil {
			t.Fatal(err)
		}
		clients, clocks, lengths := rangeColumns(ranges)
		if _, err := db.Pool.Exec(ctx, previousReleaseMarkerInsert, room, int64(version), clients, clocks, lengths); err != nil {
			t.Fatal(err)
		}
		requireStoredMessages(t, p, room, "after the previous release stored a message,", waitingMessage{version: int64(version), ranges: ranges})
		loaded, err := loadRoomHistory(ctx, p, room)
		if err != nil {
			t.Fatal(err)
		}
		requireGuardedClient(t, loaded.Update, f.client, f.clock, false)
		requireGuardedClient(t, loaded.guarded.update, f.client, f.clock, true)
	})
	t.Run("a message it splits", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		db, p, room, f := storeWaitingBase(t)
		message := mergedEdits(t, f.update, insertedByAnotherClient(t, f, 73, " again"))
		ranges, err := insertedRanges(message)
		if err != nil {
			t.Fatal(err)
		}
		stored, _, err := p.AppendGuardedUpdate(ctx, room, message, arrivedMessage(ranges, nil, nil).record)
		if err != nil {
			t.Fatal(err)
		}
		version := int64(stored)
		clients, clocks, lengths := rangeColumns([]guardedRange{{client: f.client, clock: f.clock, length: 3}})
		if _, err := db.Pool.Exec(ctx, previousReleaseMarkerSplit, room, clients, clocks, lengths); err != nil {
			t.Fatal(err)
		}
		requireStoredMessages(t, p, room, "after the previous release split a message,", waitingMessage{version: version, ranges: []guardedRange{
			{client: f.client, clock: 3, length: 4}, {client: 73, clock: 0, length: 6},
		}})
	})
}

type landingAtLock struct{ land func() }

func (l landingAtLock) Lock() { l.land() }

func (landingAtLock) Unlock() {}

func TestAWaitingMessageIsStoredWithTheFactsItsLandingsLeft(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, p, room, f := storeWaitingBase(t)
	appendUpdates(t, p, room, f.predecessor)
	ranges, err := insertedRanges(f.update)
	if err != nil {
		t.Fatal(err)
	}
	message := arrivedMessage(ranges, []guardedRange{{client: 74, clock: 0, length: 9}}, &messageSize{growth: -10_000}).record
	left := waitingMessage{ranges: []guardedRange{{client: f.client, clock: 3, length: 4}}, size: &messageSize{growth: -5_500, visible: 4_500}}
	message.marks = landingAtLock{land: func() {
		var free bool
		if err := db.Pool.QueryRow(ctx, `select pg_try_advisory_xact_lock(hashtext($1))`, room).Scan(&free); err != nil || free {
			t.Errorf("the append read the message's facts before it held the document's lock: free %t, %v", free, err)
		}
		message.facts.Store(&left)
	}}
	version, _, err := p.AppendGuardedUpdate(ctx, room, f.update, message)
	if err != nil {
		t.Fatal(err)
	}
	if got := message.version.Load(); got != int64(version) {
		t.Fatalf("the message is known as version %d, and it is stored as %d", got, version)
	}
	left.version = int64(version)
	requireStoredMessages(t, p, room, "after a landing that ended before the append held the lock,", left)
}

const waitingClient crdt.ClientID = 1003

const (
	waitingStart    = 1_068_576
	waitingDeletion = 10_000
)

func openWaitingRoom(t *testing.T) (sizeRoom, *statusFramePage) {
	t.Helper()
	r := storeSizeRoom(t, textOfBytes(strings.Repeat("a", waitingDeletion+10)+"\n\n", waitingStart), nil)
	r.service.hooks = newTestHooks()
	r.url = newTestServer(t, r.service).URL
	page := r.dial(t, currentPageCapabilities)
	r.requireTextBytes(t, "before the waiting message", waitingStart)
	return r, page
}

func (r sizeRoom) holdAppends(t *testing.T) (release func()) {
	t.Helper()
	if err := r.service.HoldRoomPersistenceUntilFlush(r.room, time.Hour); err != nil {
		t.Fatal(err)
	}
	release = sync.OnceFunc(func() { r.service.hooks.releaseFlushHold(r.room) })
	testcleanup.Add(t, release)
	return release
}

func (r sizeRoom) awaitWaitingPart(t *testing.T) *crdt.Doc {
	t.Helper()
	live := r.service.srv.GetDoc(r.room)
	testwait.Until(t, "the message's waiting part in the room", func() (int, bool) {
		guarded := live.PendingStats().Guarded
		return guarded, guarded > 0
	})
	return live
}

func typedPredecessor(t *testing.T, r sizeRoom, client crdt.ClientID, text string) []byte {
	t.Helper()
	doc := r.writer(t, client)
	return docspeer.Transact(doc, typeParagraph(doc, text))
}

func waitingWriter(t *testing.T, r sizeRoom, predecessors ...[]byte) *crdt.Doc {
	t.Helper()
	doc := r.writer(t, waitingClient)
	for _, predecessor := range predecessors {
		if err := decodeStoredState(doc, predecessor); err != nil {
			t.Fatal(err)
		}
	}
	return doc
}

func awaitStoredMessage(t *testing.T, r sizeRoom) {
	t.Helper()
	testwait.Until(t, "the message's own append", func() (int, bool) {
		count := guardedMarkerCount(t, r.service.store, r.room)
		return count, count > 0
	})
}

func closeWaitingRoom(t *testing.T, r sizeRoom) {
	t.Helper()
	waitForLandedAppends(t, r.service, r.room)
	if err := r.service.srv.CloseRoom(r.room, true); err != nil {
		t.Fatal(err)
	}
}

func openInAnotherProcess(t *testing.T, r sizeRoom) (*Service, *crdt.Doc) {
	t.Helper()
	service := newTestServiceOn(t, storetest.SecondProcess(t, r.service.store))
	service.settle = time.Hour
	if err := service.warmLiveDocument(context.Background(), r.room); err != nil {
		t.Fatal(err)
	}
	return service, service.srv.GetDoc(r.room)
}

func applyPredecessor(t *testing.T, live *crdt.Doc, predecessor []byte) {
	t.Helper()
	if err := crdt.ApplyUpdateV1(live, predecessor, "trusted predecessor"); err != nil {
		t.Fatal(err)
	}
}

func requireLandedThrough(t *testing.T, doc *crdt.Doc, clock uint64, text int) {
	t.Helper()
	if got := doc.StateVector()[waitingClient]; got != clock {
		t.Fatalf("the waiting message landed through clock %d, want %d", got, clock)
	}
	markdown, err := renderDocument(doc)
	if err != nil {
		t.Fatal(err)
	}
	if len(markdown) != text {
		t.Fatalf("the text is %d bytes, want %d", len(markdown), text)
	}
}

func TestAWaitingMessageIsJudgedByItsStoredFacts(t *testing.T) {
	t.Parallel()
	const predecessorText = "First."
	const start = waitingStart + len(predecessorText+"\n\n")
	const restarted, copied, caughtUp = "a restart", "a stored copy", "a process whose room was open"
	for _, row := range []struct {
		name    string
		message func(t *testing.T, writer *crdt.Doc, opening, first *crdt.YXmlText) []byte
		unknown bool
		clock   uint64
		text    int
	}{
		{
			name: "9,000 characters in place of 10,000",
			message: func(_ *testing.T, writer *crdt.Doc, opening, first *crdt.YXmlText) []byte {
				return docspeer.Transact(writer, func(tx *crdt.Transaction) {
					opening.Delete(tx, 0, waitingDeletion)
					first.Insert(tx, 0, strings.Repeat("f", 9000), nil)
				})
			},
			clock: 9000,
			text:  start - 1000,
		},
		{
			name: "4,096 characters",
			message: func(_ *testing.T, writer *crdt.Doc, _, first *crdt.YXmlText) []byte {
				return docspeer.Transact(writer, func(tx *crdt.Transaction) { first.Insert(tx, 0, strings.Repeat("f", 4096), nil) })
			},
			text: start,
		},
		{
			name: "4,096 characters that the message deletes again",
			message: func(t *testing.T, writer *crdt.Doc, _, first *crdt.YXmlText) []byte {
				return mergedEdits(t,
					docspeer.Transact(writer, func(tx *crdt.Transaction) { first.Insert(tx, 0, strings.Repeat("f", 4096), nil) }),
					docspeer.Transact(writer, func(tx *crdt.Transaction) { first.Delete(tx, 0, 4096) }))
			},
			clock: 4096,
			text:  start,
		},
		{
			name: "4,096 characters of a message stored without facts",
			message: func(_ *testing.T, writer *crdt.Doc, _, first *crdt.YXmlText) []byte {
				return docspeer.Transact(writer, func(tx *crdt.Transaction) { first.Insert(tx, 0, strings.Repeat("f", 4096), nil) })
			},
			unknown: true,
			clock:   4096,
			text:    start + 4096,
		},
	} {
		for _, reader := range []string{restarted, copied, caughtUp} {
			if row.unknown && reader == caughtUp {
				continue
			}
			t.Run(row.name+", read by "+reader, func(t *testing.T) {
				t.Parallel()
				ctx := context.Background()
				r, page := openWaitingRoom(t)
				var elsewhere *Service
				var live *crdt.Doc
				if reader == caughtUp {
					elsewhere, live = openInAnotherProcess(t, r)
				}
				predecessor := typedPredecessor(t, r, 1001, predecessorText)
				writer := waitingWriter(t, r, predecessor)
				fragment := writer.GetXmlFragment(fragmentName)
				answered := len(page.statuses)
				page.sendOwnEdit(row.message(t, writer, xmlTextWithPrefix(t, fragment, "aaaa"), xmlTextWithPrefix(t, fragment, predecessorText)))
				page.awaitAnsweredZero(answered, "the waiting message")
				awaitStoredMessage(t, r)
				closeWaitingRoom(t, r)
				if row.unknown {
					if _, err := r.service.store.Pool.Exec(ctx, `
						update doc_guarded_ranges set text_growth = null, visible_bytes = null, hidden_bytes = null where artifact_id = $1
					`, r.room); err != nil {
						t.Fatal(err)
					}
				}
				switch reader {
				case restarted:
					_, live = openInAnotherProcess(t, r)
				case caughtUp:
					if _, err := elsewhere.catchUpRoom(ctx, elsewhere.store.Pool, r.room, live); err != nil {
						t.Fatal(err)
					}
				case copied:
					p := NewPgVersioned(storetest.SecondProcess(t, r.service.store))
					appendUpdates(t, p, r.room, predecessor)
					loaded, err := p.LoadDocument(ctx, r.room)
					if err != nil {
						t.Fatal(err)
					}
					testcleanup.Add(t, loaded.Doc.Destroy)
					requireLandedThrough(t, loaded.Doc, row.clock, row.text)
					return
				}
				if live.StateVector()[waitingClient] != 0 {
					t.Fatal("the message landed before its predecessor arrived")
				}
				applyPredecessor(t, live, predecessor)
				requireLandedThrough(t, live, row.clock, row.text)
			})
		}
	}
}

func TestAPartlyLandedMessageKeepsItsFactsAcrossAReload(t *testing.T) {
	t.Parallel()
	const firstText, secondText, landed = "First.", "Second.", 4500
	const start = waitingStart - waitingDeletion + len(firstText+"\n\n") + len(secondText+"\n\n") + landed
	for _, together := range []bool{false, true} {
		for _, row := range []struct {
			size  int
			lands bool
		}{{5000, true}, {6500, false}} {
			t.Run(fmt.Sprintf("%d more characters, stored in one batch with the landing %t", row.size, together), func(t *testing.T) {
				t.Parallel()
				r, page := openWaitingRoom(t)
				let := func() {}
				if together {
					let = r.holdAppends(t)
				}
				first, second := typedPredecessor(t, r, 1001, firstText), typedPredecessor(t, r, 1002, secondText)
				writer := waitingWriter(t, r, first, second)
				fragment := writer.GetXmlFragment(fragmentName)
				opening := xmlTextWithPrefix(t, fragment, "aaaa")
				inFirst, inSecond := xmlTextWithPrefix(t, fragment, firstText), xmlTextWithPrefix(t, fragment, secondText)
				message := docspeer.Transact(writer, func(tx *crdt.Transaction) {
					opening.Delete(tx, 0, waitingDeletion)
					inFirst.Insert(tx, 0, strings.Repeat("f", landed), nil)
					inSecond.Insert(tx, 0, strings.Repeat("s", row.size), nil)
				})
				answered := len(page.statuses)
				page.sendOwnEdit(message)
				if together {
					r.awaitWaitingPart(t)
				} else {
					page.awaitAnsweredZero(answered, "the waiting message")
					awaitStoredMessage(t, r)
				}
				applyPredecessor(t, r.service.srv.GetDoc(r.room), first)
				if together {
					if count := guardedMarkerCount(t, r.service.store, r.room); count != 0 {
						t.Fatalf("the message stored %d ranges before its landing was stored", count)
					}
					batches := r.service.appendFigures.batches.Load()
					let()
					waitForLandedAppends(t, r.service, r.room)
					if stored := r.service.appendFigures.batches.Load() - batches; stored != 1 {
						t.Fatalf("the message and its landing were stored in %d batches, want one", stored)
					}
					awaitStoredMessage(t, r)
				}
				waitForLandedAppends(t, r.service, r.room)
				loaded, err := loadRoomHistory(context.Background(), NewPgVersioned(r.service.store), r.room)
				if err != nil {
					t.Fatal(err)
				}
				want := messageSize{growth: landed - waitingDeletion, visible: landed}
				if messages := loaded.guarded.messages; len(messages) != 1 || messages[0].size == nil || *messages[0].size != want {
					t.Fatalf("the partly landed message is stored as %q, want the facts %+v", describedMessages(messages), want)
				}
				closeWaitingRoom(t, r)

				_, live := openInAnotherProcess(t, r)
				if got := live.StateVector()[waitingClient]; got != landed {
					t.Fatalf("the message is loaded through clock %d, want %d", got, landed)
				}
				applyPredecessor(t, live, second)
				if row.lands {
					requireLandedThrough(t, live, uint64(landed+row.size), start+row.size)
				} else {
					requireLandedThrough(t, live, landed, start)
				}
			})
		}
	}
}

func TestAMessageThatOnlyWaitsKeepsItsFactsWhenItsLandingIsStoredFirst(t *testing.T) {
	t.Parallel()
	r := openSizeRoom(t, "Earlier.\n", nil)
	page := r.dial(t, currentPageCapabilities)
	held, release := make(chan struct{}), make(chan struct{})
	let := sync.OnceFunc(func() { close(release) })
	testcleanup.Add(t, let)
	hold := sync.OnceFunc(func() {
		close(held)
		<-release
	})
	r.service.beforeParkedAppend = func(string) { hold() }
	first, second := typedPredecessor(t, r, 1001, "First."), typedPredecessor(t, r, 1002, "Second.")
	writer := waitingWriter(t, r, first, second)
	fragment := writer.GetXmlFragment(fragmentName)
	inFirst, inSecond := xmlTextWithPrefix(t, fragment, "First."), xmlTextWithPrefix(t, fragment, "Second.")
	page.sendOwnEdit(docspeer.Transact(writer, func(tx *crdt.Transaction) {
		inFirst.Insert(tx, 0, "fff", nil)
		inSecond.Insert(tx, 0, "ss", nil)
	}))
	testwait.Receive(t, "the message's own append to start", held)
	applyPredecessor(t, r.service.srv.GetDoc(r.room), first)
	waitForLandedAppends(t, r.service, r.room)
	if count := guardedMarkerCount(t, r.service.store, r.room); count != 0 {
		t.Fatalf("the message stored %d ranges before its landing was stored", count)
	}
	let()
	awaitStoredMessage(t, r)
	requireFirstMessageFacts(t, r, "after its landing was stored first,", messageSize{growth: 3, visible: 3})
	closeWaitingRoom(t, r)

	_, live := openInAnotherProcess(t, r)
	if got := live.StateVector()[waitingClient]; got != 3 {
		t.Fatalf("the message is loaded through clock %d, want 3", got)
	}
	applyPredecessor(t, live, second)
	if text := markdownOf(live); live.StateVector()[waitingClient] != 5 || !strings.Contains(text, "fffFirst.") || !strings.Contains(text, "ssSecond.") {
		t.Fatalf("the rest of the message left %q, want both its pieces", text)
	}
}

func replaceBehind(t *testing.T, r sizeRoom, predecessor []byte, predecessorText string, deletes, inserts int) []byte {
	t.Helper()
	writer := waitingWriter(t, r, predecessor)
	fragment := writer.GetXmlFragment(fragmentName)
	opening, behind := xmlTextWithPrefix(t, fragment, "aaaa"), xmlTextWithPrefix(t, fragment, predecessorText)
	return docspeer.Transact(writer, func(tx *crdt.Transaction) {
		if deletes > 0 {
			opening.Delete(tx, 0, deletes)
		}
		behind.Insert(tx, 0, strings.Repeat("f", inserts), nil)
	})
}

func TestTheSavedStartOfAMessageIsNeverStoredWithoutItsWaitingPart(t *testing.T) {
	t.Parallel()
	const predecessorText = "First."
	const start = waitingStart + len(predecessorText+"\n\n")
	for _, row := range []struct {
		inserts int
		clock   uint64
		text    int
	}{{9000, 9000, start - 1000}, {11000, 0, start - waitingDeletion}} {
		t.Run(fmt.Sprintf("%d characters in place of 10,000", row.inserts), func(t *testing.T) {
			t.Parallel()
			r, page := openWaitingRoom(t)
			release := make(chan struct{})
			testcleanup.Add(t, sync.OnceFunc(func() { close(release) }))
			r.service.beforeParkedAppend = func(string) { <-release }
			predecessor := typedPredecessor(t, r, 1001, predecessorText)
			rows := len(storedRows(t, r.service.store, r.room))
			page.sendOwnEdit(replaceBehind(t, r, predecessor, predecessorText, waitingDeletion, row.inserts))
			r.awaitWaitingPart(t)
			waitForLandedAppends(t, r.service, r.room)
			requireFirstMessageFacts(t, r, "once the start of its message was stored,", messageSize{growth: -waitingDeletion})
			if stored := len(storedRows(t, r.service.store, r.room)); stored != rows+1 {
				t.Fatalf("the message was stored in %d rows, want one", stored-rows)
			}

			_, live := openInAnotherProcess(t, r)
			requireLandedThrough(t, live, 0, waitingStart-waitingDeletion)
			applyPredecessor(t, live, predecessor)
			requireLandedThrough(t, live, row.clock, row.text)
		})
	}
}

func TestAMessageAndItsLandingFlushedInOneTransactionLeaveOnlyTheRestWaiting(t *testing.T) {
	t.Parallel()
	const firstText, secondText = "First.", "Second."
	const start = waitingStart - waitingDeletion + len(firstText+"\n\n") + len(secondText+"\n\n") + landedPieceBytes
	for _, atOnce := range []bool{false, true} {
		t.Run(fmt.Sprintf("the transaction sends each write at once %t", atOnce), func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			r, page := openWaitingRoom(t)
			let := r.holdAppends(t)
			first, second := typedPredecessor(t, r, 1001, firstText), typedPredecessor(t, r, 1002, secondText)
			writer := waitingWriter(t, r, first, second)
			fragment := writer.GetXmlFragment(fragmentName)
			opening := xmlTextWithPrefix(t, fragment, "aaaa")
			inFirst, inSecond := xmlTextWithPrefix(t, fragment, firstText), xmlTextWithPrefix(t, fragment, secondText)
			page.sendOwnEdit(docspeer.Transact(writer, func(tx *crdt.Transaction) {
				opening.Delete(tx, 0, waitingDeletion)
				inFirst.Insert(tx, 0, strings.Repeat("f", landedPieceBytes), nil)
				inSecond.Insert(tx, 0, strings.Repeat("s", 5000), nil)
			}))
			live := r.awaitWaitingPart(t)
			flushTwice := func(ctx context.Context, tx pgx.Tx, flush func(roomPoint) error) error {
				if err := lockDocumentRoom(ctx, tx, r.room); err != nil {
					return err
				}
				_, point, _, err := r.service.readPoint(r.room, live)
				if err != nil {
					return err
				}
				if err := flush(point); err != nil {
					return err
				}
				applyPredecessor(t, live, first)
				if _, point, _, err = r.service.readPoint(r.room, live); err != nil {
					return err
				}
				return flush(point)
			}
			if atOnce {
				tx, err := r.service.store.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(ctx)
				flush := &RoomFlush{service: r.service, room: r.room, cursor: r.service.cursorOf(live)}
				if err := flushTwice(ctx, tx, func(point roomPoint) error { return r.service.flushThrough(ctx, tx, flush, point.seq) }); err != nil {
					t.Fatal(err)
				}
				if err := r.service.commitConsuming(ctx, tx.Commit, []roomCapture{flushCapture(flush)}, nil); err != nil {
					t.Fatal(err)
				}
			} else if err := joinedWrite(r.service, func(ctx context.Context) error {
				tx, _ := txFromContext(ctx)
				return flushTwice(ctx, tx, func(point roomPoint) error { return ledgerFrom(ctx).flushThrough(ctx, tx, r.room, point) })
			}); err != nil {
				t.Fatal(err)
			}
			requireFirstMessageFacts(t, r, "after a transaction that stored it and its landing,", onePieceFacts)
			if count := guardedMarkerCount(t, r.service.store, r.room); count != 1 {
				t.Fatalf("the message has %d markers after a part of it landed, want one for the rest", count)
			}
			let()
			waitForLandedAppends(t, r.service, r.room)

			_, reloaded := openInAnotherProcess(t, r)
			requireLandedThrough(t, reloaded, landedPieceBytes, start-len(secondText+"\n\n"))
			applyPredecessor(t, reloaded, second)
			requireLandedThrough(t, reloaded, landedPieceBytes+5000, start+5000)
		})
	}
}

func TestAMessageStoredInOneBatchWithItsLandingKeepsNoLandedTextInItsRow(t *testing.T) {
	t.Parallel()
	for _, length := range []uint64{3, uint64(len(" landed"))} {
		t.Run(fmt.Sprintf("%d of its characters land", length), func(t *testing.T) {
			t.Parallel()
			db, p, room, f := storeWaitingBase(t)
			start := insertedText(t, copyPageDocument(t, f.base, 75), "n", nil)
			ranges, err := insertedRanges(f.update)
			if err != nil {
				t.Fatal(err)
			}
			landed := []guardedRange{{client: f.client, clock: f.clock, length: length}}
			_, piece, err := cutRanges(f.update, rangesForIDs(idsForRanges(landed)))
			if err != nil {
				t.Fatal(err)
			}
			message := arrivedMessage(ranges, nil, &messageSize{})
			left := *message
			left.before = &waitingMessage{ranges: message.ranges, size: message.size}
			left.ranges = withoutRanges(message.ranges, landed)
			left.size = &messageSize{growth: int64(length), visible: int64(length)}
			version, err := p.AppendUpdatesWithCredit(context.Background(), room, []BrowserUpdate{
				{Update: mergedEdits(t, start, f.update), ContentChanged: true, guarded: ranges, message: message.record},
				{Update: f.predecessor, ContentChanged: true},
				{Update: piece, ContentChanged: true, partial: []waitingMessage{left}},
			})
			if err != nil {
				t.Fatal(err)
			}
			var want []waitingMessage
			if len(left.ranges) > 0 {
				want = []waitingMessage{{version: int64(version), ranges: left.ranges, size: left.size}}
			}
			requireStoredMessages(t, p, room, "after the batch,", want...)
			for _, stored := range storedRows(t, db, room) {
				if stored.version != int64(version) {
					continue
				}
				held, err := insertedRanges(stored.update)
				if err != nil {
					t.Fatal(err)
				}
				if rangesMeet(held, landed) {
					t.Fatalf("the message's row still holds the clocks that landed: %v", held)
				}
			}
			loaded, err := p.LoadDocument(context.Background(), room)
			if err != nil {
				t.Fatal(err)
			}
			testcleanup.Add(t, loaded.Doc.Destroy)
			if text := markdownOf(loaded.Doc); !strings.Contains(text, "nEarlier.") || !strings.Contains(text, "before"+" landed"[:length]) {
				t.Fatalf("the batch loads as %q, want the message's start and its landed text", text)
			}
		})
	}
}

func TestAWaitingPartThatAnotherProcessRefusedLeavesItsMessagesSavedStart(t *testing.T) {
	t.Parallel()
	const predecessorText = "First."
	for _, joined := range []bool{false, true} {
		t.Run(fmt.Sprintf("stored in another write's transaction %t", joined), func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			r, page := openWaitingRoom(t)
			predecessor := typedPredecessor(t, r, 1001, predecessorText)
			let := func() {}
			if joined {
				let = r.holdAppends(t)
			}
			elsewhere := NewPgVersioned(storetest.SecondProcess(t, r.service.store))
			if _, _, err := elsewhere.RefuseGuarded(ctx, r.room, []crdt.ID{{Client: waitingClient, Clock: 0}}, errors.New("membership")); err != nil {
				t.Fatal(err)
			}
			answered := len(page.statuses)
			page.sendOwnEdit(replaceBehind(t, r, predecessor, predecessorText, waitingDeletion, 9000))
			if joined {
				live := r.awaitWaitingPart(t)
				if err := joinedWrite(r.service, func(ctx context.Context) error {
					tx, _ := txFromContext(ctx)
					if err := lockDocumentRoom(ctx, tx, r.room); err != nil {
						return err
					}
					_, point, _, err := r.service.readPoint(r.room, live)
					if err != nil {
						return err
					}
					return ledgerFrom(ctx).flushThrough(ctx, tx, r.room, point)
				}); err != nil {
					t.Fatal(err)
				}
				let()
			}
			ended := page.readUntilEndWithin(20 * time.Second)
			requireNoOneFor(t, page, answered, ended, "the message whose waiting part another process refused")
			waitForLandedAppends(t, r.service, r.room)
			if count := guardedMarkerCount(t, r.service.store, r.room); count != 0 {
				t.Fatalf("the refused part still has %d markers", count)
			}
			_, live := openInAnotherProcess(t, r)
			requireLandedThrough(t, live, 0, waitingStart-waitingDeletion)
			applyPredecessor(t, live, predecessor)
			requireLandedThrough(t, live, 0, waitingStart-waitingDeletion+len(predecessorText+"\n\n"))
		})
	}
}

func TestARoomIsChargedForAWaitingPartWhenItArrives(t *testing.T) {
	t.Parallel()
	for _, deletes := range []int{0, waitingDeletion} {
		t.Run(fmt.Sprintf("the message deletes %d characters at once", deletes), func(t *testing.T) {
			t.Parallel()
			r, page := openWaitingRoom(t)
			waitForLandedAppends(t, r.service, r.room)
			storedBytes := func() (size int64) {
				for _, row := range storedRows(t, r.service.store, r.room) {
					size += int64(len(row.update))
				}
				return size
			}
			charged, stored := chargeOf(r.service, r.room), storedBytes()
			predecessor := typedPredecessor(t, r, 1001, "First.")
			answered := len(page.statuses)
			page.sendOwnEdit(replaceBehind(t, r, predecessor, "First.", deletes, 9000))
			page.awaitAnsweredZero(answered, "the waiting message")
			awaitStoredMessage(t, r)
			waitForLandedAppends(t, r.service, r.room)
			took := storedBytes() - stored
			if got := chargeOf(r.service, r.room) - charged; took < 9000 || got != took*roomHeapPerStoredByte {
				t.Fatalf("the room is charged %d more for the %d bytes the message stored, want %d, as after a reload", got, took, took*roomHeapPerStoredByte)
			}
		})
	}
}

func requireFirstMessageFacts(t *testing.T, r sizeRoom, when string, want messageSize) {
	t.Helper()
	loaded, err := loadRoomHistory(context.Background(), NewPgVersioned(r.service.store), r.room)
	if err != nil {
		t.Fatal(err)
	}
	if messages := loaded.guarded.messages; len(messages) == 0 || messages[0].size == nil || *messages[0].size != want {
		t.Fatalf("%s the waiting messages are stored as %q, want the first with the facts %+v", when, describedMessages(messages), want)
	}
}

type waitingProcess struct {
	service *Service
	live    *crdt.Doc
	room    string
}

func (p waitingProcess) receive(t *testing.T, predecessor []byte) {
	t.Helper()
	applyPredecessor(t, p.live, predecessor)
	waitForLandedAppends(t, p.service, p.room)
}

func (p waitingProcess) catchUp(t *testing.T) {
	t.Helper()
	if outcome, err := p.service.catchUpRoom(context.Background(), p.service.store.Pool, p.room, p.live); err != nil || outcome == catchUpGone || outcome == catchUpReplaced {
		t.Fatalf("catch the room up: outcome %d, %v", outcome, err)
	}
}

const (
	firstPieceText, secondPieceText, thirdPieceText = "First.", "Second.", "Third."

	landedPieceBytes = 4500
	threePieceStart  = waitingStart - waitingDeletion + len(firstPieceText+"\n\n") + len(secondPieceText+"\n\n") + len(thirdPieceText+"\n\n") + 2*landedPieceBytes
)

var (
	onePieceFacts  = messageSize{growth: landedPieceBytes - waitingDeletion, visible: landedPieceBytes}
	twoPiecesFacts = messageSize{growth: 2*landedPieceBytes - waitingDeletion, visible: 2 * landedPieceBytes}
)

func openThreePieceMessage(t *testing.T, size int) (r sizeRoom, one, two waitingProcess, first, second, third []byte) {
	t.Helper()
	r, page := openWaitingRoom(t)
	first, second, third = typedPredecessor(t, r, 1001, firstPieceText), typedPredecessor(t, r, 1002, secondPieceText), typedPredecessor(t, r, 1004, thirdPieceText)
	writer := waitingWriter(t, r, first, second, third)
	fragment := writer.GetXmlFragment(fragmentName)
	opening := xmlTextWithPrefix(t, fragment, "aaaa")
	inFirst, inSecond, inThird := xmlTextWithPrefix(t, fragment, firstPieceText), xmlTextWithPrefix(t, fragment, secondPieceText), xmlTextWithPrefix(t, fragment, thirdPieceText)
	message := docspeer.Transact(writer, func(tx *crdt.Transaction) {
		opening.Delete(tx, 0, waitingDeletion)
		inFirst.Insert(tx, 0, strings.Repeat("f", landedPieceBytes), nil)
		inSecond.Insert(tx, 0, strings.Repeat("s", landedPieceBytes), nil)
		inThird.Insert(tx, 0, strings.Repeat("t", size), nil)
	})
	answered := len(page.statuses)
	page.sendOwnEdit(message)
	page.awaitAnsweredZero(answered, "the waiting message")
	awaitStoredMessage(t, r)
	requireFirstMessageFacts(t, r, "before any piece landed", messageSize{growth: -waitingDeletion})
	one = waitingProcess{service: r.service, live: r.service.srv.GetDoc(r.room), room: r.room}
	elsewhere, live := openInAnotherProcess(t, r)
	return r, one, waitingProcess{service: elsewhere, live: live, room: r.room}, first, second, third
}

func requireThirdPieceJudged(t *testing.T, r sizeRoom, last waitingProcess, third []byte, size int, lands bool) {
	t.Helper()
	requireFirstMessageFacts(t, r, "after two pieces", twoPiecesFacts)
	requireLandedThrough(t, last.live, 2*landedPieceBytes, threePieceStart-len(thirdPieceText+"\n\n"))
	applyPredecessor(t, last.live, third)
	if lands {
		requireLandedThrough(t, last.live, uint64(2*landedPieceBytes+size), threePieceStart+size)
	} else {
		requireLandedThrough(t, last.live, 2*landedPieceBytes, threePieceStart)
	}
}

func TestAMessageThatLandsInTwoProcessesIsJudgedByAllItsPieces(t *testing.T) {
	t.Parallel()
	for _, order := range []struct {
		name string
		land func(t *testing.T, r sizeRoom, one, two waitingProcess, first, second []byte) waitingProcess
	}{
		{
			name: "the second process lands the second piece and the third",
			land: func(t *testing.T, r sizeRoom, one, two waitingProcess, first, second []byte) waitingProcess {
				one.receive(t, first)
				requireFirstMessageFacts(t, r, "after the first piece", onePieceFacts)
				two.catchUp(t)
				two.receive(t, second)
				return two
			},
		},
		{
			name: "the second process lands the second piece and the first process the third",
			land: func(t *testing.T, r sizeRoom, one, two waitingProcess, first, second []byte) waitingProcess {
				one.receive(t, first)
				requireFirstMessageFacts(t, r, "after the first piece", onePieceFacts)
				two.catchUp(t)
				two.receive(t, second)
				one.catchUp(t)
				return one
			},
		},
		{
			name: "the second process lands a piece that the first process stored with a later one",
			land: func(t *testing.T, r sizeRoom, one, two waitingProcess, first, second []byte) waitingProcess {
				one.receive(t, first)
				one.receive(t, second)
				requireFirstMessageFacts(t, r, "after the first process landed two pieces", twoPiecesFacts)
				two.receive(t, first)
				requireFirstMessageFacts(t, r, "after the second process landed the first piece again", twoPiecesFacts)
				two.catchUp(t)
				return two
			},
		},
	} {
		for _, row := range []struct {
			size  int
			lands bool
		}{{900, true}, {1100, false}} {
			t.Run(fmt.Sprintf("%s, %d more characters", order.name, row.size), func(t *testing.T) {
				t.Parallel()
				r, one, two, first, second, third := openThreePieceMessage(t, row.size)
				requireThirdPieceJudged(t, r, order.land(t, r, one, two, first, second), third, row.size, row.lands)
			})
		}
	}
}

func TestARoomThatLandsOverFactsItHasNotReadLoadsThem(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		size  int
		lands bool
	}{{900, true}, {1100, false}} {
		t.Run(fmt.Sprintf("%d more characters", row.size), func(t *testing.T) {
			t.Parallel()
			r, one, two, first, second, third := openThreePieceMessage(t, row.size)
			one.receive(t, first)
			requireFirstMessageFacts(t, r, "after the first piece", onePieceFacts)

			both := mergedEdits(t, first, second)
			applyPredecessor(t, two.live, both)
			waitFor(t, roomWait(t), "the room that had not read the first piece's facts to close", func() bool {
				return two.service.srv.GetDoc(r.room) != two.live
			})
			requireFirstMessageFacts(t, r, "after the room closed", onePieceFacts)

			if err := two.service.warmLiveDocument(context.Background(), r.room); err != nil {
				t.Fatal(err)
			}
			two.live = two.service.srv.GetDoc(r.room)
			two.receive(t, both)
			requireThirdPieceJudged(t, r, two, third, row.size, row.lands)
		})
	}
}

func TestAMessageLeavesTheFactsOfAStoredMessageItRepeats(t *testing.T) {
	t.Parallel()
	const firstText, secondText = "First.", "Second."
	const firstDeletion, firstInsert, secondDeletion, secondInsert = 4000, 3000, 6000, 5000
	const end = waitingStart - firstDeletion - secondDeletion + firstInsert + secondInsert + len(firstText+"\n\n") + len(secondText+"\n\n")
	for _, reloaded := range []bool{false, true} {
		t.Run(fmt.Sprintf("the rest lands after a reload %t", reloaded), func(t *testing.T) {
			t.Parallel()
			r, page := openWaitingRoom(t)
			let := r.holdAppends(t)
			first, second := typedPredecessor(t, r, 1001, firstText), typedPredecessor(t, r, 1002, secondText)
			writer := waitingWriter(t, r, first, second)
			fragment := writer.GetXmlFragment(fragmentName)
			opening := xmlTextWithPrefix(t, fragment, "aaaa")
			inFirst, inSecond := xmlTextWithPrefix(t, fragment, firstText), xmlTextWithPrefix(t, fragment, secondText)
			earlier := docspeer.Transact(writer, func(tx *crdt.Transaction) {
				opening.Delete(tx, 0, firstDeletion)
				inFirst.Insert(tx, 0, strings.Repeat("f", firstInsert), nil)
			})
			later := docspeer.Transact(writer, func(tx *crdt.Transaction) {
				opening.Delete(tx, 0, secondDeletion)
				inSecond.Insert(tx, 0, strings.Repeat("s", secondInsert), nil)
			})
			facts := messageSize{growth: -secondDeletion}
			appendWaitingMessage(t, NewPgVersioned(storetest.SecondProcess(t, r.service.store)), r.room, later, facts)

			page.sendOwnEdit(mergedEdits(t, earlier, later))
			live := r.awaitWaitingPart(t)
			applyPredecessor(t, live, first)
			if got := live.StateVector()[waitingClient]; got != firstInsert {
				t.Fatalf("the message landed through clock %d, want %d", got, firstInsert)
			}
			requireFirstMessageFacts(t, r, "after a message that repeats it landed in part,", facts)

			rows := len(storedRows(t, r.service.store, r.room))
			let()
			waitForLandedAppends(t, r.service, r.room)
			testwait.Until(t, "the message's own append", func() (int, bool) {
				count := len(storedRows(t, r.service.store, r.room))
				return count, count > rows
			})
			requireFirstMessageFacts(t, r, "after the message that repeats it was stored,", facts)
			if reloaded {
				closeWaitingRoom(t, r)
				_, live = openInAnotherProcess(t, r)
			} else {
				waitingProcess{service: r.service, live: live, room: r.room}.catchUp(t)
			}
			applyPredecessor(t, live, second)
			requireLandedThrough(t, live, firstInsert+secondInsert, end)
		})
	}
}

func deletionOfWaitingText(t *testing.T, f guardedHistory) []byte {
	t.Helper()
	doc := copyPageDocument(t, mergedEdits(t, mergedEdits(t, f.base, f.predecessor), f.update), 74)
	run := firstPageText(t, elementOfType(t, doc.GetXmlFragment(fragmentName), "requirement"))
	waiting := len(" landed")
	return docspeer.Transact(doc, func(tx *crdt.Transaction) { run.Delete(tx, run.Len()-waiting, waiting) })
}

func TestACompactionKeepsWaitingTextUntilItsMessageEnds(t *testing.T) {
	t.Parallel()
	for _, lands := range []bool{true, false} {
		t.Run(fmt.Sprintf("the message lands %t", lands), func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			db, p, room, f := storeWaitingBase(t)
			message := appendWaitingMessage(t, p, room, f.update, messageSize{growth: -4})
			appendUpdates(t, p, room, f.predecessor)
			appendUpdates(t, p, room, deletionOfWaitingText(t, f))
			compactAged(t, p, db, room)
			rows := storedRows(t, db, room)
			if len(rows) != 1 || !bytes.Contains(rows[0].update, []byte("landed")) {
				t.Fatalf("the compaction left %d rows, and the first holds the waiting text %t", len(rows), bytes.Contains(rows[0].update, []byte("landed")))
			}
			requireStoredMessages(t, p, room, "after the compaction,", message)
			loaded, err := loadRoomHistory(ctx, p, room)
			if err != nil {
				t.Fatal(err)
			}
			requireGuardedClient(t, loaded.Update, f.client, f.clock, false)
			if !bytes.Contains(loaded.guarded.update, []byte("landed")) {
				t.Fatal("the compacted document loads the waiting message without its text")
			}

			if lands {
				landing := BrowserUpdate{Update: f.update, partial: []waitingMessage{factsAfter(message, message.ranges, messageSize{growth: -4})}}
				if _, err := p.AppendUpdatesWithCredit(ctx, room, []BrowserUpdate{landing}); err != nil {
					t.Fatal(err)
				}
				compactAged(t, p, db, room)
			} else if _, _, err := p.RefuseGuarded(ctx, room, []crdt.ID{{Client: f.client, Clock: f.clock}}, errors.New("membership")); err != nil {
				t.Fatal(err)
			}
			if count := guardedMarkerCount(t, db, room); count != 0 {
				t.Fatalf("the ended message still has %d markers", count)
			}
			for _, row := range storedRows(t, db, room) {
				if bytes.Contains(row.update, []byte("landed")) {
					t.Fatalf("document update %d still holds the deleted text of the ended message", row.version)
				}
			}
		})
	}
}

func TestACompactionIsDroppedWhenAWaitingMessageChangesUnderIt(t *testing.T) {
	t.Parallel()
	for _, lands := range []bool{true, false} {
		t.Run(fmt.Sprintf("the message lands in part %t", lands), func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			db, p, room, f := storeWaitingBase(t)
			message := appendWaitingMessage(t, p, room, f.update, messageSize{growth: -4})
			appendUpdates(t, p, room, f.predecessor)
			ageUpdatesThrough(t, db, room, everyVersion, time.Hour)
			pool, err := db.Pool.Compaction()
			if err != nil {
				t.Fatal(err)
			}
			folded, _, err := p.readCompaction(ctx, pool, room, tailRule)
			if err != nil {
				t.Fatal(err)
			}
			var want []waitingMessage
			if lands {
				want = []waitingMessage{factsAfter(message, []guardedRange{{client: f.client, clock: f.clock, length: 3}}, messageSize{growth: -1, visible: 3})}
				if err := landFirstClocks(t, p, room, f, 3, want...); err != nil {
					t.Fatal(err)
				}
			} else if _, _, err := p.RefuseGuarded(ctx, room, []crdt.ID{{Client: f.client, Clock: f.clock}}, errors.New("membership")); err != nil {
				t.Fatal(err)
			}
			result, err := p.writeCompaction(ctx, pool, room, true, folded)
			if err != nil || result.outcome != compactDropped {
				t.Fatalf("the compaction ended as %+v, %v, want it dropped", result, err)
			}
			requireStoredMessages(t, p, room, "after the dropped compaction,", want...)
			compactAged(t, p, db, room)
			requireStoredMessages(t, p, room, "after the next compaction,", want...)
		})
	}
}

func TestAMessageKeepsTheCreditForWaitingTextThroughACompaction(t *testing.T) {
	t.Parallel()
	const typist crdt.ClientID = 1005
	const firstText, secondText = "First.", "Second."
	const end = waitingStart - waitingDeletion + len(firstText+"\n\n") + len(secondText+"\n\n")
	for _, row := range []struct {
		size    int
		lands   bool
		deletes int
	}{{9000, true, 0}, {11000, false, 0}, {9000, true, 4}, {11000, false, 4}} {
		t.Run(fmt.Sprintf("%d characters in place of 10,000 that wait, and %d deleted at once", row.size, row.deletes), func(t *testing.T) {
			t.Parallel()
			r, page := openWaitingRoom(t)
			first, second := typedPredecessor(t, r, 1001, firstText), typedPredecessor(t, r, 1002, secondText)
			earlier := r.writer(t, typist)
			if err := decodeStoredState(earlier, first); err != nil {
				t.Fatal(err)
			}
			fragment := earlier.GetXmlFragment(fragmentName)
			opening, inFirst := xmlTextWithPrefix(t, fragment, "aaaa"), xmlTextWithPrefix(t, fragment, firstText)
			replaced := docspeer.Transact(earlier, func(tx *crdt.Transaction) {
				opening.Delete(tx, 0, waitingDeletion)
				inFirst.Insert(tx, 0, strings.Repeat("x", waitingDeletion), nil)
			})
			writer := waitingWriter(t, r, first, second, replaced)
			fragment = writer.GetXmlFragment(fragmentName)
			waiting, inSecond := xmlTextWithPrefix(t, fragment, "xxxx"), xmlTextWithPrefix(t, fragment, secondText)
			opening = xmlTextWithPrefix(t, fragment, "aaaa")
			message := docspeer.Transact(writer, func(tx *crdt.Transaction) {
				if row.deletes > 0 {
					opening.Delete(tx, 0, row.deletes)
				}
				waiting.Delete(tx, 0, waitingDeletion)
				inSecond.Insert(tx, 0, strings.Repeat("s", row.size), nil)
			})
			for index, edit := range [][]byte{replaced, message} {
				answered := len(page.statuses)
				page.sendOwnEdit(edit)
				page.awaitAnsweredZero(answered, "a waiting message")
				testwait.Until(t, "the message's own append", func() (int, bool) {
					count := guardedMarkerCount(t, r.service.store, r.room)
					return count, count > index
				})
			}
			closeWaitingRoom(t, r)
			compactAged(t, NewPgVersioned(r.service.store), r.service.store, r.room)
			if rows := len(storedRows(t, r.service.store, r.room)); rows != 1 {
				t.Fatalf("the compaction left %d rows, want one", rows)
			}

			_, live := openInAnotherProcess(t, r)
			applyPredecessor(t, live, first)
			if got := live.StateVector()[typist]; got != waitingDeletion {
				t.Fatalf("the replaced text landed through clock %d, want %d", got, waitingDeletion)
			}
			applyPredecessor(t, live, second)
			if row.lands {
				requireLandedThrough(t, live, uint64(row.size), end-row.deletes+row.size)
			} else {
				requireLandedThrough(t, live, 0, end-row.deletes)
			}
		})
	}
}
