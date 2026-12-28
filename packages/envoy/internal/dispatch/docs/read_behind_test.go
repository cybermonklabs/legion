package docs

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type behindReader struct {
	*Service
	loads *loadCountingStore
}

// It runs no room sync, so an open room stays behind the commits of other processes.
func newBehindReader(t *testing.T, database *store.Store) behindReader {
	t.Helper()
	second := storetest.SecondProcess(t, database)
	loads := &loadCountingStore{VersionedStore: NewPgVersioned(second)}
	reader := behindReader{Service: newReadCacheService(t, second, loads), loads: loads}
	holdRoomsResident(t, reader.Service)
	return reader
}

func (r behindReader) open(t *testing.T, artifactID string) {
	t.Helper()
	if err := r.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("open the reader's room: %v", err)
	}
}

func (r behindReader) requireReadsTheStore(t *testing.T, database *store.Store, artifactID string, wholeLoads int64) string {
	t.Helper()
	if !roomBehind(t, r.Service, artifactID) {
		t.Fatal("the reader's room stands at the head, so nothing here is tested")
	}
	before := r.loads.loads.Load()
	text, token, _, err := r.TextWithTokenAndBlocks(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read the room behind the head: %v", err)
	}
	if loads := r.loads.loads.Load() - before; loads != wholeLoads {
		t.Errorf("the read of the room behind the head loaded the whole document %d times, want %d", loads, wholeLoads)
	}
	if storedText, storedToken := storedMarkdown(t, database, artifactID), tokenOfStored(t, database, artifactID); text != storedText || token != storedToken {
		t.Fatalf("the read of the room behind the head = %q (token %s), want the stored document %q (token %s)", text, token, storedText, storedToken)
	}
	return text
}

func TestAReadBehindTheHeadLoadsNothingWhole(t *testing.T) {
	t.Parallel()
	for name, invalid := range map[string]bool{"an edit that waited and then fits": false, "an edit that waited and then breaks the document": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			writer, artifactID, history := storeGuardedHistoryIn(t, database, invalid, false)
			reader := newBehindReader(t, database)
			reader.open(t, artifactID)
			appendUpdates(t, writer, artifactID, history.predecessor)
			if guardedMarkerCount(t, database, artifactID) == 0 {
				t.Fatal("no stored row holds an edit that waits, so nothing here is tested")
			}
			text := reader.requireReadsTheStore(t, database, artifactID, 0)
			if landed := strings.Contains(text, "before landed"); landed == invalid {
				t.Fatalf("the read = %q; the edit that waited shows: %t, want %t", text, landed, !invalid)
			}
		})
	}
	t.Run("a history folded up to the room's own version", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		artifactID := createDocument(t, database, "folded")
		writer, history := NewPgVersioned(database), newProofHistory(t, 501)
		appendUpdates(t, writer, artifactID, history.write("One.\n"), history.write("One.\n\nTwo.\n"))
		reader := newBehindReader(t, database)
		reader.open(t, artifactID)
		appendUpdates(t, writer, artifactID, history.write("One.\n\nTwo.\n\nThree.\n"))
		if folded, err := writer.Compact(context.Background(), artifactID, 1); err != nil || folded == 0 {
			t.Fatalf("fold the stored history = %d, %v; want its first two rows folded", folded, err)
		}
		if text := reader.requireReadsTheStore(t, database, artifactID, 0); !strings.Contains(text, "Three.") {
			t.Fatalf("the read = %q, want the newest row", text)
		}
	})
}

func TestNewerRowsOnACopyEqualTheWholeHistory(t *testing.T) {
	t.Parallel()
	histories := map[string][]storedRow{}
	fixtures := readHistoryFixtures(t)
	for index, fixture := range fixtures {
		histories[fixture.Name] = rowsOf(documentHistory(t, fixture.update, fixtures[(index+1)%len(fixtures)].update)...)
	}
	for name, invalid := range map[string]bool{"a waiting edit that fits": false, "a waiting edit that breaks the document": true} {
		f := makeGuardedHistory(t, invalid)
		rows := rowsOf(f.base, f.update, f.predecessor)
		ranges, err := insertedRanges(f.update)
		if err != nil || len(ranges) == 0 {
			t.Fatalf("%s: the waiting edit inserts nothing: %v", name, err)
		}
		var markers []string
		for _, inserted := range ranges {
			markers = append(markers, fmt.Sprintf("[%d, %d, %d]", inserted.client, inserted.clock, inserted.length))
		}
		rows[1].markers = []byte("[" + strings.Join(markers, ", ") + "]")
		histories[name] = rows
	}
	for name, rows := range histories {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			want := readDocument(t, "the whole history", wholeHistory(t, rows))
			for held := range len(rows) + 1 {
				sent := slices.DeleteFunc(slices.Clone(rows), func(row storedRow) bool {
					return row.version <= int64(held) && row.markers == nil
				})
				doc, err := copyWithRows(openedRoom(t, rows[:held]), sent)
				if err != nil {
					t.Fatalf("apply the rows after version %d to a copy of the room: %v", held, err)
				}
				if got := readDocument(t, "the copy", doc); got != want {
					t.Fatalf("a room of the first %d rows, with the rest on a copy, reads\n%+v\nwant the whole history\n%+v", held, got, want)
				}
			}
		})
	}
}

func rowsOf(updates ...[]byte) []storedRow {
	rows := make([]storedRow, 0, len(updates))
	for index, update := range updates {
		rows = append(rows, storedRow{version: int64(index + 1), update: update})
	}
	return rows
}

func wholeHistory(t *testing.T, rows []storedRow) *crdt.Doc {
	t.Helper()
	var kept, guarded [][]byte
	for _, row := range rows {
		update, cut, err := splitGuardedBlob(row.update, row.markers)
		if err != nil {
			t.Fatalf("cut row %d: %v", row.version, err)
		}
		kept = append(kept, update)
		if len(cut) > 0 {
			guarded = append(guarded, cut)
		}
	}
	doc, err := documentThrough(nil, "the whole history", persistence.Version(len(rows)), memoryUpdates(t.Context(), kept), maxUpdateItems)
	if err != nil {
		t.Fatalf("read the whole history: %v", err)
	}
	for _, part := range guarded {
		if err := restoreGuardedScratch(doc, part); err != nil {
			t.Fatalf("judge the whole history's guarded part: %v", err)
		}
	}
	return doc
}

func openedRoom(t *testing.T, rows []storedRow) *crdt.Doc {
	t.Helper()
	kept, guarded, err := cutStoredRows(rows)
	if err != nil {
		t.Fatalf("cut the rows the room opens with: %v", err)
	}
	live := copyPageDocument(t, kept, 9001)
	(&Service{}).installPageUpdateCheck("the opened room", live)
	live.OnGuardedRefused(func([]crdt.ID, error) {})
	if len(guarded) > 0 {
		if err := live.ApplyGuardedUpdateV1(guarded); err != nil {
			t.Fatalf("park the edit that waits: %v", err)
		}
	}
	return live
}

func TestAReadBehindTheHeadSurvivesARebuild(t *testing.T) {
	t.Parallel()
	replace := func(t *testing.T, database *store.Store, artifactID string) {
		t.Helper()
		replaceStoredHistory(t, database, artifactID, "The rebuilt text.\n")
		storeParagraph(t, database, artifactID, 701, "The first row after the rebuild.")
		storeParagraph(t, database, artifactID, 702, "The second row after the rebuild.")
	}
	t.Run("of a room that held text", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		artifactID := createDocument(t, database, "rebuilt")
		history := newProofHistory(t, 703)
		appendUpdates(t, NewPgVersioned(database), artifactID, history.write("An old text.\n"))
		reader := newBehindReader(t, database)
		reader.open(t, artifactID)
		appendUpdates(t, NewPgVersioned(database), artifactID, history.write("An old text.\n\nAnd its end.\n"))
		reader.beforeRowsBehindRead = func(string) { replace(t, database, artifactID) }
		if text := reader.requireReadsTheStore(t, database, artifactID, 1); strings.Contains(text, "old text") {
			t.Fatalf("the read = %q, want only the new text", text)
		}
	})
	t.Run("of a room that opened empty and takes its first write late", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		artifactID := createDocument(t, database, "opened empty")
		reader := newBehindReader(t, database)
		reader.open(t, artifactID)
		publish := holdPublish(t, reader.Service, artifactID)
		written := make(chan error, 1)
		go func() {
			_, err := joinedReplaceText(reader.Service, artifactID, "A first write.\n", model.Actor{Kind: "user", ID: "alice"})
			written <- err
		}()
		testwait.Receive(t, "the room's first write to commit", publish.committed)
		storeParagraph(t, database, artifactID, 704, "From the other process.")
		reader.beforeRowsBehindRead = func(string) {
			replace(t, database, artifactID)
			publish.release()
			if err := testwait.Receive(t, "the room's first write to publish", written); err != nil {
				t.Errorf("the room's first write: %v", err)
			}
		}
		if text := reader.requireReadsTheStore(t, database, artifactID, 1); strings.Contains(text, "A first write.") {
			t.Fatalf("the read = %q, want only the new text", text)
		}
	})
	t.Run("of a room that drops a refused edit", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		artifactID := createDocument(t, database, "refused")
		history := newProofHistory(t, 705)
		appendUpdates(t, NewPgVersioned(database), artifactID, history.write("One.\n"))
		reader := newBehindReader(t, database)
		reader.open(t, artifactID)
		appendUpdates(t, NewPgVersioned(database), artifactID, history.write("One.\n\nTwo.\n"))
		cursor := reader.cursorOf(reader.srv.GetDoc(artifactID))
		reader.beforeRowsBehindRead = func(string) { cursor.dropRefused() }
		reader.requireReadsTheStore(t, database, artifactID, 1)
	})
}

func TestReadsBehindTheHeadDecodeAFewAtATimeAndHoldNoConnection(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	reader := newBehindReader(t, database)
	writer := NewPgVersioned(database)
	current := createDocument(t, database, "current")
	appendUpdates(t, writer, current, newProofHistory(t, 801).write("A room at the head.\n"))
	reader.open(t, current)
	cached := createDocument(t, database, "cached")
	appendUpdates(t, writer, cached, newProofHistory(t, 802).write("A cached document.\n"))
	readText(t, reader.Service, cached)
	behind := make([]string, store.DocumentChecksPoolSize+1)
	for index := range behind {
		behind[index] = createDocument(t, database, fmt.Sprintf("behind %d", index))
		history := newProofHistory(t, crdt.ClientID(810+index))
		appendUpdates(t, writer, behind[index], history.write("One.\n"))
		reader.open(t, behind[index])
		appendUpdates(t, writer, behind[index], history.write("One.\n\nTwo.\n"))
	}
	decoding, released := make(chan string, 2*len(behind)), make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	testcleanup.Add(t, release)
	reader.beforeRowsBehindDecode = func(room string) {
		decoding <- room
		<-released
	}
	read := func(ctx context.Context, artifactID string) error {
		text, err := reader.Text(ctx, artifactID)
		if err == nil && !strings.Contains(text, "Two.") {
			err = fmt.Errorf("the read of a room behind the head = %q, want its newest row", text)
		}
		return err
	}
	first, last := behind[:len(behind)-1], behind[len(behind)-1]
	answers := make(chan error, len(first))
	for _, artifactID := range first {
		go func() { answers <- read(context.Background(), artifactID) }()
	}
	for range first {
		testwait.Receive(t, "a read of a room behind the head to have its rows", decoding)
	}
	checks, err := reader.store.Pool.DocumentChecks()
	if err != nil {
		t.Fatalf("open the pool of the document checks: %v", err)
	}
	if held := checks.Stat().AcquiredConns(); held != 0 {
		t.Errorf("reads that have their rows hold %d connections of the document checks, want none", held)
	}

	waiting, stop := context.WithCancel(context.Background())
	defer stop()
	started, ended := make(chan uint64, 1), make(chan error, 1)
	go func() {
		started <- goroutinetest.ID()
		ended <- read(waiting, last)
	}()
	id := testwait.Receive(t, "one more read to start", started)
	testwait.Eventually(t, "one more read to wait for its turn to decode", func() bool {
		trace, _ := goroutinetest.Trace(id)
		frames := strings.SplitN(trace, "\n", 3)
		return len(frames) == 3 && strings.Contains(frames[1], ").treeOfRoomAndRows(")
	})
	for artifactID, want := range map[string]string{current: "A room at the head.", cached: "A cached document."} {
		if text := readText(t, reader.Service, artifactID); !strings.Contains(text, want) {
			t.Errorf("a read beside the held decodes = %q, want %q", text, want)
		}
	}
	stop()
	if err := testwait.Receive(t, "the waiting read to end with its context", ended); !errors.Is(err, context.Canceled) {
		t.Errorf("a read that waited for its turn ended with %v, want its context's end", err)
	}
	if more := len(decoding); more != 0 {
		t.Errorf("%d more reads reached their decode beside %d others, want none", more, len(first))
	}
	release()
	for range first {
		if err := testwait.Receive(t, "a read of a room behind the head", answers); err != nil {
			t.Error(err)
		}
	}
	if err := read(context.Background(), last); err != nil {
		t.Errorf("a read once the others gave their turns back: %v", err)
	}
}

func TestAReadBehindTheHeadThatFailsGivesItsTurnBack(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "failing")
	history := newProofHistory(t, 851)
	appendUpdates(t, NewPgVersioned(database), artifactID, history.write("One.\n"))
	reader := newBehindReader(t, database)
	reader.open(t, artifactID)
	appendUpdates(t, NewPgVersioned(database), artifactID, history.write("One.\n\nTwo.\n"))
	rename := func(from, to string) {
		if _, err := database.Pool.Exec(context.Background(), "alter table "+from+" rename to "+to); err != nil {
			t.Fatalf("rename %s: %v", from, err)
		}
	}
	for range store.DocumentChecksPoolSize {
		reader.beforeRowsBehindRead = func(string) { rename("doc_guarded_ranges", "doc_guarded_ranges_away") }
		if _, err := reader.Text(testwait.Context(t), artifactID); !errors.Is(err, ErrServiceUnavailable) {
			t.Fatalf("a read whose fetch the database refused ended with %v, want %v", err, ErrServiceUnavailable)
		}
		rename("doc_guarded_ranges_away", "doc_guarded_ranges")

		canceled, cancel := context.WithCancel(testwait.Context(t))
		reader.beforeRowsBehindRead = func(string) { cancel() }
		if _, err := reader.Text(canceled, artifactID); !errors.Is(err, context.Canceled) {
			t.Fatalf("a read whose context ended before its fetch ended with %v, want %v", err, context.Canceled)
		}
	}
	reader.beforeRowsBehindRead = nil
	if text, err := reader.Text(testwait.Context(t), artifactID); err != nil || !strings.Contains(text, "Two.") {
		t.Fatalf("a read after the failed ones = %q, %v; want the newest row", text, err)
	}
}

func TestAReadBesideAnUnpublishedWriteShowsBothCommits(t *testing.T) {
	t.Parallel()
	pair := newReadPair(t)
	const held, other = "Second, committed and not yet in the room.", "Third, from the other process."
	room := pair.reader.srv.GetDoc(pair.artifactID)
	cursor := pair.reader.cursorOf(room)
	before := cursor.heldThrough()
	publish := holdPublish(t, pair.reader, pair.artifactID)
	written := make(chan error, 1)
	go func() {
		_, err := joinedApplyOps(pair.reader, pair.artifactID, []model.EditOp{
			{Op: "replace", Find: "Second.", With: held},
		}, model.Actor{Kind: "session", ID: "session-0123456789abcdef"}, nil)
		written <- err
	}()
	testwait.Receive(t, "the reader's own write to commit", publish.committed)
	if cursor.heldThrough() == before {
		t.Fatalf("the room's cursor stands at %d after the reader's own commit, as before it, so nothing here is tested", before)
	}
	pair.gate.hold()
	storeParagraph(t, pair.database, pair.artifactID, 601, other)
	pair.gate.awaitHeld(t, "the other process's commit")

	vector := room.StateVector()
	through, above := cursor.held()
	loads := pair.loads.loads.Load()
	text := readText(t, pair.reader, pair.artifactID)
	for _, want := range []string{held, other} {
		if !strings.Contains(text, want) {
			t.Errorf("the read beside the unpublished write = %q, want %q", text, want)
		}
	}
	if whole := pair.loads.loads.Load() - loads; whole != 0 {
		t.Errorf("the read beside the unpublished write loaded the whole document %d times, want none", whole)
	}
	if afterThrough, afterAbove := cursor.held(); !maps.Equal(room.StateVector(), vector) || afterThrough != through || !slices.Equal(afterAbove, above) {
		t.Errorf("the read moved the room from %v at %d and %v to %v at %d and %v, want it untouched",
			vector, through, above, room.StateVector(), afterThrough, afterAbove)
	}

	publish.release()
	if err := testwait.Receive(t, "the reader's own write to publish", written); err != nil {
		t.Fatalf("the reader's own write: %v", err)
	}
	pair.gate.open()
	testwait.Eventually(t, "the room to reach the head", func() bool { return !roomBehind(t, pair.reader, pair.artifactID) })
	settleCurrentGeneration(t, pair.reader, pair.artifactID)
	if inDocument, counted := cursor.heldInDocument(), cursor.heldThrough(); inDocument != counted {
		t.Errorf("the room's document holds every version through %d and its cursor counts through %d once the write published: a mark stayed", inDocument, counted)
	}
	if text := liveMarkdownOf(t, pair.reader, pair.artifactID); !strings.Contains(text, held) || !strings.Contains(text, other) {
		t.Errorf("the room = %q at the head, want both commits", text)
	}
}

type heldPublish struct {
	committed chan struct{}
	release   func()
}

func holdPublish(t *testing.T, service *Service, artifactID string) heldPublish {
	t.Helper()
	released := make(chan struct{})
	held := heldPublish{committed: make(chan struct{}, 1), release: sync.OnceFunc(func() { close(released) })}
	testcleanup.Add(t, held.release)
	service.beforePublish = func(write *liveWrite) {
		if write.artifactID != artifactID || len(write.updates) == 0 {
			return
		}
		select {
		case held.committed <- struct{}{}:
		default:
		}
		<-released
	}
	return held
}

func storeParagraph(t *testing.T, database *store.Store, artifactID string, client crdt.ClientID, text string) {
	t.Helper()
	versioned := NewPgVersioned(database)
	stored, err := versioned.Load(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("load the stored document: %v", err)
	}
	doc := copyPageDocument(t, stored.Update, client)
	before := doc.StateVector()
	doc.Transact(typeParagraph(doc, text))
	appendUpdates(t, versioned, artifactID, crdt.EncodeStateAsUpdateV1(doc, before))
}
