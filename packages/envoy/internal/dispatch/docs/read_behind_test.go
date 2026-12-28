package docs

import (
	"context"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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
