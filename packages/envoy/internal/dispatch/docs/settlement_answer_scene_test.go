package docs

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

//nolint:paralleltest // goroutinesIn reads every goroutine's stack in the process.
func TestSceneAnEditBehindASettlementsUncommittedStampHasNoAnswer(t *testing.T) {
	service, document := newTestService(t)
	service.settle = time.Hour
	service.hooks = newTestHooks()
	seedServiceText(t, service, document, "start\n")
	server := newTestServer(t, service)
	alice := connectWriter(t, server.URL, document, "alice")
	if err := alice.AwaitText(t, peerMarkdown, roomMarkdown(t, service, document)); err != nil {
		t.Fatalf("the browser never held the document: %v", err)
	}
	block := topBlockIDs(liveTree(t, service, document))[0]
	send := func(word string) {
		fragment := alice.Doc.GetXmlFragment(fragmentName)
		var editErr error
		if _, err := alice.Send(func(txn *crdt.Transaction) { editErr = typeInto(word+" ", block)(txn, fragment) }); err != nil || editErr != nil {
			t.Errorf("type %s: %v, %v", word, err, editErr)
		}
	}
	send("acknowledged")
	requireRoomAnswers(t, alice, "the answer to the browser once its edit is taken")
	editLiveTree(t, service, document, appendUnidentifiedBlocks(t, "unstamped"))
	waitForLandedAppends(t, service, document)
	silent, err := storetest.SecondProcess(t, service.store).Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("open the transaction that keeps the database from answering: %v", err)
	}
	testcleanup.Add(t, func() { _ = silent.Rollback(context.Background()) })
	answers := func() []HoldVerdict {
		verdicts, err := service.HoldVerdicts(document)
		if err != nil {
			t.Errorf("read the answers to the browser: %v", err)
		}
		return verdicts
	}
	answered := len(answers())
	live := service.srv.GetDoc(document)
	service.afterSettleReconcile = func(string) {
		service.afterSettleReconcile = nil
		if _, err := silent.Exec(context.Background(), `lock table doc_updates in share mode`); err != nil {
			t.Errorf("keep the database from answering: %v", err)
		}
		send("unanswered")
		if !testwait.HeldBeforeGiveUp(t, func() bool {
			return bytes.Contains(crdt.EncodeStateAsUpdateV1(live, nil), []byte("unanswered"))
		}) {
			t.Error("the browser's edit never reached the room")
		}
	}
	settled := make(chan struct{})
	go func() {
		defer close(settled)
		settleNow(service, document)
	}()
	testwait.Until(t, "the settlement to wait for the database, and the room's store worker for the settlement", func() ([2]int, bool) {
		seen := [2]int{lockWaits(t, context.Background(), service.store, "%doc_updates%"), goroutinesIn("consumeSuppressedPersistence", "[chan receive")}
		return seen, seen[0] > 0 && seen[1] > 0
	})
	testwait.Span(t, 2*time.Second, "the edit stands in the room and nothing answers it")
	if got := answers(); len(got) != answered {
		t.Errorf("SCENE: an answer to the edit behind the stamp was offered: %+v, %d before it", got, answered)
	} else {
		t.Logf("SCENE: the edit stands in the room behind the settlement's uncommitted stamp; answers offered: %d, as before it", len(got))
	}
	if err := silent.Rollback(context.Background()); err != nil {
		t.Fatalf("let the database answer again: %v", err)
	}
	testwait.Receive(t, "the settlement to end", settled)
	testwait.Until(t, "the answer to the edit once the database answers", func() ([]HoldVerdict, bool) {
		got := answers()
		return got, len(got) > answered && got[len(got)-1].Verdict == HoldVerdictReleased
	})
	if stored := storedMarkdown(t, service.store, document); !strings.Contains(stored, "unanswered") {
		t.Errorf("the edit was answered and the store holds %q", stored)
	}
	t.Log("SCENE: once the settlement had committed, the edit was stored and then answered")
}
