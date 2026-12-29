package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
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
	newer, undecodable := newerElementUpdate(t), []byte{0xff}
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
		{name: "the history stops at an update that cannot be cut", updates: [][]byte{first}, ends: fmt.Errorf("%w: cut", ErrDocumentUnloadable), refused: "cut", clients: []crdt.ClientID{1}},
		{name: "newer content stands before an update that does not decode", updates: [][]byte{newer, undecodable}, fails: ErrDocNewerContent},
		{name: "newer content stands before an update that cannot be cut", updates: [][]byte{newer}, ends: fmt.Errorf("%w: cut", ErrDocumentUnloadable), fails: ErrDocNewerContent},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			source, err := readRebuildSource(func(use func([]byte) error) error {
				if err := memoryUpdates(context.Background(), test.updates)(use); err != nil {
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
				if source.Doc != nil || source.Refused == nil || !strings.Contains(source.Refused.Error(), test.refused) {
					t.Fatalf("the source is %+v, want no document and a refusal naming %q", source, test.refused)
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
			source, err := readRebuildSource(memoryUpdates(context.Background(), test.updates), maxUpdateItems)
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
	if _, err := stateWithGuarded([]byte{0xff}, guarded, maxUpdateItems); !errors.Is(err, ErrDocumentUnloadable) {
		t.Fatalf("join a guarded part to a state that does not decode: %v, want ErrDocumentUnloadable", err)
	}
	if _, err := stateWithGuarded(emptyUpdateV1, []byte{0xff}, maxUpdateItems); !errors.Is(err, ErrDocumentUnloadable) {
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

func (s *unloadableStore) RebuildSource(ctx context.Context, room string) (RebuildSource, error) {
	source, err := s.VersionedStore.RebuildSource(ctx, room)
	if s.afterSourceRead != nil {
		s.afterSourceRead()
	}
	return source, err
}

func (s *unloadableStore) RebuildTx(ctx context.Context, tx pgx.Tx, room string, loaded persistence.Version, generation int64, seed []byte) (RebuildReport, error) {
	report, err := s.VersionedStore.RebuildTx(ctx, tx, room, loaded, generation, seed)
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
	deps.Persistence, deps.Logger, deps.Settle = held, logger, time.Hour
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
	requireCommentKept(t, service, artifactID, commentID, quote, body)
	if line := linesHolding(logs.String(), "rebuilt a document's history"); !strings.Contains(line, "source=stored_updates") || !strings.Contains(line, "waiting_items=0") || !strings.Contains(line, artifactID) {
		t.Fatalf("the rebuild logged %q, want the document, its source and no waiting item", line)
	}

	settleCurrentGeneration(t, service, artifactID)
	after := savedVersionsOf(t, service, artifactID)
	number := len(saved) + 1
	if len(after) != number || after[number] != newest {
		t.Fatalf("the versions after the settlement are %v, want one more than %v, holding %q", after, saved, newest)
	}
	if authors := versionAuthors(t, database, artifactID, number); len(authors) != 1 || !bob.SameAs(authors[0]) {
		t.Fatalf("version %d is credited to %+v, want bob alone, who typed", number, authors)
	}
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

func TestARebuildThatLostToAnotherOneIsRefusedAndChangesNothing(t *testing.T) {
	t.Parallel()
	const sentence = "Words of the old history."
	for _, test := range []struct {
		name    string
		replace func(t *testing.T, database *store.Store, artifactID string)
	}{
		{"another process rebuilds the document", func(t *testing.T, database *store.Store, artifactID string) {
			other, held, _ := newUnloadableService(t, storetest.SecondProcess(t, database))
			held.broken.Store(true)
			if _, _, err := rebuildDocument(t, other, artifactID, nil); err != nil {
				t.Fatalf("rebuild the document in the other process: %v", err)
			}
		}},
		{"a new history stands at the same head", func(t *testing.T, database *store.Store, artifactID string) {
			stored, err := ReadRoomHead(context.Background(), database.Pool, artifactID)
			if err != nil {
				t.Fatalf("read the document's room head: %v", err)
			}
			replaceHistoryAtSameHead(t, database, artifactID, stored.Generation+1, stored.Head, sentence+"\n")
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			artifactID := createDocument(t, database, sentence+"\n")
			appendUpdates(t, NewPgVersioned(database), artifactID, newProofHistory(t, 7).write(sentence+"\n"))
			service, held, _ := newUnloadableService(t, database)
			held.broken.Store(true)
			standing := func() (RoomHead, []historyRow, map[crdt.ClientID]struct{}) {
				head, err := ReadRoomHead(context.Background(), database.Pool, artifactID)
				if err != nil {
					t.Fatalf("read the document's room head: %v", err)
				}
				retired, err := readRetiredClients(context.Background(), database.Pool, artifactID)
				if err != nil {
					t.Fatalf("read the old history's clients: %v", err)
				}
				return head, storedHistory(t, database, artifactID), retired
			}
			var head RoomHead
			var history []historyRow
			var retired map[crdt.ClientID]struct{}
			held.afterSourceRead = func() {
				test.replace(t, database, artifactID)
				head, history, retired = standing()
			}

			_, _, err := rebuildDocument(t, service, artifactID, nil)
			if !errors.Is(err, ErrDocumentLive) || !strings.Contains(err.Error(), "changed while it was being rebuilt") {
				t.Fatalf("the rebuild that lost answered %v, want ErrDocumentLive, because the document changed meanwhile", err)
			}
			headAfter, historyAfter, retiredAfter := standing()
			if headAfter != head || !slices.EqualFunc(historyAfter, history, historyRow.equal) || !maps.Equal(retiredAfter, retired) {
				t.Fatalf("the rebuild that lost left the document at %+v with %d updates and the old clients %v, want %+v, %d and %v as the winner left them",
					headAfter, len(historyAfter), retiredAfter, head, len(history), retired)
			}
			requireOnce(t, "the document", storedMarkdown(t, database, artifactID), sentence)
		})
	}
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
}

func TestARebuildThatResolvesAClosedIssuesAskKeepsTheDocumentsComment(t *testing.T) {
	t.Parallel()
	const commentID, quote, body = "00000000-0000-4000-8000-000000000073", "Commented words", "Is this so?"
	const seed = "Commented words stand here.\n\n:::ask{#closed-ask urgency=\"med\" multiple=\"false\"}\nShip it?\n\n- Yes: Now.\n- No: Later.\n:::\n"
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
	for _, test := range []struct {
		name     string
		markdown *string
		broken   bool
	}{
		{"with no new text", nil, false},
		{"with the text that a person gives", &markdown, false},
		{"with an update after it that does not decode", nil, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "One.\n")
			first, second, _ := sourceUpdates(t)
			appendUpdates(t, NewPgVersioned(database), artifactID, first, newerElementUpdate(t), second)
			if test.broken {
				breakStoredUpdate(t, database, artifactID, 3)
			}
			service, held, _ := newUnloadableService(t, database)
			held.broken.Store(true)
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
	_, _, waiting := sourceUpdates(t)
	noText := crdt.New(crdt.WithClientID(5))
	other := noText.GetMap("other")
	noText.Transact(func(txn *crdt.Transaction) { other.Set(txn, "key", "value") })
	for _, test := range []struct {
		name   string
		update []byte
	}{
		{"a tree outside the schema", outsideSchemaUpdate(t)},
		{"no text", crdt.EncodeStateAsUpdateV1(noText, nil)},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "Saved.\n")
			appendUpdates(t, NewPgVersioned(database), artifactID, test.update, waiting)
			service, held, logs := newUnloadableService(t, database)
			held.broken.Store(true)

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
			if !strings.Contains(line, "source=saved_version") || !strings.Contains(line, "refused=") || !strings.Contains(line, "waiting_items=") || strings.Contains(line, "waiting_items=0") {
				t.Fatalf("the rebuild logged %q, want its source, the reason and the items that waited", line)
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
	})
}
