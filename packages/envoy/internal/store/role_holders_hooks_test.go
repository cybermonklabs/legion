//go:build testhooks

package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func restartRoleViewTimingOutAfter(t *testing.T, conn *natsgo.Conn, reg *Registry, rawRoles natsgo.KeyValue, delivered int) (reread func()) {
	t.Helper()
	reg.roleWatcher.Stop()
	reg.resetRoleHolders()
	roles, err := bus.WrapKeyValue(conn, rawRoles)
	if err != nil {
		t.Fatalf("wrap the role bucket: %v", err)
	}
	stalling := bus.NewKeyValue(rawRoles, &stallFirstKV{KeyValue: roles.WatchHandle(), after: delivered}, roles.Streams())
	waits := clocktest.New(registryClockStart)
	reg.roleWatcher = kvwatch.New("role claims", stalling, roleCache{reg},
		kvwatch.WithAfterFunc(func(d time.Duration, f func()) kvwatch.Timer { return waits.AfterFunc(d, f) }),
		kvwatch.WithNow(waits.Now), kvwatch.WithStreamProbeInterval(0))
	reg.roleWatcher.Start()
	testwait.Until(t, fmt.Sprintf("the stalled first read to deliver %d claims", delivered), func() (string, bool) {
		reg.holdersMu.RLock()
		held := reg.roleHolders.Len()
		reg.holdersMu.RUnlock()
		return fmt.Sprintf("the view holds %d claims", held), held == delivered
	})
	waits.AwaitArmedAt(t, "the stalled scan's idle wait", registryClockStart.Add(kvwatch.ScanIdleTimeout))
	waits.Advance(kvwatch.ScanIdleTimeout)
	return func() {
		t.Helper()
		armed := waits.AwaitArmed(t, "the re-read the timed-out scan armed", 1)
		waits.Set(armed[0])
	}
}

func TestARoleViewWhoseFirstScanTimedOutAnswersOnlyOnceItsRescanCompletes(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	reg := openRegistry(t, conn)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	rawRoles, err := js.KeyValue(bus.RoleClaimBucket)
	if err != nil {
		t.Fatalf("open the role bucket: %v", err)
	}
	putRoleClaim(t, rawRoles, "architect", "ses_other", reg.now)
	putRoleClaim(t, rawRoles, "reviewer", "ses_holder", reg.now)
	putRoleClaim(t, rawRoles, "planner", "ses_holder", reg.now)
	waitForHeld(t, reg, "ses_holder", "planner", "reviewer")

	reread := restartRoleViewTimingOutAfter(t, conn, reg, rawRoles, 1)
	waitFor(t, reg.roleWatcher.Ready)
	if roles, err := reg.RolesHeldBy("ses_holder"); !errors.Is(err, ErrRoleViewNotReady) {
		t.Fatalf("after a first scan the idle timer ended, RolesHeldBy(ses_holder) = %v, %v; want ErrRoleViewNotReady", roles, err)
	}
	if refusals := heldOnceComplete(t, reg, "ses_holder", []string{"planner", "reviewer"}, reread); refusals == 0 {
		t.Fatal("the view answered at once; the test needs it refused until the rescan completes")
	}
	if got := heldRoles(t, reg, "ses_other"); !slices.Equal(got, []string{"architect"}) {
		t.Fatalf("after the rescan ses_other holds %v, want [architect]", got)
	}
}

// If this test fails because it is brittle, delete it.
func TestWaitForCacheReadyHoldsUntilTheRoleClaimViewAnswers(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	reg := openRegistry(t, conn)
	if _, _, err := reg.SetRole("ses_holder", "m1", "reviewer", false); err != nil {
		t.Fatalf("claim reviewer: %v", err)
	}
	if _, _, err := reg.SetRole("ses_holder", "m1", "planner", false); err != nil {
		t.Fatalf("claim planner: %v", err)
	}
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	rawRoles, err := js.KeyValue(bus.RoleClaimBucket)
	if err != nil {
		t.Fatalf("open the role bucket: %v", err)
	}
	waitForHeld(t, reg, "ses_holder", "planner", "reviewer")

	reread := restartRoleViewTimingOutAfter(t, conn, reg, rawRoles, 1)

	type readiness struct {
		err   error
		roles []string
		read  error
	}
	ctx := &doneCounted{Context: testwait.Context(t)}
	returned := make(chan readiness, 1)
	go func() {
		err := reg.WaitForCacheReady(ctx)
		roles, read := reg.RolesHeldBy("ses_holder")
		returned <- readiness{err: err, roles: roles, read: read}
	}()
	if roles, err := reg.RolesHeldBy("ses_holder"); !errors.Is(err, ErrRoleViewNotReady) {
		t.Fatalf("between the timed-out scan and its re-read, RolesHeldBy(ses_holder) = %v, %v; want ErrRoleViewNotReady", roles, err)
	}
	testwait.Until(t, "WaitForCacheReady to wait on the role claim view, its context's Done called twice", func() (string, bool) {
		if len(returned) != 0 {
			t.Fatalf("WaitForCacheReady returned before the re-read, its context's Done called %d times", ctx.calls.Load())
		}
		calls := ctx.calls.Load()
		return fmt.Sprintf("Done called %d times", calls), calls >= 2
	})
	reread()
	ready := testwait.Receive(t, "WaitForCacheReady to return once the re-read completes", returned)
	if ready.err != nil {
		t.Fatalf("WaitForCacheReady: %v", ready.err)
	}
	if ready.read != nil {
		t.Fatalf("RolesHeldBy(ses_holder) refused the read right after WaitForCacheReady returned: %v", ready.read)
	}
	if !slices.Equal(ready.roles, []string{"planner", "reviewer"}) {
		t.Fatalf("right after WaitForCacheReady returned, ses_holder holds %v, want [planner reviewer]", ready.roles)
	}
}

type doneCounted struct {
	context.Context

	calls atomic.Int64
}

func (c *doneCounted) Done() <-chan struct{} {
	c.calls.Add(1)
	return c.Context.Done()
}
