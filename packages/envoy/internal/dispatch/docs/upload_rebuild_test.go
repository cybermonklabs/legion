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

// rebuildUpload refuses a rebuild wherever a room of the document may be open, as the decode cap's
// refusal with the next step for that cause, and leaves the stored history as it was: a live
// process that is no member, a live process of another build, a member this process cannot hear,
// since its own listener is not connected, another rebuild of the document, and a room that starts
// to load in this process after the write read the document cold. With none of those it stores the
// seed as the document's whole history and the replaced history's clients as retired. Each attempt
// calls rebuildUpload on a small document inside a joined write; it does not weigh the live state
// against the cap, its caller does. A fork read warm is refused before these checks, as a second
// guard: the room it was read from is resident, which roomHeld finds too.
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

	// The test service runs no room sync, so it is no member. With no member at all, a live
	// process of this build outnumbers the members, and one of another build is refused for the
	// deploy.
	gone := registerProcess(t, service.store, service.buildCommit)
	refused("a live process that is no member", upload(func() {}), roomUnanswered, uploadAfterAnswer)
	gone()
	gone = registerProcess(t, service.store, service.buildCommit+"-next")
	refused("a live process of another build", upload(func() {}), roomOtherBuild, uploadAfterDeploy)
	gone()

	// A member this process cannot hear, since it is no member itself.
	leave := silentMember(t, service)
	refused("a member this process cannot hear", upload(func() {}), roomUnanswered, uploadAfterAnswer)
	leave()

	// A rebuild that starts after the write's read: one that starts before it refuses the read
	// itself (refuseIfRebuilding).
	refused("another rebuild of the document", upload(func() { service.rebuilding.Store(artifactID, struct{}{}) }), roomRebuilding, readThenUpload)
	service.rebuilding.Delete(artifactID)

	// The room is loading, not resident: its load is held at the start of its hook.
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
	requireRebuiltInItsTransaction(t, service, artifactID, history, "the upload")
	retired, err := readRetiredClients(ctx, service.store.Pool, artifactID)
	if err != nil {
		t.Fatalf("read the document's retired clients: %v", err)
	}
	if len(retired) == 0 {
		t.Fatal("the rebuild stored no retired client, want the replaced history's")
	}
}

// An upload's rebuild in one process asks every other process whether it holds a room of the
// document, and is refused by a member whose room is still loading, which answers that it holds
// it (roomHeld), not by its resident rooms alone. Task A rebuilds; task B's load is held at the
// start of its hook. Both run room sync, so each is a member that hears the other.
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

// A member that stays silent past the wait refuses an upload's rebuild: the asker hears the other
// members and waits for every answer, and one that does not come is a room that may be open. The
// service runs room sync, so it is a member that hears answers, and the refusal comes only after
// the wait (askMembers' timer), where a process that cannot hear refuses at once.
func TestAnUploadsRebuildIsRefusedByAMemberSilentPastTheWait(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	// Production's wait, which the silent member costs.
	service.roomQueries.wait = roomQueryWait
	seedServiceText(t, service, artifactID, "Text.\n")
	runRoomSync(t, newRoomSync(service))
	history := historyCountOf(t, service, artifactID)
	silentMember(t, service)

	// The wait is timed from the write's read of the document: its flush of other processes' rooms
	// as it joins the document (flushOtherRooms) waits for the silent member as well, before the
	// read and before the rebuild asks anything.
	var started time.Time
	_, err := attemptRebuild(service, artifactID, capRebuildUpload, func() { started = time.Now() })
	if waited := time.Since(started); waited < roomQueryWait {
		t.Fatalf("the rebuild answered %v after the write read the document, want it to wait %v for the silent member's answer", waited, roomQueryWait)
	}
	rebuildRefused(t, service, artifactID, "a member silent past the wait", err, roomUnanswered, uploadAfterAnswer, history)
}

// A process counts once however many listener connections Postgres lists for it. When a listener
// redials, Postgres can keep the old backend until TCP keepalive finds the dead peer, so the
// process shows twice for that time; counted twice, it would hide a live process that is no
// member. Here the service's own listener stands beside a second connection under its name, and
// two processes of this build are live: the service's own row and one that is no member.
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

// attemptRebuild calls rebuildUpload for a write of kind on artifactID's document inside a joined
// write of service, after a cold read of it, and runs meanwhile between that read and the
// rebuild. An edit's write carries a record of the text it inserted, as its batch leaves one
// (recordInsertedText), and an upload's carries none; kept is the record the write carries once
// the rebuild has returned.
func attemptRebuild(service *Service, artifactID string, kind capRebuildKind, meanwhile func()) (kept *lossCheck, err error) {
	err = joinedWrite(service, func(ctx context.Context) error {
		op, err := service.openLiveOperation(ctx, artifactID)
		if err != nil {
			return err
		}
		defer op.abandon()
		meanwhile()
		valid, err := service.readForkTree(op.fork)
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

// rebuildRefused fails the test named name unless err is the decode cap's refusal naming cause and
// next, and artifactID's stored history is still history.
func rebuildRefused(t *testing.T, service *Service, artifactID, name string, err error, cause, next string, history historyCount) {
	t.Helper()
	if !errors.Is(err, ErrDocumentTooLarge) || !strings.Contains(err.Error(), cause) || !strings.Contains(err.Error(), next) {
		t.Fatalf("%s: the rebuild answered %v, want the decode cap's refusal naming %q and %q", name, err, cause, next)
	}
	if after := historyCountOf(t, service, artifactID); after != history {
		t.Fatalf("%s: the refused rebuild left the stored history %+v, want it as it was, %+v", name, after, history)
	}
}

// holdRoomLoad starts a load of artifactID's room on service and returns once the load is held at
// the start of its hook: ygo holds the room in its table and hands out no document of it, so the
// room is loading (roomHeld) and not resident. let lets the load go, and loaded is what the load
// returns.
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

// A browser that held a document before its rebuild still holds the replaced history, and the
// whole-state message it sends when it connects again hands all of it back. The room refuses an
// update carrying a struct or a delete range of a client the document's rebuilds retired, which it
// read from the store at its load, before the apply, and closes that browser with the code the
// editor answers by loading the document afresh. An update of any other client reaches the apply.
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

// silentMember connects to service's database as a room-sync member that answers no query: a
// process whose listener connection stands but which does not answer (roomQueries.askMembers).
// The returned func closes it; a test that fails first has it closed when it ends.
func silentMember(t *testing.T, service *Service) func() {
	t.Helper()
	return listenerConnection(t, service, uuid.NewString())
}

// listenerConnection connects to service's database under the name of process id's listener
// connection (ListenerApplicationPrefix), which is all membership reads. The returned func closes
// it and returns once pg_stat_activity no longer lists it: pgx's Close does not wait for the
// server's backend to exit. A test that fails first has it closed when it ends.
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

// historyCount is a document's stored history as a test compares it: how many updates it holds,
// and the version it stands at.
type historyCount struct {
	rows int
	head int64
}

// historyCountOf is artifactID's stored history now, as its readers read it: at or above its floor.
func historyCountOf(t *testing.T, service *Service, artifactID string) historyCount {
	t.Helper()
	var history historyCount
	if err := service.store.Pool.QueryRow(context.Background(), `
		select count(*), coalesce(max(version), 0) from doc_updates where artifact_id = $1 and version >= `+historyFloor+`
	`, artifactID).Scan(&history.rows, &history.head); err != nil {
		t.Fatalf("read the stored history: %v", err)
	}
	return history
}

// requireRebuiltAhead fails unless artifactID was rebuilt ahead of what's write (rebuildAhead):
// its floor at the version after before's head, which holds the seed, and that write stored after
// it, the last row of a history read at or above the floor.
func requireRebuiltAhead(t *testing.T, service *Service, artifactID string, before historyCount, what string) {
	t.Helper()
	floor, seed := floorOf(t, service, artifactID)
	after := historyCountOf(t, service, artifactID)
	if floor != before.head+1 || !seed || after.rows < 2 || after.head <= floor {
		t.Fatalf("%s left the floor at %d (seed stored %t) and the history read above it %+v, want the seed at %d and %s stored after it",
			what, floor, seed, after, before.head+1, what)
	}
}

// requireRebuiltInItsTransaction fails unless what's write, one its route did not prepare,
// rebuilt artifactID in its own transaction (rebuildUpload): its floor at the version after
// before's head, and the seed there, which holds the write, the whole history read at or above it.
func requireRebuiltInItsTransaction(t *testing.T, service *Service, artifactID string, before historyCount, what string) {
	t.Helper()
	floor, seed := floorOf(t, service, artifactID)
	if after := historyCountOf(t, service, artifactID); floor != before.head+1 || !seed || after != (historyCount{rows: 1, head: floor}) {
		t.Fatalf("%s left the floor at %d (seed stored %t) and the history read above it %+v, want the seed alone at %d, holding %s",
			what, floor, seed, after, before.head+1, what)
	}
}

// floorOf is artifactID's history floor and whether a row stands at it.
func floorOf(t *testing.T, service *Service, artifactID string) (int64, bool) {
	t.Helper()
	var floor int64
	var seed bool
	if err := service.store.Pool.QueryRow(context.Background(), `
		select `+historyFloor+`, exists(select 1 from doc_updates where artifact_id = $1 and version = `+historyFloor+`)
	`, artifactID).Scan(&floor, &seed); err != nil {
		t.Fatalf("read the document's floor: %v", err)
	}
	return floor, seed
}

// historyRows is how many doc_updates rows a predicate selects and their bytes.
type historyRows struct {
	rows, bytes int64
}

// historyRowsWhere counts the doc_updates rows where holds, with args, whatever the floor.
func historyRowsWhere(t *testing.T, service *Service, where string, args ...any) historyRows {
	t.Helper()
	var counted historyRows
	if err := service.store.Pool.QueryRow(context.Background(),
		`select count(*), coalesce(sum(octet_length(update)), 0)::bigint from doc_updates where `+where, args...).Scan(&counted.rows, &counted.bytes); err != nil {
		t.Fatalf("count the doc_updates rows where %s: %v", where, err)
	}
	return counted
}

// Every reader of a rebuilt document's stored history reads it from its floor, with the history
// the rebuild superseded standing below it: a load and ygo's Load, the stored tree, the document's
// stamp, a replay of its rows, a cold edit's fork read and the version it writes, a prepared edit's
// read and its catch-up, and a compaction of its aged rows, which folds the rows at and above the
// floor and leaves the superseded ones to the deleter. The superseded history is a whole document
// of its own text, which any reader that read below the floor would bring back.
func TestEveryReaderReadsARebuiltDocumentFromItsFloor(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, _ := newTestService(t)
	service.settle = time.Hour
	service.holdSupersededDeletes = true
	versioned := NewPgVersioned(service.store)
	const superseded = "Superseded paragraph."
	artifactID := createDocument(t, service.store, "# First")
	other := createDocument(t, service.store, "# First")
	for document, text := range map[string]string{artifactID: superseded + "\n", other: "Rebuilt paragraph.\n"} {
		seedServiceText(t, service, document, text)
		if err := service.Evict(ctx, document); err != nil {
			t.Fatalf("close the room of a seeded document: %v", err)
		}
	}
	loaded, err := versioned.LoadDocument(ctx, other)
	if err != nil {
		t.Fatalf("load the document the seed is made of: %v", err)
	}
	seed, _, err := service.storedSeed(other, loaded)
	if err != nil {
		t.Fatalf("make the seed: %v", err)
	}
	var floor int64
	if err := service.store.Pool.QueryRow(ctx, `
		with seeded as (
			insert into doc_updates (artifact_id, version, update, content_changed)
			select $1, max(version) + 1, $2, true from doc_updates where artifact_id = $1
			returning version
		)
		insert into doc_history_floors (artifact_id, floor) select $1, version from seeded
		returning floor`, artifactID, seed).Scan(&floor); err != nil {
		t.Fatalf("store a rebuild's seed and floor: %v", err)
	}
	below := historyRowsWhere(t, service, `artifact_id = $1 and version < $2`, artifactID, floor)
	if below.rows == 0 {
		t.Fatal("no superseded row stands below the floor")
	}
	reads := func(when, text string, version int64) {
		t.Helper()
		loaded := loadDocument(t, versioned, artifactID)
		if got := docMarkdown(loaded.Doc); !strings.Contains(got, text) || strings.Contains(got, superseded) || loaded.Stamp.Version != version {
			t.Fatalf("%s the document loads %q at version %d, want %q at version %d and none of the superseded history", when, got, loaded.Stamp.Version, text, version)
		}
		result, err := versioned.Load(ctx, artifactID)
		if err != nil {
			t.Fatalf("%s Load the document: %v", when, err)
		}
		doc, err := buildFork(crdt.NewClientID(), result.Update)
		if got := docMarkdown(doc); err != nil || !strings.Contains(got, text) || strings.Contains(got, superseded) || int64(result.Version) != version {
			t.Fatalf("%s Load answers %q at version %d (%v), want %q at version %d and none of the superseded history", when, got, result.Version, err, text, version)
		}
		tree, err := service.storedTree(ctx, artifactID)
		if err != nil {
			t.Fatalf("%s read the stored tree: %v", when, err)
		}
		if got, err := pmdoc.Render(tree); err != nil || !strings.Contains(got, text) || strings.Contains(got, superseded) {
			t.Fatalf("%s the stored tree renders %q (%v), want %q and none of the superseded history", when, got, err, text)
		}
		if stamp, err := readDocumentStamp(ctx, service.store.Pool, artifactID); err != nil || stamp.Version != version {
			t.Fatalf("%s the document's stamp is %+v (%v), want version %d", when, stamp, err, version)
		}
		if after := historyRowsWhere(t, service, `artifact_id = $1 and version < $2`, artifactID, floor); after != below {
			t.Fatalf("%s %+v stands below the floor, want the superseded %+v", when, after, below)
		}
	}
	reads("after the rebuild", "Rebuilt paragraph.", floor)
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the replay: %v", err)
	}
	var replayed []int64
	err = replayStoredRange(ctx, tx, artifactID, 0, floor, nil, func(version int64, _, _ []byte) error {
		replayed = append(replayed, version)
		return nil
	})
	_ = tx.Rollback(ctx)
	if err != nil || len(replayed) != 1 || replayed[0] != floor {
		t.Fatalf("a replay of the stored rows reads versions %v (%v), want the seed's %d alone", replayed, err, floor)
	}

	alice := model.Actor{Kind: "user", ID: "alice"}
	if err := joinedWrite(service, func(ctx context.Context) error {
		_, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "replace", Find: "Rebuilt paragraph.", With: "Edited paragraph."}}, alice, nil)
		return err
	}); err != nil {
		t.Fatalf("edit the rebuilt document cold: %v", err)
	}
	reads("after a cold edit", "Edited paragraph.", floor+1)
	if err := service.Evict(ctx, artifactID); err != nil {
		t.Fatalf("close the document's room: %v", err)
	}
	if err := service.WithPrepared(ctx, []string{artifactID}, func(ctx context.Context) error {
		return preparedWrite(ctx, service, func(ctx context.Context) error {
			_, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "replace", Find: "Edited paragraph.", With: "Prepared paragraph."}}, alice, nil)
			return err
		})
	}); err != nil {
		t.Fatalf("edit the rebuilt document as its route prepares it: %v", err)
	}
	reads("after a prepared edit", "Prepared paragraph.", floor+2)
	if err := service.Evict(ctx, artifactID); err != nil {
		t.Fatalf("close the document's room: %v", err)
	}
	if result := compactAged(t, versioned, service.store, artifactID); result.outcome != compactCompacted {
		t.Fatalf("the compaction of the aged rows answered %+v, want them compacted", result)
	}
	reads("after a compaction", "Prepared paragraph.", floor+2)
}

// savedVersionsOf is artifactID's saved versions, each number's markdown.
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

// holdsMark reports whether tree's text carries a mark of kind whose id is id.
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
