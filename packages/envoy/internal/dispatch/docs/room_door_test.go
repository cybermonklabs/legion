package docs

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAReadBesideAStaleRoomAnswersTheStoredDocument(t *testing.T) {
	t.Parallel()
	room := openRoomAcrossDelete(t)
	if err := restoreDocument(context.Background(), room.database, "DOC-1", room.artifactID); err != nil {
		t.Fatal(err)
	}
	room.requireHeldAcrossTheRestore(t)
	if got := residentRoomMarkdown(t, room.service, room.artifactID); !strings.Contains(got, refusedKeystrokeText) {
		t.Fatalf("the room holds %q, want what alice typed while the document was deleted: nothing here is tested", got)
	}

	text, err := room.service.Text(context.Background(), room.artifactID)
	if err != nil || strings.Contains(text, refusedKeystrokeText) {
		t.Fatalf("a read of the restored document beside the room that outlived the delete answered %q (%v), want the stored text %q",
			text, err, room.text)
	}
}

// If this test fails because it is brittle, delete it.
func TestAStaleRoomsRenderingAndVerdictAreNotRead(t *testing.T) {
	t.Parallel()
	for _, reader := range []string{"rendering", "schema verdict"} {
		t.Run(reader, func(t *testing.T) {
			room := openRoomAcrossDelete(t)
			if err := restoreDocument(context.Background(), room.database, "DOC-1", room.artifactID); err != nil {
				t.Fatal(err)
			}
			room.requireHeldAcrossTheRestore(t)
			rendering := room.service.renderingOf(room.service.srv.GetDoc(room.artifactID))
			if rendering == nil || schemaVerdict(rendering.verdict.Load()) == verdictUnknown {
				t.Fatal("the stale room has no cached rendering verdict, so the read below proves nothing")
			}
			switch reader {
			case "rendering":
				live, rendered, err := room.service.residentRendering(context.Background(), room.artifactID)
				if err != nil || live != nil || rendered != nil {
					t.Fatalf("read the stale room's rendering = %p, %p, %v; want no resident document or rendering", live, rendered, err)
				}
			case "schema verdict":
				verdict, err := room.service.residentVerdict(context.Background(), room.artifactID)
				if err != nil || verdict != verdictUnknown {
					t.Fatalf("read the stale room's schema verdict = %v, %v; want unknown", verdict, err)
				}
			}
		})
	}
}

func TestAnEditsLossCheckBesideAStaleRoomPublishedAfterItsForkRefusesNothing(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "Alpha paragraph.\n\nBravo paragraph.\n")
	service, _ := newTestServiceInstance(t, database)
	seedServiceText(t, service, artifactID, "Alpha paragraph.\n\nBravo paragraph.\n")
	closeDocumentRoom(t, service, artifactID)

	reached, resume := make(chan struct{}), make(chan struct{})
	var held atomic.Bool
	service.afterLoadDeletesVerified = func(room string) {
		if room == artifactID && held.CompareAndSwap(false, true) {
			close(reached)
			<-resume
		}
	}
	loaded := make(chan error, 1)
	go func() { loaded <- service.warmLiveDocument(context.Background(), artifactID) }()
	testwait.Receive(t, "the room's load to read the count of deletes and be held there", reached)
	markDocumentDeleted(t, database, "DOC-1", artifactID)
	if err := restoreDocument(context.Background(), database, "DOC-1", artifactID); err != nil {
		t.Fatal(err)
	}

	var published atomic.Bool
	service.afterForkRead = func(room string) {
		if room != artifactID || !published.CompareAndSwap(false, true) {
			return
		}
		close(resume)
		testwait.Until(t, "the held load to publish its room", func() (int, bool) {
			return 0, service.srv.GetDoc(artifactID) != nil
		})
		if err := browserStyleWrite(service, artifactID, withoutTopLevelBlock("Bravo paragraph."), make(chan struct{})); err != nil {
			t.Errorf("the browser deletes the paragraph the edit rewrites: %v", err)
		}
	}
	ops := []model.EditOp{{Op: "replace", Find: "Bravo", With: "Charlie"}}
	agent := model.Actor{Kind: "session", ID: "agent"}
	err := joinedWrite(service, func(ctx context.Context) error {
		if _, err := service.ApplyOps(ctx, artifactID, ops, agent, madeAt(1)); err != nil {
			return err
		}
		_, err := service.SnapshotVersion(ctx, artifactID, agent)
		return err
	})
	var lost *ErrEditLost
	if errors.As(err, &lost) {
		t.Fatalf("a valid edit was refused as lost to what a browser typed into a room that outlived the delete: %v", err)
	}
	if err != nil {
		t.Fatalf("apply and version a valid edit beside a room that outlived the delete: %v", err)
	}
	if !published.Load() {
		t.Fatal("the write never read the document, so the room was not published after its fork")
	}
	if err := testwait.Receive(t, "the held load to return", loaded); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	if stored := storedMarkdown(t, database, artifactID); !strings.Contains(stored, "Charlie paragraph.") {
		t.Fatalf("the store holds %q, want the edit", stored)
	}
}

func TestTheRoomPersistencePauseHoldsEveryUpdateUntilRelease(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		service := &Service{hooks: newTestHooks()}
		const point LiveWritePausePoint = "before-room-persistence"
		if err := service.ArmLiveWritePause("held", point); err != nil {
			t.Fatalf("arm the room's persistence pause: %v", err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		held := make(chan struct{}, 2)
		for range cap(held) {
			go func() {
				service.hooks.awaitPersistenceHold(ctx, "held")
				held <- struct{}{}
			}()
		}
		unrelated := make(chan struct{})
		go func() {
			service.hooks.awaitPersistenceHold(ctx, "other")
			close(unrelated)
		}()
		wait, stop := context.WithTimeout(ctx, time.Second)
		defer stop()
		if err := service.AwaitLiveWriteParked(wait, "held", point); err != nil {
			t.Fatalf("observe a parked append: %v", err)
		}
		synctest.Wait()
		select {
		case <-unrelated:
		default:
			t.Fatal("the pause blocked an unrelated room")
		}
		if len(held) != 0 {
			t.Fatalf("%d updates passed the pause before release", len(held))
		}
		if parked, err := service.ReleaseLiveWritePause("held", point); err != nil || !parked {
			t.Fatalf("release the parked updates: parked=%t, error=%v", parked, err)
		}
		synctest.Wait()
		if len(held) != cap(held) {
			t.Fatalf("only %d of %d parked updates resumed", len(held), cap(held))
		}
	})
}
