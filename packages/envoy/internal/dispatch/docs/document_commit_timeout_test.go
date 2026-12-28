package docs

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAWriteWhoseCommitGetsNoAnswerFreesItsDocument(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	alice, bob := model.Actor{Kind: "user", ID: "alice"}, model.Actor{Kind: "user", ID: "bob"}
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	through, answer := storetest.LosesCommitAnswer(t, database)
	fake := clocktest.New(time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC))
	deps := testServiceDeps(through)
	deps.Settle, deps.Clock = time.Hour, fake
	service := newSeamService(t, deps)
	service.SetFormGate(formKept)
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	if err := service.warmLiveDocument(ctx, artifactID); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	waitForLandedAppends(t, service, artifactID)
	roomFailed := watchRoomFailed(t, service, artifactID)
	head := storedHead(t, database, artifactID)

	answer.Lose("insert into doc_updates")
	written, commit := make(chan struct{}), make(chan struct{})
	first := make(chan error, 1)
	go func() {
		first <- joinedWrite(service, func(ctx context.Context) error {
			err := service.ProjectMark(ctx, artifactID, "alices-mark", MarkRecord{
				Kind: "comment", By: "user:alice", CreatedAt: time.Now().UTC().Format(time.RFC3339Nano), Text: "note",
			}, alice)
			close(written)
			<-commit
			return err
		})
	}()
	testwait.Receive(t, "the first write to hold the document's lock", written)
	peer := typeInRoom(t, service, artifactID, 1, bob, appendBlocks(t, "Bob's paragraph.\n"))
	waitForLockWait(t, ctx, database, "%pg_advisory_xact_lock%", first)
	close(commit)
	testwait.Receive(t, "the first write's commit to leave", answer.Lost())
	waitForResolutionWaiters(t, service, artifactID, 1, first)
	if stored := storedHead(t, database, artifactID); stored != head+1 {
		t.Fatalf("the document's head is %d with the first write's commit in and its answer lost, want %d", stored, head+1)
	}

	fake.Advance(documentCommitTimeout)
	if err := testwait.Receive(t, "the first write to give up on its commit's answer", first); !errors.Is(err, ErrCommitUnanswered) {
		t.Errorf("the first write answered %v, want %v", err, ErrCommitUnanswered)
	}
	testwait.Eventually(t, "the room to fail", roomFailed)

	lock, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the lock's transaction: %v", err)
	}
	defer lock.Rollback(ctx)
	if err := lockDocumentRoom(testwait.Context(t), lock, artifactID); err != nil {
		t.Fatalf("take the document's lock as another process does: %v", err)
	}
	if err := lock.Rollback(ctx); err != nil {
		t.Fatalf("give the document's lock back: %v", err)
	}

	resendUntilStored(t, service, artifactID, 1, bob, peer)
	if stored := storedMarkdown(t, database, artifactID); strings.Count(stored, "Bob's paragraph.") != 1 {
		t.Errorf("the stored document holds Bob's paragraph %d times, want once:\n%s", strings.Count(stored, "Bob's paragraph."), stored)
	}
	if !storedMarkRecord(t, database, artifactID, "alices-mark") {
		t.Error("the stored document lost the mark of the first write, whose commit Postgres took")
	}
	if checked := assertStoredOrder(t, service, artifactID); checked.UpdatesChecked == 0 {
		t.Fatal("the check compared no update, so a clean result means nothing")
	}
}
