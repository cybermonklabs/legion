package docs

import (
	"bytes"
	"context"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestAColdWriteLoadsNoRoom(t *testing.T) {
	t.Parallel()
	for _, conditional := range []bool{false, true} {
		name := "unconditional"
		if conditional {
			name = "conditional"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newTestService(t)
			service.settle = stagedAhead
			seedServiceText(t, service, artifactID, "Alpha paragraph.\n\nBravo paragraph.\n")
			closeDocumentRoom(t, service, artifactID)
			ops := []model.EditOp{{Op: "replace", Find: "Bravo", With: "Charlie"}}
			var precondition *model.EditPrecondition
			if conditional {
				token := documentToken(t, service, artifactID)
				closeDocumentRoom(t, service, artifactID)
				precondition = &model.EditPrecondition{Document: token}
			}
			var write *liveWrite
			var ledger *Ledger
			err := joinedWrite(service, func(ctx context.Context) error {
				if _, err := service.ApplyOps(ctx, artifactID, ops, model.Actor{Kind: "user", ID: "alice"}, precondition); err != nil {
					return err
				}
				if service.srv.GetDoc(artifactID) != nil {
					t.Error("the write loaded the document's room before it committed")
				}
				write, ledger = joinedLiveWrite(ctx, artifactID), ledgerFrom(ctx)
				if write == nil || write.fork == nil || !write.cold {
					t.Errorf("the write's fork is not the stored document's: %+v", write)
				}
				return nil
			})
			if err != nil {
				t.Fatalf("apply the edit: %v", err)
			}
			if write.fork != nil || write.tree != nil || write.updates != nil || write.renderings != nil || write.forkMarkdown != nil {
				t.Error("the committed write kept its fork, its rendering, its updates or the renderings beside them")
			}
			if service.roomHeld(artifactID) {
				t.Fatal("the published write loaded a room of the document")
			}
			if lost, verdict := ledger.LostOps(artifactID); !verdict || len(lost) != 0 {
				t.Fatalf("the write's lost operations = %v (verdict %t), want none, judged on the store", lost, verdict)
			}
			got, err := service.Text(context.Background(), artifactID)
			if err != nil {
				t.Fatalf("read the document: %v", err)
			}
			if want := "Alpha paragraph.\n\nCharlie paragraph.\n"; got != want {
				t.Fatalf("document = %q, want %q", got, want)
			}
		})
	}
}

// A cold write forks the document its load decoded to read the stored updates back, not a second
// decode of the update the load answers (loadDecoded). That fork is the document buildFork makes of
// the update: the client ID, the state, the parked structs, the text and the update an edit of it
// makes are the same. So is the document a published write is judged on at the stored head, and the
// loss lostAtStoredHead finds in it, after that head moved past the room's previous load.
func TestAColdForkIsTheDocumentItsLoadedUpdateDecodesTo(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = stagedAhead
	ctx := context.Background()
	seedServiceText(t, service, artifactID, "Alpha paragraph.\n")
	closeDocumentRoom(t, service, artifactID)
	forked := map[*liveWrite]bool{}
	service.checkRendering = func(at string, write *liveWrite) {
		if at != "fork" || write.artifactID != artifactID || !write.cold || len(write.updates) > 0 || forked[write] {
			return
		}
		forked[write] = true
		loaded, err := service.persistence.Load(ctx, artifactID)
		if err != nil {
			t.Errorf("load the stored document beside write %d's fork: %v", len(forked), err)
			return
		}
		what := fmt.Sprintf("write %d's fork", len(forked))
		want := decodedFork(t, what, write.clientID, loaded.Update)
		if write.fork.ClientID() != want.ClientID() {
			t.Errorf("%s writes as client %d, buildFork's document as %d", what, write.fork.ClientID(), want.ClientID())
		}
		requireSameDocument(t, what, write.fork, want)
	}
	const writes = 4
	for index := 1; index <= writes; index++ {
		insert := []model.EditOp{{Op: "insert", After: "end", Markdown: fmt.Sprintf("# Write %d\n", index)}}
		if _, err := joinedApplyOps(service, artifactID, insert, model.Actor{Kind: "user", ID: "alice"}, nil); err != nil {
			t.Fatalf("write %d: %v", index, err)
		}
		if service.roomHeld(artifactID) {
			t.Fatalf("write %d loaded a room of the document, and no later write forks the stored document", index)
		}
	}
	service.checkRendering = nil
	if len(forked) != writes {
		t.Fatalf("%d of %d writes forked the stored document cold", len(forked), writes)
	}
	text, err := service.Text(ctx, artifactID)
	if err != nil || !strings.HasPrefix(text, "Alpha paragraph.\n") || strings.Count(text, "# Write ") != writes {
		t.Fatalf("document = %q (%v), want the seeded paragraph and the %d written headings", text, err, writes)
	}
	if rows := storedUpdateCount(t, service.store, artifactID); rows < 2 {
		t.Fatalf("the document holds %d stored update(s), want the writes' rows beside the seed's: one update is not folded", rows)
	}

	if _, decoded, err := service.loadFork(ctx, artifactID, crdt.NewClientID()); err != nil || decoded == nil {
		t.Fatalf("a fork's load of the stored updates answered document %v (%v), want the one it read back", decoded, err)
	}
	fresh := crdt.NewClientID()
	fork, want := coldForkBeside(t, service, artifactID, fresh)
	if fork.ClientID() != fresh || want.ClientID() != fresh {
		t.Fatalf("a cold fork as client %d writes as %d, buildFork's document as %d", fresh, fork.ClientID(), want.ClientID())
	}
	requireSameDocument(t, "a cold fork", fork, want)
	requireSameEdit(t, "a cold fork", fork, want)

	head, deletes := storedHeadAndDeletes(t, service, artifactID)
	released := &liveWrite{artifactID: artifactID, clientID: crdt.NewClientID(), state: newRoomState()}
	first, err := service.coldFork(ctx, released, head, deletes)
	if err != nil {
		t.Fatalf("fork the stored document cold: %v", err)
	}
	written := editOf(first)
	released.updates = [][]byte{written}
	released.releaseFork()
	client := released.clientID
	rebuilt, err := service.rebuildFork(ctx, released)
	if err != nil {
		t.Fatalf("rebuild the released cold fork: %v", err)
	}
	if released.fork != rebuilt || released.clientID != rebuilt.ClientID() {
		t.Fatalf("the rebuilt fork is not the write's, or writes as client %d beside the write's %d", rebuilt.ClientID(), released.clientID)
	}
	loaded, err := service.persistence.Load(ctx, artifactID)
	if err != nil {
		t.Fatal(err)
	}
	want = decodedFork(t, "the stored document", client, loaded.Update)
	if err := crdt.ApplyUpdateV1(want, written, nil); err != nil {
		t.Fatal(err)
	}
	requireSameDocument(t, "a released cold fork rebuilt with the write's update", rebuilt, want)

	versioned := NewPgVersioned(service.store)
	for _, caps := range []struct {
		store, caller int
		reused        bool
	}{
		{maxUpdateItems, maxUpdateItems, true},
		{testPendingItems, maxUpdateItems, true},
		{maxUpdateItems, testPendingItems, false},
		{0, 1, false},
	} {
		versioned.maxPendingItems = caps.store
		if _, decoded, err := loadDecoded(ctx, versioned, artifactID, caps.caller); err != nil || (decoded != nil) != caps.reused {
			t.Fatalf("a load for a pending cap of %d from a store whose cap is %d answered document %v (%v), want one: %t", caps.caller, caps.store, decoded, err, caps.reused)
		}
	}

	stored := newDocumentCopy()
	loaded, err = service.persistence.Load(ctx, artifactID)
	if err != nil {
		t.Fatal(err)
	}
	if err := crdt.ApplyUpdateV1(stored, loaded.Update, nil); err != nil {
		t.Fatal(err)
	}
	var writer crdt.ClientID
	clocks := stored.StateVector()
	for client, clock := range clocks {
		if clock > clocks[writer] {
			writer = client
		}
	}
	if clocks[writer] == 0 {
		t.Fatalf("the stored document's state vector %v names no client that wrote it", clocks)
	}
	fork, want = coldForkBeside(t, service, artifactID, writer)
	if fork.ClientID() == writer || want.ClientID() == writer {
		t.Fatalf("a cold fork as client %d, which wrote the stored history, writes as %d, buildFork's document as %d; want both moved off it", writer, fork.ClientID(), want.ClientID())
	}
	requireSameDocument(t, "a cold fork as a client of the stored history", fork, want)

	missing := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(missing, loaded.Update, nil); err != nil {
		t.Fatal(err)
	}
	missing.Transact(typeParagraph(missing, "Never stored."))
	before := missing.StateVector()
	missing.Transact(typeParagraph(missing, "Parked behind it."))
	if _, err := service.persistence.pgVersioned().AppendUpdate(ctx, artifactID, crdt.EncodeStateAsUpdateV1(missing, before)); err != nil {
		t.Fatalf("store an update whose origin the store lacks: %v", err)
	}
	fork, want = coldForkBeside(t, service, artifactID, fresh)
	requireSameDocument(t, "a cold fork of a history that parks", fork, want)
	if want.PendingStats().Items == 0 {
		t.Fatal("a decode of the update whose origin the store lacks parks nothing; nothing parked is compared")
	}
	requireSameEdit(t, "a cold fork of a history that parks", fork, want)

	prior, decoded, err := service.loadFork(ctx, artifactID, crdt.NewClientID())
	if err != nil || decoded == nil {
		t.Fatalf("a write's fork load of the stored updates answered document %v (%v), want the one it read back", decoded, err)
	}
	check := storeParagraphPast(t, service, artifactID, prior.Update)
	if service.roomHeld(artifactID) {
		t.Fatal("a room of the document is resident, so lostAtStoredHead judges the room, not a load of the stored head")
	}
	rooms, err := service.store.Pool.Rooms()
	if err != nil {
		t.Fatal(err)
	}
	judgedLost, err := service.lostAtStoredHead(ctx, rooms, &liveWrite{artifactID: artifactID, loss: check}, false)
	if err != nil {
		t.Fatalf("judge the paragraph stored after the fork's load: %v", err)
	}
	atHead, err := service.persistence.Load(ctx, artifactID)
	if err != nil {
		t.Fatal(err)
	}
	priorLost, priorErr := check.lost(storedDocument(t, prior.Update))
	headLost, headErr := check.lost(storedDocument(t, atHead.Update))
	if priorErr != nil || headErr != nil || len(priorLost) == 0 || len(headLost) != 0 {
		t.Fatalf("the paragraph stored after the fork's load is lost %v (%v) in a decode of that load and %v (%v) in a decode of the stored head, want lost in the first alone: nothing tells the two loads apart", priorLost, priorErr, headLost, headErr)
	}
	if !reflect.DeepEqual(judgedLost, headLost) {
		t.Errorf("lostAtStoredHead finds the paragraph stored after the room's previous load lost %v, a decode of the stored head it loads %v", judgedLost, headLost)
	}

	storeParagraphPast(t, service, artifactID, atHead.Update)
	moved, judged, err := loadDecoded(ctx, service.persistence, artifactID, maxUpdateItems)
	if err != nil || judged == nil {
		t.Fatalf("the published write's load of the stored updates answered document %v (%v), want the one it read back", judged, err)
	}
	if bytes.Equal(moved.Update, atHead.Update) {
		t.Fatal("the stored head did not move past the room's previous load; nothing tells the two loads apart")
	}
	requireSameDocument(t, "the document a published write is judged on after the stored head moved", judged, storedDocument(t, moved.Update))
}

// An eligible cold fork, its rebuild after a release, and the judgment of a published write at the
// stored head each decode the state their load answers once, in the load's read-back, and use that
// document; the fork and its rebuild carry that load's history generation. A caller that decodes
// the answered state again passes the equality checks above; this test counts the decodes of those
// bytes instead. Not parallel: it is what storedStateDecodes reports to, and that hook has one
// receiver.
func TestAnEligibleColdLoadDecodesItsAnsweredStateOnce(t *testing.T) {
	service, artifactID := newTestService(t)
	service.settle = stagedAhead
	ctx := context.Background()
	seedServiceText(t, service, artifactID, "Alpha paragraph.\n")
	closeDocumentRoom(t, service, artifactID)
	insert := []model.EditOp{{Op: "insert", After: "end", Markdown: "# Written\n"}}
	if _, err := joinedApplyOps(service, artifactID, insert, model.Actor{Kind: "user", ID: "alice"}, nil); err != nil {
		t.Fatalf("write: %v", err)
	}
	if rows := storedUpdateCount(t, service.store, artifactID); rows < 2 {
		t.Fatalf("the document holds %d stored update(s), want two or more: one update is not folded", rows)
	}
	written, err := service.persistence.Load(ctx, artifactID)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.persistence.pgVersioned().PruneAfter(ctx, artifactID, written.Version+3, nil); err != nil {
		t.Fatalf("record the history's generation in its room state row (a prune above the head removes nothing): %v", err)
	}
	if _, decoded, err := service.loadFork(ctx, artifactID, crdt.NewClientID()); err != nil || decoded == nil {
		t.Fatalf("a fork's load answered document %v (%v), want the one it read back: the load is not eligible, so one decode proves no reuse", decoded, err)
	}

	var mu sync.Mutex
	var states [][]byte
	note := func(state []byte) {
		mu.Lock()
		states = append(states, bytes.Clone(state))
		mu.Unlock()
	}
	decodesOnce := func(what string, run func() error) {
		t.Helper()
		mu.Lock()
		states = nil
		mu.Unlock()
		storedStateDecodes.Store(&note)
		err := run()
		storedStateDecodes.Store(nil)
		mu.Lock()
		decoded := states
		mu.Unlock()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		answered, err := service.persistence.Load(ctx, artifactID)
		if err != nil {
			t.Fatal(err)
		}
		same := 0
		for _, state := range decoded {
			if bytes.Equal(state, answered.Update) {
				same++
			}
		}
		if same != 1 {
			t.Errorf("%s decoded the %d bytes of state its load answered %d times, want once, in the load's read-back", what, len(answered.Update), same)
		}
	}

	head, deletes := storedHeadAndDeletes(t, service, artifactID)
	write := &liveWrite{artifactID: artifactID, clientID: crdt.NewClientID(), state: newRoomState()}
	var fork *crdt.Doc
	decodesOnce("a cold fork", func() (err error) {
		fork, err = service.coldFork(ctx, write, head, deletes)
		return err
	})
	if head.generation == 0 {
		t.Fatal("the stored history stands at generation 0, so a fork that dropped its load's generation reads the same")
	}
	if write.generation != head.generation {
		t.Errorf("a cold fork of the handed document carries history generation %d, want its load's %d", write.generation, head.generation)
	}
	write.updates = [][]byte{editOf(fork)}
	write.releaseFork()
	write.generation = 0
	decodesOnce("the rebuild of a released cold fork", func() error {
		_, err := service.rebuildFork(ctx, write)
		return err
	})
	if write.generation != head.generation {
		t.Errorf("the rebuild of a released cold fork carries history generation %d, want its load's %d", write.generation, head.generation)
	}

	stored, err := service.persistence.Load(ctx, artifactID)
	if err != nil {
		t.Fatal(err)
	}
	check := storeParagraphPast(t, service, artifactID, stored.Update)
	if service.roomHeld(artifactID) {
		t.Fatal("a room of the document is resident, so lostAtStoredHead judges the room, not a load of the stored head")
	}
	rooms, err := service.store.Pool.Rooms()
	if err != nil {
		t.Fatal(err)
	}
	decodesOnce("the judgment of a published write at the stored head", func() error {
		_, err := service.lostAtStoredHead(ctx, rooms, &liveWrite{artifactID: artifactID, loss: check}, false)
		return err
	})
}

// A cold fork through a store that wraps PgVersioned is a decode of the update the wrapper answers,
// whatever the wrapper did in place to the bytes of the load under it, and whichever other room it
// loaded after it: only PgVersioned's own load hands over the document it read back.
func TestAColdForkThroughAWrappedStoreDecodesTheUpdateTheWrapperAnswers(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createIssueDocument(t, database, 1, "# First")
	other := createIssueDocument(t, database, 2, "# First")
	wrapped := &rewritingLoads{VersionedStore: NewPgVersioned(database)}
	deps := testServiceDeps(database)
	deps.Persistence, deps.Settle = wrapped, stagedAhead
	service := New(deps)
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, context.Background(), service); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	ctx := context.Background()
	for _, room := range []struct{ id, text string }{{artifactID, "Alpha paragraph.\n"}, {other, "Other paragraph.\n"}} {
		seedServiceText(t, service, room.id, room.text)
		closeDocumentRoom(t, service, room.id)
		insert := []model.EditOp{{Op: "insert", After: "end", Markdown: "# Written\n"}}
		if _, err := joinedApplyOps(service, room.id, insert, model.Actor{Kind: "user", ID: "alice"}, nil); err != nil {
			t.Fatalf("write to %s: %v", room.id, err)
		}
		if _, decoded, err := loadDecoded(ctx, wrapped.VersionedStore, room.id, maxUpdateItems); err != nil || decoded == nil {
			t.Fatalf("PgVersioned's own load of %s answered document %v (%v), want the one it read back", room.id, decoded, err)
		}
	}
	t.Run("loads another room after", func(t *testing.T) {
		wrapped.alsoLoad.Store(&other)
		defer wrapped.alsoLoad.Store(nil)
		fork, want := coldForkBeside(t, service, artifactID, crdt.NewClientID())
		requireSameDocument(t, "a cold fork through a store that loads another room after", fork, want)
		if text, err := renderDocument(fork); err != nil || !strings.Contains(text, "Alpha paragraph.") {
			t.Fatalf("the fork reads %q (%v), want the document's own seeded paragraph", text, err)
		}
	})
	t.Run("rewritten in place", func(t *testing.T) {
		wrapped.rewrite.Store(true)
		defer wrapped.rewrite.Store(false)
		fork, want := coldForkBeside(t, service, artifactID, crdt.NewClientID())
		requireSameDocument(t, "a cold fork through a store that rewrites its load in place", fork, want)
		if text, err := renderDocument(fork); err != nil || !strings.Contains(text, "Bravo paragraph.") {
			t.Fatalf("the fork reads %q (%v), want the wrapper's rewrite of the seeded paragraph", text, err)
		}
	})
}

type rewritingLoads struct {
	VersionedStore
	rewrite  atomic.Bool
	alsoLoad atomic.Pointer[string]
}

func (s *rewritingLoads) LoadRoom(ctx context.Context, room string) (StoredLoad, error) {
	loaded, err := s.VersionedStore.LoadRoom(ctx, room)
	if err != nil {
		return loaded, err
	}
	if at := bytes.Index(loaded.Update, []byte("Alpha paragraph.")); s.rewrite.Load() && at >= 0 {
		copy(loaded.Update[at:], "Bravo paragraph.")
	}
	if also := s.alsoLoad.Load(); also != nil && *also != room {
		if _, err := s.VersionedStore.Load(ctx, *also); err != nil {
			return StoredLoad{}, err
		}
	}
	return loaded, nil
}

func (s *rewritingLoads) Load(ctx context.Context, room string) (persistence.LoadResult, error) {
	loaded, err := s.LoadRoom(ctx, room)
	if err != nil {
		return persistence.LoadResult{}, err
	}
	return loaded.loadResult(), nil
}

func coldForkBeside(t *testing.T, service *Service, artifactID string, client crdt.ClientID) (fork, want *crdt.Doc) {
	t.Helper()
	ctx := context.Background()
	head, deletes := storedHeadAndDeletes(t, service, artifactID)
	write := &liveWrite{artifactID: artifactID, clientID: client, state: newRoomState()}
	fork, err := service.coldFork(ctx, write, head, deletes)
	if err != nil {
		t.Fatalf("fork the stored document cold: %v", err)
	}
	if write.clientID != fork.ClientID() || !write.cold {
		t.Fatalf("the write's client ID = %d, cold %t; its fork's client ID = %d", write.clientID, write.cold, fork.ClientID())
	}
	loaded, err := service.persistence.Load(ctx, artifactID)
	if err != nil {
		t.Fatal(err)
	}
	return fork, decodedFork(t, "the stored document", client, loaded.Update)
}

func storedHeadAndDeletes(t *testing.T, service *Service, artifactID string) (historyHead, int64) {
	t.Helper()
	ctx := context.Background()
	_, deletes, err := service.readStoredHeadAndDeletes(ctx, artifactID)
	if err != nil {
		t.Fatal(err)
	}
	head, err := service.persistence.historyHead(ctx, artifactID)
	if err != nil {
		t.Fatal(err)
	}
	return head, deletes
}

func decodedFork(t *testing.T, what string, client crdt.ClientID, update []byte) *crdt.Doc {
	t.Helper()
	fork, err := buildFork(client, update)
	if err != nil {
		t.Fatalf("%s: buildFork of the loaded update: %v", what, err)
	}
	return fork
}

func storedDocument(t *testing.T, update []byte) *crdt.Doc {
	t.Helper()
	doc := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(doc, update, nil); err != nil {
		t.Fatalf("decode the loaded update: %v", err)
	}
	return doc
}

func storeParagraphPast(t *testing.T, service *Service, artifactID string, loaded []byte) *lossCheck {
	t.Helper()
	author := decodedFork(t, "the loaded update", crdt.NewClientID(), loaded)
	client := author.ClientID()
	since := author.StateVector()[client]
	if _, err := service.persistence.pgVersioned().AppendUpdate(context.Background(), artifactID, editOf(author)); err != nil {
		t.Fatalf("store a paragraph past the load: %v", err)
	}
	inserted, err := pmdoc.AuthoredTextRuns(author.GetXmlFragment(fragmentName), client, since, nil)
	if err != nil {
		t.Fatal(err)
	}
	blocks := map[string]struct{}{}
	for block := range inserted {
		blocks[block] = struct{}{}
	}
	check := newLossCheck(client, since, []map[string]struct{}{blocks}, inserted)
	if check == nil {
		t.Fatal("the stored paragraph holds no text its author wrote")
	}
	return check
}

func requireSameDocument(t *testing.T, what string, got, want *crdt.Doc) {
	t.Helper()
	if gotState, wantState := crdt.EncodeStateAsUpdateV1(got, nil), crdt.EncodeStateAsUpdateV1(want, nil); !bytes.Equal(gotState, wantState) {
		t.Fatalf("%s encodes %d bytes of state, unlike the %d bytes of a decode of the loaded update", what, len(gotState), len(wantState))
	}
	if gotParked, wantParked := got.PendingStats(), want.PendingStats(); !reflect.DeepEqual(gotParked, wantParked) {
		t.Fatalf("%s parks %+v, a decode of the loaded update %+v", what, gotParked, wantParked)
	}
	gotText, gotErr := renderDocument(got)
	wantText, wantErr := renderDocument(want)
	if gotText != wantText || fmt.Sprint(gotErr) != fmt.Sprint(wantErr) {
		t.Fatalf("%s reads %q (%v), a decode of the loaded update %q (%v)", what, gotText, gotErr, wantText, wantErr)
	}
}

func requireSameEdit(t *testing.T, what string, got, want *crdt.Doc) {
	t.Helper()
	if gotEdit, wantEdit := editOf(got), editOf(want); len(gotEdit) == 0 || !bytes.Equal(gotEdit, wantEdit) {
		t.Fatalf("%s: an edit of it makes a %d-byte update, the same edit of a decode of the loaded update a %d-byte one, and they differ", what, len(gotEdit), len(wantEdit))
	}
}

func editOf(doc *crdt.Doc) []byte {
	var update []byte
	unsubscribe := doc.OnUpdate(func(made []byte, _ any) { update = append(update, made...) })
	doc.Transact(typeParagraph(doc, "An edit of the fork."))
	unsubscribe()
	return update
}

// If this test fails because it is brittle, delete it.
func TestColdWritesSettledOneAfterAnotherLoadTheDocumentOnce(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = 20 * time.Millisecond
	holdRoomsResident(t, service)
	var loads atomic.Int32
	service.bootstrapping = func(room string, _ []byte) {
		if room == artifactID {
			loads.Add(1)
		}
	}
	if service.srv.GetDoc(artifactID) != nil {
		t.Fatal("a room of the document is resident before the first write; nothing here is tested")
	}
	const writes = 5
	for i := 1; i <= writes; i++ {
		if _, err := joinedReplaceText(service, artifactID, fmt.Sprintf("Write %d of an agent, with no browser open.\n", i), model.Actor{Kind: "user", ID: "alice"}); err != nil {
			t.Fatalf("write %d: %v", i, err)
		}
		testwait.Until(t, fmt.Sprintf("write %d to settle and its settlement to end", i), func() (string, bool) {
			owed, err := settlementPending(context.Background(), service.store.Pool, artifactID)
			underway := settlementUnderway(service, artifactID)
			return fmt.Sprintf("owed %t (%v), settlement underway %t", owed, err, underway), err == nil && !owed && !underway
		})
	}
	if got := loads.Load(); got != 1 {
		t.Errorf("%d writes, each settled before the next, loaded the document %d times, want once: the room the first settlement loaded stays for the writes after it", writes, got)
	}
	if service.srv.GetDoc(artifactID) == nil {
		t.Error("no room of the document is resident after its writes settled, want the one the first settlement loaded")
	}
}

type insideFirstLoadStore struct {
	VersionedStore
	room   string
	armed  atomic.Bool
	during func()
}

// LoadRoom is the room's own load and the cold read behind a socket's admission, which is where
// the window this store holds opens; Load, ygo's, runs through it so a cold write's read lands in
// the same window.
func (s *insideFirstLoadStore) LoadRoom(ctx context.Context, room string) (StoredLoad, error) {
	result, err := s.VersionedStore.LoadRoom(ctx, room)
	if err == nil && room == s.room && s.armed.CompareAndSwap(true, false) {
		s.during()
	}
	return result, err
}

func (s *insideFirstLoadStore) Load(ctx context.Context, room string) (persistence.LoadResult, error) {
	loaded, err := s.LoadRoom(ctx, room)
	if err != nil {
		return persistence.LoadResult{}, err
	}
	return loaded.loadResult(), nil
}

func TestABrowserOpeningADocumentMidColdWriteKeepsBothEdits(t *testing.T) {
	t.Parallel()
	for _, during := range []bool{true, false} {
		name := "after the store read"
		if during {
			name = "during the store read"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "# First")
			store := &insideFirstLoadStore{VersionedStore: NewPgVersioned(database), room: artifactID}
			deps := testServiceDeps(database)
			deps.Persistence, deps.Settle = store, stagedAhead
			service := New(deps)
			testcleanup.Add(t, func() {
				drainToGiveUp(t, service)
				if err := docstest.Shutdown(t, context.Background(), service); err != nil {
					t.Errorf("shutdown document service: %v", err)
				}
			})
			seedServiceText(t, service, artifactID, "Alpha paragraph.\n\nBravo paragraph.\n")
			closeDocumentRoom(t, service, artifactID)

			browserEdit := appendBlocks(t, "Browser paragraph.\n")
			browserOpens := func() {
				if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
					t.Errorf("a browser opens the document: %v", err)
					return
				}
				if err := browserStyleWrite(service, artifactID, browserEdit, make(chan struct{})); err != nil {
					t.Errorf("the browser edits the document: %v", err)
				}
			}
			if during {
				store.during = browserOpens
				store.armed.Store(true)
			} else {
				opened := false
				service.afterForkRead = func(room string) {
					if room == artifactID && !opened && service.srv.GetDoc(artifactID) == nil {
						opened = true
						browserOpens()
					}
				}
			}

			ops := []model.EditOp{{Op: "replace", Find: "Bravo", With: "Charlie"}}
			err := joinedWrite(service, func(ctx context.Context) error {
				if _, err := service.ApplyOps(ctx, artifactID, ops, model.Actor{Kind: "user", ID: "alice"}, nil); err != nil {
					return err
				}
				room := service.srv.GetDoc(artifactID)
				if room == nil {
					t.Error("the browser's room is not resident")
					return nil
				}
				write := joinedLiveWrite(ctx, artifactID)
				if during && (write.cold || write.point.cursor != service.cursorOf(room)) {
					t.Error("the write kept a copy of the document read from the store beside the browser's room")
				}
				return nil
			})
			if err != nil {
				t.Fatalf("apply the edit: %v", err)
			}
			if during && store.armed.Load() {
				t.Fatal("the cold write never read the store")
			}
			want := "Alpha paragraph.\n\nCharlie paragraph.\n\nBrowser paragraph.\n"
			requireText(t, service, artifactID, want)
			closeDocumentRoom(t, service, artifactID)
			requireText(t, service, artifactID, want)
		})
	}
}

func closeDocumentRoom(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	if service.srv.GetDoc(artifactID) == nil {
		return
	}
	if err := closeRoomJoined(t, service, artifactID, true); err != nil {
		t.Fatalf("close the document's room: %v", err)
	}
	waitForNoLiveDocument(t, service, artifactID)
}

func documentToken(t *testing.T, service *Service, artifactID string) string {
	t.Helper()
	outcome, err := joinedApplyOps(service, artifactID, nil, model.Actor{Kind: "user", ID: "alice"}, nil)
	if err != nil {
		t.Fatalf("read the document's token: %v", err)
	}
	return outcome.Token
}
