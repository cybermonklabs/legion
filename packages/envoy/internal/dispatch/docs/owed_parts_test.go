package docs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func owedRanges(ranges []guardedRange) crdt.OwedPart {
	return crdt.OwedPart{Ranges: rangesForIDs(idsForRanges(ranges))}
}

func appendOne(t *testing.T, p *PgVersioned, room string, update BrowserUpdate) persistence.Version {
	t.Helper()
	version, err := p.AppendUpdatesWithCredit(context.Background(), room, []BrowserUpdate{update})
	if err != nil {
		t.Fatal(err)
	}
	return version
}

func requireSenderHeldRanges(t *testing.T, p *PgVersioned, room, when string, ranges, deletes []guardedRange) {
	t.Helper()
	loaded, err := loadRoomHistory(context.Background(), p, room)
	if err != nil {
		t.Fatal(err)
	}
	var owes, owesDeletes []guardedRange
	for _, message := range loaded.guarded.messages {
		owes = append(owes, message.owes()...)
		owesDeletes = append(owesDeletes, message.owesDeletes()...)
	}
	if !slices.Equal(owes, ranges) || !slices.Equal(owesDeletes, deletes) {
		t.Fatalf("%s the sender keeps %v and the deletions %v, want %v and %v", when, owes, owesDeletes, ranges, deletes)
	}
}

type savedStart struct {
	db            *store.Store
	p             *PgVersioned
	room          string
	f             guardedHistory
	message       *waitingMessage
	stored        waitingMessage
	first, second []guardedRange
}

func storeSavedStart(t *testing.T) savedStart {
	t.Helper()
	db, p, room, f := storeWaitingBase(t)
	ranges, err := insertedRanges(f.update)
	if err != nil {
		t.Fatal(err)
	}
	deletes := []guardedRange{{client: 74, clock: 2, length: 5}}
	rest := owedRanges(ranges)
	rest.Deletes = rangesForIDs(idsForRanges(deletes))
	message := arrivedPart(ranges, deletes, rest, &messageSize{growth: 1, visible: 1})
	start := insertedText(t, copyPageDocument(t, f.base, 75), "n", nil)
	version := appendOne(t, p, room, BrowserUpdate{Update: start, ContentChanged: true, message: message.record})
	message.record.version.Store(int64(version))
	stored := *message
	stored.version = int64(version)
	first := []guardedRange{{client: f.client, clock: f.clock, length: 3}}
	return savedStart{db: db, p: p, room: room, f: f, message: message, stored: stored, first: first, second: withoutRanges(ranges, first)}
}

func (s savedStart) laterPartWaits(t *testing.T) (update BrowserUpdate, after waitingMessage) {
	t.Helper()
	_, piece, err := cutRanges(s.f.update, rangesForIDs(idsForRanges(s.first)))
	if err != nil {
		t.Fatal(err)
	}
	before := s.stored
	after = s.stored
	after.owed, after.before = s.second, &before
	return BrowserUpdate{Update: piece, guarded: s.first, message: s.message.record, continues: true, partial: []waitingMessage{after}}, after
}

func TestAPartThatItsSenderKeepsStaysWithItsMessage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := storeSavedStart(t)
	requireStoredMessages(t, s.p, s.room, "after the start is saved,", s.stored)
	requireSenderHeldRanges(t, s.p, s.room, "after the start is saved,", s.stored.ranges, s.stored.deletes)

	later, after := s.laterPartWaits(t)
	row := appendOne(t, s.p, s.room, later)
	requireStoredMessages(t, s.p, s.room, "after a later part waits,", after)
	requireSenderHeldRanges(t, s.p, s.room, "after a later part waits,", s.second, s.stored.deletes)

	stale := NewPgVersioned(storetest.SecondProcess(t, s.db))
	if _, err := stale.AppendUpdatesWithCredit(ctx, s.room, []BrowserUpdate{later}); !errors.Is(err, ErrRoomBehindHead) {
		t.Fatalf("a process that still takes the part for its sender's stored it again: %v, want ErrRoomBehindHead", err)
	}

	appendUpdates(t, s.p, s.room, s.f.predecessor)
	compactAged(t, s.p, s.db, s.room)
	if rows := storedRows(t, s.db, s.room); len(rows) != 1 || rows[0].version <= int64(row) {
		t.Fatalf("the compaction left %d rows, want one above version %d", len(rows), row)
	}
	requireStoredMessages(t, s.p, s.room, "after the compaction,", after)
	requireSenderHeldRanges(t, s.p, s.room, "after the compaction,", s.second, s.stored.deletes)

	done := after
	done.ranges, done.before = nil, &after
	appendOne(t, s.p, s.room, BrowserUpdate{Update: s.f.update, ContentChanged: true, partial: []waitingMessage{done}})
	if count := guardedMarkerCount(t, s.db, s.room); count != 0 {
		t.Fatalf("the finished message still has %d markers", count)
	}
	loaded, err := s.p.LoadDocument(ctx, s.room)
	if err != nil {
		t.Fatal(err)
	}
	defer loaded.Doc.Destroy()
	if text := markdownOf(loaded.Doc); !strings.Contains(text, "nEarlier.") || strings.Count(text, " landed") != 1 {
		t.Fatalf("the finished message loads as %q, want its start and its rest once", text)
	}
}

func TestALaterPartThatARollbackRemovesIsItsSendersAgain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := storeSavedStart(t)
	later, _ := s.laterPartWaits(t)
	appendOne(t, s.p, s.room, later)
	target := persistence.Version(s.stored.version)
	state, err := s.p.MaterializeAt(ctx, s.room, target)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.p.PruneAfter(ctx, s.room, target, state); err != nil {
		t.Fatal(err)
	}
	requireStoredMessages(t, s.p, s.room, "after the rollback,", s.stored)
	requireSenderHeldRanges(t, s.p, s.room, "after the rollback,", s.stored.ranges, s.stored.deletes)
}

func TestAPartThatItsSenderKeepsIsNotReadWithoutSizes(t *testing.T) {
	t.Parallel()
	s := storeSavedStart(t)
	if _, err := s.db.Pool.Exec(context.Background(), `
		update doc_guarded_ranges set text_growth = null, visible_bytes = null, hidden_bytes = null, waiting_deletes = null where artifact_id = $1
	`, s.room); err != nil {
		t.Fatal(err)
	}
	if _, err := s.p.LoadRoom(context.Background(), s.room); !errors.Is(err, ErrDocumentUnloadable) {
		t.Fatalf("a part with its sender and no sizes loads: %v, want ErrDocumentUnloadable", err)
	}
}

func TestTheCostOfPartsThatSendersKeep(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		ranges, deletes int
		want            owedCost
		fits            bool
	}{
		{0, 5, owedCost{}, true},
		{1, 0, owedCost{cells: 2, bytes: 80}, true},
		{3, 2, owedCost{cells: 6, bytes: 3 * (80 + 128)}, true},
		{1, 1<<20 - 2, owedCost{cells: 1 << 20, bytes: 80 + 64*(1<<20-2)}, true},
		{1<<20 - 1, 0, owedCost{cells: 1 << 20, bytes: 80 * (1<<20 - 1)}, false},
		{262, 4000, owedCost{cells: 4263, bytes: 67_092_960}, true},
		{263, 4000, owedCost{cells: 4264, bytes: 67_349_040}, false},
	} {
		if got := owedCostOf(row.ranges, row.deletes); got != row.want || got.fits() != row.fits {
			t.Errorf("%d ranges and %d deletions cost %+v (fits %t), want %+v (fits %t)", row.ranges, row.deletes, got, got.fits(), row.want, row.fits)
		}
	}
	if huge := owedCostOf(1<<40, 1<<40); huge.fits() || huge.bytes < 0 {
		t.Errorf("a cost past the integer range is %+v, want one that does not fit", huge)
	}
}

func TestACostPastTheIntegerRangeDoesNotFit(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ ranges, deletes int }{
		{math.MaxInt, 0}, {math.MaxInt, 1}, {math.MaxInt, math.MaxInt}, {1, math.MaxInt}, {1, math.MaxInt - 1},
		{1 << 60, 0}, {1 << 32, 1 << 32}, {1<<20 + 1, 0}, {1, 1<<20 + 1}, {-1, 0}, {1, -1}, {math.MinInt, math.MinInt},
	} {
		if got := owedCostOf(row.ranges, row.deletes); got.fits() {
			t.Errorf("%d ranges and %d deletions cost %+v, which fits", row.ranges, row.deletes, got)
		}
	}

	one, limit := owedCost{cells: 1, bytes: 1}, owedCost{cells: maxOwedCells, bytes: maxOwedBytes}
	most := owedCost{cells: math.MaxInt64, bytes: math.MaxInt64}
	for _, row := range []struct {
		why  string
		a, b owedCost
	}{
		{"one past the limit", limit, one},
		{"cells past the integer range", owedCost{cells: math.MaxInt64}, one},
		{"bytes past the integer range", owedCost{bytes: math.MaxInt64}, one},
		{"both parts at the end of the integer range", most, most},
		{"a part that does not fit and nothing", most, owedCost{}},
		{"a part below zero", owedCost{cells: -1, bytes: -1}, limit},
	} {
		for _, sum := range []owedCost{row.a.plus(row.b), row.b.plus(row.a)} {
			if sum.fits() {
				t.Errorf("%s: %+v and %+v cost %+v, which fits", row.why, row.a, row.b, sum)
			}
			if again := sum.plus(most).plus(one); again.fits() {
				t.Errorf("%s: a sum that does not fit became %+v, which fits", row.why, again)
			}
		}
	}

	rest := owedCost{cells: maxOwedCells - 2, bytes: maxOwedBytes - 80}
	if sum := rest.plus(owedCostOf(1, 0)); sum != limit || !sum.fits() {
		t.Errorf("a sum at the limit is %+v (fits %t), want exactly %+v", sum, sum.fits(), limit)
	}
}

// owedFiller stores two messages whose senders never return. They leave 80*(198-others)+64 bytes
// of the limit.
func owedFiller(t *testing.T, db *store.Store, room string, others int) {
	t.Helper()
	if _, err := db.Pool.Exec(context.Background(), `
		insert into doc_guarded_ranges (artifact_id, version, client, clock, length, text_growth, visible_bytes, hidden_bytes, waiting_deletes, original, owed)
		select $1::uuid, 1, 900000 + filler.message * 1000 + span, 0, 1, 0, 0, 0,
			case when filler.deletes > 0 then (select jsonb_agg(jsonb_build_array(800000, 2 * n, 1, 0)) from generate_series(1, filler.deletes) n) end,
			-filler.message, true
		from (values (1, 262, 4000), (2, $2::int, 0)) as filler(message, ranges, deletes), generate_series(1, filler.ranges) span
	`, room, others); err != nil {
		t.Fatal(err)
	}
}

func TestADocumentStoresNoMorePartsThatSendersKeepThanItsLimit(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		filler int
		fits   bool
	}{{197, true}, {198, false}} {
		t.Run(fmt.Sprintf("beside %d other ranges", row.filler), func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			db, p, room, f := storeWaitingBase(t)
			owedFiller(t, db, room, row.filler)
			var stored owedCost
			if err := db.Pool.QueryRow(ctx, owedCostSQL(""), room).Scan(&stored.cells, &stored.bytes); err != nil {
				t.Fatal(err)
			}
			if want := owedCostOf(262, 4000).plus(owedCostOf(row.filler, 0)); stored != want {
				t.Fatalf("the stored rows cost %+v, want %+v, as the check in memory counts them", stored, want)
			}
			ranges := []guardedRange{{client: f.client, clock: f.clock, length: 7}}
			message := arrivedPart(ranges, nil, owedRanges(ranges), &messageSize{growth: 1, visible: 1})
			head := storedHead(t, db, room)
			_, err := p.AppendUpdatesWithCredit(ctx, room, []BrowserUpdate{{
				Update: insertedText(t, copyPageDocument(t, f.base, 75), "n", nil), ContentChanged: true, message: message.record,
			}})
			if row.fits {
				if err != nil {
					t.Fatalf("a part within the limit: %v", err)
				}
				return
			}
			if !errors.Is(err, ErrRoomBehindHead) {
				t.Fatalf("a part past the limit: %v, want ErrRoomBehindHead", err)
			}
			if got := storedHead(t, db, room); got != head {
				t.Fatalf("the head is %d after the refused append, want %d: the start was stored without its rest", got, head)
			}
		})
	}
}

func TestARetryOfTheWaitingMessagesIsGivenOncePerState(t *testing.T) {
	t.Parallel()
	admission := &schemaAdmission{}
	judge := &roomRendering{instance: &roomInstance{}, limit: &measuredText{size: 100}}
	resyncs := &judge.instance.resyncs
	resyncs.frames = map[any]*resyncFrame{"page": {admission: admission}, "other": {admission: &schemaAdmission{}}}
	for _, step := range []struct {
		why      string
		origin   any
		progress uint64
		text     int
		want     bool
	}{
		{"the first repeat", "page", 0, 100, true},
		{"the same state", "page", 0, 100, false},
		{"longer text", "page", 0, 120, false},
		{"another sender", "other", 0, 120, true},
		{"shorter text", "page", 0, 90, true},
		{"the same shorter text", "page", 0, 90, false},
		{"something left the queue", "page", 1, 90, true},
		{"a frame the room does not know", "gone", 2, 90, false},
	} {
		judge.limit.size = step.text
		if got := judge.retryGuarded(step.origin, step.progress); got != step.want {
			t.Fatalf("%s: retry %t, want %t", step.why, got, step.want)
		}
	}
	resyncs.active.Store(true)
	judge.instance.forgetSocket(admission)
	resyncs.frames["page"] = &resyncFrame{admission: admission}
	if !judge.retryGuarded("page", 1) {
		t.Fatal("a page that connected again got no retry")
	}
}

const (
	repeatedClient crdt.ClientID = 1181
	replayClient   crdt.ClientID = 1182
)

type fullRoom struct {
	sizeRoom
	// base is the room's document before each of the edits below.
	base                              []byte
	predecessor, waiting, first, last []byte
	firstHidden                       int
	// landingFails makes the check of the waiting message's landing panic. The page's frame brings what
	// that message waits for, so if it lands, the frame's end has space at once.
	landingFails *atomic.Bool
}

type fullRoomFixture struct {
	firstHidden, lastHidden int
	// unopened, if it is not empty, is what last inserts, in a root that no page opens. Each byte of
	// it counts as hidden, and each of its characters takes one clock.
	unopened string
	// spare is how many parts more than the waiting message the queue has space for.
	spare int
	// stored runs before the room loads its rows.
	stored func(r sizeRoom)
}

const unopenedRoot = "unopened"

// openFullRoom has a message that waits for predecessor and fills the queue of waiting parts, and the
// parts of another page's frame: first can go at once, and last follows the waiting message.
func openFullRoom(t *testing.T, firstHidden, lastHidden int) (fullRoom, *statusFramePage) {
	t.Helper()
	return openFullRoomOf(t, fullRoomFixture{firstHidden: firstHidden, lastHidden: lastHidden})
}

func openFullRoomOf(t *testing.T, fixture fullRoomFixture) (fullRoom, *statusFramePage) {
	t.Helper()
	r := storeSizeRoom(t, "Earlier.\n", nil)
	landingFails := &atomic.Bool{}
	r.service.pageCheckJudged = func(item crdt.InsertedItem) {
		if item.ID.Client == repeatedClient && landingFails.Load() {
			panic("the check of the waiting message's landing")
		}
	}
	if fixture.stored != nil {
		fixture.stored(r)
	}
	structs := 1 + fixture.spare
	if fixture.unopened != "" {
		structs++
	}
	r.service.maxPendingItems, r.service.srv.MaxPendingItems = structs, structs
	r.url = newTestServer(t, r.service).URL
	holder, page := r.dial(t, currentPageCapabilities), r.dial(t, currentPageCapabilities)
	full := fullRoom{
		sizeRoom: r, base: r.state(), predecessor: typedPredecessor(t, r, 1180, "before"),
		firstHidden: fixture.firstHidden, landingFails: landingFails,
	}
	blocked := copyPageDocument(t, mergedEdits(t, full.base, full.predecessor), repeatedClient)
	blockedRun, blockedRoot := editedText(t, blocked), blocked.GetText(unopenedRoot)
	full.waiting = docspeer.Transact(blocked, func(tx *crdt.Transaction) {
		blockedRun.Insert(tx, 0, "m", nil)
		if fixture.unopened != "" {
			blockedRoot.Insert(tx, 0, "r", nil)
		}
	})
	var writer *crdt.Doc
	writer, full.first = full.writeStart(t)
	if fixture.unopened != "" {
		full.last = full.unopenedRest(t, fixture.unopened)
	} else {
		full.last = writeRest(t, writer, strings.Repeat("t", fixture.lastHidden))
	}

	answered := len(holder.statuses)
	holder.sendOwnEdit(full.waiting)
	holder.awaitAnsweredZero(answered, "the message that fills the queue")
	return full, page
}

// writeStart is the document of the frame's page after it wrote first, and first. The page also
// holds loaded. Each caller writes first again, since a document that loads edits of its own client
// takes another client id.
func (r fullRoom) writeStart(t *testing.T, loaded ...[]byte) (*crdt.Doc, []byte) {
	t.Helper()
	held := append([][]byte{r.base, r.predecessor, r.waiting}, loaded...)
	writer := copyPageDocument(t, mergedEdits(t, held...), replayClient)
	run := xmlTextWithPrefix(t, writer.GetXmlFragment(fragmentName), "Earlier.")
	return writer, docspeer.Transact(writer, func(tx *crdt.Transaction) {
		run.Insert(tx, 0, "n", authorMark(strings.Repeat("n", r.firstHidden)))
	})
}

// writeRest is the edit that follows the waiting message's text, with author as the hidden content.
func writeRest(t *testing.T, writer *crdt.Doc, author string) []byte {
	t.Helper()
	run := xmlTextWithPrefix(t, writer.GetXmlFragment(fragmentName), "mbefore")
	return docspeer.Transact(writer, func(tx *crdt.Transaction) { run.Insert(tx, 1, "t", authorMark(author)) })
}

// unopenedRest is the end of the page's frame with text as its content. Two texts of the same
// length in characters take the same clocks.
func (r fullRoom) unopenedRest(t *testing.T, text string) []byte {
	t.Helper()
	writer, _ := r.writeStart(t)
	root := writer.GetText(unopenedRoot)
	return docspeer.Transact(writer, func(tx *crdt.Transaction) { root.Insert(tx, 1, text, nil) })
}

// restBehindUnsent is the end of the page's frame in a paragraph that no page has sent yet, and the
// edit that adds the paragraph. The end takes the same clocks as last, so it is the same message's.
func (r fullRoom) restBehindUnsent(t *testing.T, at sizeRoom, hidden int) (unsent, rest []byte) {
	t.Helper()
	unsent = typedPredecessor(t, at, 1198, "unsent")
	writer, _ := r.writeStart(t, unsent)
	run := xmlTextWithPrefix(t, writer.GetXmlFragment(fragmentName), "unsent")
	rest = docspeer.Transact(writer, func(tx *crdt.Transaction) {
		run.Insert(tx, 0, "t", authorMark(strings.Repeat("t", hidden)))
	})
	want, err := insertedRanges(r.last)
	if err != nil {
		t.Fatal(err)
	}
	if clocks, err := insertedRanges(rest); err != nil || !slices.Equal(clocks, want) {
		t.Fatalf("the moved end has the clocks %v (%v), want those of the first sending, %v", clocks, err, want)
	}
	return unsent, rest
}

func (r fullRoom) frame(t *testing.T) []byte {
	t.Helper()
	return mergedEdits(t, r.predecessor, r.waiting, r.first, r.last)
}

// saveStart sends the page's frame while the waiting message cannot land, so the document saves the
// frame's start and the page keeps its end.
func (r fullRoom) saveStart(t *testing.T, page *statusFramePage) {
	t.Helper()
	r.landingFails.Store(true)
	answered := len(page.statuses)
	page.sendOwnEdit(r.frame(t))
	page.awaitAnsweredZero(answered, "the frame whose end has no space")
	r.landingFails.Store(false)
	waitForLandedAppends(t, r.service, r.room)
	if text := r.text(t); !strings.Contains(text, "nEarlier.") || strings.Contains(text, "mbefore") {
		t.Fatalf("the frame left %q, want its start saved and the other message still waiting", text)
	}
	loaded, err := loadRoomHistory(context.Background(), NewPgVersioned(r.service.store), r.room)
	if err != nil {
		t.Fatal(err)
	}
	for _, message := range loaded.guarded.messages {
		if message.unfinished() {
			return
		}
	}
	t.Fatalf("the document stores the messages %q and no part that its sender keeps", describedMessages(loaded.guarded.messages))
}

func requireMessageEnd(t *testing.T, r sizeRoom, page *statusFramePage, answered int, saved bool) {
	t.Helper()
	requireRestEnd(t, r, page, answered, saved, "mtbefore")
}

func requireRestEnd(t *testing.T, r sizeRoom, page *statusFramePage, answered int, saved bool, rest string) {
	t.Helper()
	if saved {
		done := page.readUntilWithin(resyncWait, func() bool {
			return len(page.statuses) > answered && page.statuses[len(page.statuses)-1] == 1
		})
		if text := r.text(t); !done || !strings.Contains(text, rest) || !strings.Contains(text, "nEarlier.") {
			t.Fatalf("the text is %q after the statuses %v (socket end %v), want every part saved and a last answer of 1", text, page.statuses, page.ended)
		}
	} else {
		ended := page.readUntilEndWithin(resyncWait)
		var closed *gws.CloseError
		if !ended || !errors.As(page.ended, &closed) || closed.Code != contracts.DocumentTooLargeCloseCode {
			t.Fatalf("the page whose message is too large ended with %v (statuses %v), want the refused-update close", page.ended, page.statuses)
		}
		if text := r.text(t); !strings.Contains(text, "mbefore") || !strings.Contains(text, "nEarlier.") {
			t.Fatalf("the refusal left %q, want the saved start and the other message", text)
		}
	}
	testwait.Until(t, "no marker of the message", func() (int, bool) {
		count := guardedMarkerCount(t, r.service.store, r.room)
		return count, count == 0
	})
}

func TestTheRestOfASavedStartIsJudgedWithIt(t *testing.T) {
	t.Parallel()
	for _, size := range []struct {
		hidden int
		saved  bool
	}{{400_000, true}, {600_000, false}} {
		for _, restarted := range []bool{false, true} {
			t.Run(fmt.Sprintf("%d hidden bytes in each part, in a restarted room %t", size.hidden, restarted), func(t *testing.T) {
				t.Parallel()
				full, page := openFullRoom(t, size.hidden, size.hidden)
				full.saveStart(t, page)
				if !restarted {
					other := full.dial(t, currentPageCapabilities)
					for index := range 3 {
						requireSaved(t, other, "an edit of another page", typedPredecessor(t, full.sizeRoom, crdt.ClientID(1190+index), "x"))
					}
					requireSaved(t, page, "a later edit of the page", typedPredecessor(t, full.sizeRoom, 1199, "y"))
					if len(page.step1At) != 1 {
						t.Fatalf("the room asked the page for its state again after %v answers, and nothing left the queue", page.step1At)
					}
					answered := len(page.statuses)
					// Only a page that repeats the waiting message has it tried again.
					other.sendSync(ygsync.EncodeUpdate(full.waiting))
					requireMessageEnd(t, full.sizeRoom, page, answered, size.saved)
					return
				}
				closeWaitingRoom(t, full.sizeRoom)
				service, _ := openInAnotherProcess(t, full.sizeRoom)
				r := sizeRoom{service: service, room: full.room, url: newTestServer(t, service).URL}
				again := r.dial(t, currentPageCapabilities)
				answered := len(again.statuses)
				again.sendOwnEdit(full.frame(t))
				requireMessageEnd(t, r, again, answered, size.saved)
			})
		}
	}
}

// The frame's end waits in the queue until the frame's start has landed the message that it follows. So
// the end is refused as it lands, in the same apply that saved the start.
func TestAFrameWhoseEndIsRefusedAsItLandsIsToldOnceAndNotAskedAgain(t *testing.T) {
	t.Parallel()
	full, page := openFullRoomOf(t, fullRoomFixture{firstHidden: 600_000, lastHidden: 600_000, spare: 1})
	end, err := insertedRanges(full.last)
	if err != nil {
		t.Fatal(err)
	}
	answered, asked := len(page.statuses), len(page.step1At)
	page.sendOwnEdit(full.frame(t))
	requireMessageEnd(t, full.sizeRoom, page, answered, false)
	requireSizeClose(t, page, "the frame whose end is too large", "DOC_TOO_LARGE", [][2]uint64{{uint64(replayClient), end[0].clock}})
	if slices.Contains(page.statuses[answered:], 1) {
		t.Fatalf("the frame was answered %v, and the document did not save its end", page.statuses[answered:])
	}
	if len(page.step1At) != asked {
		t.Fatalf("the room asked the page to send the refused end again, after %v answers", page.step1At[asked:])
	}
}

func TestARestThatComesBackWithOtherContentIsJudgedByWhatItHolds(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		hidden int
		saved  bool
	}{{400_000, true}, {600_000, false}} {
		t.Run(fmt.Sprintf("%d hidden bytes", row.hidden), func(t *testing.T) {
			t.Parallel()
			full, page := openFullRoom(t, 500_000, 100)
			full.saveStart(t, page)
			writer, _ := full.writeStart(t)
			changed := writeRest(t, writer, strings.Repeat("c", row.hidden))
			original, err := insertedRanges(full.last)
			if err != nil {
				t.Fatal(err)
			}
			if clocks, err := insertedRanges(changed); err != nil || !slices.Equal(clocks, original) {
				t.Fatalf("the other content has the clocks %v (%v), want those of the first sending, %v", clocks, err, original)
			}
			again := full.dial(t, currentPageCapabilities)
			answered := len(again.statuses)
			again.sendOwnEdit(mergedEdits(t, full.predecessor, full.waiting, full.first, changed))
			requireMessageEnd(t, full.sizeRoom, again, answered, row.saved)
		})
	}
}

func TestARestThatComesBackInLongerCharactersIsJudgedByItsBytes(t *testing.T) {
	t.Parallel()
	const startHidden, restClocks = 600_000, 200_000
	for _, row := range []struct {
		character string
		saved     bool
	}{{"\u00e9", true}, {"\u6f22", false}} {
		for _, reloaded := range []bool{false, true} {
			t.Run(fmt.Sprintf("%d bytes in each clock, after a reload %t", len(row.character), reloaded), func(t *testing.T) {
				t.Parallel()
				full, page := openFullRoomOf(t, fullRoomFixture{firstHidden: startHidden, unopened: strings.Repeat("a", restClocks)})
				full.saveStart(t, page)
				content := strings.Repeat(row.character, restClocks)
				changed := full.unopenedRest(t, content)
				original, err := insertedRanges(full.last)
				if err != nil {
					t.Fatal(err)
				}
				if clocks, err := insertedRanges(changed); err != nil || !slices.Equal(clocks, original) || len(clocks) != 1 || clocks[0].length != restClocks {
					t.Fatalf("the longer characters have the clocks %v (%v), want the %d of the first sending, %v", clocks, err, restClocks, original)
				}

				r := full.sizeRoom
				if reloaded {
					closeWaitingRoom(t, full.sizeRoom)
					service, _ := openInAnotherProcess(t, full.sizeRoom)
					r = sizeRoom{service: service, room: full.room, url: newTestServer(t, service).URL}
				}
				loaded, err := loadRoomHistory(context.Background(), NewPgVersioned(r.service.store), r.room)
				if err != nil {
					t.Fatal(err)
				}
				at := slices.IndexFunc(loaded.guarded.messages, waitingMessage.unfinished)
				if at < 0 {
					t.Fatal("the document stores no part that its sender keeps")
				}
				kept := loaded.guarded.messages[at]
				if owes := kept.owes(); !slices.Equal(owes, original) || kept.size.hidden < startHidden || kept.size.hidden >= startHidden+1_000 {
					t.Fatalf("the sender keeps %v beside %d hidden bytes, want %v beside the %d of the saved start alone", owes, kept.size.hidden, original, startHidden)
				}

				again := r.dial(t, currentPageCapabilities)
				answered := len(again.statuses)
				again.sendOwnEdit(mergedEdits(t, full.waiting, full.first, changed))
				if !row.saved {
					requireMessageEnd(t, r, again, answered, false)
				} else if !again.readUntilWithin(resyncWait, func() bool { return len(again.statuses) > answered }) || again.statuses[answered] != 1 {
					t.Fatalf("the rest within the limit was answered %v (socket end %v), want 1", again.statuses[answered:], again.ended)
				}
				waitForLandedAppends(t, r.service, r.room)
				end := original[0].clock
				if row.saved {
					end += restClocks
				}
				if clock := r.service.srv.GetDoc(r.room).StateVector()[replayClient]; clock != end {
					t.Fatalf("the message landed through clock %d, want %d", clock, end)
				}
				if landed := bytes.Contains(r.state(), []byte(content)); landed != row.saved {
					t.Fatalf("the document holds the longer characters %t, want %t", landed, row.saved)
				}
				testwait.Until(t, "no marker of the message", func() (int, bool) {
					count := guardedMarkerCount(t, r.service.store, r.room)
					return count, count == 0
				})
			})
		}
	}
}

func storedMarkers(t *testing.T, db *store.Store, room string) string {
	t.Helper()
	var digest string
	if err := db.Pool.QueryRow(context.Background(), `
		select count(*) || ' rows, ' || md5(coalesce(string_agg(md5(g::text), '' order by version, client, clock), ''))
		from doc_guarded_ranges g where artifact_id = $1
	`, room).Scan(&digest); err != nil {
		t.Fatal(err)
	}
	return digest
}

func TestAStartWhoseRestCannotBeStoredIsRefusedBeforeItCommits(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		others        int
		records, fits bool
	}{{197, true, true}, {198, true, false}, {197, false, false}} {
		t.Run(fmt.Sprintf("beside %d other ranges, in a process that records sizes %t", row.others, row.records), func(t *testing.T) {
			t.Parallel()
			full, page := openFullRoomOf(t, fullRoomFixture{firstHidden: 100, lastHidden: 100, stored: func(r sizeRoom) {
				r.service.recordsMessageFacts = row.records
				owedFiller(t, r.service.store, r.room, row.others)
			}})
			waitForLandedAppends(t, full.service, full.room)
			live := full.service.srv.GetDoc(full.room)
			markers, head := storedMarkers(t, full.service.store, full.room), storedHead(t, full.service.store, full.room)
			if row.fits {
				full.saveStart(t, page)
				if clock := live.StateVector()[replayClient]; clock == 0 {
					t.Fatal("the start whose rest fits did not commit")
				}
				if got := storedHead(t, full.service.store, full.room); got != head+1 {
					t.Fatalf("the start whose rest fits took the head from %d to %d, want one row", head, got)
				}
				return
			}

			other := full.dial(t, currentPageCapabilities)
			readDocument := func() {
				step2s := other.step2s
				other.sendSync(ygsync.EncodeSyncStep1(other.doc))
				other.readUntil("the other page's read of the document", func() bool { return other.step2s > step2s })
			}
			readDocument()
			updates := other.updates
			answered := len(page.statuses)
			page.sendOwnEdit(full.frame(t))
			page.awaitAnsweredZero(answered, "the frame whose rest cannot be stored")
			if clock := live.StateVector()[replayClient]; clock != 0 {
				t.Fatalf("the start committed through clock %d, and the document cannot store what its sender keeps", clock)
			}
			readDocument()
			if other.updates != updates {
				t.Fatal("the refused start reached another page")
			}
			waitForLandedAppends(t, full.service, full.room)
			if got := storedMarkers(t, full.service.store, full.room); got != markers {
				t.Fatalf("the refused frame changed the stored markers from %s to %s", markers, got)
			}
			if got := storedHead(t, full.service.store, full.room); got != head {
				t.Fatalf("the refused frame took the head from %d to %d", head, got)
			}
			requireSaved(t, other, "an edit of another page after the refusal", typedPredecessor(t, full.sizeRoom, 1195, "x"))
			requireSaved(t, page, "a later edit of the page", typedPredecessor(t, full.sizeRoom, 1196, "y"))
			if full.service.srv.GetDoc(full.room) != live {
				t.Fatal("the refusal closed the room")
			}
		})
	}
}

func TestAFrameThatIsAllBehindAFullQueueIsAskedForOnceThereIsSpace(t *testing.T) {
	t.Parallel()
	full, page := openFullRoom(t, 100, 100)
	if err := crdt.ApplyUpdateV1(page.doc, full.predecessor, nil); err != nil {
		t.Fatal(err)
	}
	if err := crdt.ApplyUpdateV1(page.doc, full.first, nil); err != nil {
		t.Fatal(err)
	}
	requireSaved(t, page, "the page's edit before the frame", full.first)
	waitForLandedAppends(t, full.service, full.room)
	markers := guardedMarkerCount(t, full.service.store, full.room)
	answered := len(page.statuses)
	page.sendOwnEdit(mergedEdits(t, full.waiting, full.last))
	page.awaitAnsweredZero(answered, "the frame with nothing that can go")
	waitForLandedAppends(t, full.service, full.room)
	if got := guardedMarkerCount(t, full.service.store, full.room); got != markers {
		t.Fatalf("the refused frame took the markers from %d to %d, want nothing of it stored", markers, got)
	}
	answered = len(page.statuses)
	other := full.dial(t, currentPageCapabilities)
	other.sendSync(ygsync.EncodeUpdate(full.predecessor))
	requireMessageEnd(t, full.sizeRoom, page, answered, true)
}

// Each of the first page's characters is a message of its own that its sender keeps, and the second
// page's message has edits after each of them. So that message is read again after each character.
func TestAFrameThatTheDocumentStopsReadingIsAskedForAgainAtOnce(t *testing.T) {
	t.Parallel()
	const characters, edits = 80, 2000
	const early, late crdt.ClientID = 1201, 1202
	full, _ := openFullRoomOf(t, fullRoomFixture{firstHidden: 1, lastHidden: 1, stored: func(r sizeRoom) {
		if _, err := r.service.store.Pool.Exec(context.Background(), `
			insert into doc_guarded_ranges (artifact_id, version, client, clock, length, text_growth, visible_bytes, hidden_bytes, original, owed)
			select $1::uuid, 1, $2::bigint, n, 1, 0, 0, 0, -1 - n, true from generate_series(0, $3::int - 1) n
			union all select $1::uuid, 1, $4::bigint, 0, $5::int, 0, 0, 0, -1 - $3::int, true
		`, r.room, int64(early), characters, int64(late), edits); err != nil {
			t.Fatal(err)
		}
	}})
	writer := copyPageDocument(t, full.base, early)
	run := xmlTextWithPrefix(t, writer.GetXmlFragment(fragmentName), "Earlier.")
	first := docspeer.Transact(writer, func(tx *crdt.Transaction) {
		run.Insert(tx, 0, strings.Repeat("e", characters), nil)
	})
	editor := copyPageDocument(t, mergedEdits(t, full.base, first), late)
	run = xmlTextWithPrefix(t, editor.GetXmlFragment(fragmentName), "eee")
	second := docspeer.Transact(editor, func(tx *crdt.Transaction) {
		for edit := range edits {
			character, before := edit%characters, edit/characters
			run.Insert(tx, 1+character+character*(before+1), "z", nil)
		}
	})
	page := full.dial(t, previousPageCapabilities)
	answered, asked := len(page.statuses), len(page.step1At)

	page.sendOwnEdit(mergedEdits(t, first, second))

	page.awaitAnsweredZero(answered, "the frame that the document stopped reading")
	saved := page.readUntilWithin(resyncWait, func() bool { return page.statuses[len(page.statuses)-1] == 1 })
	text := full.text(t)
	if !saved || strings.Count(text, "z") != edits || strings.Contains(text, "ee") {
		t.Fatalf("the text is %q after the statuses %v (socket end %v), want every edit saved and a last answer of 1", text, page.statuses, page.ended)
	}
	if got := len(page.step1At) - asked; got != 1 {
		t.Fatalf("the server asked the page %d times, want once", got)
	}
}

func TestAFrameThatTheDocumentStoppedReadingIsAskedForOnlyIfSomeOfItWasApplied(t *testing.T) {
	t.Parallel()
	for _, applied := range []bool{true, false} {
		asked := 0
		instance := &roomInstance{}
		instance.resyncs.resync = func(any) bool { asked++; return true }
		instance.resyncs.frames = map[any]*resyncFrame{"page": {admission: &schemaAdmission{}, decided: applied}}

		told := instance.awaitProgress(crdt.New(), "page", &crdt.PartialApplyError{Err: crdt.ErrStagedReads})

		if told != applied || (asked == 1) != applied || (len(instance.resyncs.blocked) == 0) != applied {
			t.Errorf("applied %t: asked %d times (told %t), and %d frames wait for space", applied, asked, told, len(instance.resyncs.blocked))
		}
	}
}

func TestTheDocumentIsToldAgainOnlyOfAChangedMessage(t *testing.T) {
	const messages = 1000
	judge := &roomRendering{}
	for n := range uint64(messages) {
		ranges := []guardedRange{{client: 1, clock: 3 * n, length: 2}}
		judge.messages.waiting = append(judge.messages.waiting, &waitingMessage{
			ranges: ranges, owed: ranges, record: storedRecord(waitingMessage{version: int64(n + 1)}),
		})
	}
	first := judge.owedParts(nil)
	if len(first) != messages {
		t.Fatalf("the document is told of %d messages, want %d", len(first), messages)
	}
	if allocations := testing.AllocsPerRun(5, func() { judge.owedParts(nil) }); allocations > 100 {
		t.Errorf("a second answer about %d unchanged messages makes %.0f allocations", messages, allocations)
	}
	changed, done := judge.messages.waiting[1], judge.messages.waiting[2]
	changed.ranges = withoutRanges(changed.ranges, []guardedRange{{client: 1, clock: 3, length: 1}})
	done.ranges = nil

	again := judge.owedParts(nil)

	want := map[crdt.ClientID][]crdt.ClockRange{1: {{Clock: 4, Len: 1}}}
	if len(again) != messages-1 || again[1].ID != changed || !maps.EqualFunc(again[1].Ranges, want, slices.Equal) {
		t.Fatalf("after a change the document is told of %d messages, the second as %+v, want %d and %v", len(again), again[1], messages-1, want)
	}
}
