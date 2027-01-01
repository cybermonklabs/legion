package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
)

var (
	errClaimReadFailed  = errors.New("the role bucket did not answer the read")
	errClaimWriteFailed = errors.New("the role bucket did not answer the write")
)

type countedKeyValue struct {
	natsgo.KeyValue

	leader      func(ctx context.Context, key string) (natsgo.KeyValueEntry, error)
	gets        atomic.Int64
	failGets    atomic.Bool
	failUpdates atomic.Bool
}

func (kv *countedKeyValue) Get(key string) (natsgo.KeyValueEntry, error) {
	kv.gets.Add(1)
	if kv.failGets.Load() {
		return nil, errClaimReadFailed
	}
	return kv.KeyValue.Get(key)
}

func (kv *countedKeyValue) GetFromLeader(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
	kv.gets.Add(1)
	if kv.failGets.Load() {
		return nil, errClaimReadFailed
	}
	if kv.leader == nil {
		return nil, errors.New("this counted handle reads no bucket stream's leader")
	}
	return kv.leader(ctx, key)
}

func (kv *countedKeyValue) Update(key string, value []byte, revision uint64) (uint64, error) {
	if kv.failUpdates.Load() {
		return 0, errClaimWriteFailed
	}
	return kv.KeyValue.Update(key, value, revision)
}

func (kv *countedKeyValue) reads() int64 { return kv.gets.Load() }

func countRoleReads(t *testing.T, reg *Registry) *countedKeyValue {
	t.Helper()
	base := reg.roles()
	return swapRoleBucketHandle(t, reg, func(legacy natsgo.KeyValue) *countedKeyValue {
		return &countedKeyValue{KeyValue: legacy, leader: base.GetFromLeader}
	}, nil)
}

func countInterestReads(t *testing.T, reg *Registry) *countedKeyValue {
	t.Helper()
	counted := &countedKeyValue{KeyValue: reg.watcher.KV().Legacy()}
	useKV(t, reg, counted)
	return counted
}

func stopInterestCache(reg *Registry) {
	reg.watcher.Stop()
}

func seedStaleInterest(t *testing.T, rig *repairRig, sessionID, topic string) Interest {
	t.Helper()
	entry, err := rig.interests.Get(sessionID)
	if err != nil {
		t.Fatalf("read %s's interest record: %v", sessionID, err)
	}
	var row Interest
	if err := json.Unmarshal(entry.Value(), &row); err != nil {
		t.Fatalf("decode %s's interest record: %v", sessionID, err)
	}
	row.Topics = slices.DeleteFunc(slices.Clone(row.Topics), func(stored string) bool { return stored == topic })
	rig.reg.mu.Lock()
	_, epoch := rig.reg.watcher.Handle()
	outcome := rig.reg.cache.Put(rig.reg.watcher, epoch, sessionID, storedRow{Interest: row}, entry.Revision())
	rig.reg.mu.Unlock()
	if outcome != kvwatch.Applied {
		t.Fatalf("the cache refused %s's row at revision %d (outcome %d)", sessionID, entry.Revision(), outcome)
	}
	return row
}

func settle(rig *repairRig) { rig.repair() }

func beat(rig *repairRig) time.Time {
	at := rig.clock.Now().Add(contracts.SessionHeartbeat)
	rig.clock.Set(at)
	return at
}

func registered(t *testing.T, reg *Registry, sessionID string, topics ...string) Interest {
	t.Helper()
	row, err := reg.UpsertWithin(context.Background(), Interest{SessionID: sessionID, MachineID: "m1"}, topics, nil)
	if err != nil {
		t.Fatalf("register %s: %v", sessionID, err)
	}
	return row
}

func controllerRegistration(t *testing.T, rig *repairRig, sessionID string, topics ...string) map[string][]string {
	t.Helper()
	ctx := context.Background()
	plan, err := rig.reg.PlanInterest(ctx, sessionID, topics)
	if err != nil {
		t.Fatalf("plan %s's registration of %v: %v", sessionID, topics, err)
	}
	row, _, err := rig.reg.UpsertPlanned(ctx, Interest{SessionID: sessionID, MachineID: "m1"}, plan, nil)
	if err != nil {
		t.Fatalf("write %s's registration of %v: %v", sessionID, topics, err)
	}
	return map[string][]string{"planned": plan.Topics, "written": row.Topics, "stored": storedInterest(t, rig.conn, sessionID).Topics}
}

func requireLane(t *testing.T, sets map[string][]string, lane string, kept bool, why string) {
	t.Helper()
	want := "without"
	if kept {
		want = "with"
	}
	for name, topics := range sets {
		if slices.Contains(topics, lane) != kept {
			t.Fatalf("the %s topics are %v, want them %s %s: %s", name, topics, want, lane, why)
		}
	}
}

func assertNoRenewalFailure(t *testing.T, reg *Registry, role, sessionID string) {
	t.Helper()
	if failure, failed := reg.RenewalFailedWithin(role, sessionID, contracts.SessionLiveWindow); failed {
		t.Fatalf("a renewal failure of %s's claim for %s is recorded at %s (%v), want none", role, sessionID, failure.At, failure.Err)
	}
}

func requireRenewalFailure(t *testing.T, reg *Registry, role, sessionID string, at time.Time, cause error) RenewalFailure {
	t.Helper()
	failure, failed := reg.RenewalFailedWithin(role, sessionID, contracts.SessionLiveWindow)
	if !failed {
		t.Fatalf("no renewal failure of %s's claim for %s is recorded, want one at %s", role, sessionID, at)
	}
	if !failure.At.Equal(at) || !errors.Is(failure.Err, cause) || !strings.Contains(failure.Err.Error(), role) {
		t.Fatalf("the renewal failure of %s's claim for %s is recorded at %s as %v, want it at %s as %v, naming the role", role, sessionID, failure.At, failure.Err, at, cause)
	}
	return failure
}

func TestARenewRenewsAClaimTheCopyLostFromTheRecordItIsGiven(t *testing.T) {
	t.Parallel()
	const (
		role   = "planner"
		holder = "ses_renew_from_record"
	)
	own := contracts.AgentTopicPrefix + holder
	rig := newRepairRig(t, nil)
	claimRoleAs(t, rig.reg, holder, "m1", role, roleClaimInstance)
	settle(rig)
	loseRoleClaim(rig.reg, role)
	if got := heldRoles(t, rig.reg, holder); len(got) != 0 {
		t.Fatalf("with its claim taken out of the copy, RolesHeldBy(%s) = %v, want nothing", holder, got)
	}
	claimed := storedRoleClaim(t, rig.reg, role)
	reads := rig.reg.RoleClaimRepair().Completed
	at := beat(rig)

	control, err := rig.reg.RenewRoleClaims(context.Background(), holder, roleClaimInstance, Interest{SessionID: holder}, 0, nil, HolderStatement{})
	if err != nil {
		t.Fatalf("the renewal from the copy alone: %v", err)
	}
	if len(control.Set) != 0 || len(control.Renewed) != 0 {
		t.Fatalf("the renewal from the copy alone weighed %v and renewed %v, want nothing: the copy lost the claim", control.Set, control.Renewed)
	}
	if stored := storedRoleClaim(t, rig.reg, role); stored.RenewedAt != claimed.RenewedAt {
		t.Fatalf("the renewal from the copy alone renewed the claim at %d, want it left at %d", stored.RenewedAt, claimed.RenewedAt)
	}

	row := registered(t, rig.reg, holder, own)
	renewal, err := rig.reg.RenewRoleClaims(context.Background(), holder, roleClaimInstance, row, 0, nil, HolderStatement{})
	if err != nil {
		t.Fatalf("renew %s's role claims: %v", holder, err)
	}
	renewed := storedRoleClaim(t, rig.reg, role)
	t.Logf("the claim was renewed at %d before the registration and at %d after it (the registration's moment is %d)", claimed.RenewedAt, renewed.RenewedAt, at.UnixMilli())
	if !slices.Equal(renewal.Set, []string{role}) || !slices.Equal(renewal.Renewed, []string{role}) {
		t.Fatalf("the renewal weighed %v and renewed %v, want [%s] for both: the record it was given names the role", renewal.Set, renewal.Renewed, role)
	}
	if renewed.RenewedAt != at.UnixMilli() {
		t.Fatalf("the claim is renewed at %d, want the registration's moment %d", renewed.RenewedAt, at.UnixMilli())
	}
	if got := rig.reg.RoleClaimRepair().Completed; got != reads {
		t.Fatalf("%d reads of the role claims completed before the renewal and %d after it, want none between: the renewal must not wait on the repair", reads, got)
	}
}

func TestTheSetReadFromTheStoreRenewsARoleAStaleInterestCacheHides(t *testing.T) {
	t.Parallel()
	const (
		role   = "reviewer"
		holder = "ses_stale_interest_cache"
	)
	own := contracts.AgentTopicPrefix + holder
	roleTopic := contracts.RoleTopicPrefix + role
	ctx := context.Background()
	rig := newRepairRig(t, nil)
	interests := countInterestReads(t, rig.reg)
	registered(t, rig.reg, holder, own)
	stopInterestCache(rig.reg)

	other := openRegistry(t, rig.conn, WithClock(rig.clock.Now))
	if err := other.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("WaitForCacheReady on the other listener's registry: %v", err)
	}
	claimRoleAs(t, other, holder, "m2", role, roleClaimInstance)
	waitForHeld(t, rig.reg, holder, role)
	settle(rig)
	loseRoleClaim(rig.reg, role)
	if got := heldRoles(t, rig.reg, holder); len(got) != 0 {
		t.Fatalf("with its claim taken out of the copy, RolesHeldBy(%s) = %v, want nothing", holder, got)
	}
	cached, _ := rig.reg.Cached(holder)
	stored := storedInterest(t, rig.conn, holder)
	t.Logf("the cache holds %s's topics %v and the bucket %v", holder, cached.Topics, stored.Topics)
	if slices.Contains(cached.Topics, roleTopic) || !slices.Contains(stored.Topics, roleTopic) {
		t.Fatalf("the cache holds %v and the bucket %v, want the lane topic %s in the bucket's row alone", cached.Topics, stored.Topics, roleTopic)
	}
	claimed := storedRoleClaim(t, rig.reg, role)
	at := beat(rig)

	start := interests.reads()
	item := Interest{SessionID: holder, MachineID: "m1"}
	plan, err := rig.reg.PlanInterest(ctx, holder, []string{own})
	if err != nil {
		t.Fatalf("plan the registration: %v", err)
	}
	if slices.Contains(plan.Topics, roleTopic) {
		t.Fatalf("the first plan holds %v, want it made from the cache, which lacks %s", plan.Topics, roleTopic)
	}
	if _, _, err := rig.reg.UpsertPlanned(ctx, item, plan, nil); !errors.Is(err, ErrInterestPlanConflict) {
		t.Fatalf("the write of the plan made from the cache answered %v, want ErrInterestPlanConflict", err)
	}
	if plan, err = rig.reg.PlanInterestAfterConflict(ctx, holder, []string{own}); err != nil {
		t.Fatalf("plan the registration again: %v", err)
	}
	row, _, err := rig.reg.UpsertPlanned(ctx, item, plan, nil)
	if err != nil {
		t.Fatalf("write the registration's second plan: %v", err)
	}
	registrationReads := interests.reads() - start

	renewal, err := rig.reg.RenewRoleClaims(ctx, holder, roleClaimInstance, row, 0, nil, HolderStatement{})
	if err != nil {
		t.Fatalf("renew %s's role claims: %v", holder, err)
	}
	renewalReads := interests.reads() - start - registrationReads
	t.Logf("interest bucket reads: the registration's %d, the renewal's %d", registrationReads, renewalReads)
	if registrationReads == 0 {
		t.Fatal("the registration read the interest bucket no times, want at least one: the count is not counting")
	}
	if renewalReads != 0 {
		t.Fatalf("the renewal read the interest bucket %d times, want none: its set is the row it was handed", renewalReads)
	}
	renewed := storedRoleClaim(t, rig.reg, role)
	t.Logf("the claim was renewed at %d before the registration and at %d after it", claimed.RenewedAt, renewed.RenewedAt)
	if !slices.Equal(renewal.Renewed, []string{role}) || renewed.RenewedAt != at.UnixMilli() {
		t.Fatalf("the renewal renewed %v and left the claim renewed at %d, want [%s] renewed at %d", renewal.Renewed, renewed.RenewedAt, role, at.UnixMilli())
	}
}

func TestTheMergeReadsTheRecordAndKeepsARoleTopicAStaleCacheLacks(t *testing.T) {
	t.Parallel()
	const (
		role   = "merge-role"
		holder = "ses_merge_reads_record"
	)
	own := contracts.AgentTopicPrefix + holder
	roleTopic := contracts.RoleTopicPrefix + role
	ctx := context.Background()
	item := Interest{SessionID: holder, MachineID: "m1"}
	rig := newRepairRig(t, nil)
	claimRoleAs(t, rig.reg, holder, "m1", role, roleClaimInstance)
	stopInterestCache(rig.reg)

	writes := []struct {
		name  string
		topic string
		write func(topic string) error
	}{
		{name: "UpsertPlanned", topic: "notifications.team.merge-planned", write: func(topic string) error {
			plan, err := rig.reg.PlanInterest(ctx, holder, []string{own, topic})
			if err != nil {
				return err
			}
			_, _, err = rig.reg.UpsertPlanned(ctx, item, plan, nil)
			return err
		}},
		{name: "UpsertWithin", topic: "notifications.team.merge-within", write: func(topic string) error {
			_, err := rig.reg.UpsertWithin(ctx, item, []string{topic}, nil)
			return err
		}},
	}
	for _, write := range writes {
		cached := seedStaleInterest(t, rig, holder, roleTopic)
		before := storedInterest(t, rig.conn, holder)
		t.Logf("before %s: the cache holds %v and the bucket %v", write.name, cached.Topics, before.Topics)
		if err := write.write(write.topic); err != nil {
			t.Fatalf("%s: %v", write.name, err)
		}
		after := storedInterest(t, rig.conn, holder)
		t.Logf("after %s: the bucket holds %v", write.name, after.Topics)
		if !slices.Contains(after.Topics, write.topic) {
			t.Fatalf("after %s the bucket's row holds %v, want the write's own topic %s: the write did not land", write.name, after.Topics, write.topic)
		}
		if !slices.Contains(after.Topics, roleTopic) {
			t.Fatalf("after %s the bucket's row holds %v, want %s kept: the write merged over the cached row", write.name, after.Topics, roleTopic)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestARenewalThatLandsClearsItsFailureRecord(t *testing.T) {
	t.Parallel()
	const (
		role      = "landing-role"
		unclaimed = "unclaimed-role"
		holder    = "ses_renewal_lands"
	)
	ctx := context.Background()
	rig := newRepairRig(t, nil)
	claimRoleAs(t, rig.reg, holder, "m1", role, roleClaimInstance)
	row := registered(t, rig.reg, holder)
	roles := countRoleReads(t, rig.reg)

	roles.failGets.Store(true)
	readFailedAt := beat(rig)
	if _, err := rig.reg.RenewRoleClaims(ctx, holder, roleClaimInstance, row, 0, nil, HolderStatement{}); !errors.Is(err, errClaimReadFailed) {
		t.Fatalf("a renewal whose claim read failed answered %v, want %v", err, errClaimReadFailed)
	}
	requireRenewalFailure(t, rig.reg, role, holder, readFailedAt, errClaimReadFailed)
	roles.failGets.Store(false)

	roles.failUpdates.Store(true)
	writeFailedAt := beat(rig)
	if _, err := rig.reg.RenewRoleClaims(ctx, holder, roleClaimInstance, row, 0, nil, HolderStatement{}); !errors.Is(err, errClaimWriteFailed) {
		t.Fatalf("a renewal whose write failed answered %v, want %v", err, errClaimWriteFailed)
	}
	requireRenewalFailure(t, rig.reg, role, holder, writeFailedAt, errClaimWriteFailed)
	roles.failUpdates.Store(false)

	beat(rig)
	stood, err := rig.reg.RenewRoleClaims(ctx, holder, roleClaimSecondInstance, row, 0, nil, HolderStatement{})
	if err != nil || len(stood.Renewed) != 0 {
		t.Fatalf("a renewal by another process renewed %v with %v, want nothing and no error", stood.Renewed, err)
	}
	requireRenewalFailure(t, rig.reg, role, holder, writeFailedAt, errClaimWriteFailed)

	landedAt := beat(rig)
	withUnclaimed := row
	withUnclaimed.Topics = append(slices.Clone(row.Topics), contracts.RoleTopicPrefix+unclaimed)
	landed, err := rig.reg.RenewRoleClaims(ctx, holder, roleClaimInstance, withUnclaimed, 0, nil, HolderStatement{})
	if err != nil {
		t.Fatalf("a renewal with reads and writes answering: %v", err)
	}
	if !slices.Equal(landed.Set, []string{role, unclaimed}) || !slices.Equal(landed.Renewed, []string{role}) {
		t.Fatalf("the renewal weighed %v and renewed %v, want [%s %s] weighed and [%s] renewed", landed.Set, landed.Renewed, role, unclaimed, role)
	}
	if renewed := storedRoleClaim(t, rig.reg, role); renewed.RenewedAt != landedAt.UnixMilli() {
		t.Fatalf("the claim is renewed at %d, want %d", renewed.RenewedAt, landedAt.UnixMilli())
	}
	assertNoRenewalFailure(t, rig.reg, role, holder)
	assertNoRenewalFailure(t, rig.reg, unclaimed, holder)
}

type countedRenewalCause struct {
	text  string
	calls int
}

func (cause *countedRenewalCause) Error() string {
	cause.calls++
	return cause.text
}

// If this test fails because it is brittle, delete it.
func TestARenewalFailureRecordIsKeyedByHolderAndPrunedPastTheLiveWindow(t *testing.T) {
	t.Parallel()
	const (
		holder    = "ses_failed_registration"
		other     = "ses_other_registration"
		both      = "both-role"
		lostRole  = "row-only-role"
		copyRole  = "copy-only-role"
		otherRole = "other-role"
		window    = contracts.SessionLiveWindow
	)
	ctx := context.Background()
	alive := func(string) bool { return true }
	cause := &countedRenewalCause{text: "the interest bucket did not answer: " + strings.Repeat("padding", 300)}
	rig := newRepairRig(t, nil)
	claimRoleAs(t, rig.reg, holder, "m1", both, roleClaimInstance)
	claimRoleAs(t, rig.reg, holder, "m1", lostRole, roleClaimInstance)
	putRoleClaim(t, rig.roles, copyRole, holder, rig.clock.Now)
	registered(t, rig.reg, other, contracts.RoleTopicPrefix+otherRole)
	waitForHeld(t, rig.reg, holder, both, copyRole, lostRole)
	settle(rig)
	loseRoleClaim(rig.reg, lostRole)
	cached, _ := rig.reg.Cached(holder)
	t.Logf("the copy gives %s %v and its cached row holds %v", holder, heldRoles(t, rig.reg, holder), cached.Topics)
	interests := countInterestReads(t, rig.reg)
	roles := countRoleReads(t, rig.reg)

	recorded := rig.clock.Now()
	rig.reg.RecordRenewalFailures(holder, cause, rig.reg.CopiedRoles(holder), nil)
	if cause.calls != 0 {
		t.Errorf("recording failures formatted the shared cause %d times, want none", cause.calls)
	}
	if got := interests.reads() + roles.reads(); got != 0 {
		t.Fatalf("recording the registration's failures read the buckets %d times, want none", got)
	}
	for _, role := range []string{both, lostRole, copyRole} {
		failure := requireRenewalFailure(t, rig.reg, role, holder, recorded, cause)
		if text := failure.Err.Error(); !strings.Contains(text, holder) || !strings.Contains(text, cause.text) {
			t.Errorf("the failure lost its holder or shared cause: %q", text)
		}
	}
	assertNoRenewalFailure(t, rig.reg, both, other)
	assertNoRenewalFailure(t, rig.reg, otherRole, holder)
	assertNoRenewalFailure(t, rig.reg, otherRole, other)

	rig.clock.Set(recorded.Add(2 * window))
	otherRecorded := rig.clock.Now()
	rig.reg.RecordRenewalFailures(other, cause, rig.reg.CopiedRoles(other), nil)
	requireRenewalFailure(t, rig.reg, otherRole, other, otherRecorded, cause)
	if _, err := rig.reg.ReapRoleClaims(ctx, alive, 0, window); err != nil {
		t.Fatalf("the role claim reaper's pass: %v", err)
	}
	for _, role := range []string{both, lostRole, copyRole} {
		if failure, kept := rig.reg.RenewalFailedWithin(role, holder, 3*window); kept {
			t.Fatalf("the reaper's pass kept %s's failure of %s from %s, %s old: want it pruned at the live window %s", holder, role, failure.At, 2*window, window)
		}
	}
	rig.clock.Set(otherRecorded.Add(window - time.Millisecond))
	if _, err := rig.reg.ReapRoleClaims(ctx, alive, 0, window); err != nil {
		t.Fatalf("the role claim reaper's second pass: %v", err)
	}
	if _, kept := rig.reg.RenewalFailedWithin(otherRole, other, 2*window); !kept {
		t.Fatalf("the reaper's pass pruned %s's failure younger than the live window", other)
	}
}

// TestARequestKeepsNoRecordOfAnEarlierHolderOutsideTheLimits holds a role that a session held in one outage and only
// states in the next. The statement is a record of its own, of one whole window, and gives way like each other one that
// rests on a request. It does not prolong the record of the first outage, and that one stays for its own window. The
// reaper ages each of the two by its own time, and a renewal that writes clears both.
func TestARequestKeepsNoRecordOfAnEarlierHolderOutsideTheLimits(t *testing.T) {
	t.Parallel()
	const (
		session = "ses_states_what_it_held"
		early   = "held-in-an-early-outage"
		late    = "held-in-a-late-outage"
		window  = contracts.SessionLiveWindow
	)
	rig := newRepairRig(t, nil)
	cause := errors.New("the list of private projects did not answer")
	state := func(session string, roles ...string) {
		t.Helper()
		epochs := HolderEpochs{}
		for _, role := range roles {
			epochs[role] = 1
		}
		if onlyStated := rig.reg.RecordRenewalFailures(session, cause, nil, epochs); len(onlyStated) != len(roles) {
			t.Fatalf("%d of the %d roles that %s states were recorded as stated alone, want each", len(onlyStated), len(roles), session)
		}
	}
	onRecord := func(role string) bool {
		_, failed := rig.reg.RenewalFailedWithin(role, session, window)
		return failed
	}
	reap := func() {
		t.Helper()
		if _, err := rig.reg.ReapRoleClaims(context.Background(), func(string) bool { return true }, 0, window); err != nil {
			t.Fatalf("the role claim reaper's pass: %v", err)
		}
	}

	start := rig.clock.Now()
	rig.reg.RecordRenewalFailures(session, cause, []string{early}, nil)
	rig.clock.Set(start.Add(window - time.Second))
	rig.reg.RecordRenewalFailures(session, cause, []string{late}, nil)
	state(session, early, late)
	rig.clock.Set(start.Add(window + time.Second))
	if !onRecord(early) {
		t.Errorf("2 seconds after the statement %s is not on record, while the record of the first outage still stands beside it", early)
	}
	reap()
	if !onRecord(early) || !onRecord(late) {
		t.Fatalf("2 seconds after the statement %s is on record %v and %s %v, want both", early, onRecord(early), late, onRecord(late))
	}

	for request := range 4096 / 64 {
		var roles []string
		for i := range 64 {
			roles = append(roles, fmt.Sprintf("made-up-%d-%d", request, i))
		}
		state("ses_makes_up_roles", roles...)
	}
	if failure, kept := rig.reg.RenewalFailedWithin(early, session, 3*window); kept {
		t.Errorf("%s is on record from %s after 4,096 newer statements and a reaper's pass past the window of the outage in which the session held it", early, failure.At)
	}
	if !onRecord(late) {
		t.Errorf("4,096 statements pushed out the record of %s, inside the window of the outage in which the session held it", late)
	}

	state(session, late)
	claimRoleAs(t, rig.reg, session, "m1", late, roleClaimInstance)
	if !onRecord(late) {
		t.Fatalf("the claim of %s cleared its record, want it to stand until a renewal", late)
	}
	rig.clock.Set(rig.clock.Now().Add(time.Minute))
	if _, err := rig.reg.RenewRoleClaims(context.Background(), session, roleClaimInstance, registeredRow(t, rig.reg, session), 0, nil, HolderStatement{}); err != nil {
		t.Fatalf("the renewal of %s: %v", late, err)
	}
	if failure, kept := rig.reg.RenewalFailedWithin(late, session, 3*window); kept {
		t.Errorf("%s is on record from %s after a renewal that wrote its claim", late, failure.At)
	}

	const lastMadeUp = "made-up-63-63"
	if _, kept := rig.reg.RenewalFailedWithin(lastMadeUp, "ses_makes_up_roles", window); !kept {
		t.Fatalf("%s is not on record a minute after its statement", lastMadeUp)
	}
	rig.clock.Set(rig.clock.Now().Add(window))
	reap()
	if failure, kept := rig.reg.RenewalFailedWithin(lastMadeUp, "ses_makes_up_roles", 3*window); kept {
		t.Errorf("the reaper's pass kept the statement of %s from %s, more than a live window old", lastMadeUp, failure.At)
	}
}

// If this test fails because it is brittle, delete it.
func TestEachActReadsTheRecordInBothDirections(t *testing.T) {
	t.Parallel()
	t.Run("renewal", func(t *testing.T) {
		t.Parallel()
		const (
			role   = "direction-role"
			holder = "ses_direction_holder"
			other  = "ses_direction_other"
		)
		own := contracts.AgentTopicPrefix + holder

		t.Run("surplus", func(t *testing.T) {
			t.Parallel()
			for name, storeHolder := range map[string]string{"another session": other, "no claim": ""} {
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					rig := newRepairRig(t, nil)
					revision := uint64(1)
					if storeHolder != "" {
						claimRoleAs(t, rig.reg, storeHolder, "m1", role, roleClaimInstance)
					}
					settle(rig)
					claimed := storedRoleClaim(t, rig.reg, role)
					if claimed.Revision > 0 {
						revision = claimed.Revision + 1
					}
					rig.reg.applyRoleClaim(roleClaimEntry(role, holder, revision))
					if got := heldRoles(t, rig.reg, holder); !slices.Equal(got, []string{role}) {
						t.Fatalf("with the surplus claim in the copy, RolesHeldBy(%s) = %v, want [%s]", holder, got, role)
					}
					row := registered(t, rig.reg, holder, own)
					beat(rig)

					renewal, err := rig.reg.RenewRoleClaims(context.Background(), holder, roleClaimInstance, row, 0, nil, HolderStatement{})
					if err != nil {
						t.Fatalf("renew %s's role claims: %v", holder, err)
					}
					if !slices.Equal(renewal.Set, []string{role}) || len(renewal.Renewed) != 0 {
						t.Fatalf("the renewal weighed %v and renewed %v, want [%s] weighed and nothing renewed: the store gives the role to %q", renewal.Set, renewal.Renewed, role, storeHolder)
					}
					if stored := storedRoleClaim(t, rig.reg, role); !reflect.DeepEqual(stored, claimed) {
						t.Fatalf("the claim is now %+v, want it as the store held it, %+v", stored, claimed)
					}
					assertNoRenewalFailure(t, rig.reg, role, holder)
				})
			}
		})

		t.Run("lost", func(t *testing.T) {
			t.Parallel()
			rig := newRepairRig(t, nil)
			claimRoleAs(t, rig.reg, holder, "m1", role, roleClaimInstance)
			settle(rig)
			loseRoleClaim(rig.reg, role)
			if got := heldRoles(t, rig.reg, holder); len(got) != 0 {
				t.Fatalf("with its claim taken out of the copy, RolesHeldBy(%s) = %v, want nothing", holder, got)
			}
			row := registered(t, rig.reg, holder, own)
			at := beat(rig)

			renewal, err := rig.reg.RenewRoleClaims(context.Background(), holder, roleClaimInstance, row, 0, nil, HolderStatement{})
			if err != nil {
				t.Fatalf("renew %s's role claims: %v", holder, err)
			}
			if !slices.Equal(renewal.Renewed, []string{role}) {
				t.Fatalf("the renewal weighed %v and renewed %v, want [%s] renewed: the store gives the session the role", renewal.Set, renewal.Renewed, role)
			}
			if renewed := storedRoleClaim(t, rig.reg, role); renewed.RenewedAt != at.UnixMilli() {
				t.Fatalf("the claim is renewed at %d, want the registration's moment %d", renewed.RenewedAt, at.UnixMilli())
			}
		})
	})

	t.Run("release", func(t *testing.T) {
		t.Parallel()
		const (
			role   = "direction-release-role"
			holder = "ses_direction_releaser"
			other  = "ses_direction_release_other"
		)
		own := contracts.AgentTopicPrefix + holder
		lane := contracts.RoleTopicPrefix + role

		t.Run("surplus", func(t *testing.T) {
			t.Parallel()
			for name, storeHolder := range map[string]string{"another session": other, "no claim": ""} {
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					rig := newRepairRig(t, nil)
					revision := uint64(1)
					if storeHolder != "" {
						claimRoleAs(t, rig.reg, storeHolder, "m1", role, roleClaimInstance)
					}
					settle(rig)
					claimed := storedRoleClaim(t, rig.reg, role)
					if claimed.Revision > 0 {
						revision = claimed.Revision + 1
					}
					rig.reg.applyRoleClaim(roleClaimEntry(role, holder, revision))
					if got := heldRoles(t, rig.reg, holder); !slices.Equal(got, []string{role}) {
						t.Fatalf("with the surplus claim in the copy, RolesHeldBy(%s) = %v, want [%s]", holder, got, role)
					}
					registered(t, rig.reg, holder, own)
					claims := countRoleReads(t, rig.reg)

					if _, err := rig.reg.Remove(context.Background(), holder, nil, releasedByItsProcess, nil); err != nil {
						t.Fatalf("deregister %s: %v", holder, err)
					}
					if reads := claims.reads(); reads != 1 {
						t.Fatalf("the deregistration read %s's claim %d times, want once: the copy names it, and the claim record decides it", role, reads)
					}
					if stored := storedRoleClaim(t, rig.reg, role); !reflect.DeepEqual(stored, claimed) {
						t.Fatalf("the claim is now %+v, want it as the store held it, %+v: the store gives the role to %q", stored, claimed, storeHolder)
					}
					assertInterestRecordEmptied(t, rig, holder)
				})
			}
		})

		t.Run("lost", func(t *testing.T) {
			t.Parallel()
			for name, staleCache := range map[string]bool{"the role claim copy": false, "the role claim copy and the interest cache": true} {
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					rig := newRepairRig(t, nil)
					claimRoleAs(t, rig.reg, holder, "m1", role, roleClaimInstance)
					settle(rig)
					loseRoleClaim(rig.reg, role)
					if got := heldRoles(t, rig.reg, holder); len(got) != 0 {
						t.Fatalf("with its claim taken out of the copy, RolesHeldBy(%s) = %v, want nothing", holder, got)
					}
					if staleCache {
						stopInterestCache(rig.reg)
						if cached := seedStaleInterest(t, rig, holder, lane); slices.Contains(cached.Topics, lane) {
							t.Fatalf("the interest cache holds %s's row with %s, want it without", holder, lane)
						}
					}

					if _, err := rig.reg.Remove(context.Background(), holder, nil, releasedByItsProcess, nil); err != nil {
						t.Fatalf("deregister %s: %v", holder, err)
					}
					if stored := storedRoleClaim(t, rig.reg, role); stored.Revision != 0 {
						t.Fatalf("the claim is now %+v, want it released: the store gave the session the role", stored)
					}
					assertInterestRecordEmptied(t, rig, holder)
				})
			}
		})
	})

	t.Run("controller lane", func(t *testing.T) {
		t.Parallel()
		const (
			role   = "legion-DIRECTION-controller"
			lane   = "notifications.legion.DIRECTION.controller"
			holder = "ses_direction_controller"
			other  = "ses_direction_controller_other"
		)
		own := contracts.AgentTopicPrefix + holder

		t.Run("surplus", func(t *testing.T) {
			t.Parallel()
			for name, seed := range map[string]func(t *testing.T, rig *repairRig) uint64{
				"another session": func(t *testing.T, rig *repairRig) uint64 {
					claimRoleAs(t, rig.reg, other, "m1", role, roleClaimInstance)
					return storedRoleClaim(t, rig.reg, role).Revision
				},
				"no claim": func(*testing.T, *repairRig) uint64 { return 0 },
				"a claim this build cannot decode": func(t *testing.T, rig *repairRig) uint64 {
					revision, err := rig.roles.Put(role, []byte(`{"holder_session_id":""}`))
					if err != nil {
						t.Fatalf("store a claim of %s naming no holder: %v", role, err)
					}
					return revision
				},
			} {
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					rig := newRepairRig(t, nil)
					revision := seed(t, rig) + 1
					putInterest(t, rig.interests, Interest{SessionID: holder, MachineID: "m1", Topics: []string{own, lane}}, rig.reg.now)
					settle(rig)
					rig.reg.applyRoleClaim(roleClaimEntry(role, holder, revision))
					if got := heldRoles(t, rig.reg, holder); !slices.Equal(got, []string{role}) {
						t.Fatalf("with the surplus claim in the copy, RolesHeldBy(%s) = %v, want [%s]", holder, got, role)
					}
					claims := countRoleReads(t, rig.reg)

					requireLane(t, controllerRegistration(t, rig, holder, lane, own), lane, false, "the store's claim of "+role+" ("+name+") does not name "+holder)
					if reads := claims.reads(); reads != 1 {
						t.Fatalf("the registration read %s's claim %d times, want once for the lane its body and its row both name", role, reads)
					}
				})
			}
		})

		t.Run("lost", func(t *testing.T) {
			t.Parallel()
			rig := newRepairRig(t, nil)
			claimRoleAs(t, rig.reg, holder, "m1", role, roleClaimInstance)
			settle(rig)
			loseRoleClaim(rig.reg, role)
			if got := heldRoles(t, rig.reg, holder); len(got) != 0 {
				t.Fatalf("with its claim taken out of the copy, RolesHeldBy(%s) = %v, want nothing", holder, got)
			}
			claims := countRoleReads(t, rig.reg)

			requireLane(t, controllerRegistration(t, rig, holder, lane, own), lane, true, "the store gives "+role+" to "+holder)
			requireLane(t, controllerRegistration(t, rig, holder, own), lane, true, "the heartbeat's row holds the lane of a role the store gives "+holder)
			if reads := claims.reads(); reads != 2 {
				t.Fatalf("the registration and the heartbeat read %s's claim %d times, want once each", role, reads)
			}
		})
	})
}

// If this test fails because it is brittle, delete it.
func TestTheActHoldsOnAFailedRead(t *testing.T) {
	t.Parallel()
	t.Run("renewal", func(t *testing.T) {
		t.Parallel()
		const (
			role   = "held-role"
			holder = "ses_held_on_failed_read"
		)
		for name, fails := range map[string]bool{"failed read": true, "reads working": false} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				rig := newRepairRig(t, nil)
				claimRoleAs(t, rig.reg, holder, "m1", role, roleClaimInstance)
				row := registered(t, rig.reg, holder)
				claimed := storedRoleClaim(t, rig.reg, role)
				roles := countRoleReads(t, rig.reg)
				roles.failGets.Store(fails)
				at := beat(rig)

				renewal, err := rig.reg.RenewRoleClaims(context.Background(), holder, roleClaimInstance, row, 0, nil, HolderStatement{})
				roles.failGets.Store(false)
				stored := storedRoleClaim(t, rig.reg, role)
				if !fails {
					if err != nil || !slices.Equal(renewal.Renewed, []string{role}) || stored.RenewedAt != at.UnixMilli() {
						t.Fatalf("with the claim read working the renewal renewed %v (claim renewed at %d, want %d) with %v, want [%s] and no error",
							renewal.Renewed, stored.RenewedAt, at.UnixMilli(), err, role)
					}
					assertNoRenewalFailure(t, rig.reg, role, holder)
					return
				}
				if err == nil || !errors.Is(err, errClaimReadFailed) || !strings.Contains(err.Error(), role) {
					t.Fatalf("the renewal whose claim read failed answered %v, want an error naming %s and carrying %v", err, role, errClaimReadFailed)
				}
				if len(renewal.Renewed) != 0 || !reflect.DeepEqual(stored, claimed) {
					t.Fatalf("the renewal whose claim read failed renewed %v and left the claim %+v, want nothing renewed and the claim %+v", renewal.Renewed, stored, claimed)
				}
				requireRenewalFailure(t, rig.reg, role, holder, at, errClaimReadFailed)
			})
		}
	})

	t.Run("release", func(t *testing.T) {
		t.Parallel()
		const (
			role   = "held-release-role"
			holder = "ses_release_held_on_failed_read"
		)
		for name, fails := range map[string]bool{"failed read": true, "reads working": false} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				rig := newRepairRig(t, nil)
				claimRoleAs(t, rig.reg, holder, "m1", role, roleClaimInstance)
				claimed := storedRoleClaim(t, rig.reg, role)
				claims := countRoleReads(t, rig.reg)
				claims.failGets.Store(fails)

				_, err := rig.reg.Remove(context.Background(), holder, nil, releasedByItsProcess, nil)
				claims.failGets.Store(false)
				stored := storedRoleClaim(t, rig.reg, role)
				if !fails {
					if err != nil || stored.Revision != 0 {
						t.Fatalf("with the claim read working the deregistration answered %v and left the claim %+v, want no error and the claim released", err, stored)
					}
					assertInterestRecordEmptied(t, rig, holder)
					return
				}
				if !errors.Is(err, errClaimReadFailed) {
					t.Fatalf("the deregistration whose claim read failed answered %v, want an error carrying %v", err, errClaimReadFailed)
				}
				if !reflect.DeepEqual(stored, claimed) {
					t.Fatalf("the deregistration whose claim read failed left the claim %+v, want it as the store held it, %+v", stored, claimed)
				}
				if _, err := rig.interests.Get(holder); err != nil {
					t.Fatalf("read %s's interest record after the failed deregistration: %v, want the record left for the retry", holder, err)
				}
			})
		}
	})

	t.Run("controller lane", func(t *testing.T) {
		t.Parallel()
		const (
			role   = "legion-HELD-controller"
			lane   = "notifications.legion.HELD.controller"
			holder = "ses_controller_held_on_failed_read"
		)
		own := contracts.AgentTopicPrefix + holder
		for name, fails := range map[string]bool{"failed read": true, "reads working": false} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				rig := newRepairRig(t, nil)
				claimRoleAs(t, rig.reg, holder, "m1", role, roleClaimInstance)
				settle(rig)
				if got := heldRoles(t, rig.reg, holder); !slices.Equal(got, []string{role}) {
					t.Fatalf("RolesHeldBy(%s) = %v, want [%s]: the copy must name the session", holder, got, role)
				}
				before, err := rig.interests.Get(holder)
				if err != nil {
					t.Fatalf("read %s's interest record: %v", holder, err)
				}
				claims := countRoleReads(t, rig.reg)
				claims.failGets.Store(fails)
				if !fails {
					requireLane(t, controllerRegistration(t, rig, holder, lane, own), lane, true, "the claim read answered and names "+holder)
					return
				}

				ctx := context.Background()
				requested := []string{lane, own}
				for call, write := range map[string]func() error{
					"PlanInterest": func() error {
						_, err := rig.reg.PlanInterest(ctx, holder, requested)
						return err
					},
					"PlanInterestAfterConflict": func() error {
						_, err := rig.reg.PlanInterestAfterConflict(ctx, holder, requested)
						return err
					},
				} {
					if err := write(); !errors.Is(err, errClaimReadFailed) || !strings.Contains(err.Error(), role) {
						t.Fatalf("%s of a registration whose controller claim read failed answered %v, want an error naming %s and carrying %v", call, err, role, errClaimReadFailed)
					}
				}
				claims.failGets.Store(false)
				after, err := rig.interests.Get(holder)
				if err != nil {
					t.Fatalf("read %s's interest record after the refused registration: %v", holder, err)
				}
				if after.Revision() != before.Revision() {
					t.Fatalf("%s's interest record moved from revision %d to %d, want nothing stored by a registration whose controller claim read failed", holder, before.Revision(), after.Revision())
				}
			})
		}

		t.Run("a key NATS refuses", func(t *testing.T) {
			t.Parallel()
			const refused = "notifications.legion.HELD:bad.controller"
			if role, lane := bus.ControllerNoticeRole(refused); !lane || role != "legion-HELD:bad-controller" {
				t.Fatalf("ControllerNoticeRole(%s) = %q, %v; want legion-HELD:bad-controller, a controller notice lane", refused, role, lane)
			}
			rig := newRepairRig(t, nil)
			sets := controllerRegistration(t, rig, holder, refused, own)
			requireLane(t, sets, refused, false, "no read can tell the holder of a claim under a key NATS refuses")
			requireLane(t, sets, own, true, "the rest of the registration is stored")
		})
	})
}
