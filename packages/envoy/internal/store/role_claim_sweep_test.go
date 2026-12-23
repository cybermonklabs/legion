package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	otherRoleClaims = 5000
	smallRoleClaims = 50
)

type sweepRoleKeyValue struct {
	natsgo.KeyValue

	failDelete        map[string]error
	beforeFirstDelete func(key string)

	mu          sync.Mutex
	gets        map[string]int
	deletes     map[string]int
	getTotal    int
	deleteTotal int
	scanTotal   int
}

func (kv *sweepRoleKeyValue) Get(key string) (natsgo.KeyValueEntry, error) {
	kv.mu.Lock()
	kv.gets[key]++
	kv.getTotal++
	kv.mu.Unlock()
	return kv.KeyValue.Get(key)
}

func (kv *sweepRoleKeyValue) Delete(key string, opts ...natsgo.DeleteOpt) error {
	if err := kv.deleting(key); err != nil {
		return err
	}
	return kv.KeyValue.Delete(key, opts...)
}

func (kv *sweepRoleKeyValue) deleting(key string) error {
	kv.mu.Lock()
	kv.deletes[key]++
	kv.deleteTotal++
	first := kv.deleteTotal == 1
	kv.mu.Unlock()
	if first && kv.beforeFirstDelete != nil {
		kv.beforeFirstDelete(key)
	}
	return kv.failDelete[key]
}

func (kv *sweepRoleKeyValue) totals() (gets, deletes int) {
	kv.mu.Lock()
	defer kv.mu.Unlock()
	return kv.getTotal, kv.deleteTotal
}

func (kv *sweepRoleKeyValue) callsOn(key string) (gets, deletes int) {
	kv.mu.Lock()
	defer kv.mu.Unlock()
	return kv.gets[key], kv.deletes[key]
}

func (kv *sweepRoleKeyValue) scans() int {
	kv.mu.Lock()
	defer kv.mu.Unlock()
	return kv.scanTotal
}

type sweepRoleWatchHandle struct {
	jetstream.KeyValue

	counts *sweepRoleKeyValue
}

func (kv sweepRoleWatchHandle) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	kv.counts.mu.Lock()
	kv.counts.scanTotal++
	kv.counts.mu.Unlock()
	return kv.KeyValue.Watch(ctx, keys, opts...)
}

func swapRoleBucketHandle[H natsgo.KeyValue](t *testing.T, reg *Registry, build func(legacy natsgo.KeyValue) H, wrapWatch func(watch jetstream.KeyValue, handle H) jetstream.KeyValue) H {
	t.Helper()
	reg.kvMu.Lock()
	previous := reg.roleKV
	handle := build(previous.Legacy())
	watch := watchHandleFor(handle, previous.WatchHandle())
	if wrapWatch != nil {
		watch = wrapWatch(watch, handle)
	}
	reg.roleKV = bus.NewKeyValue(handle, watch, previous.Streams())
	reg.kvMu.Unlock()
	t.Cleanup(func() {
		reg.kvMu.Lock()
		defer reg.kvMu.Unlock()
		reg.roleKV = previous
	})
	return handle
}

func countRoleBucketCalls(t *testing.T, reg *Registry, handle *sweepRoleKeyValue) *sweepRoleKeyValue {
	t.Helper()
	handle.gets = map[string]int{}
	handle.deletes = map[string]int{}
	return swapRoleBucketHandle(t, reg,
		func(legacy natsgo.KeyValue) *sweepRoleKeyValue {
			handle.KeyValue = legacy
			return handle
		},
		func(watch jetstream.KeyValue, counts *sweepRoleKeyValue) jetstream.KeyValue {
			return sweepRoleWatchHandle{KeyValue: watch, counts: counts}
		})
}

func putRoleClaimsInParallel(t *testing.T, kv natsgo.KeyValue, roles []string, holder func(role string) string, now func() time.Time) {
	t.Helper()
	const workers = 32
	pending := make(chan string)
	failed := make(chan error, workers)
	var pool sync.WaitGroup
	for range workers {
		pool.Go(func() {
			for role := range pending {
				if _, err := putRoleClaimOffTest(kv, role, holder(role), now); err != nil {
					failed <- err
					return
				}
			}
		})
	}
	var stored error
handing:
	for _, role := range roles {
		select {
		case pending <- role:
		case stored = <-failed:
			break handing
		}
	}
	close(pending)
	pool.Wait()
	if stored == nil {
		select {
		case stored = <-failed:
		default:
		}
	}
	if stored != nil {
		t.Fatalf("a claim of the parallel fixture: %v", stored)
	}
}

func otherSessionsClaims(prefix string, count int) ([]string, func(role string) string) {
	roles := make([]string, count)
	for i := range roles {
		roles[i] = fmt.Sprintf("%s-%05d", prefix, i)
	}
	return roles, func(role string) string { return "ses_holder_of_" + role }
}

func assertRoleBucketCalls(t *testing.T, handle *sweepRoleKeyValue, held []string) {
	t.Helper()
	gets, deletes := handle.totals()
	t.Logf("the deregistration made %d Gets and %d Deletes on a role bucket of %d claims", gets, deletes, otherRoleClaims+len(held))
	if gets != len(held) || deletes != len(held) {
		t.Fatalf("the deregistration made %d Gets and %d Deletes on a role bucket of %d claims; want %d of each, one per role the session holds",
			gets, deletes, otherRoleClaims+len(held), len(held))
	}
	for _, role := range held {
		roleGets, roleDeletes := handle.callsOn(role)
		if roleGets != 1 || roleDeletes != 1 {
			t.Fatalf("role %s, which the session holds, took %d Gets and %d Deletes; want one of each", role, roleGets, roleDeletes)
		}
	}
}

func scannedRoleNames(scanned []scannedRoleClaim) []string {
	names := make([]string, 0, len(scanned))
	for _, claim := range scanned {
		names = append(names, claim.Role)
	}
	return names
}

func assertBucketKeptOnlyTheOtherClaims(t *testing.T, reg *Registry, released []string) {
	t.Helper()
	scanned, err := reg.roleClaimsUntil(context.Background())
	if err != nil {
		t.Fatalf("list the role bucket's keys after the deregistration: %v", err)
	}
	keys := scannedRoleNames(scanned)
	if len(keys) != otherRoleClaims {
		t.Fatalf("the role bucket holds %d claims after the deregistration, want the %d held by other sessions", len(keys), otherRoleClaims)
	}
	for _, role := range released {
		if slices.Contains(keys, role) {
			t.Fatalf("the deregistered session's claim on %s is still in the bucket", role)
		}
	}
}

// Check v1. A deregistration costs the roles its session holds, not the size of the role bucket.
// The fixture is 5,000 claims held by other sessions and two held by the session deregistered,
// and every role bucket Get and Delete is counted: a sweep that reads the roles from the view
// makes four of those calls, and the two sweeps that read the bucket itself - the
// fallback a view that cannot be served runs, and the role claim reaper's pass - pay one scan
// over the 5,002 claims and nothing per key but the deletes they owe, which the last two cases
// here measure over the very same fixture rather than assert of the code from memory.
//
// The four cases share one bucket of that size, which is why they are subtests of one function:
// seeding it costs seconds, and each leaves it holding exactly the 5,000 claims the other
// sessions hold, whatever order they run in.
//
// The first case's interest record carries no role topic, which is the point of it: Remove
// releases the record's roles and the view's together (releaseAllRoleClaims), so a session whose
// record names its roles has them released from the record, and a case written that way would
// pass with no view at all. With no role topic on the record, only the view can name these two
// claims. The second case is the production shape, where the record does name them: the two
// sources name the same two roles, each is read and released once, and the counts are the same
// two Gets and two Deletes.
func TestTheDeregistrationSweepReadsOnlyTheClaimsItsSessionHoldsFromALargeRoleBucket(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	if _, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.InterestBucket, Replicas: 1, Storage: natsgo.FileStorage}); err != nil {
		t.Fatalf("create the interest bucket: %v", err)
	}
	rawRoles, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.RoleClaimBucket, Replicas: 1, Storage: natsgo.FileStorage})
	if err != nil {
		t.Fatalf("create the role bucket: %v", err)
	}
	clock := clocktest.New(registryClockStart)
	others, holderOfOther := otherSessionsClaims("other-role", otherRoleClaims)
	putRoleClaimsInParallel(t, rawRoles, others, holderOfOther, clock.Now)

	reg := openRegistry(t, conn, WithClock(clock.Now))
	if err := reg.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("wait for the caches over %d stored claims: %v", otherRoleClaims, err)
	}

	deregister := func(t *testing.T, session string, roles []string, topics []string) (error, *sweepRoleKeyValue) {
		t.Helper()
		for _, role := range roles {
			putRenewedRoleClaim(t, rawRoles, role, session, roleClaimInstance, reg.now())
		}
		if _, err := reg.Upsert(Interest{SessionID: session, MachineID: "m1"}, topics); err != nil {
			t.Fatalf("store %s's interest record: %v", session, err)
		}
		waitForHeld(t, reg, session, roles...)

		counting := countRoleBucketCalls(t, reg, &sweepRoleKeyValue{})
		_, err := reg.Remove(testwait.Context(t), session, nil, releasedByItsProcess, nil)
		return err, counting
	}

	t.Run("a session whose record carries no role topic has both its claims released by the view sweep alone", func(t *testing.T) {
		const session = "ses_sweep_view_only"
		roles := []string{"sweep-view-only-a", "sweep-view-only-b"}
		err, counting := deregister(t, session, roles, []string{"notifications.chat"})
		if err != nil {
			t.Fatalf("Remove(%s) over %d stored claims: %v", session, otherRoleClaims+len(roles), err)
		}
		assertRoleBucketCalls(t, counting, roles)
		assertBucketKeptOnlyTheOtherClaims(t, reg, roles)
		assertInterestMissing(t, reg, session)
	})

	t.Run("a session whose record carries its role topics pays the same two reads and two deletes", func(t *testing.T) {
		const session = "ses_sweep_with_topics"
		roles := []string{"sweep-with-topics-a", "sweep-with-topics-b"}
		topics := []string{contracts.RoleTopicPrefix + roles[0], contracts.RoleTopicPrefix + roles[1]}
		err, counting := deregister(t, session, roles, topics)
		if err != nil {
			t.Fatalf("Remove(%s) over %d stored claims: %v", session, otherRoleClaims+len(roles), err)
		}
		assertRoleBucketCalls(t, counting, roles)
		assertBucketKeptOnlyTheOtherClaims(t, reg, roles)
		assertInterestMissing(t, reg, session)
	})

	t.Run("the same fixture on a view that cannot be served answers from one scan and no per-key read", func(t *testing.T) {
		const session = "ses_sweep_fallback"
		roles := []string{"sweep-fallback-a", "sweep-fallback-b"}
		cold, rawInterests := coldRegistry(t, conn)
		cold.now = clock.Now
		viewErr := cold.RoleViewErr()
		if viewErr == nil {
			t.Fatal("the control registry's role claim view can be served, so it would take the view sweep and control nothing")
		}
		if !errors.Is(viewErr, ErrRoleViewNotReady) {
			t.Fatalf("the control registry's view refuses with %v, want ErrRoleViewNotReady", viewErr)
		}
		for _, role := range roles {
			putRenewedRoleClaim(t, rawRoles, role, session, roleClaimInstance, cold.now())
		}
		putInterest(t, rawInterests, Interest{SessionID: session, MachineID: "m1", Topics: []string{"notifications.chat"}}, cold.now)
		counting := countRoleBucketCalls(t, cold, &sweepRoleKeyValue{})

		_, err := cold.Remove(testwait.Context(t), session, nil, releasedByItsProcess, nil)
		gets, deletes := counting.totals()
		scans := counting.scans()
		t.Logf("the fallback made %d scans, %d Gets and %d Deletes over %d stored claims",
			scans, gets, deletes, otherRoleClaims+len(roles))
		if gets != 0 {
			t.Fatalf("the fallback made %d Gets over %d stored claims, want none: every claim comes from the scan",
				gets, otherRoleClaims+len(roles))
		}
		if err != nil {
			t.Fatalf("Remove(%s) on a view that cannot be served, over %d stored claims: %v",
				session, otherRoleClaims+len(roles), err)
		}
		if scans != 1 {
			t.Fatalf("the fallback made %d scans of the role bucket, want the one it reads every claim from", scans)
		}
		if deletes != len(roles) {
			t.Fatalf("the fallback made %d Deletes, want %d, one per claim %s holds", deletes, len(roles), session)
		}
		for _, role := range roles {
			roleGets, roleDeletes := counting.callsOn(role)
			if roleGets != 0 || roleDeletes != 1 {
				t.Fatalf("role %s, which the session holds, took %d Gets and %d Deletes; want no Get and the one delete",
					role, roleGets, roleDeletes)
			}
		}
		assertBucketKeptOnlyTheOtherClaims(t, cold, roles)
		assertInterestMissing(t, cold, session)
	})

	t.Run("one reaper pass over the same bucket reaps the gone holders' claims from one scan and no per-key read", func(t *testing.T) {
		gone := []string{"sweep-reaped-a", "sweep-reaped-b", "sweep-reaped-c"}
		goneHolders := map[string]bool{}
		for _, role := range gone {
			holder := "ses_gone_holder_of_" + role
			goneHolders[holder] = true
			putRoleClaim(t, rawRoles, role, holder, reg.now)
		}
		counting := countRoleBucketCalls(t, reg, &sweepRoleKeyValue{})

		sweep, err := reg.ReapRoleClaims(context.Background(), func(holder string) bool { return !goneHolders[holder] }, 0, 0)
		if err != nil {
			t.Fatalf("a reaper pass over %d stored claims: %v", otherRoleClaims+len(gone), err)
		}
		if want := (RoleClaimSweep{Reaped: len(gone)}); sweep != want {
			t.Fatalf("the pass = %+v, want %+v: the claims of the three holders that are gone reaped, and nothing skipped", sweep, want)
		}
		gets, deletes := counting.totals()
		t.Logf("the reaper pass made %d scans, %d Gets and %d Deletes over %d stored claims",
			counting.scans(), gets, deletes, otherRoleClaims+len(gone))
		if scans := counting.scans(); scans != 1 {
			t.Fatalf("the pass made %d scans of the role bucket, want the one it reads every claim from", scans)
		}
		if gets != 0 {
			t.Fatalf("the pass made %d Gets over %d stored claims, want none: every claim comes from the scan",
				gets, otherRoleClaims+len(gone))
		}
		if deletes != len(gone) {
			t.Fatalf("the pass made %d Deletes, want %d, one per claim whose holder is gone", deletes, len(gone))
		}
		scanned, err := reg.roleClaimsUntil(context.Background())
		if err != nil {
			t.Fatalf("list the role bucket after the reaper pass: %v", err)
		}
		kept := make([]string, 0, len(scanned))
		for _, claim := range scanned {
			if claim.Claim.HolderSessionID != holderOfOther(claim.Role) {
				t.Fatalf("role %s is held by %q after the pass, want the %q the fixture seeded",
					claim.Role, claim.Claim.HolderSessionID, holderOfOther(claim.Role))
			}
			kept = append(kept, claim.Role)
		}
		if !slices.Equal(kept, others) {
			t.Fatalf("the role bucket holds %d claims after the pass, want the %d held by the sessions that are alive",
				len(kept), otherRoleClaims)
		}
	})
}

func smallRoleBucketRegistry(t *testing.T, session string, held []string) (*Registry, natsgo.KeyValue, []string) {
	t.Helper()
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	reg, rawInterests := coldRegistry(t, conn)
	rawRoles := reg.roles().Legacy()
	others, holderOfOther := otherSessionsClaims("small-other", smallRoleClaims-len(held))
	putRoleClaimsInParallel(t, rawRoles, others, holderOfOther, reg.now)
	for _, role := range held {
		putRenewedRoleClaim(t, rawRoles, role, session, roleClaimInstance, reg.now())
	}
	putInterest(t, rawInterests, Interest{SessionID: session, MachineID: "m1", Topics: []string{"notifications.chat"}}, reg.now)
	if err := reg.RoleViewErr(); err == nil {
		t.Fatal("the registry's role claim view can be served, so these cases would never reach the fallback")
	}
	return reg, rawRoles, others
}

// Check v2. One stored record the sweep cannot use must not fail a deregistration that did not
// need it. The fallback reads a bucket of claims that are almost all other sessions', so a
// record among them that this build cannot decode says nothing about the session being removed:
// it is logged, naming the role, and the sweep goes on to the claims that are the session's.
// That record is the one per-claim read failure left now that every claim comes from one scan -
// there is no Get per key to fail - and it reads the same on every pass, so the claim is left
// standing for the role reaper to meet again. A delete that fails is the opposite case and must
// fail the call, because the claim it did not delete is one the session holds and nothing else
// in this deregistration will release it.
//
// These two are a pair on purpose. A sweep that returned every error alike would turn one
// stranger's unreadable claim into a failed deregistration, and one that swallowed every error
// alike would report a session deregistered while it still held a role, which is the state that
// stops the next holder from claiming it.
func TestTheDeregistrationSweepsFallbackGoesPastAClaimItCannotReadAndFailsOnOneItCannotDelete(t *testing.T) {
	t.Parallel()
	t.Run("a claim of another session that cannot be read is logged and the sweep goes on", func(t *testing.T) {
		t.Parallel()
		const session = "ses_small_unreadable"
		held := []string{"small-held-read-a", "small-held-read-b"}
		reg, rawRoles, others := smallRoleBucketRegistry(t, session, held)
		logs, logger := ownLogs()
		reg.log = logger
		unreadable := others[len(others)/2]
		if _, err := rawRoles.Put(unreadable, []byte(`["not a role claim"]`)); err != nil {
			t.Fatalf("store a record this build cannot decode under %s: %v", unreadable, err)
		}

		if _, err := reg.Remove(testwait.Context(t), session, nil, releasedByItsProcess, nil); err != nil {
			t.Fatalf("Remove(%s) over a bucket with one unreadable claim of another session's: %v, want it released and no error", session, err)
		}
		for _, role := range held {
			assertRoleHolder(t, reg, role, "")
		}
		assertInterestMissing(t, reg, session)
		const left = "role registry could not read stored claims while releasing a session's claims; they stay in the bucket, unreleased by this deregistration, and role and error are the first claim's"
		line := logLine(t, logs, left)
		if !strings.Contains(line, "role="+unreadable) || !strings.Contains(line, "session_id="+session) || !strings.Contains(line, "claims=1") {
			t.Fatalf("the sweep's line for the unread claim = %s; want it to name the claim %s, the session %s and the one claim it left", line, unreadable, session)
		}
		if wrote := logLines(logs, left); wrote != 1 {
			t.Fatalf("the sweep wrote %d lines for the claims it left, want the one summary line a degraded deregistration pays for", wrote)
		}
		scanned, err := reg.roleClaimsUntil(context.Background())
		if err != nil {
			t.Fatalf("list the role bucket's keys: %v", err)
		}
		keys := scannedRoleNames(scanned)
		if !slices.Contains(keys, unreadable) {
			t.Fatalf("the claim the sweep could not read is gone from the bucket; the line says it stays there")
		}
		if len(keys) != smallRoleClaims-len(held) {
			t.Fatalf("the bucket holds %d claims, want the %d other sessions' with both of %s's released", len(keys), smallRoleClaims-len(held), session)
		}
	})

	t.Run("a claim the session holds that cannot be deleted fails the deregistration", func(t *testing.T) {
		t.Parallel()
		const session = "ses_small_undeletable"
		held := []string{"small-held-delete-a", "small-held-delete-b"}
		reg, _, _ := smallRoleBucketRegistry(t, session, held)
		refusal := errors.New("nats: the bus refused the delete")
		countRoleBucketCalls(t, reg, &sweepRoleKeyValue{failDelete: map[string]error{held[0]: refusal}})

		_, err := reg.Remove(testwait.Context(t), session, nil, releasedByItsProcess, nil)
		if !errors.Is(err, refusal) {
			t.Fatalf("Remove(%s) answered %v, want the refused delete of the claim it still holds", session, err)
		}
		for _, role := range held {
			assertRoleHolder(t, reg, role, session)
		}
		if _, err := reg.Get(context.Background(), session); err != nil {
			t.Fatalf("read %s's interest record after the failed deregistration: %v, want the record left for the retry", session, err)
		}
	})
}
