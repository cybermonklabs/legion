//go:build testhooks

package architecture

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func fencedSync(refusal error, steps *atomic.Int32) context.Context {
	return store.WithFenceStep(context.Background(), func(context.Context, pgx.Tx) error {
		steps.Add(1)
		return refusal
	})
}

func TestASyncRefusedAtItsStartersFenceAnswersNoOtherCaller(t *testing.T) {
	t.Parallel()
	startersRefusal, callersRefusal := errors.New("the fence stands above the starter's epoch"), errors.New("the fence stands above the caller's epoch")
	for _, shared := range []struct {
		name  string
		ended bool
	}{{"joined while it runs", false}, {"looked up once it ended", true}} {
		for _, caller := range []struct {
			name    string
			fenced  bool
			refusal error
		}{{"a daemon at the fence's epoch", true, nil}, {"a person", false, nil}, {"another deposed daemon", true, callersRefusal}} {
			t.Run(shared.name+"/"+caller.name, func(t *testing.T) {
				t.Parallel()
				rig := newRefusersRig(t, 0)
				installation := rig.holdNextInstallation(t)
				var stamped, starterSteps, callerSteps atomic.Int32
				callerStamped, held := make(chan struct{}), make(chan struct{})
				releaseCaller := sync.OnceFunc(func() { close(held) })
				t.Cleanup(releaseCaller)
				rig.process.afterCalledAt = func() {
					if stamped.Add(1) == 2 {
						close(callerStamped)
						if shared.ended {
							<-held
						}
					}
				}
				syncUnder := func(ctx context.Context) <-chan syncAnswer {
					answer := make(chan syncAnswer, 1)
					go func() {
						source, err := rig.process.Sync(ctx, "CORE", archRepo)
						answer <- syncAnswer{source: source, err: err}
					}()
					return answer
				}

				starter := syncUnder(fencedSync(startersRefusal, &starterSteps))
				arrived, _ := installation.channels(t)
				receiveBeforeTheDeadline(t, "the starter's run to reach its installation lookup", arrived)
				ctx := context.Background()
				if caller.fenced {
					ctx = fencedSync(caller.refusal, &callerSteps)
				}
				later := syncUnder(ctx)
				receiveBeforeTheDeadline(t, "the later caller to stamp its call", callerStamped)
				if !shared.ended {
					testwait.WithinPolling(t, beforeTheDeadline(t), testwait.Poll, "the later caller to join the starter's run",
						func() bool { return rig.taken.Load() >= 2 })
				}
				installation.releaseHeld(t)
				if answer := receiveBeforeTheDeadline(t, "the starter's answer", starter); !errors.Is(answer.err, startersRefusal) {
					t.Fatalf("the starter answered %+v (err %v); want its own refusal", answer.source, answer.err)
				}
				releaseCaller()
				answer := receiveBeforeTheDeadline(t, "the later caller's answer", later)
				if errors.Is(answer.err, startersRefusal) || !errors.Is(answer.err, caller.refusal) {
					t.Fatalf("the later caller answered err %v; want %v, what its own fence step answers", answer.err, caller.refusal)
				}
				if caller.refusal == nil && commitOf(answer) != commitOne {
					t.Fatalf("the later caller answered commit %s; want %s", commitOf(answer), commitOne)
				}
				if got := callerSteps.Load(); (got > 0) != caller.fenced {
					t.Fatalf("the later caller's own fence step ran %d times; fenced: %t", got, caller.fenced)
				}
				if starterSteps.Load() == 0 {
					t.Fatal("the starter's fence step never ran, so nothing refused its run")
				}
			})
		}
	}
}

func TestAPushThatJoinsASyncRefusedAtItsStartersFenceIsImported(t *testing.T) {
	t.Parallel()
	refusal := errors.New("the fence stands above the starter's epoch")
	rig := newRefusersRig(t, 0)
	installation := rig.holdNextInstallation(t)
	var steps atomic.Int32
	starter := make(chan syncAnswer, 1)
	go func() {
		source, err := rig.process.Sync(fencedSync(refusal, &steps), "CORE", archRepo)
		starter <- syncAnswer{source: source, err: err}
	}()
	arrived, _ := installation.channels(t)
	receiveBeforeTheDeadline(t, "the starter's run to reach its installation lookup", arrived)
	if err := handPush(context.Background(), rig.process, archRepo, "main"); err != nil {
		t.Fatal(err)
	}
	testwait.WithinPolling(t, beforeTheDeadline(t), testwait.Poll, "the push to join the starter's run",
		func() bool { return rig.taken.Load() >= 2 })
	installation.releaseHeld(t)
	if answer := receiveBeforeTheDeadline(t, "the starter's answer", starter); !errors.Is(answer.err, refusal) {
		t.Fatalf("the starter answered %+v (err %v); want its own refusal", answer.source, answer.err)
	}
	waitForPushWorkers(t, rig.process)
	if commit := recordedImport(t, rig.database); commit != commitOne {
		t.Fatalf("the push left the source at %q; want it imported at %s", commit, commitOne)
	}
}
