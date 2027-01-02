//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAMoveCrossingKeepsTheTypistsWordsAndTheOtherWriterConnected(t *testing.T) {
	t.Parallel()
	t.Run("missed_relay", func(t *testing.T) { testMoveRoomCrossing(t, false) })
	t.Run("same_process", func(t *testing.T) { testMoveRoomCrossing(t, true) })
	t.Run("first_archive_during_lookup", testFirstMoveDuringArchiveLookup)
}

func testMoveRoomCrossing(t *testing.T, sameProcess bool) {
	t.Helper()
	const seed = "Tin lantern.\n\nRiver stone.\n\nPaper kite.\n"
	const typed = "Glazed "
	var mover, receiver *Service
	var moverURL, receiverURL, room string
	var gate *gatedAppends
	var afterMove func()
	var pauseNextCommit atomic.Bool
	var pauseNextPublish atomic.Bool
	movePrepared, resumeCommit := make(chan struct{}), make(chan struct{})
	commitMove := sync.OnceFunc(func() { close(resumeCommit) })
	defer commitMove()
	movePublishing, resumePublish := make(chan struct{}), make(chan struct{})
	publishMove := sync.OnceFunc(func() { close(resumePublish) })
	defer publishMove()
	ctx := testwait.Context(t)
	if sameProcess {
		database := storetest.Open(t)
		room = createDocument(t, database, "Typing during a local move")
		gate = newGatedAppends(database, nil)
		deps := testServiceDeps(database)
		deps.Persistence, deps.TestHooks, deps.Settle = gate, testHooksOn, time.Hour
		mover = newSeamService(t, deps)
		mover.checkRendering = func(at string, write *liveWrite) {
			if at == "commit" && write.artifactID == room && pauseNextCommit.CompareAndSwap(true, false) {
				close(movePrepared)
				select {
				case <-resumeCommit:
				case <-ctx.Done():
				}
			}
		}
		mover.beforePublish = func(write *liveWrite) {
			if write.artifactID == room && pauseNextPublish.CompareAndSwap(true, false) {
				close(movePublishing)
				select {
				case <-resumePublish:
				case <-ctx.Done():
				}
			}
		}
		receiver = mover
		moverURL = newTestServer(t, mover).URL
		receiverURL = moverURL
	} else {
		pair := newBusProcessPair(t, func(pair processPair) {
			relayAlone(t, pair.taskA, roombus.FaultSettings{DropSent: []roombus.Kind{roombus.KindRelay}})
			relayAlone(t, pair.taskB, roombus.FaultSettings{})
		})
		room = createDocument(t, pair.database, "Typing during a move whose relay is lost")
		pair.artifactID = room
		mover, receiver = pair.taskA, pair.taskB
		moverURL, receiverURL, gate = pair.serverA.URL, pair.serverB.URL, pair.gateB
		afterMove = func() { afterRelaySends(t, pair) }
	}
	database := mover.store
	seedServiceText(t, mover, room, seed)
	settleCurrentGeneration(t, mover, room)
	moverPage := dialWritableStatusFramePage(t, moverURL, room)
	moverPage.handshake()
	takeQueryOwner(t, mover, room)
	seeded := movePeerPageParagraphs(t, moverPage)
	if len(seeded) != 3 || seeded[0].text != "Tin lantern." || seeded[1].text != "River stone." || seeded[2].text != "Paper kite." {
		t.Fatalf("the mover starts with %+v, want the three seeded paragraphs", seeded)
	}
	ids := make(map[string]bool, len(seeded))
	for _, paragraph := range seeded {
		if paragraph.kind != "paragraph" || paragraph.id == "" || ids[paragraph.id] {
			t.Fatalf("the seeded paragraphs have invalid or duplicate block IDs: %+v", seeded)
		}
		ids[paragraph.id] = true
	}
	move := func(block, after string, token *model.EditPrecondition) error {
		return joinedWriteContext(ctx, mover, func(joined context.Context) error {
			_, err := mover.ApplyOps(joined, room, []model.EditOp{{Op: "move", Block: block, After: "block:" + after}}, editingSession, token)
			return err
		})
	}
	if err := move(seeded[1].id, seeded[2].id, liveDocumentToken(t, mover, room)); err != nil {
		t.Fatalf("move a different block to start the archive: %v", err)
	}
	if archive, err := readMoveMappings(ctx, database.Pool, room); err != nil || !archive.Present {
		t.Fatalf("the first move left no readable archive: present=%t, error=%v", archive.Present, err)
	}
	before := []movePeerParagraph{seeded[0], seeded[2], seeded[1]}
	wantMoved := []movePeerParagraph{before[1], before[0], before[2]}
	wantEdited := slices.Clone(wantMoved)
	wantEdited[1].text = "Glazed Tin lantern."
	requireStored := func(after string, want []movePeerParagraph) {
		t.Helper()
		tree, err := readPersistedProofTree(t, ctx, database, room)
		if err != nil {
			t.Fatalf("read the durable document %s: %v", after, err)
		}
		if got := movePeerParagraphs(tree); !slices.Equal(got, want) {
			t.Errorf("%s, the durable paragraphs are %+v, want %+v", after, got, want)
		}
	}

	typist := dialWritableStatusFramePage(t, receiverURL, room)
	typist.handshake()
	witness := dialWritableStatusFramePage(t, receiverURL, room)
	witness.handshake()
	if !sameProcess {
		awaitRelayRoom(t, receiver, room)
	}
	waitForLandedAppends(t, receiver, room)
	for _, page := range []*statusFramePage{typist, witness} {
		if got := movePeerPageParagraphs(t, page); !slices.Equal(got, before) {
			t.Fatalf("a writer starts with %+v, want %+v", got, before)
		}
	}
	if roomBehind(t, receiver, room) {
		t.Fatal("the typist's room is already behind before the crossing")
	}

	fragment := typist.doc.GetXmlFragment(fragmentName)
	block, _, err := elementOfBlock(fragment, before[0].id)
	if err != nil {
		t.Fatal(err)
	}
	oldOwner := crdt.NewIDSet()
	block.EachChildItem(func(id crdt.ID, length uint64, deleted bool) bool {
		if !deleted {
			oldOwner.Add(id.Client, id.Clock, length)
		}
		return true
	})
	if oldOwner.IsEmpty() {
		t.Fatal("the typist's initial block has no live text owner")
	}
	var editErr error
	update := docspeer.Transact(typist.doc, func(tx *crdt.Transaction) {
		editErr = typeInto(typed, before[0].id)(tx, fragment)
	})
	if editErr != nil || len(update) == 0 {
		t.Fatalf("capture the typist's edit on the original owner: %d bytes, %v", len(update), editErr)
	}
	if got := movePeerPageParagraphs(t, typist); !slices.Equal(got, []movePeerParagraph{wantEdited[1], before[1], before[2]}) {
		t.Fatalf("the typist's local edit produced %+v", got)
	}
	landed := make(chan struct{}, 1)
	live := receiver.srv.GetDoc(room)
	unlisten := live.OnUpdate(func(raw []byte, _ any) {
		if slices.Equal(raw, update) {
			select {
			case landed <- struct{}{}:
			default:
			}
		}
	})
	defer unlisten()
	typistAnswers := watchAnswers(typist.connection)
	beforeHead := storedHead(t, database, room)
	token := liveDocumentToken(t, mover, room)
	gate.hold()
	defer gate.release()
	moveDone := make(chan error, 1)
	if sameProcess {
		pauseNextCommit.Store(true)
		pauseNextPublish.Store(true)
		go func() { moveDone <- move(before[0].id, before[1].id, token) }()
		select {
		case <-movePrepared:
		case err := <-moveDone:
			t.Fatalf("the move returned before reaching the pre-commit hook: %v", err)
		case <-ctx.Done():
			t.Fatal("the move never reached the pre-commit hook")
		}
	}
	typist.sendSync(ygsync.EncodeUpdate(update))
	appliedBeforeMove := true
	if sameProcess {
		state := receiver.lockState(room)
		receiver.unlockState(room, state)
		appliedBeforeMove = within(t, "the typist's Update to be deferred or reach the original room", func() (bool, bool) {
			select {
			case <-landed:
				return true, true
			default:
			}
			state.moveAdmission.mu.Lock()
			waiting := state.moveAdmission.settled.ch != nil
			state.moveAdmission.mu.Unlock()
			return false, waiting
		})
	} else {
		testwait.Receive(t, "the typist's exact Update to reach the resident room", landed)
	}
	if appliedBeforeMove {
		testwait.Eventually(t, "the typist's live edit to wait at the append gate", func() bool { return gate.waiting.Load() == 1 })
	}
	requireStored("while the original Update is queued before the move commits", before)
	var unlock func()
	if sameProcess {
		commitMove()
		select {
		case <-movePublishing:
		case err := <-moveDone:
			t.Fatalf("the move returned before reaching publication: %v", err)
		case <-ctx.Done():
			t.Fatal("the move never reached publication")
		}
		if !appliedBeforeMove {
			select {
			case <-landed:
				t.Fatal("the exact Update applied before the committed move was published")
			default:
			}
		}
		unlock = holdDocumentLock(t, database, room)
		defer unlock()
		publishMove()
		if err := testwait.Receive(t, "the local API move to commit and publish", moveDone); err != nil {
			t.Fatalf("commit the local API move: %v", err)
		}
	} else {
		if err := move(before[0].id, before[1].id, token); err != nil {
			t.Fatalf("commit the API move on the other process: %v", err)
		}
		afterMove()
		if !roomBehind(t, receiver, room) {
			t.Fatal("the typist's room received the move before its append was released")
		}
	}
	if receiver.srv.GetDoc(room) != live {
		t.Fatal("the receiver replaced its room before it checked the queued append")
	}
	requireStored("after the move and before the original append", wantMoved)
	moveRows := storedRows(t, database, room)
	if len(moveRows) == 0 || moveRows[len(moveRows)-1].version <= beforeHead {
		t.Fatalf("the API move left no durable row after head %d", beforeHead)
	}
	var retired bool
	for _, row := range moveRows {
		if row.version <= beforeHead {
			continue
		}
		clocks, err := crdt.ContentIDsFromUpdateV1(row.update)
		if err != nil {
			t.Fatalf("decode the durable move row at %d: %v", row.version, err)
		}
		retired = retired || !crdt.IntersectIDSets(oldOwner, clocks.Deletes).IsEmpty()
	}
	if !retired {
		t.Fatal("the committed move did not delete the text owner used by the typist's Update")
	}
	if sameProcess && roomBehind(t, receiver, room) {
		t.Fatal("the local room did not install the move before checking the queued append")
	}

	if unlock == nil {
		unlock = holdDocumentLock(t, database, room)
		defer unlock()
	}
	gate.release()
	waitForLockWait(t, ctx, database, documentRoomTransactionLockWait, nil)
	if appliedBeforeMove {
		typistAnswers.pingAnsweredFirst(t, typist.connection, room, "the typist's Pong while PostgreSQL holds the append lock",
			"the original Update received SyncStatus 1 before PostgreSQL could check the retired owner")
	} else {
		if err := pingMoveRoomCrossingWriter(witness); err != nil {
			t.Fatalf("the third writer's Pong while PostgreSQL holds the deferred Update: %v", err)
		}
		if got := typistAnswers.statuses(); len(got) != 0 || typistAnswers.end() != nil {
			t.Errorf("the deferred Update received statuses %v, close %v before PostgreSQL could check the retired owner", got, typistAnswers.end())
		}
	}
	requireRowsAsStored(t, database, room, moveRows)
	unlock()

	answers := within(t, "the typist's original Update to receive SyncStatus or a socket close", func() ([]answerEvent, bool) {
		statuses := typistAnswers.statuses()
		return statuses, len(statuses) > 0 || typistAnswers.end() != nil
	})
	acknowledged := false
	switch {
	case len(answers) == 1 && answers[0].status == 1:
		acknowledged = true
		requireStored("at the original Update's positive receipt", wantEdited)
	case len(answers) == 1 && answers[0].status == 0, len(answers) == 0 && moveRoomReloadClose(typistAnswers.end()):
		t.Logf("original Update was refused or its socket closed: statuses=%v, close=%v", answers, typistAnswers.end())
		requireStored("after the original Update was refused", wantMoved)
		requireRowsAsStored(t, database, room, moveRows)
	default:
		t.Errorf("the original Update received unexpected replies: statuses=%v, close=%v", answers, typistAnswers.end())
	}

	witnessErr := pingMoveRoomCrossingWriter(witness)
	switch {
	case witnessErr == nil:
		t.Log("the original third writer answered Pong")
	case !sameProcess && moveRoomReloadClose(witnessErr):
		t.Logf("the third writer on the stale process received a server reload close: %v", witnessErr)
	default:
		t.Errorf("the original third writer did not answer Pong after the typist's reply: %v", witnessErr)
	}
	if sameProcess && !acknowledged {
		t.Errorf("the original local Update received statuses %v, close %v, want one positive receipt", answers, typistAnswers.end())
	}
	if !sameProcess && !acknowledged {
		retry := dialWritableStatusFramePage(t, receiverURL, room)
		retry.handshake()
		sendMovePeerFrame(t, retry, encodeSyncStep2Update(update), "the typist's original bytes on reconnect")
		requireStored("at the reconnect's positive receipt", wantEdited)
	}
}

func testFirstMoveDuringArchiveLookup(t *testing.T) {
	t.Helper()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	room := createDocument(t, database, "Typing while the first move archive is written")
	query := &statementEnd{StatementGate: storetest.NewStatementGate()}
	deps := testServiceDeps(storetest.TracedStore(t, database, query))
	deps.TestHooks, deps.Settle = testHooksOn, time.Hour
	service := newSeamService(t, deps)
	seedServiceText(t, service, room, "Orchard wall.\n\nQuartz shelf.\n\nCanvas sail.\n")
	settleCurrentGeneration(t, service, room)
	server := newTestServer(t, service)
	mover := dialWritableStatusFramePage(t, server.URL, room)
	mover.handshake()
	takeQueryOwner(t, service, room)
	typist := dialWritableStatusFramePage(t, server.URL, room)
	typist.handshake()
	witness := dialWritableStatusFramePage(t, server.URL, room)
	witness.handshake()
	waitForLandedAppends(t, service, room)
	before := movePeerPageParagraphs(t, mover)
	if len(before) != 3 || before[0].text != "Orchard wall." || before[1].text != "Quartz shelf." || before[2].text != "Canvas sail." {
		t.Fatalf("the mover starts with %+v, want the three seeded paragraphs", before)
	}
	ids := make(map[string]bool, len(before))
	for _, block := range before {
		if block.kind != "paragraph" || block.id == "" || ids[block.id] {
			t.Fatalf("the seeded paragraphs have invalid or duplicate block IDs: %+v", before)
		}
		ids[block.id] = true
	}
	for _, page := range []*statusFramePage{typist, witness} {
		if got := movePeerPageParagraphs(t, page); !slices.Equal(got, before) {
			t.Fatalf("a writer starts with %+v, want %+v", got, before)
		}
	}
	wantMoved := []movePeerParagraph{before[1], before[2], before[0]}
	wantEdited := slices.Clone(wantMoved)
	wantEdited[0].text = "Low Quartz shelf."
	wantEdited[1].text = "Striped Canvas sail."
	fragment := typist.doc.GetXmlFragment(fragmentName)
	var editErr error
	update := docspeer.Transact(typist.doc, func(tx *crdt.Transaction) {
		if editErr = typeInto("Low ", before[1].id)(tx, fragment); editErr == nil {
			editErr = typeInto("Striped ", before[2].id)(tx, fragment)
		}
	})
	if editErr != nil || len(update) == 0 {
		t.Fatalf("make one frame that writes to both unmoved text owners: %d bytes, %v", len(update), editErr)
	}
	wantTyped := []movePeerParagraph{before[0], wantEdited[0], wantEdited[1]}
	if got := movePeerPageParagraphs(t, typist); !slices.Equal(got, wantTyped) {
		t.Fatalf("the original frame produced %+v in the typist's page, want %+v", got, wantTyped)
	}

	read := make(chan pgx.TraceQueryEndData, 1)
	resume := make(chan struct{})
	releaseRead := sync.OnceFunc(func() { close(resume) })
	defer releaseRead()
	query.Arm(func(data pgx.TraceQueryStartData) bool {
		return data.SQL == "select "+hasMoveArchiveSQL && len(data.Args) == 1 && data.Args[0] == room
	}, func(statement context.Context, _ *pgx.Conn) {
		query.hold(statement, func(_ context.Context, data pgx.TraceQueryEndData) {
			read <- data
			select {
			case <-resume:
			case <-ctx.Done():
			}
		})
	})
	token := liveDocumentToken(t, service, room)
	live := service.srv.GetDoc(room)
	original := watchAnswers(typist.connection)
	typist.sendSync(ygsync.EncodeUpdate(update))
	if result := testwait.Receive(t, "the typist's archive lookup to finish reading from PostgreSQL", read); result.Err != nil || result.CommandTag.RowsAffected() != 1 {
		t.Fatalf("the typist's archive lookup returned %s, %v, want one row and no error", result.CommandTag, result.Err)
	}
	if present, err := hasMoveArchive(ctx, database.Pool, room); err != nil || present {
		t.Fatalf("the typist's completed read preceded the first archive: present=%t, error=%v", present, err)
	}
	if _, err := joinedApplyOps(service, room, []model.EditOp{{Op: "move", Block: before[0].id, After: "block:" + before[2].id}}, editingSession, token); err != nil {
		t.Fatalf("commit and publish the first move while the typist holds its old lookup result: %v", err)
	}
	if present, err := hasMoveArchive(ctx, database.Pool, room); err != nil || !present {
		t.Fatalf("the first move did not commit its archive: present=%t, error=%v", present, err)
	}
	if service.srv.GetDoc(room) != live || roomBehind(t, service, room) {
		t.Fatal("the first move did not publish into the original room before the lookup resumed")
	}
	if got := movePeerParagraphs(persistedProofTree(t, database, room)); !slices.Equal(got, wantMoved) {
		t.Fatalf("the first move stored %+v while the typist held its old lookup result, want %+v", got, wantMoved)
	}
	moveRows := storedRows(t, database, room)
	unlock := holdDocumentLock(t, database, room)
	defer unlock()
	releaseRead()
	waitForLockWait(t, ctx, database, documentRoomTransactionLockWait, nil)
	if err := pingMoveRoomCrossingWriter(witness); err != nil {
		t.Fatalf("the third writer's Pong while PostgreSQL holds the typist's append lock: %v", err)
	}
	if got := original.statuses(); len(got) != 0 || original.end() != nil {
		t.Errorf("the typist received statuses %v, close %v before taking the append lock", got, original.end())
	}
	requireRowsAsStored(t, database, room, moveRows)
	unlock()
	answers := within(t, "the original multi-owner Update to receive SyncStatus or close", func() ([]answerEvent, bool) {
		got := original.statuses()
		return got, len(got) != 0 || original.end() != nil
	})
	if len(answers) != 1 || answers[0].status != 1 {
		t.Errorf("the original multi-owner Update received statuses %v, close %v, want one positive receipt", answers, original.end())
	}
	if got := movePeerParagraphs(persistedProofTree(t, database, room)); !slices.Equal(got, wantEdited) {
		t.Errorf("after the typist's reply, the store holds %+v, want %+v", got, wantEdited)
	}
	if err := pingMoveRoomCrossingWriter(witness); err != nil {
		t.Errorf("the original third writer did not answer Pong after the typist's reply: %v", err)
	}
}

func moveRoomReloadClose(err error) bool {
	var closed *gws.CloseError
	return errors.As(err, &closed) && closed.Code == contracts.DocumentAdmissionRevokedCloseCode
}

func pingMoveRoomCrossingWriter(page *statusFramePage) error {
	frame := encoding.EncodeBytes(func(encoder *encoding.Encoder) {
		encoder.WriteVarString(page.artifactID)
		encoder.WriteVarUint(hocuspocusPing)
	})
	writeErr := page.connection.WriteMessage(gws.BinaryMessage, frame)
	start := len(page.reads)
	deadline := time.Now().Add(roomWait(page.t))
	for page.ended == nil && page.readOneBefore(deadline) {
		if slices.Contains(page.reads[start:], hocuspocusPong) {
			return nil
		}
	}
	if page.ended != nil {
		return page.ended
	}
	return fmt.Errorf("no Pong by the read deadline (write error: %v)", writeErr)
}
