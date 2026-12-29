package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch/kvwatchtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

func (r *Registry) applyRoleClaim(entry natsgo.KeyValueEntry) {
	roleCache{r}.Apply(kvwatch.LegacyEntry(entry), kvwatch.Read{})
}

func (r *Registry) resetRoleHolders() {
	r.holdersMu.Lock()
	defer r.holdersMu.Unlock()
	r.roleHolders = newRoleHolderCopy(r)
}

func holderOf(r *Registry, role string) string {
	r.holdersMu.RLock()
	defer r.holdersMu.RUnlock()
	holder, _ := r.roleHolders.Get(role)
	return holder
}

func servableView(r *Registry) bool { return r.roleWatcher.Servable() == nil }

type gatedRoleClaims struct {
	r     *Registry
	hold  func(key string)
	began func(read kvwatch.Read)
}

func (g gatedRoleClaims) BeginRead(read kvwatch.Read) {
	if g.began != nil {
		g.began(read)
	}
	roleCache{g.r}.BeginRead(read)
}

func (g gatedRoleClaims) Apply(entry kvwatch.Entry, read kvwatch.Read) {
	if g.hold != nil {
		g.hold(entry.Key)
	}
	roleCache{g.r}.Apply(entry, read)
}

func (g gatedRoleClaims) CompleteRead(read kvwatch.Read) { roleCache{g.r}.CompleteRead(read) }

func holdRoleView(t *testing.T, reg *Registry, held string) {
	t.Helper()
	gate := make(chan struct{})
	t.Cleanup(func() { close(gate) })
	reg.roleWatcher.Stop()
	reg.roleWatcher = kvwatch.New("role claims", reg.roles(), gatedRoleClaims{r: reg, hold: func(key string) {
		if key == held {
			<-gate
		}
	}})
	reg.roleWatcher.Start()
	waitFor(t, func() bool { return servableView(reg) })
}

type stallFirstKV struct {
	jetstream.KeyValue

	after   int
	stalled atomic.Bool
}

func (k *stallFirstKV) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	if k.stalled.Swap(true) {
		return k.KeyValue.Watch(ctx, keys, opts...)
	}
	return earlyEndKV{KeyValue: k.KeyValue, after: k.after}.Watch(ctx, keys, opts...)
}

func heldRoles(t *testing.T, reg *Registry, sessionID string) []string {
	t.Helper()
	roles, err := reg.RolesHeldBy(sessionID)
	if err != nil {
		t.Fatalf("RolesHeldBy(%s): %v", sessionID, err)
	}
	return roles
}

// If this test fails because it is brittle, delete it.
func TestRolesHeldByFollowsTheRoleClaims(t *testing.T) {
	t.Parallel()
	logs, logger := ownLogs()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	rawRoles, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.RoleClaimBucket, Storage: natsgo.FileStorage})
	if err != nil {
		t.Fatalf("create the role bucket: %v", err)
	}
	clock := clocktest.New(registryClockStart)
	putRoleClaim(t, rawRoles, "restored", "ses_a", clock.Now)

	reg := openRegistry(t, conn, WithClock(clock.Now), WithLogger(logger))
	if err := reg.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("WaitForCacheReady: %v", err)
	}
	if _, err := reg.Upsert(Interest{SessionID: "ses_b", MachineID: "m1"}, []string{"notifications.role.restored"}); err != nil {
		t.Fatalf("upsert ses_b: %v", err)
	}
	if got := heldRoles(t, reg, "ses_a"); !slices.Equal(got, []string{"restored"}) {
		t.Fatalf("the holder of a claim stored before Open holds %v, want [restored]", got)
	}
	if got := heldRoles(t, reg, "ses_b"); len(got) != 0 {
		t.Fatalf("a session whose record carries a role topic but whose claim names another holds %v, want none", got)
	}

	held := func(sessionID string, want ...string) func() bool {
		return func() bool {
			got, err := reg.RolesHeldBy(sessionID)
			return err == nil && slices.Equal(got, append([]string{}, want...))
		}
	}
	putRoleClaim(t, rawRoles, "reviewer", "ses_a", reg.now)
	waitFor(t, held("ses_a", "restored", "reviewer"))

	putRoleClaim(t, rawRoles, "reviewer", "ses_b", reg.now)
	waitFor(t, held("ses_b", "reviewer"))
	waitFor(t, held("ses_a", "restored"))

	if err := rawRoles.Delete("reviewer"); err != nil {
		t.Fatalf("delete reviewer's claim: %v", err)
	}
	waitFor(t, held("ses_b"))

	if _, err := rawRoles.Put("restored", []byte(`{"holder_session_id":""}`)); err != nil {
		t.Fatalf("store a claim naming no holder: %v", err)
	}
	waitFor(t, held("ses_a"))
	logtest.AwaitLogged(t, logs, "the WARN that reports the claim naming no holder", "role claim watcher found a claim it cannot read")
	if n := strings.Count(logs.String(), "role claim watcher found a claim it cannot read"); n != 1 {
		t.Fatalf("one undecodable claim logged %d times, want once:\n%s", n, logs.String())
	}

	gate := make(chan struct{})
	var openOnce sync.Once
	open := func() { openOnce.Do(func() { close(gate) }) }
	t.Cleanup(open)
	reg.roleWatcher.Stop()
	reg.roleWatcher = kvwatch.New("role claims", reg.roles(), gatedRoleClaims{r: reg, hold: func(key string) {
		if key == "planner" {
			<-gate
		}
	}}, kvwatch.WithLogger(logger))
	reg.roleWatcher.Start()
	waitFor(t, func() bool {
		return servableView(reg)
	})
	claimRoleAs(t, reg, "ses_c", "m1", "planner", roleClaimInstance)
	if got := heldRoles(t, reg, "ses_c"); !slices.Equal(got, []string{"planner"}) {
		t.Fatalf("a claim this registry wrote is not in its view as the write answers: %v", got)
	}
	if _, err := reg.Remove(context.Background(), "ses_c", []string{"notifications.role.planner"}, releasedByItsProcess, nil); err != nil {
		t.Fatalf("release planner: %v", err)
	}
	if got := heldRoles(t, reg, "ses_c"); len(got) != 0 {
		t.Fatalf("a claim this registry released is still in its view as the release answers: %v", got)
	}
	open()
}

// RolesHeld counts the claims that stand in the watcher's copy: a deleted claim leaves the count,
// though its delete marker stays a message of the bucket's stream.
func TestRolesHeldCountsTheClaimsThatStand(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	rawRoles, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.RoleClaimBucket, Storage: natsgo.FileStorage})
	if err != nil {
		t.Fatalf("create the role bucket: %v", err)
	}
	clock := clocktest.New(registryClockStart)
	putRoleClaim(t, rawRoles, "restored", "ses_a", clock.Now)
	reg := openRegistry(t, conn, WithClock(clock.Now))
	if err := reg.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("WaitForCacheReady: %v", err)
	}
	if got := reg.RolesHeld(); got != 1 {
		t.Fatalf("RolesHeld = %d over the one claim stored before Open, want 1", got)
	}
	putRoleClaim(t, rawRoles, "reviewer", "ses_b", reg.now)
	waitFor(t, func() bool { return reg.RolesHeld() == 2 })
	if err := rawRoles.Delete("reviewer"); err != nil {
		t.Fatalf("delete reviewer's claim: %v", err)
	}
	waitFor(t, func() bool { return reg.RolesHeld() == 1 })
	status, err := rawRoles.Status()
	if err != nil {
		t.Fatalf("read the role bucket's status: %v", err)
	}
	if values := status.Values(); values != 2 {
		t.Fatalf("the role bucket's stream holds %d messages, want 2: restored's claim and reviewer's delete marker", values)
	}
}

func TestRolesHeldByRefusesWhenItsViewCannotAnswer(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	reg := openRegistry(t, conn)
	if err := reg.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("WaitForCacheReady: %v", err)
	}
	if _, err := reg.RolesHeldBy("ses_a"); err != nil {
		t.Fatalf("a ready view refused: %v", err)
	}
	roles := reg.roles()
	reg.roleWatcher.Stop()
	ending := bus.NewKeyValue(roles.Legacy(), earlyEndKV{KeyValue: roles.WatchHandle(), after: 1, ended: true}, roles.Streams())
	reg.roleWatcher = kvwatch.New("role claims", ending, roleCache{reg})
	reg.roleWatcher.Start()
	testwait.Until(t, "the view to answer once its watcher's read of the empty bucket completes", func() (string, bool) {
		_, err := reg.RolesHeldBy("ses_a")
		return fmt.Sprintf("RolesHeldBy(ses_a) refused with %v", err), err == nil
	})
	putRoleClaim(t, roles.Legacy(), "reviewer", "ses_b", reg.now)
	testwait.Until(t, "RolesHeldBy to refuse once the role claim watcher's updates closed", func() (string, bool) {
		held, err := reg.RolesHeldBy("ses_a")
		return fmt.Sprintf("RolesHeldBy(ses_a) = %v, %v", held, err), errors.Is(err, ErrRoleViewNotReady)
	})
	if reg.WatchErr() == nil {
		t.Fatal("the registry reports no watcher error while its role claim view cannot answer")
	}

	if _, err := (&Registry{}).RolesHeldBy("ses_a"); !errors.Is(err, ErrRoleViewNotReady) {
		t.Fatalf("a registry no watcher feeds answered RolesHeldBy with %v, want ErrRoleViewNotReady", err)
	}
}

func heldOnceComplete(t *testing.T, reg *Registry, sessionID string, want []string, release func()) int {
	t.Helper()
	refusals := 0
	testwait.Until(t, fmt.Sprintf("RolesHeldBy(%s) to answer %v", sessionID, want), func() (string, bool) {
		roles, err := reg.RolesHeldBy(sessionID)
		switch {
		case err == nil && slices.Equal(roles, want):
			return fmt.Sprintf("%v after %d refusals", roles, refusals), true
		case err == nil:
			t.Fatalf("RolesHeldBy(%s) answered %v, want %v or ErrRoleViewNotReady: a holder reported without its role", sessionID, roles, want)
		case !errors.Is(err, ErrRoleViewNotReady):
			t.Fatalf("RolesHeldBy(%s) refused with %v, want ErrRoleViewNotReady", sessionID, err)
		}
		refusals++
		if refusals == 1 && release != nil {
			release()
		}
		return fmt.Sprintf("refused %d times, last with %v", refusals, err), false
	})
	return refusals
}

func waitForHeld(t *testing.T, reg *Registry, sessionID string, want ...string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the role claim view to name %s the holder of %v", sessionID, want), func() (string, bool) {
		roles, err := reg.RolesHeldBy(sessionID)
		return fmt.Sprintf("RolesHeldBy(%s) = %v, %v", sessionID, roles, err), err == nil && slices.Equal(roles, want)
	})
}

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

func TestARecreatedRoleBucketsViewAnswersOnlyOnceItsRefillCompletes(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	reg := openRegistry(t, conn)
	if _, _, err := reg.SetRole("ses_holder", "m1", "reviewer", false); err != nil {
		t.Fatalf("SetRole: %v", err)
	}
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	old, err := js.KeyValue(bus.RoleClaimBucket)
	if err != nil {
		t.Fatalf("open the role bucket: %v", err)
	}
	putRoleClaim(t, old, "planner", "ses_holder", reg.now)
	oldArchitect := putRoleClaim(t, old, "architect", "ses_other", reg.now)
	waitFor(t, func() bool {
		holder, errHolder := reg.RolesHeldBy("ses_holder")
		other, errOther := reg.RolesHeldBy("ses_other")
		return errHolder == nil && errOther == nil &&
			slices.Equal(holder, []string{"planner", "reviewer"}) && slices.Equal(other, []string{"architect"})
	})

	var refilling atomic.Bool
	held := make(chan struct{})
	var holdOnce, releaseOnce sync.Once
	released := make(chan struct{})
	release := func() { releaseOnce.Do(func() { close(released) }) }
	t.Cleanup(release)
	cache := gatedRoleClaims{
		r: reg,
		hold: func(key string) {
			if refilling.Load() && key == "reviewer" {
				holdOnce.Do(func() { close(held) })
				<-released
			}
		},
		began: func(read kvwatch.Read) {
			if read.Recreated {
				refilling.Store(true)
			}
		},
	}
	reg.roleWatcher.Stop()
	reg.roleWatcher = kvwatch.New("role claims", reg.roles(), cache, kvwatch.WithRequestWait(untilGiveUp(t)), kvwatch.WithStreamProbeInterval(0))
	reg.roleWatcher.Start()
	waitFor(t, reg.roleWatcher.Ready)
	heldOnceComplete(t, reg, "ses_holder", []string{"planner", "reviewer"}, nil)

	if err := js.DeleteKeyValue(bus.RoleClaimBucket); err != nil {
		t.Fatalf("delete the role bucket: %v", err)
	}
	recreated := testnats.RecreateKeyValue(t, js, &natsgo.KeyValueConfig{Bucket: bus.RoleClaimBucket, Replicas: 1, Storage: natsgo.FileStorage})
	if newArchitect := putRoleClaim(t, recreated, "architect", "ses_other", reg.now); newArchitect >= oldArchitect {
		t.Fatalf("the new bucket's architect claim is at revision %d, the old one's at %d; the test needs the new one lower", newArchitect, oldArchitect)
	}
	putRoleClaim(t, recreated, "reviewer", "ses_holder", reg.now)
	rewatchWhileGated(t, reg, conn)
	testwait.Receive(t, "a refill of the recreated bucket to reach the holder's claim", held)
	if got := heldRoles(t, reg, "ses_holder"); !slices.Equal(got, []string{"planner", "reviewer"}) {
		t.Fatalf("with the refill short of the holder's claim, ses_holder holds %v, want the copy it had, [planner reviewer]", got)
	}
	release()
	kvwatchtest.AwaitFollowing(t, "the refill of the recreated bucket to complete", reg.roleWatcher)
	if got := heldRoles(t, reg, "ses_holder"); !slices.Equal(got, []string{"reviewer"}) {
		t.Fatalf("after the refill ses_holder holds %v, want [reviewer]: a claim only the old bucket had outlived the reset", got)
	}
	if got := heldRoles(t, reg, "ses_other"); !slices.Equal(got, []string{"architect"}) {
		t.Fatalf("after the refill ses_other holds %v, want [architect]: the old bucket's revision fenced out the new bucket's claim", got)
	}
}

type endingGetKeyValue struct {
	natsgo.KeyValue

	key       string
	end       context.CancelFunc
	answer    <-chan struct{}
	answered  chan struct{}
	answering sync.Once
}

func (kv *endingGetKeyValue) Get(key string) (natsgo.KeyValueEntry, error) {
	if key != kv.key {
		return kv.KeyValue.Get(key)
	}
	defer kv.answering.Do(func() { close(kv.answered) })
	kv.end()
	<-kv.answer
	return kv.KeyValue.Get(key)
}

// If this test fails because it is brittle, delete it.
func TestAClaimWhoseRequestEndsDuringItsCleanupSucceedsAndLogsNoFailure(t *testing.T) {
	t.Parallel()
	logs, logger := ownLogs()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	const (
		oldSession = "ses_old"
		newSession = "ses_new"
		role       = "legion-controller"
		roleTopic  = "notifications.role.legion-controller"
	)
	reg, kv := coldRegistry(t, conn)
	reg.log = logger
	putInterest(t, kv, Interest{SessionID: oldSession, MachineID: "example-host", Topics: []string{roleTopic, "notifications.slack.>"}}, reg.now)
	registerBeforeClaim(t, reg, newSession, "example-host")
	if _, err := reg.roleKV.Put(role, []byte(oldSession)); err != nil {
		t.Fatalf("seed role claim: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	answer := make(chan struct{})
	var letting sync.Once
	letAnswer := func() { letting.Do(func() { close(answer) }) }
	t.Cleanup(letAnswer)
	ending := &endingGetKeyValue{KeyValue: kv, key: oldSession, end: cancel, answer: answer, answered: make(chan struct{})}
	interests := reg.watcher.KV()
	reg.watcher = kvwatch.New("interest registry", bus.NewKeyValue(ending, interests.WatchHandle(), interests.Streams()), interestCache{reg}, kvwatch.WithLogger(logger))

	claim := RoleClaimRequest{SessionID: newSession, MachineID: "example-host", ClientInstanceID: roleClaimInstance, Role: role}
	var err error
	testwait.Returns(t, "the claim to answer once its request ended during the cleanup", func() {
		_, _, err = reg.SetRoleWithPrevious(ctx, claim)
	})
	if err != nil {
		t.Fatalf("a claim that landed returned %v when its request ended during the cleanup, want success", err)
	}
	assertRoleHolder(t, reg, role, newSession)
	letAnswer()
	testwait.Receive(t, "the read of the old holder's record the request's end cut short to answer", ending.answered)
	out := logs.String()
	if !strings.Contains(out, "level=INFO") || !strings.Contains(out, "the request ended first") {
		t.Fatalf("the cut-short cleanup was not logged at INFO:\n%s", out)
	}
	if strings.Contains(out, "level=WARN") {
		t.Fatalf("a cleanup the request's end cut short was logged at WARN:\n%s", out)
	}
	t.Logf("cut-short cleanup: %s", strings.TrimSpace(out))
}

// If this test fails because it is brittle, delete it.
func TestAClaimWriteAnsweredAcrossARecreatedRoleBucketLeavesTheNewBucketsView(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	reg := openRegistry(t, conn)
	reg.roleWatcher.Stop()
	epoch := reg.roleWatcher.Epoch()

	reg.setOwnRoleHolder("reviewer", "ses_old_bucket", 7, epoch+1)
	reg.applyRoleClaim(roleClaimEntry("reviewer", "ses_new_bucket", 1))
	if got := holderOf(reg, "reviewer"); got != "ses_new_bucket" {
		t.Fatalf("after a watch moved the epoch, reviewer's holder = %q, want ses_new_bucket: the old bucket's claim write at revision 7 fenced out the new bucket's revision 1", got)
	}

	reg.setOwnRoleHolder("planner", "ses_written", 7, epoch)
	reg.applyRoleClaim(roleClaimEntry("planner", "ses_delayed", 6))
	if got := holderOf(reg, "planner"); got != "ses_written" {
		t.Fatalf("with no recreate, planner's holder = %q, want ses_written: a delayed delivery at revision 6 undid the registry's own write at 7", got)
	}
}

func roleClaimEntry(role, holder string, revision uint64) natsgo.KeyValueEntry {
	return watchedRoleClaim{role: role, value: []byte(`{"holder_session_id":"` + holder + `"}`), revision: revision}
}

type watchedRoleClaim struct {
	role     string
	value    []byte
	revision uint64
}

func (e watchedRoleClaim) Bucket() string               { return bus.RoleClaimBucket }
func (e watchedRoleClaim) Key() string                  { return e.role }
func (e watchedRoleClaim) Value() []byte                { return e.value }
func (e watchedRoleClaim) Revision() uint64             { return e.revision }
func (e watchedRoleClaim) Created() time.Time           { return time.Time{} }
func (e watchedRoleClaim) Delta() uint64                { return 0 }
func (e watchedRoleClaim) Operation() natsgo.KeyValueOp { return natsgo.KeyValuePut }
