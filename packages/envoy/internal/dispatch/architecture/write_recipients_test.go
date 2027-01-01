//go:build testhooks

package architecture

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type observedSyncAnswer struct {
	syncAnswer
	ids []int64
}

func observeArchitectureSync(ctx context.Context, process *Importer) <-chan observedSyncAnswer {
	answered := make(chan observedSyncAnswer, 1)
	go func() {
		var ids []int64
		ctx := events.WithCommittedObserver(ctx, func(id int64) { ids = append(ids, id) })
		source, err := process.Sync(ctx, "CORE", archRepo)
		answered <- observedSyncAnswer{syncAnswer: syncAnswer{source: source, err: err}, ids: ids}
	}()
	return answered
}

func TestArchitectureWriteRecipientsReachEachAcceptingWaiter(t *testing.T) {
	t.Parallel()
	for _, cancelStarter := range []bool{false, true} {
		t.Run(map[bool]string{false: "two_waiters", true: "cancelled_starter"}[cancelStarter], func(t *testing.T) {
			rig := newRefusersRig(t, 0)
			hold := rig.holdNextInstallation(t)
			held, _ := hold.channels(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			first := observeArchitectureSync(ctx, rig.process)
			receiveBeforeTheDeadline(t, "starter to enter the installation read", held)
			second := observeArchitectureSync(t.Context(), rig.process)
			testwait.Until(t, "both callers to join before the head lookup", func() (int32, bool) {
				got := rig.taken.Load()
				return got, got >= 2
			})
			var one observedSyncAnswer
			if cancelStarter {
				cancel()
				one = receiveBeforeTheDeadline(t, "cancelled starter result", first)
			}
			hold.releaseHeld(t)
			if !cancelStarter {
				one = receiveBeforeTheDeadline(t, "starter result", first)
			}
			two := receiveBeforeTheDeadline(t, "waiter result", second)
			if two.err != nil || len(two.ids) != 1 || two.ids[0] == 0 {
				t.Fatalf("waiter result: %#v", two)
			}
			if cancelStarter {
				if !errors.Is(one.err, context.Canceled) || len(one.ids) != 0 {
					t.Fatalf("cancelled starter observed a later commit: %#v", one)
				}
			} else if one.err != nil || len(one.ids) != 1 || one.ids[0] != two.ids[0] {
				t.Fatalf("waiters did not observe one shared committed identity: %#v, %#v", one, two)
			}
			if got := rig.lookups.Load(); got != 1 {
				t.Fatalf("shared flight made %d head lookups", got)
			}
		})
	}
}

func TestArchitectureWriteRecipientsExcludeRefusedStaleFlight(t *testing.T) {
	t.Parallel()
	rig := newRefusersRig(t, 0)
	first := rig.holdTheFirstFlight(t)
	later := observeArchitectureSync(t.Context(), rig.process)
	testwait.Until(t, "later caller to join the stale flight", func() (int32, bool) {
		got := rig.taken.Load()
		return got, got >= 2
	})
	rig.branch.moveHead(commitTwo)
	rig.branch.releaseHeld()
	if answer := receiveBeforeTheDeadline(t, "first flight result", first); answer.err != nil {
		t.Fatal(answer.err)
	}
	answer := receiveBeforeTheDeadline(t, "fresh flight result", later)
	if answer.err != nil || len(answer.ids) != 1 {
		t.Fatalf("fresh result: %#v", answer)
	}
	var committed string
	if err := rig.database.Pool.QueryRow(t.Context(), `select payload->>'commit' from events where id = $1`, answer.ids[0]).Scan(&committed); err != nil {
		t.Fatal(err)
	}
	if committed != commitTwo || commitOf(answer.syncAnswer) != commitTwo {
		t.Fatalf("caller observed the refused flight: %s, %#v", committed, answer)
	}
	if rig.refusals.Load() == 0 {
		t.Fatal("the later caller accepted a flight older than calledAt")
	}
}

func TestArchitectureWriteRecipientsLeaveEventlessFlightsEmpty(t *testing.T) {
	t.Parallel()
	rig := newRefusersRig(t, 0)
	if _, err := rig.process.Sync(t.Context(), "CORE", archRepo); err != nil {
		t.Fatal(err)
	}
	answer := receiveBeforeTheDeadline(t, "unchanged flight result", observeArchitectureSync(t.Context(), rig.process))
	if answer.err != nil || len(answer.ids) != 0 {
		t.Fatalf("unchanged flight invented an event: %#v", answer)
	}
}

func TestArchitectureWriteRecipientsObserveCommittedFailures(t *testing.T) {
	t.Parallel()
	rig := newRefusersRig(t, 0)
	rig.branch.holdNextHeadLookupAnswering(http.StatusBadGateway)
	answering := observeArchitectureSync(t.Context(), rig.process)
	rig.branch.waitHeld(t)
	rig.branch.releaseHeld()
	answer := receiveBeforeTheDeadline(t, "failed flight result", answering)
	if answer.err == nil || len(answer.ids) != 1 {
		t.Fatalf("recorded failure missing: %#v", answer)
	}
	var kind string
	if err := rig.database.Pool.QueryRow(t.Context(), `select type from events where id = $1`, answer.ids[0]).Scan(&kind); err != nil {
		t.Fatal(err)
	}
	if kind != "architecture.sync_failed" {
		t.Fatalf("observed %s, want the committed failure", kind)
	}
}
