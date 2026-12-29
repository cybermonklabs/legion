//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

func TestEditNoticeQuietStartsWhenTheNoticeIsWrittenNotWhenItsTransactionBegan(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	service.editNoticeQuiet = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	alice := model.Actor{Kind: "user", ID: "alice@example.com"}
	editAsConnectedPeer(t, service, artifactID, 1, alice, replaceRun("First.", "First, edited."))
	var reached time.Time
	service.afterSettleVersionWrite = func(room string) error {
		if room == artifactID {
			return service.store.Pool.QueryRow(context.Background(), `select clock_timestamp()`).Scan(&reached)
		}
		return nil
	}
	settleCurrentGeneration(t, service, artifactID)
	service.afterSettleVersionWrite = nil
	row, open := readEditNotice(t, service, artifactID)
	if !open {
		t.Fatal("alice's settled edit opened no edit notice")
	}
	if quietFrom := row.dueAt.Add(-time.Hour); reached.IsZero() || quietFrom.Before(reached) {
		t.Fatalf("the notice's quiet window starts at %v, before %v, a moment its settlement had passed once it wrote its version", quietFrom, reached)
	}
	if sent, err := service.sendDueEditNotices(context.Background()); err != nil || sent != 0 {
		t.Fatalf("a sweep right after the settlement = %d sent, %v; want none sent", sent, err)
	}
}

func TestAnEditNoticeWaitsForItsTurnWithoutAConnection(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	service.editNoticeQuiet = time.Hour
	seedServiceText(t, service, artifactID, "First.\n")
	settleCurrentGeneration(t, service, artifactID)
	alice := model.Actor{Kind: "user", ID: "alice@example.com"}
	editAsConnectedPeer(t, service, artifactID, 1, alice, replaceRun("First.", "First, edited."))
	settleCurrentGeneration(t, service, artifactID)
	makeEditNoticeDue(t, service.store, artifactID)
	published, unsubscribe := service.events.Subscribe()
	defer unsubscribe()
	storetest.RequireWaitWithoutConnection(t, service.store, store.IssueOwner("DOC-1"), "the sweep of edit notices", func(ctx context.Context) error {
		sent, err := service.sendDueEditNotices(ctx)
		if err == nil && sent != 1 {
			err = fmt.Errorf("the sweep sent %d notices, want 1", sent)
		}
		return err
	})
	if edits := humanEdits(t, service.store, artifactID); len(edits) != 1 {
		t.Errorf("the document has the notices %+v, want 1", edits)
	}
	if _, open := readEditNotice(t, service, artifactID); open {
		t.Error("the sent notice is still open")
	}
	if sent := len(published); sent != 1 {
		t.Errorf("the broker's subscriber holds %d events, want the notice alone", sent)
	}
}

func TestEditNoticeSweepDuringSettlement(t *testing.T) {
	t.Parallel()
	logs, logger := testLogger(slog.LevelInfo)
	service, artifactID := newTestServiceTo(t, logger)
	service.settle = time.Hour
	service.editNoticeQuiet = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	alice := model.Actor{Kind: "user", ID: "alice@example.com"}
	editAsConnectedPeer(t, service, artifactID, 1, alice, replaceRun("First.", "First, edited."))
	settleCurrentGeneration(t, service, artifactID)
	aliceVersion := latestVersionNumber(t, service, artifactID)
	makeEditNoticeDue(t, service.store, artifactID)

	limits := service.store.Pool.TurnLimits()
	limits.GiveWay = 0
	service.store.Pool.SetTurnLimitsForTest(limits)
	bob := model.Actor{Kind: "user", ID: "bob@example.com"}
	editAsConnectedPeer(t, service, artifactID, 2, bob, replaceRun("Second.", "Second, edited."))
	type sweepResult struct {
		sent int
		err  error
	}
	swept := make(chan sweepResult, 1)
	held := false
	service.afterSettleVersionWrite = func(room string) error {
		if room != artifactID || held {
			return nil
		}
		held = true
		go func() {
			sent, err := service.sendDueEditNotices(poolguard.WithTransactionTracking(context.Background()))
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
	service.afterSettleVersionWrite = nil
	if !held {
		t.Fatal("bob's settlement never reached the window after its version write")
	}
	bobVersion := latestVersionNumber(t, service, artifactID)
	if bobVersion != aliceVersion+1 {
		t.Fatalf("bob's settlement wrote version %d, want %d", bobVersion, aliceVersion+1)
	}
	if result := testwait.Receive(t, "the sweep that met the settlement to finish", swept); result.err != nil || result.sent != 0 {
		t.Fatalf("the sweep that met the settlement = %d sent, %v; want none sent, since the settlement moved the notice on", result.sent, result.err)
	}

	makeEditNoticeDue(t, service.store, artifactID)
	if sent, err := service.sendDueEditNotices(poolguard.WithTransactionTracking(context.Background())); err != nil || sent != 1 {
		t.Fatalf("the sweep once the quiet time passed = %d sent, %v; want 1 sent", sent, err)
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
	if logged := logs.String(); store.TextNamesSQLState(logged, pgerrcode.DeadlockDetected) || strings.Contains(logged, "deadlock detected") {
		t.Fatalf("the settlement and the sweep logged a deadlock:\n%s", logged)
	}
}
