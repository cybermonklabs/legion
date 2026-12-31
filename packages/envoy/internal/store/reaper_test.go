package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
)

func storeRoleClaim(t *testing.T, kv natsgo.KeyValue, role string, claim RoleClaim) {
	t.Helper()
	value, err := json.Marshal(claim)
	if err != nil {
		t.Fatalf("encode %s's claim: %v", role, err)
	}
	if _, err := kv.Put(role, value); err != nil {
		t.Fatalf("store %s's claim: %v", role, err)
	}
}

func putRenewedRoleClaim(t *testing.T, kv natsgo.KeyValue, role, holder, instance string, answered time.Time) {
	t.Helper()
	storeRoleClaim(t, kv, role, RoleClaim{
		HolderSessionID:  holder,
		ClaimedAt:        answered.UnixMilli(),
		ClientInstanceID: instance,
		RenewedAt:        answered.UnixMilli(),
	})
}

func putHandedBackRoleClaim(t *testing.T, kv natsgo.KeyValue, role, holder, instance string, answered time.Time) {
	t.Helper()
	storeRoleClaim(t, kv, role, RoleClaim{
		HolderSessionID:  holder,
		ClaimedAt:        answered.UnixMilli(),
		ClientInstanceID: instance,
		RenewedAt:        answered.UnixMilli(),
		HandedBack:       true,
	})
}

func TestARoleClaimPassKeepsAClaimItsHolderStillRenews(t *testing.T) {
	t.Parallel()
	reg, raw, start, _ := clockedColdRegistry(t)
	const (
		renewing   = "legion-controller"
		stopped    = "legion-reviewer"
		holder     = "ses_gone_from_the_session_bucket"
		liveWindow = time.Minute
	)
	putRenewedRoleClaim(t, raw, renewing, holder, roleClaimInstance, start.Add(-liveWindow/2))
	putRenewedRoleClaim(t, raw, stopped, holder, roleClaimInstance, start.Add(-2*liveWindow))

	sweep, err := reg.ReapRoleClaims(context.Background(), func(string) bool { return false }, 0, liveWindow)
	if err != nil {
		t.Fatalf("a pass over a renewing holder's claim: %v", err)
	}
	if want := (RoleClaimSweep{Reaped: 1}); sweep != want {
		t.Fatalf("the pass = %+v, want %+v: the claim nobody answers for freed, the renewed one kept", sweep, want)
	}
	assertRoleHolder(t, reg, renewing, holder)
	assertRoleHolder(t, reg, stopped, "")

	sweep, err = reg.ReapRoleClaims(context.Background(), func(string) bool { return false }, 0, liveWindow)
	if err != nil || sweep != (RoleClaimSweep{}) {
		t.Fatalf("a second pass over the renewed claim = %+v, %v; want nothing freed: the holder still renews it", sweep, err)
	}
	assertRoleHolder(t, reg, renewing, holder)
}

func clockedColdRegistry(t *testing.T) (reg *Registry, roles natsgo.KeyValue, start time.Time, fake *clocktest.Fake) {
	t.Helper()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	reg, _ = coldRegistry(t, conn)
	start = time.Date(2026, 11, 6, 9, 30, 0, 0, time.UTC)
	fake = clocktest.New(start)
	reg.now = fake.Now
	reg.timers = fake
	return reg, reg.roleKV.Legacy(), start, fake
}

func TestAPassKeepsALapsedClaimThatNamesAProcessWhileItsHolderIsAlive(t *testing.T) {
	t.Parallel()
	const (
		role       = "legion-controller"
		holder     = "ses_out_of_touch_and_still_answering"
		liveWindow = time.Minute
	)
	reg, raw, start, _ := clockedColdRegistry(t)
	putRenewedRoleClaim(t, raw, role, holder, roleClaimInstance, start.Add(-2*liveWindow))

	sweep, err := reg.ReapRoleClaims(context.Background(), func(id string) bool { return id == holder }, 0, liveWindow)
	if err != nil || sweep != (RoleClaimSweep{}) {
		t.Fatalf("a pass over a lapsed claim of a process whose holder session is alive = %+v, %v; want nothing freed: only a hand-back takes a role past a live holder", sweep, err)
	}
	assertRoleHolder(t, reg, role, holder)

	sweep, err = reg.ReapRoleClaims(context.Background(), func(string) bool { return false }, 0, liveWindow)
	if err != nil || sweep != (RoleClaimSweep{Reaped: 1}) {
		t.Fatalf("a pass over that same claim once its holder session is gone = %+v, %v; want the one claim freed", sweep, err)
	}
	assertRoleHolder(t, reg, role, "")
}

func TestAPassFreesAHandedBackClaimWhileItsHolderSessionIsStillAlive(t *testing.T) {
	t.Parallel()
	const (
		marked     = "legion-reviewer"
		unmarked   = "legion-controller"
		holder     = "ses_handed_one_role_back_and_runs_on"
		liveWindow = time.Minute
	)
	reg, raw, start, _ := clockedColdRegistry(t)
	putHandedBackRoleClaim(t, raw, marked, holder, roleClaimInstance, start.Add(-2*liveWindow))
	putRenewedRoleClaim(t, raw, unmarked, holder, roleClaimInstance, start.Add(-2*liveWindow))

	sweep, err := reg.ReapRoleClaims(context.Background(), func(string) bool { return true }, 0, liveWindow)
	if err != nil {
		t.Fatalf("a pass over a marked claim whose holder session is alive: %v", err)
	}
	if want := (RoleClaimSweep{Reaped: 1}); sweep != want {
		t.Fatalf("the pass = %+v, want %+v: the marked claim freed though its holder session answers, the unmarked one kept", sweep, want)
	}
	assertRoleHolder(t, reg, marked, "")
	assertRoleHolder(t, reg, unmarked, holder)
}

func TestAPassKeepsAMarkedClaimWhoseRenewalIsStillInsideTheWindow(t *testing.T) {
	t.Parallel()
	const (
		role       = "legion-controller"
		holder     = "ses_marked_by_an_older_clients_hand_back"
		liveWindow = time.Minute
	)
	reg, raw, start, fake := clockedColdRegistry(t)
	putHandedBackRoleClaim(t, raw, role, holder, roleClaimInstance, start.Add(-liveWindow/2))
	gone := func(string) bool { return false }

	sweep, err := reg.ReapRoleClaims(context.Background(), gone, 0, liveWindow)
	if err != nil || sweep != (RoleClaimSweep{}) {
		t.Fatalf("a pass over a marked claim renewed %s ago = %+v, %v; want nothing freed: the mark frees a claim once its renewal has lapsed and not before",
			liveWindow/2, sweep, err)
	}
	assertRoleHolder(t, reg, role, holder)

	fake.Advance(liveWindow)
	sweep, err = reg.ReapRoleClaims(context.Background(), gone, 0, liveWindow)
	if err != nil || sweep != (RoleClaimSweep{Reaped: 1}) {
		t.Fatalf("a pass a live window later = %+v, %v; want the marked claim freed", sweep, err)
	}
	assertRoleHolder(t, reg, role, "")
}

// If this test fails because it is brittle, delete it.
func TestAPassKeepsALapsedClaimThatNamesNoProcessWhileItsHolderIsAlive(t *testing.T) {
	t.Parallel()
	const (
		role       = "legion-controller"
		holder     = "ses_holding_a_claim_from_an_earlier_build"
		liveWindow = time.Minute
	)
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	raw, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.RoleClaimBucket, Replicas: 1, Storage: natsgo.FileStorage})
	if err != nil {
		t.Fatalf("create the role bucket: %v", err)
	}
	roles, err := bus.WrapKeyValue(conn, raw)
	if err != nil {
		t.Fatalf("wrap the role bucket: %v", err)
	}
	start := time.Date(2026, 11, 6, 9, 30, 0, 0, time.UTC)
	fake := clocktest.New(start)
	reg := &Registry{roleKV: roles, now: fake.Now, timers: fake}
	putRenewedRoleClaim(t, raw, role, holder, "", start.Add(-2*liveWindow))

	sweep, err := reg.ReapRoleClaims(context.Background(), func(id string) bool { return id == holder }, 0, liveWindow)
	if err != nil || sweep != (RoleClaimSweep{}) {
		t.Fatalf("a pass over a lapsed claim that names no process, whose holder is alive = %+v, %v; want nothing freed", sweep, err)
	}
	assertRoleHolder(t, reg, role, holder)

	sweep, err = reg.ReapRoleClaims(context.Background(), func(string) bool { return false }, 0, liveWindow)
	if err != nil || sweep != (RoleClaimSweep{Reaped: 1}) {
		t.Fatalf("a pass over that same claim once its holder session is gone = %+v, %v; want the one claim freed", sweep, err)
	}
	assertRoleHolder(t, reg, role, "")
}

func restoredRoleClaimRegistry(t *testing.T, seed func(roles natsgo.KeyValue, start time.Time)) (*Registry, func(time.Duration)) {
	t.Helper()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	raw, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.RoleClaimBucket, Replicas: 1, Storage: natsgo.FileStorage})
	if err != nil {
		t.Fatalf("create the role bucket: %v", err)
	}
	start := time.Now()
	seed(raw, start)
	serviceSince := time.Now()
	fake := clocktest.New(serviceSince)
	reg, err := openOnScanClock(t, t.Context(), conn, WithReplicas(1), WithClock(fake.Now),
		WithServiceSince(func() time.Time { return serviceSince }))
	if err != nil {
		t.Fatalf("open a registry over the stored claims: %v", err)
	}
	if err := reg.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("WaitForCacheReady: %v", err)
	}
	return reg, func(since time.Duration) { fake.Set(serviceSince.Add(since)) }
}

func TestTheRestartGraceOfARestoredClaimStillHolds(t *testing.T) {
	t.Parallel()
	const (
		role       = "legion-controller"
		holder     = "ses_held_the_role_before_the_restart"
		liveWindow = time.Minute
		sessionTTL = 2 * time.Minute
	)
	reg, advance := restoredRoleClaimRegistry(t, func(raw natsgo.KeyValue, start time.Time) {
		putRenewedRoleClaim(t, raw, role, holder, roleClaimInstance, start.Add(-2*liveWindow))
	})
	gone := func(string) bool { return false }

	advance(sessionTTL - time.Second)
	sweep, err := reg.ReapRoleClaims(context.Background(), gone, sessionTTL, liveWindow)
	if err != nil || sweep != (RoleClaimSweep{}) {
		t.Fatalf("a pass %s into the restart grace = %+v, %v; want nothing freed: the holder has one session TTL to register again",
			sessionTTL-time.Second, sweep, err)
	}
	assertRoleHolder(t, reg, role, holder)

	advance(sessionTTL)
	sweep, err = reg.ReapRoleClaims(context.Background(), gone, sessionTTL, liveWindow)
	if err != nil || sweep != (RoleClaimSweep{Reaped: 1}) {
		t.Fatalf("a pass once the restart grace is spent = %+v, %v; want the one claim freed", sweep, err)
	}
	assertRoleHolder(t, reg, role, "")
}

func TestARestoredClaimItsHolderHandedBackTakesNoRestartGrace(t *testing.T) {
	t.Parallel()
	const (
		marked     = "legion-reviewer"
		unmarked   = "legion-controller"
		holder     = "ses_handed_the_role_back_before_the_restart"
		liveWindow = time.Minute
		sessionTTL = 2 * time.Minute
	)
	reg, advance := restoredRoleClaimRegistry(t, func(raw natsgo.KeyValue, start time.Time) {
		putHandedBackRoleClaim(t, raw, marked, holder, roleClaimInstance, start.Add(-2*liveWindow))
		putRenewedRoleClaim(t, raw, unmarked, holder, roleClaimInstance, start.Add(-2*liveWindow))
	})
	gone := func(string) bool { return false }

	sweep, err := reg.ReapRoleClaims(context.Background(), gone, sessionTTL, liveWindow)
	if err != nil || sweep != (RoleClaimSweep{Reaped: 1}) {
		t.Fatalf("the first pass inside the restart grace = %+v, %v; want the marked claim freed: no registration renews it, so the grace can only hold the role longer",
			sweep, err)
	}
	assertRoleHolder(t, reg, marked, "")
	assertRoleHolder(t, reg, unmarked, holder)

	advance(sessionTTL)
	sweep, err = reg.ReapRoleClaims(context.Background(), gone, sessionTTL, liveWindow)
	if err != nil || sweep != (RoleClaimSweep{Reaped: 1}) {
		t.Fatalf("a pass once the restart grace is spent = %+v, %v; want the unmarked claim freed: the grace is the whole of what kept it", sweep, err)
	}
	assertRoleHolder(t, reg, unmarked, "")
}

func logLine(t *testing.T, logs *lockedBuffer, msg string) string {
	t.Helper()
	for _, line := range strings.Split(logs.String(), "\n") {
		if strings.Contains(line, `msg="`+msg+`"`) {
			return line
		}
	}
	t.Fatalf("no line says %q; the log is:\n%s", msg, logs.String())
	return ""
}

func logLines(logs *lockedBuffer, msg string) int {
	count := 0
	for _, line := range strings.Split(logs.String(), "\n") {
		if strings.Contains(line, `msg="`+msg+`"`) {
			count++
		}
	}
	return count
}

// If this test fails because it is brittle, delete it.
func TestTheRoleClaimReaperGoesPastAClaimItCouldNotRead(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	raw, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.RoleClaimBucket, Replicas: 1, Storage: natsgo.FileStorage})
	if err != nil {
		t.Fatalf("create the role bucket: %v", err)
	}
	roleKV, err := bus.WrapKeyValue(conn, raw)
	if err != nil {
		t.Fatalf("wrap the role bucket: %v", err)
	}
	logs, logger := ownLogs()
	fake := clocktest.New(time.Date(2026, 11, 6, 9, 30, 0, 0, time.UTC))
	reg := &Registry{roleKV: roleKV, log: logger, now: fake.Now, timers: fake}
	const unreadable = "legion-controller"
	roles := []string{"legion-architect", unreadable, "legion-merger", "legion-reviewer"}
	for _, role := range roles {
		if role == unreadable {
			continue
		}
		putRoleClaim(t, raw, role, "ses_gone", reg.now)
	}
	if _, err := raw.Put(unreadable, []byte(`["not a role claim"]`)); err != nil {
		t.Fatalf("store a record this build cannot decode under %s: %v", unreadable, err)
	}

	sweep, err := reg.ReapRoleClaims(context.Background(), func(string) bool { return false }, 0, 0)
	if err != nil {
		t.Fatalf("a pass over a record it cannot decode: %v, want the pass to go on", err)
	}
	if want := (RoleClaimSweep{Reaped: len(roles) - 1, Skipped: 1}); sweep != want {
		t.Fatalf("the pass = %+v, want %+v: every claim but %s reaped, and that one counted skipped", sweep, want, unreadable)
	}
	for _, role := range roles {
		if role == unreadable {
			continue
		}
		assertRoleHolder(t, reg, role, "")
	}
	if _, err := raw.Get(unreadable); err != nil {
		t.Fatalf("%s's claim after the pass: %v, want it kept for the next one", unreadable, err)
	}
	line := logLine(t, logs, "role reaper skipped a claim it could not read")
	if !strings.Contains(line, "role="+unreadable) || !strings.Contains(line, ErrMalformedRoleClaim.Error()) {
		t.Fatalf("the line for the claim the pass left = %s; want it to name %s and the decode failure", line, unreadable)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheRoleClaimReaperGoesPastAClaimItCouldNotRelease(t *testing.T) {
	t.Parallel()
	reg, raw, _, _ := clockedColdRegistry(t)
	logs, logger := ownLogs()
	reg.log = logger
	const undeletable = "legion-architect"
	const holder = "ses_gone"
	roles := []string{"legion-controller", undeletable, "legion-reviewer", "legion-merger"}
	for _, role := range roles {
		putRoleClaim(t, raw, role, holder, reg.now)
	}
	refusal := errors.New("nats: the bus refused the delete")
	countRoleBucketCalls(t, reg, &sweepRoleKeyValue{failDelete: map[string]error{undeletable: refusal}})

	sweep, err := reg.ReapRoleClaims(context.Background(), func(string) bool { return false }, 0, 0)
	if err != nil {
		t.Fatalf("a pass over a claim whose release fails: %v, want the pass to go on", err)
	}
	if want := (RoleClaimSweep{Reaped: len(roles) - 1, Skipped: 1}); sweep != want {
		t.Fatalf("the pass = %+v, want %+v: every claim but %s reaped, and that one counted skipped", sweep, want, undeletable)
	}
	for _, role := range roles {
		if role == undeletable {
			continue
		}
		assertRoleHolder(t, reg, role, "")
	}
	if _, err := raw.Get(undeletable); err != nil {
		t.Fatalf("%s's claim after the pass: %v, want it kept for the next one", undeletable, err)
	}
	line := logLine(t, logs, "role reaper skipped a claim it could not release")
	if !strings.Contains(line, "role="+undeletable) || !strings.Contains(line, "holder_session_id="+holder) {
		t.Fatalf("the line for the claim the pass left = %s; want it to name %s and its holder %s", line, undeletable, holder)
	}
}

type endedContextRoleKeyValue struct {
	natsgo.KeyValue

	end func()

	mu      sync.Mutex
	deletes int
}

func (kv *endedContextRoleKeyValue) Delete(key string, opts ...natsgo.DeleteOpt) error {
	kv.mu.Lock()
	kv.deletes++
	kv.mu.Unlock()
	kv.end()
	return errors.New("nats: no responders available for request")
}

func (kv *endedContextRoleKeyValue) DeleteWithHeader(_ context.Context, key string, revision uint64, _ natsgo.Header) error {
	return kv.Delete(key, natsgo.LastRevision(revision))
}

func (kv *endedContextRoleKeyValue) count() int {
	kv.mu.Lock()
	defer kv.mu.Unlock()
	return kv.deletes
}

func failRoleClaimDeletesAndEndTheContext(t *testing.T, reg *Registry, end func()) *endedContextRoleKeyValue {
	t.Helper()
	return swapRoleBucketHandle(t, reg, func(legacy natsgo.KeyValue) *endedContextRoleKeyValue {
		return &endedContextRoleKeyValue{KeyValue: legacy, end: end}
	}, nil)
}

// If this test fails because it is brittle, delete it.
func TestTheRoleClaimReaperEndsThePassWhenItsContextEnds(t *testing.T) {
	t.Parallel()
	reg, raw, start, fake := clockedColdRegistry(t)
	logs, logger := ownLogs()
	reg.log = logger
	roles := []string{"legion-architect", "legion-controller", "legion-merger", "legion-reviewer", "legion-tester"}
	for _, role := range roles {
		putRoleClaim(t, raw, role, "ses_gone", reg.now)
	}
	const releaseFailure = "role reaper skipped a claim it could not release"

	passCtx, endPass := context.WithCancel(context.Background())
	defer endPass()
	deletes := failRoleClaimDeletesAndEndTheContext(t, reg, endPass)
	sweep, err := reg.ReapRoleClaims(passCtx, func(string) bool { return false }, 0, 0)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("a pass whose context ended under it = %+v, %v; want it to end with the context's error", sweep, err)
	}
	if want := (RoleClaimSweep{}); sweep != want {
		t.Fatalf("the pass = %+v, want %+v: the counts it had reached when the context ended", sweep, want)
	}
	if got := logLines(logs, releaseFailure); got != 0 {
		t.Fatalf("the pass wrote %d lines for claims it could not release, over %d roles; want none, since the cycle's own line says the pass ended", got, len(roles))
	}
	if got := deletes.count(); got != 1 {
		t.Fatalf("the pass sent %d deletes to the bucket over %d roles; want the one it was making when the context ended", got, len(roles))
	}

	loopCtx, endLoop := context.WithCancel(context.Background())
	defer endLoop()
	failRoleClaimDeletesAndEndTheContext(t, reg, endLoop)
	const interval = time.Minute
	done := reg.StartRoleClaimReaper(loopCtx, func(string) bool { return false }, interval, 0, 0)
	fake.AwaitArmedAt(t, "the role claim reaper loop's first tick", start.Add(interval))
	fake.Advance(interval)
	testwait.Receive(t, "the role claim reaper loop's end, once its pass has ended the loop's context", done)
	if got := logLines(logs, releaseFailure); got != 0 {
		t.Fatalf("the loop's pass wrote %d lines for claims it could not release, over %d roles; want none", got, len(roles))
	}
	if got := logLines(logs, "role claim reaper cycle failed"); got != 0 {
		t.Fatalf("the loop wrote %d cycle failure lines for a pass its own context ended; want none, since that pass ended with the listener rather than failing. the log is:\n%s", got, logs.String())
	}
	const endedCycle = "role claim reaper cycle ended with its loop"
	if got := logLines(logs, endedCycle); got != 1 {
		t.Fatalf("the loop wrote %d lines for the pass its own context ended, want the one line a cut-short pass costs; the log is:\n%s", got, logs.String())
	}
	line := logLine(t, logs, endedCycle)
	for _, want := range []string{"level=INFO", "context canceled", "reaped=0", "skipped=0"} {
		if !strings.Contains(line, want) {
			t.Fatalf("the line the loop wrote for the pass its own context ended = %s; want it to carry %q, so a clean shutdown reads as one and a pass cut short is still readable", line, want)
		}
	}
}

type blockedDeleteRoleKeyValue struct {
	natsgo.KeyValue

	release <-chan struct{}
	sent    chan struct{}

	first   sync.Once
	mu      sync.Mutex
	deletes int
}

func (kv *blockedDeleteRoleKeyValue) Delete(key string, opts ...natsgo.DeleteOpt) error {
	kv.mu.Lock()
	kv.deletes++
	kv.mu.Unlock()
	kv.first.Do(func() { close(kv.sent) })
	<-kv.release
	return errors.New("nats: no responders available for request")
}

func (kv *blockedDeleteRoleKeyValue) DeleteWithHeader(_ context.Context, key string, revision uint64, _ natsgo.Header) error {
	return kv.Delete(key, natsgo.LastRevision(revision))
}

func (kv *blockedDeleteRoleKeyValue) count() int {
	kv.mu.Lock()
	defer kv.mu.Unlock()
	return kv.deletes
}

func blockRoleClaimDeletes(t *testing.T, reg *Registry, release <-chan struct{}) *blockedDeleteRoleKeyValue {
	t.Helper()
	return swapRoleBucketHandle(t, reg, func(legacy natsgo.KeyValue) *blockedDeleteRoleKeyValue {
		return &blockedDeleteRoleKeyValue{KeyValue: legacy, release: release, sent: make(chan struct{})}
	}, nil)
}

// If this test fails because it is brittle, delete it.
func TestTheRoleClaimReaperAnswersAtItsContextsEndWhileItsDeleteOfAKeyItCannotReadIsParked(t *testing.T) {
	t.Parallel()
	reg, raw, start, _ := clockedColdRegistry(t)
	logs, logger := ownLogs()
	reg.log = logger
	stale := start.Add(-time.Hour).UnixMilli()
	claim, err := json.Marshal(RoleClaim{HolderSessionID: "ses_gone", ClaimedAt: stale})
	if err != nil {
		t.Fatalf("encode the claim the earlier listener stored: %v", err)
	}
	letters := []string{"a", "b", "c", "d", "e"}
	for _, letter := range letters {
		_, role := testnats.LegacyKeys(bus.RoleClaimBucket, letter)
		if _, err := raw.Put(role, claim); err != nil {
			t.Fatalf("store the %d-byte role: %v", len(role), err)
		}
	}

	release := make(chan struct{})
	defer close(release)
	deletes := blockRoleClaimDeletes(t, reg, release)

	passCtx, endPass := context.WithCancel(context.Background())
	defer endPass()
	type passAnswer struct {
		sweep RoleClaimSweep
		err   error
	}
	answers := make(chan passAnswer, 1)
	go func() {
		sweep, err := reg.ReapRoleClaims(passCtx, func(string) bool { return false }, 0, 0)
		answers <- passAnswer{sweep: sweep, err: err}
	}()
	testwait.Receive(t, "the pass to reach its delete of the first key it cannot read", deletes.sent)
	endPass()

	answered := testwait.Receive(t, "the pass's answer at its context's end, with its delete of a key it cannot read still parked: what bus.Bounded around that delete is for", answers)
	if !errors.Is(answered.err, context.Canceled) {
		t.Fatalf("a pass whose context ended under its parked delete of an unreadable key = %+v, %v; want it to end with the context's error", answered.sweep, answered.err)
	}
	if want := (RoleClaimSweep{}); answered.sweep != want {
		t.Fatalf("the pass = %+v, want %+v: the counts it had reached when the context ended", answered.sweep, want)
	}
	for _, msg := range []string{
		"role reaper deleted a claim it cannot read",
		"role reaper skipped a claim it cannot delete",
		"role reaper skipped a claim it cannot read whose delete failed",
	} {
		if got := logLines(logs, msg); got != 0 {
			t.Fatalf("the pass wrote %d %q lines over %d unreadable keys; want none, since it answered its context rather than the delete", got, msg, len(letters))
		}
	}
	if got := deletes.count(); got != 1 {
		t.Fatalf("the pass sent %d deletes to the bucket over %d unreadable keys; want the one it was parked on when the context ended", got, len(letters))
	}
}

// If this test fails because it is brittle, delete it.
func TestTheRoleClaimReaperLogsAPassThatFailedUnderALiveLoopAtError(t *testing.T) {
	t.Parallel()
	reg, raw, start, fake := clockedColdRegistry(t)
	logs, logger := ownLogs()
	reg.log = logger
	putRoleClaim(t, raw, "legion-architect", "ses_gone", reg.now)
	watchRoleBucketThrough(t, reg, earlyEndKV{KeyValue: reg.roles().WatchHandle(), ended: true})

	loopCtx, endLoop := context.WithCancel(context.Background())
	defer endLoop()
	const cycleFailed = "role claim reaper cycle failed"
	const interval = time.Minute
	done := reg.StartRoleClaimReaper(loopCtx, func(string) bool { return false }, interval, 0, 0)
	fake.AwaitArmedAt(t, "the role claim reaper loop's first tick", start.Add(interval))
	fake.Advance(interval)
	fake.AwaitArmedAt(t, "the role claim reaper loop's tick after its first pass, armed once that pass has returned", start.Add(2*interval))
	if got := logLines(logs, cycleFailed); got != 1 {
		t.Fatalf("the loop wrote %d cycle failure lines over the one pass it ran; want one. the log is:\n%s", got, logs.String())
	}
	line := logLine(t, logs, cycleFailed)
	endLoop()
	testwait.Receive(t, "the role claim reaper loop's end after its context ended", done)

	for _, want := range []string{"level=ERROR", "reaped=0", "skipped=0"} {
		if !strings.Contains(line, want) {
			t.Fatalf("the line the loop wrote for a pass that failed under it = %s; want it to carry %q, so a backstop that has stopped working is read as one", line, want)
		}
	}
}

const (
	outageRoleClaims = 200
)

type refusedGetRoleKeyValue struct {
	natsgo.KeyValue
	base bus.KeyValue

	mu      sync.Mutex
	gets    int
	deletes int
}

func (kv *refusedGetRoleKeyValue) Get(key string) (natsgo.KeyValueEntry, error) {
	kv.mu.Lock()
	kv.gets++
	kv.mu.Unlock()
	return nil, errors.New("nats: no responders available for request")
}

func (kv *refusedGetRoleKeyValue) Delete(key string, opts ...natsgo.DeleteOpt) error {
	kv.mu.Lock()
	kv.deletes++
	kv.mu.Unlock()
	return kv.KeyValue.Delete(key, opts...)
}

func (kv *refusedGetRoleKeyValue) DeleteWithHeader(ctx context.Context, key string, revision uint64, header natsgo.Header) error {
	kv.mu.Lock()
	kv.deletes++
	kv.mu.Unlock()
	return kv.base.DeleteWithHeader(ctx, key, revision, header)
}

func (kv *refusedGetRoleKeyValue) counts() (gets, deletes int) {
	kv.mu.Lock()
	defer kv.mu.Unlock()
	return kv.gets, kv.deletes
}

func failRoleClaimGets(t *testing.T, reg *Registry) *refusedGetRoleKeyValue {
	t.Helper()
	base := reg.roles()
	return swapRoleBucketHandle(t, reg, func(legacy natsgo.KeyValue) *refusedGetRoleKeyValue {
		return &refusedGetRoleKeyValue{KeyValue: legacy, base: base}
	}, nil)
}

// If this test fails because it is brittle, delete it.
func TestABusOutageUnderAReaperPassCostsNoPerRoleLineAndReapsEveryClaim(t *testing.T) {
	t.Parallel()
	reg, raw, _, _ := clockedColdRegistry(t)
	logs, logger := ownLogs()
	reg.log = logger
	roles, holderOf := otherSessionsClaims("outage-role", outageRoleClaims)
	putRoleClaimsInParallel(t, raw, roles, holderOf, reg.now)
	gone := func(string) bool { return false }
	perRole := []string{
		"role reaper skipped a claim it could not read",
		"role reaper skipped a claim it could not release",
		"role reaper deleted a claim it cannot read",
		"role reaper skipped a claim it cannot delete",
		"role reaper skipped a claim it cannot read whose delete failed",
	}

	outage := failRoleClaimGets(t, reg)
	sweep, err := reg.ReapRoleClaims(context.Background(), gone, 0, 0)
	if err != nil {
		t.Fatalf("a pass over %d claims whose bus refuses every read of a key = %+v, %v; want it to finish, since it makes no such read", outageRoleClaims, sweep, err)
	}
	if want := (RoleClaimSweep{Reaped: outageRoleClaims}); sweep != want {
		t.Errorf("the pass = %+v, want %+v: every holder is gone, and an outage on a read the pass does not make costs it no claim", sweep, want)
	}
	for _, msg := range perRole {
		if got := logLines(logs, msg); got != 0 {
			t.Errorf("the pass wrote %d %q lines over a bucket of %d claims whose bus refuses every read of a key; want none, since every claim came from the one scan",
				got, msg, outageRoleClaims)
		}
	}
	gets, deletes := outage.counts()
	if gets != 0 {
		t.Errorf("the pass read %d keys of the bucket on top of its one scan, over %d claims; want none: a read per key is what made this outage cost a line per role", gets, outageRoleClaims)
	}
	if deletes != outageRoleClaims {
		t.Errorf("the pass sent %d deletes over %d claims whose holders are all gone; want one per claim", deletes, outageRoleClaims)
	}
}
