//go:build testhooks

package docs

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type heldCatchUpRead struct {
	store.Queryer
	entered chan struct{}
	release chan struct{}
	once    sync.Once
	closed  sync.Once
}

func (q *heldCatchUpRead) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	q.once.Do(func() {
		close(q.entered)
		<-q.release
	})
	return q.Queryer.Query(ctx, sql, args...)
}

func (q *heldCatchUpRead) releaseRead() {
	q.closed.Do(func() { close(q.release) })
}

// A catch-up of a room reads the committed run of its cursor, which names no version a writer
// has in flight, so between a live write's commit and its publish the catch-up applies the
// write's own stored row rather than skipping it. Applied, that row leaves the publish nothing
// to record: ygo calls no update observer for an update the room already holds, so the publish
// cancels the suppression slot it queued and broadcasts nothing, and the room's next browser
// update is stored. A publish that left its slot queued would hold the room's persistence worker
// at that update for good.
func TestACatchUpThatAppliesALiveWritesRowBeforeItsPublishLeavesTheRoomWriting(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.hooks = newTestHooks()
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	waitForLandedAppends(t, service, artifactID)
	live := service.srv.GetDoc(artifactID)
	if live == nil {
		t.Fatal("no room is resident")
	}

	read := &heldCatchUpRead{Queryer: service.store.Pool, entered: make(chan struct{}), release: make(chan struct{})}
	testcleanup.Add(t, read.releaseRead)
	var outcome catchUpOutcome
	caught := make(chan error, 1)
	go func() {
		var err error
		outcome, err = service.catchUpRoom(context.Background(), read, artifactID, live)
		caught <- err
	}()
	testwait.Receive(t, "the catch-up to take the room's committed run", read.entered)

	if err := service.ArmLiveWritePause(artifactID, PauseAfterCommit); err != nil {
		t.Fatalf("arm the pause after the write's commit: %v", err)
	}
	var releaseOnce sync.Once
	var released bool
	var releaseErr error
	releaseWrite := func() (bool, error) {
		releaseOnce.Do(func() {
			released, releaseErr = service.ReleaseLiveWritePause(artifactID, PauseAfterCommit)
		})
		return released, releaseErr
	}
	testcleanup.Add(t, func() {
		if released, err := releaseWrite(); err != nil || !released {
			t.Errorf("release the write's publish = %v, %v; want it released", released, err)
		}
	})
	written := make(chan error, 1)
	go func() {
		_, err := joinedApplyOps(service, artifactID, []model.EditOp{
			{Op: "insert", Markdown: "Agent's paragraph.", After: "Second."},
		}, model.Actor{Kind: "session", ID: "agent-session"}, nil)
		written <- err
	}()
	if err := service.AwaitLiveWriteParked(testwait.Context(t), artifactID, PauseAfterCommit); err != nil {
		t.Fatalf("wait for the write to park at its publish: %v", err)
	}

	read.releaseRead()
	if err := testwait.Receive(t, "the catch-up to apply the stored rows it read", caught); err != nil {
		t.Fatalf("catch the room up between the write's commit and its publish: %v", err)
	}
	if outcome != catchUpApplied {
		t.Fatalf("the catch-up answered %v, want catchUpApplied: it skipped the write's row, so nothing here is tested", outcome)
	}
	if markdown := liveMarkdownOf(t, service, artifactID); !strings.Contains(markdown, "Agent's paragraph.") {
		t.Fatalf("the room = %q after the catch-up, want it to hold the write's paragraph", markdown)
	}

	if released, err := releaseWrite(); err != nil || !released {
		t.Fatalf("release the write's publish = %v, %v; want it released", released, err)
	}
	if err := testwait.Receive(t, "the write to publish", written); err != nil {
		t.Fatalf("the write whose row the catch-up applied: %v", err)
	}

	state := service.lockState(artifactID)
	queued := service.suppressionQueued(artifactID)
	failed := state.failed
	service.unlockState(artifactID, state)
	if queued {
		t.Error("the publish left a suppression slot queued for a room that already held its update")
	}
	if failed != nil {
		t.Errorf("the room failed under the publish: %v", failed)
	}
	requireRoomStillWrites(t, service, artifactID, 1)
	if rows := storedUpdateRows(t, service, artifactID, persistence.Version(storedHead(t, service.store, artifactID))); rows != 1 {
		t.Errorf("the room's latest update is stored in %d rows, want 1", rows)
	}
}
