//go:build testhooks

package docs

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/sqlstate"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The quiet window starts when the settlement writes the notice, not when its transaction began:
// a settlement that waited on its locks longer than the quiet time still commits a notice that is
// not due yet, so the card never goes out before the document has been quiet that long.
func TestEditNoticeQuietStartsWhenTheNoticeIsWrittenNotWhenItsTransactionBegan(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	service.editNoticeQuiet = 500 * time.Millisecond
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	alice := model.Actor{Kind: "user", ID: "alice@example.com"}
	editAsConnectedPeer(t, service, artifactID, 1, alice, replaceRun("First.", "First, edited."))
	service.settleSeams.afterSettleVersionWrite = func(room string) error {
		if room == artifactID {
			// The settlement's transaction began before this wait, as it begins before the owner
			// and advisory locks a busy document makes it wait on.
			time.Sleep(time.Second)
		}
		return nil
	}
	settleCurrentGeneration(t, service, artifactID)
	service.settleSeams.afterSettleVersionWrite = nil
	row, open := readEditNotice(t, service, artifactID)
	if !open {
		t.Fatal("alice's settled edit opened no edit notice")
	}
	if !row.dueAt.After(row.now) {
		t.Fatalf("the notice was due at %v, %v before it could be read, want it still inside its quiet window", row.dueAt, row.now.Sub(row.dueAt))
	}
	if sent, err := service.sendDueEditNotices(context.Background()); err != nil || sent != 0 {
		t.Fatalf("a sweep right after the settlement = %d sent, %v; want none sent", sent, err)
	}
}

// A sweep that meets a person's settlement of the same document takes the locks in the
// settlement's order - the document owner's, then the notice row - so the two never deadlock. The
// settlement is held after its version write, holding the owner's lock, while a sweep starts on
// the document's due notice; once the settlement goes on, it moves the notice on and commits, and
// the sweep finds nothing due. Once the quiet time passes, one notice covers both people's
// versions, so each person's version is in exactly one sent notice's range.
func TestEditNoticeSweepDuringSettlement(t *testing.T) {
	t.Parallel()
	logs, logger := testLogger(slog.LevelInfo)
	service, artifactID := newTestServiceTo(t, logger)
	service.settle = time.Hour
	service.editNoticeQuiet = 500 * time.Millisecond
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	alice := model.Actor{Kind: "user", ID: "alice@example.com"}
	editAsConnectedPeer(t, service, artifactID, 1, alice, replaceRun("First.", "First, edited."))
	settleCurrentGeneration(t, service, artifactID)
	aliceVersion := latestVersionNumber(t, service, artifactID)
	makeEditNoticeDue(t, service.store, artifactID)

	bob := model.Actor{Kind: "user", ID: "bob@example.com"}
	editAsConnectedPeer(t, service, artifactID, 2, bob, replaceRun("Second.", "Second, edited."))
	type sweepResult struct {
		sent int
		err  error
	}
	swept := make(chan sweepResult, 1)
	held := false
	service.settleSeams.afterSettleVersionWrite = func(room string) error {
		if room != artifactID || held {
			return nil
		}
		held = true
		go func() {
			sent, err := service.sendDueEditNotices(store.WithTransactionTracking(context.Background()))
			swept <- sweepResult{sent, err}
		}()
		deadline := time.Now().Add(10 * time.Second)
		for {
			waiting, err := storetest.CountLockWaits(context.Background(), service.store, "%as owner_lock%")
			if err != nil {
				t.Errorf("count the sweep's lock waits: %v", err)
				return nil
			}
			if waiting > 0 {
				return nil
			}
			if time.Now().After(deadline) {
				t.Error("the sweep never waited on the document owner's lock the settlement holds")
				return nil
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	settleCurrentGeneration(t, service, artifactID)
	service.settleSeams.afterSettleVersionWrite = nil
	if !held {
		t.Fatal("bob's settlement never reached the window after its version write")
	}
	bobVersion := latestVersionNumber(t, service, artifactID)
	if bobVersion != aliceVersion+1 {
		t.Fatalf("bob's settlement wrote version %d, want %d", bobVersion, aliceVersion+1)
	}
	select {
	case result := <-swept:
		if result.err != nil || result.sent != 0 {
			t.Fatalf("the sweep that met the settlement = %d sent, %v; want none sent, since the settlement moved the notice on", result.sent, result.err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the sweep that met the settlement never finished")
	}

	deadline := time.Now().Add(10 * time.Second)
	for len(humanEdits(t, service.store, artifactID)) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("no notice went once the quiet time passed")
		}
		if _, err := service.sendDueEditNotices(store.WithTransactionTracking(context.Background())); err != nil {
			t.Fatalf("sweep after the quiet time: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	edits := humanEdits(t, service.store, artifactID)
	for _, version := range []int{aliceVersion, bobVersion} {
		covering := 0
		for _, edit := range edits {
			if edit.payload.FromVersion < version && version <= edit.payload.ToVersion {
				covering++
			}
		}
		if covering != 1 {
			t.Errorf("version %d is in %d sent notices' ranges, want exactly 1: %+v", version, covering, edits)
		}
	}
	if !slices.Equal(edits[0].payload.Editors, []string{alice.ID, bob.ID}) || !edits[0].actor.SameAs(bob) {
		t.Errorf("the notice names %v, by %+v; want alice and bob, by bob", edits[0].payload.Editors, edits[0].actor)
	}
	if logged := logs.String(); sqlstate.TextNamesSQLState(logged, pgerrcode.DeadlockDetected) || strings.Contains(logged, "deadlock detected") {
		t.Fatalf("the settlement and the sweep logged a deadlock:\n%s", logged)
	}
}
