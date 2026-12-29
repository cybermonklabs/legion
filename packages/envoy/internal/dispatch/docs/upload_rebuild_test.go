package docs

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAnUploadsRebuildRefusesWhereARoomMayBeOpen(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	holdRoomsResident(t, service)
	seedServiceText(t, service, artifactID, "Text.\n")
	ctx := context.Background()
	history := historyCountOf(t, service, artifactID)
	refused := func(name string, err error, cause, next string) {
		t.Helper()
		rebuildRefused(t, service, artifactID, name, err, cause, next, history)
	}
	upload := func(meanwhile func()) error {
		_, err := attemptRebuild(service, artifactID, capRebuildUpload, meanwhile)
		return err
	}

	gone := registerProcess(t, service.store, service.buildCommit)
	refused("a live process that is no member", upload(func() {}), roomUnanswered, uploadAfterAnswer)
	gone()
	gone = registerProcess(t, service.store, service.buildCommit+"-next")
	refused("a live process of another build", upload(func() {}), roomOtherBuild, uploadAfterDeploy)
	gone()

	leave := silentMember(t, service)
	refused("a member this process cannot hear", upload(func() {}), roomUnanswered, uploadAfterAnswer)
	leave()

	refused("another rebuild of the document", upload(func() { service.rebuilding.Store(artifactID, struct{}{}) }), roomRebuilding, readThenUpload)
	service.rebuilding.Delete(artifactID)

	var let func()
	var loaded <-chan error
	refused("a room loading here after the cold read", upload(func() {
		let, loaded = holdRoomLoad(t, service, artifactID)
	}), roomOpenHere, closeThenUpload)
	let()
	if err := testwait.Receive(t, "the room's load to return once its hook was let go", loaded); err != nil {
		t.Fatalf("load the document's room: %v", err)
	}
	if err := service.Evict(ctx, artifactID); err != nil {
		t.Fatalf("close the document's room: %v", err)
	}

	if err := upload(func() {}); err != nil {
		t.Fatalf("with no room anywhere the rebuild answered %v, want it stored", err)
	}
	if after := historyCountOf(t, service, artifactID); after.rows != 1 || after.head != history.head+1 {
		t.Fatalf("the rebuild left the stored history %+v, want one update at head %d", after, history.head+1)
	}
	retired, err := readRetiredClients(ctx, service.store.Pool, artifactID)
	if err != nil {
		t.Fatalf("read the document's retired clients: %v", err)
	}
	if len(retired) == 0 {
		t.Fatal("the rebuild stored no retired client, want the replaced history's")
	}
}

func TestAnUploadsRebuildIsRefusedByARoomLoadingInAnotherProcess(t *testing.T) {
	t.Parallel()
	pair := newSeededProcessPair(t, "Text.\n")
	pair.runRoomSync(t)
	history := historyCountOf(t, pair.taskA, pair.artifactID)

	let, loaded := holdRoomLoad(t, pair.taskB, pair.artifactID)
	_, err := attemptRebuild(pair.taskA, pair.artifactID, capRebuildUpload, func() {})
	rebuildRefused(t, pair.taskA, pair.artifactID, "a room loading in another process", err, roomOpenElsewhere, closeThenUpload, history)
	let()
	if err := testwait.Receive(t, "task B's load to return once its hook was let go", loaded); err != nil {
		t.Fatalf("load task B's room: %v", err)
	}
}

// If this test fails because it is brittle, delete it.
func TestAnUploadsRebuildIsRefusedByAMemberSilentPastTheWait(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	service.roomQueries.wait = roomQueryWait
	seedServiceText(t, service, artifactID, "Text.\n")
	runRoomSync(t, newRoomSync(service))
	history := historyCountOf(t, service, artifactID)
	silentMember(t, service)

	var started time.Time
	_, err := attemptRebuild(service, artifactID, capRebuildUpload, func() { started = time.Now() })
	if waited := time.Since(started); waited < roomQueryWait {
		t.Fatalf("the rebuild answered %v after the write read the document, want it to wait %v for the silent member's answer", waited, roomQueryWait)
	}
	rebuildRefused(t, service, artifactID, "a member silent past the wait", err, roomUnanswered, uploadAfterAnswer, history)
}

func TestAnUploadsRebuildCountsAProcessOnTwoListenerConnectionsOnce(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Text.\n")
	runRoomSync(t, newRoomSync(service))
	history := historyCountOf(t, service, artifactID)
	listenerConnection(t, service, service.ProcessID())
	registerProcess(t, service.store, service.buildCommit)
	registerProcess(t, service.store, service.buildCommit)
	_, err := attemptRebuild(service, artifactID, capRebuildUpload, func() {})
	rebuildRefused(t, service, artifactID, "a live process hidden by a stale listener connection", err, roomUnanswered, uploadAfterAnswer, history)
}

// A rebuild whose record is refused leaves the write no loss claim of an earlier operation, since
// the rebuilt history holds that operation's text under another client. The write joins with
// joinAtOnce because RebuildTx takes the stored head alone, and under Join the earlier operation's
// update is not stored before the commit.
func TestARebuildRefusedAtItsRecordKeepsNoLossClaimOnTheReplacedHistory(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		kind capRebuildKind
	}{
		{name: "an edit", kind: capRebuildEdit},
		{name: "an upload", kind: capRebuildUpload},
	} {
		t.Run(row.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, lostEditDocument)
			ctx := context.Background()
			tx, err := service.store.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the write's transaction: %v", err)
			}
			defer tx.Rollback(ctx)
			joined, ledger := service.joinAtOnce(ctx, tx)
			defer ledger.Discard()
			if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{{
				Op: "replace", Find: "Alpha paragraph.", With: "Alpha paragraph edited.",
			}}, lostEditAgent, nil); err != nil {
				t.Fatalf("apply the earlier operation: %v", err)
			}
			op, err := service.openLiveOperation(joined, artifactID)
			if err != nil {
				t.Fatalf("open the operation that rebuilds: %v", err)
			}
			if op.write.loss == nil {
				t.Fatal("the earlier operation holds no loss claim, so the rebuild has none to drop")
			}
			valid, err := service.readForkTree(joined, op.write)
			if err != nil {
				t.Fatalf("read the write's document: %v", err)
			}
			op.capRebuild = row.kind
			op.spec = speculation{clocks: maxUpdateItems + 1, structs: maxUpdateItems + 1}
			roomFails := func(cause error) {
				op.write.state.mu.Lock()
				defer op.write.state.mu.Unlock()
				op.write.state.failed = cause
			}
			failure := errors.New("test: the room fails between the rebuild and its record")
			roomFails(failure)
			err = service.recordLiveOperation(joined, &op, lostEditAgent, renderedTree{tree: valid.Node()}, true, publishedRendering{})
			roomFails(nil)
			op.abandon()
			if !errors.Is(err, failure) || !op.write.rebuilt {
				t.Fatalf("the record answered %v (rebuilt %t), want the room's failure after the rebuild", err, op.write.rebuilt)
			}
			if err := ledger.Commit(ctx); err != nil {
				t.Fatalf("commit the write: %v", err)
			}
			if lost, known := ledger.LostOps(artifactID); !known || len(lost) != 0 {
				t.Errorf("published verdict = %v (known %t), want none lost: the rebuilt history holds the earlier operation's text", lost, known)
			}
			if text := documentText(t, service, artifactID); !strings.Contains(text, "Alpha paragraph edited.") {
				t.Errorf("the rebuilt document = %q, want the earlier operation's text in it", text)
			}
		})
	}
}

func attemptRebuild(service *Service, artifactID string, kind capRebuildKind, meanwhile func()) (kept *lossCheck, err error) {
	err = joinedWrite(service, func(ctx context.Context) error {
		op, err := service.openLiveOperation(ctx, artifactID)
		if err != nil {
			return err
		}
		defer op.abandon()
		meanwhile()
		valid, err := service.readForkTree(ctx, op.write)
		if err != nil {
			return err
		}
		op.capRebuild = kind
		if kind == capRebuildEdit {
			op.write.loss = &lossCheck{client: op.write.clientID}
		}
		_, _, err = service.rebuildUpload(ctx, &op, valid.Node())
		kept = op.write.loss
		return err
	})
	return kept, err
}

func rebuildRefused(t *testing.T, service *Service, artifactID, name string, err error, cause, next string, history historyCount) {
	t.Helper()
	if !errors.Is(err, ErrDocumentTooLarge) || !strings.Contains(err.Error(), cause) || !strings.Contains(err.Error(), next) {
		t.Fatalf("%s: the rebuild answered %v, want the decode cap's refusal naming %q and %q", name, err, cause, next)
	}
	if after := historyCountOf(t, service, artifactID); after != history {
		t.Fatalf("%s: the refused rebuild left the stored history %+v, want it as it was, %+v", name, after, history)
	}
}

func holdRoomLoad(t *testing.T, service *Service, artifactID string) (let func(), loaded <-chan error) {
	t.Helper()
	load := service.srv.OnLoadDocument
	reached := make(chan struct{})
	release := make(chan struct{})
	let = sync.OnceFunc(func() { close(release) })
	testcleanup.Add(t, let)
	var holding atomic.Bool
	service.srv.OnLoadDocument = func(ctx context.Context, room string, doc *crdt.Doc) error {
		if room == artifactID && holding.CompareAndSwap(false, true) {
			close(reached)
			<-release
		}
		return load(ctx, room, doc)
	}
	result := make(chan error, 1)
	go func() { result <- service.warmLiveDocument(context.Background(), artifactID) }()
	testwait.Receive(t, "the room's load to reach its hook", reached)
	return let, result
}

func TestARebuiltRoomRefusesTheHistoryItReplaced(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	holdRoomsResident(t, service)
	seedServiceText(t, service, artifactID, "Text.\n")
	if _, err := service.store.Pool.Exec(context.Background(),
		`insert into doc_retired_clients (artifact_id, client) values ($1, 7)`, artifactID); err != nil {
		t.Fatalf("store the document's retired client: %v", err)
	}
	state := crdt.EncodeStateAsUpdateV1(loadDocument(t, NewPgVersioned(service.store), artifactID).Doc, nil)
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("open the rebuilt room: %v", err)
	}
	live := service.srv.GetDoc(artifactID)
	if live == nil {
		t.Fatal("the rebuilt room is not resident")
	}
	deletes := encoding.NewEncoder()
	for _, value := range []uint64{0, 1, 7, 1, 0, 1} {
		deletes.WriteVarUint(value)
	}
	for _, test := range []struct {
		name    string
		update  []byte
		refused bool
	}{
		{"the replaced history's structs", newProofHistory(t, 7).write("Old text.\n"), true},
		{"a delete range of the replaced history", deletes.Bytes(), true},
		{"an edit of the rebuilt history", newProofHistory(t, 8, state).write("Text.\n\nNew.\n"), false},
	} {
		t.Run(test.name, func(t *testing.T) {
			applied := false
			err := service.onPeerUpdate(websocket.PeerUpdateInfo{Room: artifactID, Doc: live, Update: test.update}, func() error {
				applied = true
				return nil
			})
			var closed *websocket.PeerClose
			if refused := errors.As(err, &closed); refused != test.refused || applied == test.refused {
				t.Fatalf("the hook answered %v and applied the update %t, want it refused %t", err, applied, test.refused)
			}
			if test.refused && closed.Code != documentSchemaCloseCode {
				t.Fatalf("the refusal closes the browser with %d, want %d, which the editor answers by loading the document again", closed.Code, documentSchemaCloseCode)
			}
		})
	}
}

func silentMember(t *testing.T, service *Service) func() {
	t.Helper()
	return listenerConnection(t, service, uuid.NewString())
}

func listenerConnection(t *testing.T, service *Service, id string) func() {
	t.Helper()
	conn, err := service.store.Pool.Dedicated(context.Background(), ListenerApplicationPrefix+id)
	if err != nil {
		t.Fatalf("connect as process %s's listener: %v", id, err)
	}
	pid := conn.PgConn().PID()
	testcleanup.Add(t, func() { _ = conn.Close(context.Background()) })
	return func() {
		t.Helper()
		if err := conn.Close(context.Background()); err != nil {
			t.Fatalf("close process %s's listener connection: %v", id, err)
		}
		testwait.Eventually(t, "the closed listener connection to leave pg_stat_activity", func() bool {
			var listed bool
			if err := service.store.Pool.QueryRow(context.Background(),
				`select exists (select 1 from pg_stat_activity where datname = current_database() and pid = $1)`, pid).Scan(&listed); err != nil {
				t.Fatalf("read pg_stat_activity: %v", err)
			}
			return !listed
		})
	}
}

type historyCount struct {
	rows int
	head int64
}

func historyCountOf(t *testing.T, service *Service, artifactID string) historyCount {
	t.Helper()
	var history historyCount
	if err := service.store.Pool.QueryRow(context.Background(), `
		select count(*), coalesce(max(version), 0) from doc_updates where artifact_id = $1
	`, artifactID).Scan(&history.rows, &history.head); err != nil {
		t.Fatalf("read the stored history: %v", err)
	}
	return history
}

func savedVersionsOf(t *testing.T, service *Service, artifactID string) map[int]string {
	t.Helper()
	rows, err := service.store.Pool.Query(context.Background(), `select number, coalesce(markdown, '') from artifact_versions where artifact_id = $1`, artifactID)
	if err != nil {
		t.Fatalf("read the saved versions: %v", err)
	}
	defer rows.Close()
	saved := make(map[int]string)
	for rows.Next() {
		var number int
		var markdown string
		if err := rows.Scan(&number, &markdown); err != nil {
			t.Fatalf("read a saved version: %v", err)
		}
		saved[number] = markdown
	}
	if err := rows.Err(); err != nil || len(saved) == 0 {
		t.Fatalf("read the saved versions: %d, %v; want at least the document's first", len(saved), err)
	}
	return saved
}

func holdsMark(tree *pmdoc.Node, kind MarkKind, id string) bool {
	found := false
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		for _, mark := range node.Marks {
			if markID, held := mark.Attrs.ID().Get(); mark.Type == string(kind) && held && markID == id {
				found = true
			}
		}
		return !found
	})
	return found
}
