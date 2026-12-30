package docs

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	"github.com/reearth/ygo/persistence"
	"github.com/reearth/ygo/provider/websocket"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roomowner"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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

	registerProcess(t, service.store, service.buildCommit+"-next")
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

func TestAnUploadsRolledBackRebuildLeavesNoOwnership(t *testing.T) {
	t.Parallel()
	service, room := newTestService(t)
	service.settle = time.Hour
	ctx := testwait.Context(t)
	seedServiceText(t, service, room, "Text.\n")
	if err := service.Evict(ctx, room); err != nil {
		t.Fatalf("close the document's room: %v", err)
	}
	if err := service.roomOwners.Release(ctx, service.store.Pool, room); err != nil {
		t.Fatalf("give up the document before the rebuild: %v", err)
	}
	if _, err := service.store.Pool.Exec(ctx, `delete from doc_room_state where artifact_id = $1`, room); err != nil {
		t.Fatalf("take the document's room state row out: %v", err)
	}
	errStopped := errors.New("the upload stopped after its rebuild")
	if err := joinedWrite(service, func(ctx context.Context) error {
		if _, err := rebuildJoined(ctx, service, room, capRebuildUpload, func() {}); err != nil {
			return err
		}
		if !service.roomOwners.Owns(room) {
			t.Error("the upload's rebuild took no ownership, so its rollback proves nothing")
		}
		return errStopped
	}); !errors.Is(err, errStopped) {
		t.Fatalf("the upload answered %v, want %v", err, errStopped)
	}
	requireOwnership(t, service, roomowner.Standing{Room: room}, false)
}

func TestAnUploadsRebuildPassesARoomLoadingInAnotherProcess(t *testing.T) {
	t.Parallel()
	pair := newSeededProcessPair(t, "Text.\n")
	pair.runRoomSync(t)
	history := historyCountOf(t, pair.taskA, pair.artifactID)

	let, loaded := holdRoomLoad(t, pair.taskB, pair.artifactID)
	_, err := attemptRebuild(pair.taskA, pair.artifactID, capRebuildUpload, func() {})
	if err != nil {
		t.Fatalf("rebuild with no live owner while B loads: %v", err)
	}
	if after := historyCountOf(t, pair.taskA, pair.artifactID); after.rows != 1 || after.head != history.head+1 {
		t.Fatalf("rebuilt history = %+v, want one row at head %d", after, history.head+1)
	}
	let()
	if err := testwait.Receive(t, "task B's load to return once its hook was let go", loaded); err != nil {
		t.Fatalf("load task B's room: %v", err)
	}
}

func TestAWriteWhoseRebuildLosesTheDocumentIsRefusedAsTooLarge(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		kind capRebuildKind
		next string
	}{
		{"an upload", capRebuildUpload, readThenUpload},
		{"an edit", capRebuildEdit, readThenEdit},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			for _, changed := range []string{"ownership moved", "ownership row locked", "head moved", "generation moved"} {
				t.Run(changed, func(t *testing.T) {
					t.Parallel()
					logs := &storetest.LockedLog{}
					service, room := newTestServiceTo(t, slog.New(slog.NewJSONHandler(logs, nil)))
					ctx := testwait.Context(t)
					service.settle = time.Hour
					seedServiceText(t, service, room, "Text.\n")
					if err := service.Evict(ctx, room); err != nil {
						t.Fatalf("close the document's room: %v", err)
					}
					if err := service.roomOwners.Release(ctx, service.store.Pool, room); err != nil {
						t.Fatalf("give up the document before the rebuild: %v", err)
					}
					other, _ := newTestServiceInstance(t, storetest.SecondProcess(t, service.store))
					gate, err := service.store.Pool.Begin(ctx)
					if err != nil {
						t.Fatal(err)
					}
					defer gate.Rollback(ctx)
					persist := &refusedUploadRebuildStore{VersionedStore: service.persistence}
					persist.before = func(ctx context.Context, tx pgx.Tx) {
						t.Helper()
						switch changed {
						case "ownership moved":
							takeQueryOwner(t, other, room)
						case "ownership row locked":
							if _, err := gate.Exec(ctx, `select 1 from doc_room_state where artifact_id = $1 for no key update`, room); err != nil {
								t.Fatal(err)
							}
						case "head moved":
							if _, err := tx.Exec(ctx, `
								insert into doc_updates (artifact_id, version, update, content_changed)
								select artifact_id, version + 1, update, content_changed from doc_updates
								where artifact_id = $1 order by version desc limit 1
							`, room); err != nil {
								t.Fatal(err)
							}
						case "generation moved":
							if _, err := tx.Exec(ctx, `update doc_room_state set generation = generation + 1 where artifact_id = $1`, room); err != nil {
								t.Fatal(err)
							}
						}
					}
					service.persistence = persist
					history := historyCountOf(t, service, room)
					versions := savedVersionsOf(t, service, room)

					_, err = attemptRebuild(service, room, test.kind, func() {})

					if persist.rebuilds != 1 {
						t.Fatalf("%s tried to replace the history %d times (%v), want once", test.name, persist.rebuilds, err)
					}

					if !errors.Is(persist.refusal, ErrDocumentLive) {
						t.Fatalf("the persistence rebuild answered %v, want ErrDocumentLive", persist.refusal)
					}
					if !errors.Is(err, ErrDocumentTooLarge) || errors.Is(err, ErrDocumentLive) {
						t.Fatalf("%s answered %v, want ErrDocumentTooLarge without changing its route error class", test.name, err)
					}
					var refusal *liveRebuildError
					if !errors.As(persist.refusal, &refusal) {
						t.Fatalf("the persistence rebuild answered %v without a rebuild cause", persist.refusal)
					}
					rebuildRefused(t, service, room, test.name, err, refusal.cause, test.next, history)
					var logged bool
					for line := range strings.Lines(logs.String()) {
						var record map[string]any
						if err := json.Unmarshal([]byte(line), &record); err != nil {
							t.Fatal(err)
						}
						logged = logged || record["room"] == room && record["error"] == persist.refusal.Error()
					}
					if !logged {
						t.Fatalf("the refusal's underlying error was not logged for room %s:\n%s", room, logs.String())
					}
					if after := historyCountOf(t, service, room); after != history {
						t.Fatalf("the refused rebuild changed history from %+v to %+v", history, after)
					}
					if after := savedVersionsOf(t, service, room); !maps.Equal(after, versions) {
						t.Fatalf("the refused rebuild changed saved versions from %v to %v", versions, after)
					}
					if changed == "ownership moved" {
						if standing, err := roomowner.Read(ctx, service.store.Pool, room); err != nil || standing.Owner != other.processID {
							t.Fatalf("after refusal ownership is %+v (%v), want the process that took the document", standing, err)
						}
					}
				})
			}
		})
	}
}

type refusedUploadRebuildStore struct {
	VersionedStore
	before   func(context.Context, pgx.Tx)
	rebuilds int
	refusal  error
}

func (s *refusedUploadRebuildStore) RebuildTx(ctx context.Context, tx pgx.Tx, room string, loaded persistence.Version, generation int64, seed []byte, claim roomowner.Claim) (RebuildReport, error) {
	s.rebuilds++
	s.before(ctx, tx)
	report, err := s.VersionedStore.RebuildTx(ctx, tx, room, loaded, generation, seed, claim)
	s.refusal = err
	return report, err
}

func TestAnUploadsRebuildIgnoresDuplicateListenerConnections(t *testing.T) {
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
	if err != nil {
		t.Fatalf("rebuild beside duplicate listener connections: %v", err)
	}
	if after := historyCountOf(t, service, artifactID); after.rows != 1 || after.head != history.head+1 {
		t.Fatalf("rebuilt history = %+v, want one row at head %d", after, history.head+1)
	}
}

type rebuildQueryTransport struct {
	roombus.Transport
	request func(context.Context, string, []byte, envoybus.QueueBound, func(envoybus.RoomMessage) bool) (envoybus.Replies, error)
}

func (r rebuildQueryTransport) Request(ctx context.Context, subject string, data []byte, bound envoybus.QueueBound, each func(envoybus.RoomMessage) bool) (envoybus.Replies, error) {
	return r.request(ctx, subject, data, bound, each)
}

type refusedUploadRebuildStore struct {
	VersionedStore
	before   func(context.Context, pgx.Tx)
	rebuilds int
	refusal  error
}

func (s *refusedUploadRebuildStore) RebuildTx(ctx context.Context, tx pgx.Tx, room string, loaded persistence.Version, generation int64, seed []byte, claim roomowner.Claim) (RebuildReport, error) {
	s.rebuilds++
	s.before(ctx, tx)
	report, err := s.VersionedStore.RebuildTx(ctx, tx, room, loaded, generation, seed, claim)
	s.refusal = err
	return report, err
}

func TestARebuildSharesOneDeadlineWhenItsOwnerChangesDuringTheQuestion(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	database := storetest.Open(t)
	service, _ := newTestServiceInstanceOnClock(t, database, nil, fake)
	room := createDocument(t, database, "Text.\n")
	ctx := testwait.Context(t)
	service.settle = time.Hour
	service.roomAnswerWait = func() time.Duration { return roomQueryWait }
	seedServiceText(t, service, room, "Text.\n")
	first, second := uuid.NewString(), uuid.NewString()
	if _, err := service.store.Pool.Exec(ctx, `
		update doc_room_state set owner = $2::uuid, owner_fence = owner_fence + 1 where artifact_id = $1
	`, room, first); err != nil {
		t.Fatalf("set the first owner: %v", err)
	}
	probing := make(chan context.Context, 1)
	transport := rebuildQueryTransport{Transport: roombus.None()}
	transport.request = func(ctx context.Context, subject string, data []byte, _ envoybus.QueueBound, each func(envoybus.RoomMessage) bool) (envoybus.Replies, error) {
		if !strings.HasSuffix(subject, ".owner") {
			return envoybus.Replies{}, envoybus.ErrNoResponders
		}
		var query roombus.Query
		if err := json.Unmarshal(data, &query); err != nil {
			return envoybus.Replies{}, err
		}
		if query.Owner == second {
			probing <- ctx
			<-ctx.Done()
			return envoybus.Replies{}, ctx.Err()
		}
		fake.Advance(400 * time.Millisecond)
		if _, err := service.store.Pool.Exec(ctx, `
			update doc_room_state set owner = $2::uuid, owner_fence = owner_fence + 1 where artifact_id = $1
		`, room, second); err != nil {
			return envoybus.Replies{}, err
		}
		reply, err := json.Marshal(roombus.Answer{ID: query.ID, Process: first})
		if err != nil {
			return envoybus.Replies{}, err
		}
		each(envoybus.RoomMessage{Data: reply})
		return envoybus.Replies{Read: 1}, nil
	}
	service.roomBus = roombus.New(transport, service.processID, roombus.Options{Clock: fake})
	service.roomOwners = roomowner.New(service.processID, service.roomBus.Probe)
	history := historyCountOf(t, service, room)

	returned := make(chan error, 1)
	go func() {
		_, err := attemptRebuild(service, room, capRebuildUpload, func() {})
		returned <- err
	}()
	probe := testwait.Receive(t, "the replacement owner's probe after the first owner answered", probing)
	fake.Advance(100 * time.Millisecond)
	if probe.Err() == nil {
		t.Error("the replacement owner's probe outlived the room question's original deadline")
	}
	fake.Advance(400 * time.Millisecond)
	if err := testwait.Receive(t, "the rebuild to return after its shared query deadline", returned); !errors.Is(err, ErrDocumentLive) {
		t.Fatalf("rebuild after the ownership changed: %v, want ErrDocumentLive", err)
	}
	if after := historyCountOf(t, service, room); after != history {
		t.Fatalf("the refused rebuild changed the history from %+v to %+v", history, after)
	}
}

func attemptRebuild(service *Service, artifactID string, kind capRebuildKind, meanwhile func()) (kept *lossCheck, err error) {
	err = joinedWrite(service, func(ctx context.Context) (err error) {
		kept, err = rebuildJoined(ctx, service, artifactID, kind, meanwhile)
		return err
	})
	return kept, err
}

func rebuildJoined(ctx context.Context, service *Service, artifactID string, kind capRebuildKind, meanwhile func()) (*lossCheck, error) {
	op, err := service.openLiveOperation(ctx, artifactID)
	if err != nil {
		return nil, err
	}
	defer op.abandon()
	meanwhile()
	valid, err := service.readForkTree(op.fork)
	if err != nil {
		return nil, err
	}
	op.capRebuild = kind
	if kind == capRebuildEdit {
		op.write.loss = &lossCheck{client: op.write.clientID}
	}
	_, _, err = service.rebuildUpload(ctx, &op, valid.Node())
	return op.write.loss, err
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

func listenerConnection(t *testing.T, service *Service, id string) func() {
	t.Helper()
	conn, err := service.store.Pool.Dedicated(context.Background(), store.ListenerApplicationPrefix+id)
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

func TestAnUploadsRolledBackRebuildLeavesNoOwnership(t *testing.T) {
	t.Parallel()
	service, room := newTestService(t)
	service.settle = time.Hour
	ctx := testwait.Context(t)
	seedServiceText(t, service, room, "Text.\n")
	if err := service.Evict(ctx, room); err != nil {
		t.Fatalf("close the document's room: %v", err)
	}
	if err := service.roomOwners.Release(ctx, service.store.Pool, room); err != nil {
		t.Fatalf("give up the document before the rebuild: %v", err)
	}
	if _, err := service.store.Pool.Exec(ctx, `delete from doc_room_state where artifact_id = $1`, room); err != nil {
		t.Fatalf("take the document's room state row out: %v", err)
	}
	errStopped := errors.New("the upload stopped after its rebuild")
	if err := joinedWrite(service, func(ctx context.Context) error {
		if _, err := rebuildJoined(ctx, service, room, capRebuildUpload, func() {}); err != nil {
			return err
		}
		if !service.roomOwners.Owns(room) {
			t.Error("the upload's rebuild took no ownership, so its rollback proves nothing")
		}
		return errStopped
	}); !errors.Is(err, errStopped) {
		t.Fatalf("the upload answered %v, want %v", err, errStopped)
	}
	requireOwnership(t, service, roomowner.Standing{Room: room}, false)
}

func TestAWriteWhoseRebuildLosesTheDocumentIsRefusedAsTooLarge(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		kind capRebuildKind
		next string
	}{
		{"an upload", capRebuildUpload, readThenUpload},
		{"an edit", capRebuildEdit, readThenEdit},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			for _, changed := range []string{"ownership moved", "ownership row locked", "head moved", "generation moved"} {
				t.Run(changed, func(t *testing.T) {
					t.Parallel()
					logs := &storetest.LockedLog{}
					service, room := newTestServiceTo(t, slog.New(slog.NewJSONHandler(logs, nil)))
					ctx := testwait.Context(t)
					service.settle = time.Hour
					seedServiceText(t, service, room, "Text.\n")
					if err := service.Evict(ctx, room); err != nil {
						t.Fatalf("close the document's room: %v", err)
					}
					if err := service.roomOwners.Release(ctx, service.store.Pool, room); err != nil {
						t.Fatalf("give up the document before the rebuild: %v", err)
					}
					other, _ := newTestServiceInstance(t, storetest.SecondProcess(t, service.store))
					gate, err := service.store.Pool.Begin(ctx)
					if err != nil {
						t.Fatal(err)
					}
					defer gate.Rollback(ctx)
					persist := &refusedUploadRebuildStore{VersionedStore: service.persistence}
					persist.before = func(ctx context.Context, tx pgx.Tx) {
						t.Helper()
						switch changed {
						case "ownership moved":
							takeQueryOwner(t, other, room)
						case "ownership row locked":
							if _, err := gate.Exec(ctx, `select 1 from doc_room_state where artifact_id = $1 for no key update`, room); err != nil {
								t.Fatal(err)
							}
						case "head moved":
							if _, err := tx.Exec(ctx, `
								insert into doc_updates (artifact_id, version, update, content_changed)
								select artifact_id, version + 1, update, content_changed from doc_updates
								where artifact_id = $1 order by version desc limit 1
							`, room); err != nil {
								t.Fatal(err)
							}
						case "generation moved":
							if _, err := tx.Exec(ctx, `update doc_room_state set generation = generation + 1 where artifact_id = $1`, room); err != nil {
								t.Fatal(err)
							}
						}
					}
					service.persistence = persist
					history := historyCountOf(t, service, room)
					versions := savedVersionsOf(t, service, room)

					_, err = attemptRebuild(service, room, test.kind, func() {})

					if persist.rebuilds != 1 {
						t.Fatalf("%s tried to replace the history %d times (%v), want once", test.name, persist.rebuilds, err)
					}

					if !errors.Is(persist.refusal, ErrDocumentLive) {
						t.Fatalf("the persistence rebuild answered %v, want ErrDocumentLive", persist.refusal)
					}
					if !errors.Is(err, ErrDocumentTooLarge) || errors.Is(err, ErrDocumentLive) {
						t.Fatalf("%s answered %v, want ErrDocumentTooLarge without changing its route error class", test.name, err)
					}
					var refusal *liveRebuildError
					if !errors.As(persist.refusal, &refusal) {
						t.Fatalf("the persistence rebuild answered %v without a rebuild cause", persist.refusal)
					}
					rebuildRefused(t, service, room, test.name, err, refusal.cause, test.next, history)
					var logged bool
					for line := range strings.Lines(logs.String()) {
						var record map[string]any
						if err := json.Unmarshal([]byte(line), &record); err != nil {
							t.Fatal(err)
						}
						logged = logged || record["room"] == room && record["error"] == persist.refusal.Error()
					}
					if !logged {
						t.Fatalf("the refusal's underlying error was not logged for room %s:\n%s", room, logs.String())
					}
					if after := historyCountOf(t, service, room); after != history {
						t.Fatalf("the refused rebuild changed history from %+v to %+v", history, after)
					}
					if after := savedVersionsOf(t, service, room); !maps.Equal(after, versions) {
						t.Fatalf("the refused rebuild changed saved versions from %v to %v", versions, after)
					}
					if changed == "ownership moved" {
						if standing, err := roomowner.Read(ctx, service.store.Pool, room); err != nil || standing.Owner != other.processID {
							t.Fatalf("after refusal ownership is %+v (%v), want the process that took the document", standing, err)
						}
					}
				})
			}
		})
	}
}
