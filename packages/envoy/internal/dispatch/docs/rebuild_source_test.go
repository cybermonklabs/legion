package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roomowner"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func sourceUpdates(t *testing.T) (first, second, third []byte) {
	t.Helper()
	writer := newProofHistory(t, 1)
	first = writer.write("One.\n")
	other := newProofHistory(t, 2, first)
	second = other.write("One.\n\nTwo.\n")
	last := newProofHistory(t, 3, first, second)
	third = last.write("One.\n\nTwo.\n\nThree.\n")
	return first, second, third
}

func newerElementUpdate(t *testing.T) []byte {
	t.Helper()
	doc := crdt.New(crdt.WithClientID(4))
	fragment := doc.GetXmlFragment(fragmentName)
	doc.Transact(func(txn *crdt.Transaction) {
		fragment.InsertElement(txn, 0, crdt.NewYXmlElement("element_of_a_later_build"))
	})
	return crdt.EncodeStateAsUpdateV1(doc, nil)
}

func TestRebuildSourceReadsWhatTheStoredUpdatesStillGive(t *testing.T) {
	t.Parallel()
	first, second, third := sourceUpdates(t)
	undecodable := []byte{0xff}
	unread := errors.New("the database went away")
	for _, test := range []struct {
		name    string
		updates [][]byte
		ends    error
		text    string
		refused string
		clients []crdt.ClientID
		fails   error
	}{
		{name: "each update applies", updates: [][]byte{first, second, third}, text: "One.\n\nTwo.\n\nThree.\n", clients: []crdt.ClientID{1, 2, 3}},
		{name: "the second does not decode", updates: [][]byte{first, undecodable, third}, refused: "stored update 2", clients: []crdt.ClientID{1, 3}},
		{name: "one waits for an update that is missing", updates: [][]byte{first, third}, text: "One.\n", clients: []crdt.ClientID{1, 3}},
		{name: "there is no update", refused: errNoStoredText.Error()},
		{name: "the read fails", updates: [][]byte{first}, ends: unread, fails: unread},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			source, err := readRebuildSource(t.Context(), func(ctx context.Context, use func([]byte) error) error {
				if err := memoryUpdates(test.updates)(ctx, use); err != nil {
					return err
				}
				return test.ends
			}, maxUpdateItems)
			if test.fails != nil {
				if !errors.Is(err, test.fails) || source.Doc != nil {
					t.Fatalf("the read answers %+v (%v), want the error %v", source, err, test.fails)
				}
				return
			}
			if err != nil {
				t.Fatalf("read the source: %v", err)
			}
			if clients := slices.Sorted(maps.Keys(source.Clients)); !slices.Equal(clients, test.clients) {
				t.Errorf("the source names the clients %v, want %v", clients, test.clients)
			}
			if test.refused != "" {
				if source.Refused == nil || !strings.Contains(source.Refused.Error(), test.refused) {
					t.Fatalf("the source is %+v, want a refusal naming %q", source, test.refused)
				}
				return
			}
			if source.Doc == nil || source.Refused != nil {
				t.Fatalf("the source is %+v, want a document", source)
			}
			if text, err := renderDocument(source.Doc); err != nil || text != test.text {
				t.Fatalf("the source reads %q (%v), want %q", text, err, test.text)
			}
		})
	}
}

func TestStoredTextIsTheTreeAndTheMarksOfTheStoredUpdates(t *testing.T) {
	t.Parallel()
	first, _, _ := sourceUpdates(t)
	marked := crdt.New(crdt.WithClientID(5))
	marks := marked.GetMap(marksMapName)
	marked.Transact(func(txn *crdt.Transaction) { marks.Set(txn, "mark", "record") })
	record := crdt.EncodeStateAsUpdateV1(marked, nil)
	for _, test := range []struct {
		name     string
		updates  [][]byte
		maxItems int
		text     string
		refused  error
		fails    error
	}{
		{"text and a mark", [][]byte{first, record}, maxUpdateItems, "One.\n", nil, nil},
		{"text whose new history passes the cap of items", [][]byte{first, record}, 2, "", ErrDocumentTooLarge, nil},
		{"a mark and no text", [][]byte{record}, maxUpdateItems, "", errNoStoredText, nil},
		{"a tree outside the schema", [][]byte{outsideSchemaUpdate(t)}, maxUpdateItems, "", ErrDocOutsideSchema, nil},
		{"newer content", [][]byte{first, newerElementUpdate(t)}, maxUpdateItems, "", nil, ErrDocNewerContent},
		{"newer content in a tree outside the schema", [][]byte{outsideSchemaUpdate(t), newerElementUpdate(t)}, maxUpdateItems, "", nil, ErrDocNewerContent},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			source, err := readRebuildSource(t.Context(), memoryUpdates(test.updates), maxUpdateItems)
			if err != nil {
				t.Fatalf("read the source: %v", err)
			}
			held, refused, err := storedText(source, test.maxItems)
			if !errors.Is(err, test.fails) || !errors.Is(refused, test.refused) {
				t.Fatalf("the stored text is refused with %v and fails with %v, want %v and %v", refused, err, test.refused, test.fails)
			}
			if test.text == "" {
				if held.tree != nil || held.seed != nil {
					t.Fatalf("the stored text is %+v, want none", held)
				}
				return
			}
			rebuilt := crdt.New()
			if err := crdt.ApplyUpdateV1(rebuilt, held.seed, nil); err != nil {
				t.Fatalf("read the new history: %v", err)
			}
			kept, _ := rebuilt.GetMap(marksMapName).Get("mark")
			if text, err := renderDocument(rebuilt); err != nil || text != test.text || kept != "record" {
				t.Fatalf("the new history reads %q (%v) with the mark's record %v, want %q and its record", text, err, kept, test.text)
			}
		})
	}
}

func outsideSchemaUpdate(t *testing.T) []byte {
	t.Helper()
	doc := crdt.New(crdt.WithClientID(6))
	fragment := doc.GetXmlFragment(fragmentName)
	doc.Transact(func(txn *crdt.Transaction) {
		fragment.InsertElement(txn, 0, crdt.NewYXmlElement("list_item"))
	})
	return crdt.EncodeStateAsUpdateV1(doc, nil)
}

func TestAStateItsGuardedPartCannotJoinIsUnloadable(t *testing.T) {
	t.Parallel()
	guarded := makeGuardedHistory(t, false).update
	if _, err := stateWithGuarded(t.Context(), []byte{0xff}, guarded, maxUpdateItems); !errors.Is(err, ErrDocumentUnloadable) {
		t.Fatalf("join a guarded part to a state that does not decode: %v, want ErrDocumentUnloadable", err)
	}
	if _, err := stateWithGuarded(t.Context(), emptyUpdateV1, []byte{0xff}, maxUpdateItems); !errors.Is(err, ErrDocumentUnloadable) {
		t.Fatalf("join a guarded part that does not decode: %v, want ErrDocumentUnloadable", err)
	}
}

type unloadableStore struct {
	VersionedStore
	broken          atomic.Bool
	afterSourceRead func()
}

func (s *unloadableStore) LoadRoom(ctx context.Context, room string) (StoredLoad, error) {
	if s.broken.Load() {
		return StoredLoad{}, fmt.Errorf("%w: this test holds it unloadable", ErrDocumentUnloadable)
	}
	return s.VersionedStore.LoadRoom(ctx, room)
}

func (s *unloadableStore) Load(ctx context.Context, room string) (persistence.LoadResult, error) {
	loaded, err := s.LoadRoom(ctx, room)
	if err != nil {
		return persistence.LoadResult{}, err
	}
	return loaded.loadResult(), nil
}

func (s *unloadableStore) LoadDocument(ctx context.Context, room string) (LoadedDocument, error) {
	if s.broken.Load() {
		return LoadedDocument{}, fmt.Errorf("%w: this test holds it unloadable", ErrDocumentUnloadable)
	}
	return s.VersionedStore.LoadDocument(ctx, room)
}

func (s *unloadableStore) LoadForEdit(ctx context.Context, room string, client crdt.ClientID) (LoadedDocument, error) {
	if s.broken.Load() {
		return LoadedDocument{}, fmt.Errorf("%w: this test holds it unloadable", ErrDocumentUnloadable)
	}
	return s.VersionedStore.LoadForEdit(ctx, room, client)
}

func (s *unloadableStore) RebuildSource(ctx context.Context, room string) (RebuildSource, error) {
	source, err := s.VersionedStore.RebuildSource(ctx, room)
	if s.afterSourceRead != nil {
		s.afterSourceRead()
	}
	return source, err
}

func (s *unloadableStore) RebuildTx(ctx context.Context, tx pgx.Tx, room string, loaded persistence.Version, generation int64, seed []byte, claim roomowner.Claim) (RebuildReport, error) {
	report, err := s.VersionedStore.RebuildTx(ctx, tx, room, loaded, generation, seed, claim)
	if err == nil {
		s.broken.Store(false)
	}
	return report, err
}

func newUnloadableService(t *testing.T, database *store.Store) (*Service, *unloadableStore, *storetest.LockedLog) {
	t.Helper()
	held := &unloadableStore{VersionedStore: NewPgVersioned(database)}
	logs, logger := testLogger(slog.LevelInfo)
	deps := testServiceDeps(database)
	deps.Persistence, deps.Logger, deps.Settle, deps.Rooms = held, logger, time.Hour, roombus.None()
	service := New(deps)
	service.SetFormGate(formKept)
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		if err := docstest.Shutdown(t, context.Background(), service); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	return service, held, logs
}

func breakHistory(t *testing.T, service *Service, held *unloadableStore, artifactID string) {
	t.Helper()
	if err := service.Evict(context.Background(), artifactID); err != nil {
		t.Fatalf("close the document's room: %v", err)
	}
	held.broken.Store(true)
}

func requireSource(t *testing.T, report RebuildReport, from RebuildFrom, version int) {
	t.Helper()
	if report.Source != from || report.SourceVersion != version {
		t.Fatalf("the rebuild took its text from %q, with the saved version %d, want %q and %d", report.Source, report.SourceVersion, from, version)
	}
}

func TestARebuildKeepsWhatTheStoredUpdatesHold(t *testing.T) {
	t.Parallel()
	const commentID, quote, body = "00000000-0000-4000-8000-000000000072", "Commented words", "Is this so?"
	const newest = "Commented words stand here.\n\nTyped after the last saved version.\n"
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "Commented words stand here.\n")
	service, held, logs := newUnloadableService(t, database)
	seedServiceText(t, service, artifactID, "Commented words stand here.\n")
	commentOnQuote(t, service, artifactID, commentID, quote, body)
	bob := model.Actor{Kind: "user", ID: "bob"}
	editAsConnectedPeer(t, service, artifactID, 1, bob, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = append(tree.Children, parsedBlock(t, "Typed after the last saved version.\n"))
		return tree
	})
	waitForLandedAppends(t, service, artifactID)
	block := markedBlockID(t, service, artifactID, string(MarkComment), commentID)
	pinAnchorBlock(t, service, "comments", commentID, block)
	saved := savedVersionsOf(t, service, artifactID)
	breakHistory(t, service, held, artifactID)

	report, written, err := rebuildDocument(t, service, artifactID, nil)
	if err != nil {
		t.Fatalf("rebuild the document: %v", err)
	}
	requireSource(t, report, FromStoredUpdates, len(saved))
	if after := savedVersionsOf(t, service, artifactID); written.Wrote || !maps.Equal(after, saved) {
		t.Fatalf("the rebuild wrote a version (%t): %v, want %v until the settlement", written.Wrote, after, saved)
	}
	if text, err := service.Text(context.Background(), artifactID); err != nil || text != newest {
		t.Fatalf("the rebuilt document reads %q (%v), want %q", text, err, newest)
	}
	requireCommentPlace := func(when string) {
		t.Helper()
		requireCommentKept(t, service, artifactID, commentID, quote, body)
		if stands, cleared := anchorBlockAndClear(t, service, "comments", commentID); stands != block || cleared != "" {
			t.Fatalf("%s the comment names the block %q and the cleared block %q, want %q and none", when, stands, cleared, block)
		}
	}
	requireCommentPlace("after the rebuild")
	if line := linesHolding(logs.String(), "rebuilt a document's history"); !strings.Contains(line, "source=stored_updates") || !strings.Contains(line, "waiting_items=0") || !strings.Contains(line, artifactID) {
		t.Fatalf("the rebuild logged %q, want the document, its source and no waiting item", line)
	}
	requireWaitingLog(t, linesHolding(logs.String(), "rebuilt a document's history"), 0, 0, 0, 0)

	settleCurrentGeneration(t, service, artifactID)
	after := savedVersionsOf(t, service, artifactID)
	number := len(saved) + 1
	if len(after) != number || after[number] != newest {
		t.Fatalf("the versions after the settlement are %v, want one more than %v, holding %q", after, saved, newest)
	}
	if authors := versionAuthors(t, database, artifactID, number); len(authors) != 1 || !bob.SameAs(authors[0]) {
		t.Fatalf("version %d is credited to %+v, want bob alone, who typed", number, authors)
	}
	requireCommentPlace("after the settlement")
	settleCurrentGeneration(t, service, artifactID)
	if again := savedVersionsOf(t, service, artifactID); len(again) != number {
		t.Fatalf("a second settlement left %d versions, want %d", len(again), number)
	}
}

func TestARebuildFromStoredUpdatesIsSavedAsAVersionByItself(t *testing.T) {
	t.Parallel()
	first, second, _ := sourceUpdates(t)
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "One.\n")
	appendUpdates(t, NewPgVersioned(database), artifactID, first, second)
	service, held, _ := newUnloadableService(t, database)
	held.broken.Store(true)
	if _, err := database.Pool.Exec(context.Background(), `delete from doc_settlements_pending where artifact_id = $1`, artifactID); err != nil {
		t.Fatalf("clear the document's owed settlement: %v", err)
	}
	service.settle = 500 * time.Millisecond
	if _, _, err := rebuildDocument(t, service, artifactID, nil); err != nil {
		t.Fatalf("rebuild the document: %v", err)
	}
	var owed bool
	if err := database.Pool.QueryRow(context.Background(), `
		select exists (select 1 from doc_settlements_pending where artifact_id = $1)
			or exists (select 1 from artifact_versions where artifact_id = $1 and number = 2)
	`, artifactID).Scan(&owed); err != nil || !owed {
		t.Fatalf("the rebuild left no owed settlement for a process that starts later (%v)", err)
	}
	waitFor(t, 30*time.Second, "the rebuilt text to be saved as a version", func() bool {
		return savedVersionsOf(t, service, artifactID)[2] == "One.\n\nTwo.\n"
	})
}

func TestARebuildFromGivenTextLogsTheUpdatesThatWaited(t *testing.T) {
	t.Parallel()
	_, _, waiting := sourceUpdates(t)
	given := "Given text.\n"
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "One.\n")
	appendUpdates(t, NewPgVersioned(database), artifactID, newProofHistory(t, 9).write("One.\n"), waiting)
	service, held, logs := newUnloadableService(t, database)
	held.broken.Store(true)
	report, _, err := rebuildDocument(t, service, artifactID, &given)
	if err != nil {
		t.Fatalf("rebuild the document from the given text: %v", err)
	}
	requireSource(t, report, FromMarkdown, 2)
	line := linesHolding(logs.String(), "rebuilt a document's history")
	if !strings.Contains(line, "source=markdown") || !strings.Contains(line, "waiting_items=") || strings.Contains(line, "waiting_items=0") {
		t.Fatalf("the rebuild logged %q, want its source and the items that waited", line)
	}
	if !strings.Contains(line, "waiting_edits_known=true") || !strings.Contains(line, "waiting_edits=1 ") {
		t.Fatalf("the rebuild logged %q, want the one edit that waited", line)
	}
	if text, err := service.Text(context.Background(), artifactID); err != nil || text != given {
		t.Fatalf("the rebuilt document reads %q (%v), want %q", text, err, given)
	}
}

func requireWaitingLog(t *testing.T, line string, edits, items, clients, deletes int) {
	t.Helper()
	fields := make(map[string]string)
	for _, field := range strings.Fields(line) {
		key, value, found := strings.Cut(field, "=")
		if found && strings.HasPrefix(key, "waiting_") {
			fields[key] = value
		}
	}
	known := edits >= 0
	if fields["waiting_edits_known"] != strconv.FormatBool(known) {
		t.Errorf("the rebuild logged %q, want waiting_edits_known=%t", line, known)
	}
	if got, present := fields["waiting_edits"]; known {
		if !present || got != strconv.Itoa(edits) {
			t.Errorf("the rebuild logged %q, want waiting_edits=%d", line, edits)
		}
	} else if present {
		t.Errorf("the rebuild logged %q, want no scalar waiting_edits where the edit boundaries are lost", line)
	}
	for key, want := range map[string]int{"waiting_items": items, "waiting_clients": clients, "waiting_delete_ranges": deletes} {
		if fields[key] != strconv.Itoa(want) {
			t.Errorf("the rebuild logged %q, want %s=%d", line, key, want)
		}
	}
}

func waitingEditUpdates(t *testing.T, edits int) (updates [][]byte, missing []byte) {
	t.Helper()
	first := newProofHistory(t, 1).write("One.\n")
	missing = newProofHistory(t, 2, first).write("One.\n\nTwo.\n")
	updates = append(updates, first)
	for edit := 1; edit <= edits; edit++ {
		update := newProofHistory(t, crdt.ClientID(10+edit), first, missing).write(fmt.Sprintf("One.\n\nTwo.\n\nLater %d.\n", edit))
		if items, named := updateItems(update); !named || items != 6 {
			t.Fatalf("waiting edit %d holds %d items (%t), want six items in one edit", edit, items, named)
		}
		updates = append(updates, update)
	}
	return updates, missing
}

func TestARebuildCountsOriginalWaitingEdits(t *testing.T) {
	t.Parallel()
	given := "Given text.\n"
	for _, test := range []struct {
		name     string
		edits    int
		arrives  bool
		markdown *string
		text     string
	}{
		{name: "none", text: "One.\n"},
		{name: "one edit with six items", edits: 1, text: "One.\n"},
		{name: "two edits", edits: 2, text: "One.\n"},
		{name: "three edits", edits: 3, text: "One.\n"},
		{name: "the missing dependency arrives last", edits: 1, arrives: true, text: "One.\n\nTwo.\n\nLater 1.\n"},
		{name: "two edits under supplied text", edits: 2, markdown: &given, text: given},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			updates, missing := waitingEditUpdates(t, test.edits)
			edits, deletes := test.edits, 0
			if edits > 0 {
				deletes = 2
			}
			if test.arrives {
				updates = append(updates, missing)
				edits, deletes = 0, 0
			}
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "One.\n")
			appendUpdates(t, NewPgVersioned(database), artifactID, updates...)
			service, held, logs := newUnloadableService(t, database)
			held.broken.Store(true)
			report, _, err := rebuildDocument(t, service, artifactID, test.markdown)
			if err != nil {
				t.Fatalf("rebuild: %v", err)
			}
			want := FromStoredUpdates
			if test.markdown != nil {
				want = FromMarkdown
			}
			if report.Source != want {
				t.Fatalf("the rebuild took its text from %q, want %q", report.Source, want)
			}
			if text, err := service.Text(context.Background(), artifactID); err != nil || text != test.text {
				t.Fatalf("the rebuilt document reads %q (%v), want %q", text, err, test.text)
			}
			requireWaitingLog(t, linesHolding(logs.String(), "rebuilt a document's history"), edits, edits*6, edits, deletes)
		})
	}
}

func TestARebuildCountsWaitingDeleteEditsWithoutCountingRepeatedDeleteSets(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		second  bool
		arrives bool
		edits   int
	}{
		{name: "one delete with no items", edits: 1},
		{name: "a repeated historical delete set", second: true, edits: 1},
		{name: "the target arrives last", second: true, arrives: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			updates, _ := waitingEditUpdates(t, 0)
			deletion := storedOrderHex(t, "000114010101")
			updates = append(updates, deletion)
			if test.second {
				other := newProofHistory(t, 9, updates[0]).write("One.\n\nIndependent.\n")
				updates = append(updates, mergeStoredOrder(t, other, deletion))
			}
			if test.arrives {
				updates = append(updates, storedOrderHex(t, "01011400040101710361626300"))
			}
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "One.\n")
			appendUpdates(t, NewPgVersioned(database), artifactID, updates...)
			service, held, logs := newUnloadableService(t, database)
			held.broken.Store(true)
			if report, _, err := rebuildDocument(t, service, artifactID, nil); err != nil || report.Source != FromStoredUpdates {
				t.Fatalf("rebuild source %q: %v", report.Source, err)
			}
			want := "One.\n"
			if test.second {
				want = "One.\n\nIndependent.\n"
			}
			if text, err := service.Text(context.Background(), artifactID); err != nil || text != want {
				t.Fatalf("the rebuilt document reads %q (%v), want %q", text, err, want)
			}
			requireWaitingLog(t, linesHolding(logs.String(), "rebuilt a document's history"), test.edits, 0, 0, test.edits)
		})
	}
}

func TestARebuildReportsWaitingEditsUnknownAfterCompaction(t *testing.T) {
	t.Parallel()
	first := newProofHistory(t, 1).write("One.\n")
	writer := crdt.New(crdt.WithClientID(20))
	text := writer.GetText("unarrived")
	writer.Transact(func(txn *crdt.Transaction) { text.Insert(txn, 0, "a", nil) })
	missing := crdt.EncodeStateAsUpdateV1(writer, nil)
	before := writer.StateVector()
	writer.Transact(func(txn *crdt.Transaction) { text.Insert(txn, 1, "b", nil) })
	second := crdt.EncodeStateAsUpdateV1(writer, before)
	before = writer.StateVector()
	writer.Transact(func(txn *crdt.Transaction) { text.Insert(txn, 2, "c", nil) })
	third := crdt.EncodeStateAsUpdateV1(writer, before)
	for _, test := range []struct {
		name    string
		before  [][]byte
		compact bool
		after   [][]byte
		edits   int
		items   int
		waits   bool
	}{
		{name: "two edits of one client before compaction", before: [][]byte{first, second, third}, edits: 2, items: 2, waits: true},
		{name: "the same edits after compaction", before: [][]byte{first, second, third}, compact: true, edits: -1, items: 2, waits: true},
		{name: "an edit that waits after a compaction of settled edits", before: [][]byte{first, first}, compact: true, after: [][]byte{second}, edits: 1, items: 1, waits: true},
		{name: "a compacted edit and a later one that both wait", before: [][]byte{first, second}, compact: true, after: [][]byte{third}, edits: -1, items: 2, waits: true},
		{name: "compacted edits resolved by the missing dependency", before: [][]byte{first, second, third}, compact: true, after: [][]byte{missing}},
		{name: "resolved edits compacted with nothing waiting", before: [][]byte{first, second, third, missing}, compact: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "One.\n")
			versioned := NewPgVersioned(database)
			appendUpdates(t, versioned, artifactID, test.before...)
			if test.compact {
				if result := compactAged(t, versioned, database, artifactID); result.outcome != compactCompacted {
					t.Fatalf("compact the stored edits: %+v", result)
				}
				if rows := storedUpdateCount(t, database, artifactID); rows != 1 {
					t.Fatalf("compaction left %d rows, want one", rows)
				}
			}
			appendUpdates(t, versioned, artifactID, test.after...)
			source, err := versioned.RebuildSource(context.Background(), artifactID)
			if err != nil || source.Doc == nil {
				t.Fatalf("read the stored text: %+v (%v)", source, err)
			}
			if shown, err := renderDocument(source.Doc); err != nil || shown != "One.\n" {
				t.Fatalf("before the rebuild the document reads %q (%v), want One.", shown, err)
			}
			service, held, logs := newUnloadableService(t, database)
			held.broken.Store(true)
			if report, _, err := rebuildDocument(t, service, artifactID, nil); err != nil || report.Source != FromStoredUpdates {
				t.Fatalf("rebuild source %q: %v", report.Source, err)
			}
			if shown, err := service.Text(context.Background(), artifactID); err != nil || shown != "One.\n" {
				t.Fatalf("after the rebuild the document reads %q (%v), want One.", shown, err)
			}
			clients := 0
			if test.waits {
				clients = 1
			}
			requireWaitingLog(t, linesHolding(logs.String(), "rebuilt a document's history"), test.edits, test.items, clients, 0)
		})
	}
}

func TestACapTriggeredRebuildLogsWaitingEdits(t *testing.T) {
	t.Parallel()
	for _, caller := range []struct {
		kind capRebuildKind
		step bool
	}{
		{kind: capRebuildEdit},
		{kind: capRebuildUpload},
		{step: true},
	} {
		for _, compact := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s step=%t compacted=%t", caller.kind.words().noun, caller.step, compact), func(t *testing.T) {
				t.Parallel()
				database := storetest.Open(t)
				artifactID := createDocument(t, database, "One.\n")
				versioned := NewPgVersioned(database)
				updates, _ := waitingEditUpdates(t, 2)
				appendUpdates(t, versioned, artifactID, updates...)
				edits := 2
				if compact {
					if result := compactAged(t, versioned, database, artifactID); result.outcome != compactCompacted {
						t.Fatalf("compact before the cap-triggered rebuild: %+v", result)
					}
					edits = -1
				}
				service, _, logs := newUnloadableService(t, database)
				var err error
				if caller.step {
					err = joinedWrite(service, func(ctx context.Context) error {
						op, err := service.openLiveOperation(ctx, artifactID)
						if err != nil {
							return err
						}
						defer op.abandon()
						valid, err := service.readForkTree(op.fork)
						if err != nil {
							return err
						}
						op.decisionsStep = true
						_, _, err = service.rebuildUpload(ctx, &op, valid.Node())
						return err
					})
				} else {
					_, err = attemptRebuild(service, artifactID, caller.kind, func() {})
				}
				if err != nil {
					t.Fatalf("the %s rebuild: %v", caller.kind.words().noun, err)
				}
				line := linesHolding(logs.String(), "past the decode cap rebuilt")
				if !strings.Contains(line, "room="+artifactID) {
					t.Errorf("the cap-triggered rebuild logged %q, want its document", line)
				}
				requireWaitingLog(t, line, edits, 12, 2, 2)
				if shown, err := service.Text(context.Background(), artifactID); err != nil || shown != "One.\n" {
					t.Fatalf("the rebuilt document reads %q (%v), want One.", shown, err)
				}
			})
		}
	}
}

func TestARebuildCountsTheGuardedEditThatStillWaits(t *testing.T) {
	t.Parallel()
	for _, compact := range []bool{false, true} {
		t.Run(fmt.Sprintf("compacted=%t", compact), func(t *testing.T) {
			t.Parallel()
			database, versioned, artifactID, _ := storeGuardedHistory(t, false, false)
			edits := 1
			if compact {
				if result := compactAged(t, versioned, database, artifactID); result.outcome != compactCompacted {
					t.Fatalf("compact the guarded history: %+v", result)
				}
				edits = -1
			}
			service, held, logs := newUnloadableService(t, database)
			held.broken.Store(true)
			if report, _, err := rebuildDocument(t, service, artifactID, nil); err != nil || report.Source != FromStoredUpdates {
				t.Fatalf("rebuild source %q: %v", report.Source, err)
			}
			requireWaitingLog(t, linesHolding(logs.String(), "rebuilt a document's history"), edits, 1, 1, 0)
			if text, err := service.Text(context.Background(), artifactID); err != nil || text != "Earlier.\n" {
				t.Fatalf("the rebuilt document reads %q (%v), want Earlier.", text, err)
			}
		})
	}
}

func TestARebuildThatResolvesAClosedIssuesAskKeepsTheDocumentsComment(t *testing.T) {
	t.Parallel()
	requireRebuildResolvesAClosedIssuesAsk(t, func(*Service) {})
}

func requireRebuildResolvesAClosedIssuesAsk(t *testing.T, beforeRebuild func(*Service)) {
	t.Helper()
	const commentID, quote, body = "00000000-0000-4000-8000-000000000073", "Commented words", "Is this so?"
	const picture = "[![shelf](shelf.png)](https://shelves.example)"
	const seed = "Commented words stand here.\n\n" + picture + "\n\n:::ask{#closed-ask urgency=\"med\" multiple=\"false\"}\nShip it?\n\n- Yes: Now.\n- No: Later.\n:::\n"
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "Commented words stand here.\n")
	service, held, _ := newUnloadableService(t, database)
	seedServiceText(t, service, artifactID, seed)
	settleCurrentGeneration(t, service, artifactID)
	commentOnQuote(t, service, artifactID, commentID, quote, body)
	withdrawn := withdrawnAsk(blockAskOn(t, service, artifactID, "closed-ask"), model.Actor{Kind: "user", ID: "alice"})
	closeTestIssue(t, service)
	breakHistory(t, service, held, artifactID)
	resolution, err := json.Marshal(withdrawn.Resolution)
	if err != nil {
		t.Fatalf("encode the withdrawal: %v", err)
	}
	if _, err := database.Pool.Exec(context.Background(), `update asks set state = 'resolved', resolution = $2 where id = $1`, withdrawn.ID, resolution); err != nil {
		t.Fatalf("withdraw the ask: %v", err)
	}
	beforeRebuild(service)

	report, _, err := rebuildDocument(t, service, artifactID, nil)
	if err != nil || report.Source != FromStoredUpdates {
		t.Fatalf("the rebuild took its text from %q (%v), want %q", report.Source, err, FromStoredUpdates)
	}
	tree, err := treeOf(loadDocument(t, NewPgVersioned(database), artifactID).Doc)
	if err != nil {
		t.Fatalf("read the document's tree: %v", err)
	}
	if state, _ := pmdoc.AskOf(blockByID(tree, "closed-ask")).State(); state != pmdoc.AskStateResolved {
		t.Fatalf("the rebuilt document shows the withdrawn ask %q, want it resolved", state)
	}
	requireCommentKept(t, service, artifactID, commentID, quote, body)
	if text, err := documentMarkdown(tree); err != nil || !strings.Contains(text, picture) {
		t.Errorf("the rebuilt document reads %q (%v), want its picture with the link", text, err)
	}
}

func TestARebuildKeepsTheEditThatDeletedAnOpenAsk(t *testing.T) {
	t.Parallel()
	const ask = ":::ask{#deleted-ask urgency=\"med\" multiple=\"false\"}\nShip it?\n\n- Yes: Now.\n- No: Later.\n:::\n\nContext.\n"
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "Context.\n")
	service, held, _ := newUnloadableService(t, database)
	seedServiceText(t, service, artifactID, ask)
	settleCurrentGeneration(t, service, artifactID)
	if state := askState(t, database, artifactID, "deleted-ask"); state != "open" {
		t.Fatalf("the ask is %q before the page deletes it, want open", state)
	}
	editAsConnectedPeer(t, service, artifactID, 1, model.Actor{Kind: "user", ID: "bob"}, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = tree.Children[1:]
		return tree
	})
	waitForLandedAppends(t, service, artifactID)
	breakHistory(t, service, held, artifactID)

	report, _, err := rebuildDocument(t, service, artifactID, nil)
	if err != nil {
		t.Fatalf("rebuild the document: %v", err)
	}
	if report.Source != FromStoredUpdates {
		t.Fatalf("the rebuild took its text from %q, want %q", report.Source, FromStoredUpdates)
	}
	if text, err := service.Text(context.Background(), artifactID); err != nil || text != "Context.\n" {
		t.Fatalf("the rebuilt document reads %q (%v), want it without the ask", text, err)
	}
	settleCurrentGeneration(t, service, artifactID)
	if state := askState(t, database, artifactID, "deleted-ask"); state != "resolved" {
		t.Fatalf("the settlement left the deleted ask %q, want it resolved", state)
	}
}

func TestARebuildOfAClosedIssuesDocumentKeepsItsStoredEdits(t *testing.T) {
	t.Parallel()
	const newest = "Before.\n\nTyped before the close.\n"
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "Before.\n")
	service, held, _ := newUnloadableService(t, database)
	seedServiceText(t, service, artifactID, "Before.\n")
	editAsConnectedPeer(t, service, artifactID, 1, model.Actor{Kind: "user", ID: "bob"}, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = append(tree.Children, parsedBlock(t, "Typed before the close.\n"))
		return tree
	})
	waitForLandedAppends(t, service, artifactID)
	saved := savedVersionsOf(t, service, artifactID)
	closeTestIssue(t, service)
	breakHistory(t, service, held, artifactID)

	report, _, err := rebuildDocument(t, service, artifactID, nil)
	if err != nil {
		t.Fatalf("rebuild the closed issue's document: %v", err)
	}
	requireSource(t, report, FromStoredUpdates, len(saved))
	if text, err := service.Text(context.Background(), artifactID); err != nil || text != newest {
		t.Fatalf("the rebuilt document reads %q (%v), want %q", text, err, newest)
	}
	settleCurrentGeneration(t, service, artifactID)
	if after := savedVersionsOf(t, service, artifactID); after[len(saved)+1] != newest {
		t.Fatalf("the versions after the settlement are %v, want one more than %v, holding %q", after, saved, newest)
	}
}

func TestARebuildFromStoredUpdatesHoldingNewerContentIsRefused(t *testing.T) {
	t.Parallel()
	markdown := "Given text.\n"
	inOrder := func(broken bool) func(*testing.T, *store.Store, string) {
		return func(t *testing.T, database *store.Store, artifactID string) {
			t.Helper()
			first, second, _ := sourceUpdates(t)
			appendUpdates(t, NewPgVersioned(database), artifactID, first, newerElementUpdate(t), second)
			if broken {
				breakStoredUpdate(t, database, artifactID, 3)
			}
		}
	}
	afterAnotherEdit := func(heldBack bool) func(*testing.T, *store.Store, string) {
		return func(t *testing.T, database *store.Store, artifactID string) {
			t.Helper()
			history := makeGuardedHistory(t, false)
			page := copyPageDocument(t, mergeStoredOrder(t, history.base, history.predecessor), 74)
			fragment := page.GetXmlFragment(fragmentName)
			newer := docspeer.Transact(page, func(txn *crdt.Transaction) {
				fragment.InsertElement(txn, fragment.Len(), crdt.NewYXmlElement("element_of_a_later_build"))
			})
			persist := NewPgVersioned(database)
			appendUpdates(t, persist, artifactID, history.base)
			if !heldBack {
				appendUpdates(t, persist, artifactID, newer)
			} else if _, _, err := persist.AppendGuardedUpdate(context.Background(), artifactID, BrowserUpdate{Update: newer}); err != nil {
				t.Fatalf("append the edit that the server holds back: %v", err)
			}
			appendUpdates(t, persist, artifactID, history.predecessor)
		}
	}
	for _, test := range []struct {
		name     string
		markdown *string
		// unreadable is whether the stored history itself fails to load; the test holds the others unloadable.
		unreadable bool
		store      func(*testing.T, *store.Store, string)
	}{
		{"with no new text", nil, false, inOrder(false)},
		{"with the text that a person gives", &markdown, false, inOrder(false)},
		{"with an update after it that does not decode", nil, true, inOrder(true)},
		{"in an update after one that does not decode", nil, true, func(t *testing.T, database *store.Store, artifactID string) {
			t.Helper()
			first, second, _ := sourceUpdates(t)
			appendUpdates(t, NewPgVersioned(database), artifactID, first, second, newerElementUpdate(t))
			breakStoredUpdate(t, database, artifactID, 2)
		}},
		{"in an edit stored before the one it follows", nil, false, afterAnotherEdit(false)},
		{"in an edit that the server held back for the one it follows", nil, false, afterAnotherEdit(true)},
		{"in an edit that the server held back, with an update after it that does not decode", nil, true, func(t *testing.T, database *store.Store, artifactID string) {
			t.Helper()
			afterAnotherEdit(true)(t, database, artifactID)
			last, _, _ := sourceUpdates(t)
			appendUpdates(t, NewPgVersioned(database), artifactID, last)
			breakStoredUpdate(t, database, artifactID, 4)
		}},
		{"beside an edit that the server held back and that does not decode", nil, true, func(t *testing.T, database *store.Store, artifactID string) {
			t.Helper()
			history, persist := makeGuardedHistory(t, false), NewPgVersioned(database)
			appendUpdates(t, persist, artifactID, history.base)
			if _, _, err := persist.AppendGuardedUpdate(context.Background(), artifactID, BrowserUpdate{Update: history.update}); err != nil {
				t.Fatalf("append the edit that the server holds back: %v", err)
			}
			appendUpdates(t, persist, artifactID, newerElementUpdate(t))
			breakStoredUpdate(t, database, artifactID, 2)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "One.\n")
			test.store(t, database, artifactID)
			service, held, _ := newUnloadableService(t, database)
			held.broken.Store(!test.unreadable)
			history, saved := historyCountOf(t, service, artifactID), savedVersionsOf(t, service, artifactID)

			_, _, err := rebuildDocument(t, service, artifactID, test.markdown)
			if !errors.Is(err, ErrDocNewerContent) {
				t.Fatalf("the rebuild answered %v, want ErrDocNewerContent", err)
			}
			message := err.Error()
			if !strings.Contains(message, "can be rebuilt once a build that knows the element serves again") || strings.Contains(message, "Try again in one minute") {
				t.Fatalf("the refusal says %q, want that the document can be rebuilt once a build that knows the element serves again", message)
			}
			if after := historyCountOf(t, service, artifactID); after != history {
				t.Fatalf("the refused rebuild left the history %+v, want %+v", after, history)
			}
			if after := savedVersionsOf(t, service, artifactID); !maps.Equal(after, saved) {
				t.Fatalf("the refused rebuild left the versions %v, want %v", after, saved)
			}
			if retired, err := readRetiredClients(context.Background(), database.Pool, artifactID); err != nil || len(retired) != 0 {
				t.Fatalf("the refused rebuild recorded the old clients %v (%v), want none", retired, err)
			}
		})
	}
}

func TestARebuildStartsFromTheSavedVersionWhereTheStoredUpdatesGiveNoDocument(t *testing.T) {
	t.Parallel()
	first, _, waiting := sourceUpdates(t)
	noText := crdt.New(crdt.WithClientID(5))
	other := noText.GetMap("other")
	noText.Transact(func(txn *crdt.Transaction) { other.Set(txn, "key", "value") })
	page := copyPageDocument(t, first, 6)
	fragment := page.GetXmlFragment(fragmentName)
	newer := docspeer.Transact(page, func(txn *crdt.Transaction) {
		fragment.InsertElement(txn, fragment.Len(), crdt.NewYXmlElement("element_of_a_later_build"))
	})
	for _, test := range []struct {
		name          string
		update, waits []byte
		broken        bool
	}{
		{"a tree outside the schema", outsideSchemaUpdate(t), waiting, false},
		{"no text", crdt.EncodeStateAsUpdateV1(noText, nil), waiting, false},
		{"an update that does not decode, with newer content in the edit that waits for it", first, newer, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "Saved.\n")
			appendUpdates(t, NewPgVersioned(database), artifactID, test.update, test.waits)
			if test.broken {
				breakStoredUpdate(t, database, artifactID, 1)
			}
			service, held, logs := newUnloadableService(t, database)
			held.broken.Store(!test.broken)

			report, written, err := rebuildDocument(t, service, artifactID, nil)
			if err != nil {
				t.Fatalf("rebuild the document: %v", err)
			}
			requireSource(t, report, FromSavedVersion, 1)
			if written.Wrote {
				t.Fatal("the rebuild from the saved version wrote a version")
			}
			if text, err := service.Text(context.Background(), artifactID); err != nil || text != "Saved.\n" {
				t.Fatalf("the rebuilt document reads %q (%v), want its saved version", text, err)
			}
			line := linesHolding(logs.String(), "rebuilt a document's history")
			if !strings.Contains(line, "source=saved_version") || !strings.Contains(line, "refused=") {
				t.Fatalf("the rebuild logged %q, want its source and the reason", line)
			}
			if test.broken {
				requireWaitingLog(t, line, 1, 1, 1, 0)
			} else if !strings.Contains(line, "waiting_items=") || strings.Contains(line, "waiting_items=0") {
				t.Fatalf("the rebuild logged %q, want the items that waited", line)
			}
		})
	}
}

func TestAPageThatHoldsBothHistoriesIsClosed(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "Words.\n")
	old := newProofHistory(t, 7).write("Words.\n")
	appendUpdates(t, NewPgVersioned(database), artifactID, old)
	service, held, _ := newUnloadableService(t, database)
	server := newTestServer(t, service)
	held.broken.Store(true)
	if _, _, err := rebuildDocument(t, service, artifactID, nil); err != nil {
		t.Fatalf("rebuild the document: %v", err)
	}
	rebuilt := loadDocument(t, NewPgVersioned(database), artifactID)
	page := newProofHistory(t, 8, old, crdt.EncodeStateAsUpdateV1(rebuilt.Doc, nil)).doc
	requireClosedAsRebuilt(t, joinPage(t, server.URL, artifactID, page))
}

func TestRebuildSourceLeavesOutGuardedRanges(t *testing.T) {
	t.Parallel()
	t.Run("each update decodes", func(t *testing.T) {
		t.Parallel()
		_, versioned, artifactID, history := storeGuardedHistory(t, true, true)
		source, err := versioned.RebuildSource(context.Background(), artifactID)
		if err != nil || source.Doc == nil {
			t.Fatalf("read the source: %+v, %v", source, err)
		}
		requireGuardedClient(t, crdt.EncodeStateAsUpdateV1(source.Doc, nil), history.client, history.clock, false)
		if held, refused, err := storedText(source, maxUpdateItems); err != nil || refused != nil || held.tree == nil {
			t.Fatalf("read the stored text without the guarded part: %v, %v", refused, err)
		}
	})
	t.Run("the update that holds one does not decode", func(t *testing.T) {
		t.Parallel()
		database, _, artifactID, _ := storeGuardedHistory(t, true, true)
		breakStoredUpdate(t, database, artifactID, 2)
		service := newTestServiceOn(t, database)
		service.settle = time.Hour
		report, _, err := rebuildDocument(t, service, artifactID, nil)
		if err != nil {
			t.Fatalf("rebuild the document: %v", err)
		}
		requireSource(t, report, FromSavedVersion, 1)
		if text, err := service.Text(context.Background(), artifactID); err != nil || text != "Earlier.\n" {
			t.Fatalf("the rebuilt document reads %q (%v), want its saved version", text, err)
		}
		retired, err := readRetiredClients(context.Background(), database.Pool, artifactID)
		if want := map[crdt.ClientID]struct{}{70: {}, 71: {}}; err != nil || !maps.Equal(retired, want) {
			t.Fatalf("the rebuild recorded the old clients %v (%v), want those of the updates that decode, %v", retired, err, want)
		}
	})
}

func TestARebuildKeepsTheWordsThatAColdReadShows(t *testing.T) {
	t.Parallel()
	for _, invalid := range []bool{false, true} {
		t.Run(fmt.Sprint("the guarded part is refused=", invalid), func(t *testing.T) {
			t.Parallel()
			database, versioned, artifactID, _ := storeGuardedHistory(t, invalid, true)
			shown, err := renderDocument(loadDocument(t, versioned, artifactID).Doc)
			if err != nil || strings.Contains(shown, "landed") == invalid {
				t.Fatalf("a cold read before the rebuild shows %q (%v), want the guarded words only where the part is not refused", shown, err)
			}
			service, held, _ := newUnloadableService(t, database)
			held.broken.Store(true)
			report, _, err := rebuildDocument(t, service, artifactID, nil)
			if err != nil || report.Source != FromStoredUpdates {
				t.Fatalf("the rebuild took its text from %q (%v), want %q", report.Source, err, FromStoredUpdates)
			}
			if text, err := service.Text(context.Background(), artifactID); err != nil || text != shown {
				t.Fatalf("the rebuilt document reads %q (%v), want what a cold read showed: %q", text, err, shown)
			}
			if left := guardedMarkerCount(t, database, artifactID); left != 0 {
				t.Fatalf("the new history holds %d guarded ranges of the old one", left)
			}
		})
	}
}
