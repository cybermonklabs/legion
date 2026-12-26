package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testwait"
)

type earlyTimedRemovalKV struct {
	*delayedRemovalKV
	timedOut chan error
	clock    clock.Clock
}

func (kv *earlyTimedRemovalKV) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &earlyTimedRemovalJS{KeyValue: inner, kv: kv}
}

type earlyTimedRemovalJS struct {
	jetstream.KeyValue
	kv *earlyTimedRemovalKV
}

func (j *earlyTimedRemovalJS) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	if key != j.kv.key || !j.kv.armed.Load() {
		return j.KeyValue.Update(ctx, key, value, revision)
	}
	returned := make(chan delayedRemovalResult, 1)
	go func() {
		underlying := delayedRemovalJS{KeyValue: j.KeyValue, kv: j.kv.delayedRemovalKV}
		landed, err := underlying.Update(ctx, key, value, revision)
		returned <- delayedRemovalResult{revision: landed, err: err}
	}()
	timeout, cancelTimeout := j.kv.clock.WithTimeout(ctx, time.Second)
	defer cancelTimeout()
	select {
	case answer := <-returned:
		return answer.revision, answer.err
	case <-timeout.Done():
		j.kv.timedOut <- timeout.Err()
		return 0, timeout.Err()
	}
}

func TestAnUncertainRemovalFencesAPresentTopicAfterACleanNonholderRead(t *testing.T) {
	t.Parallel()
	for _, absent := range []bool{false, true} {
		t.Run(fmt.Sprintf("absent_role=%t", absent), func(t *testing.T) {
			t.Parallel()
			for _, topicPresent := range []bool{false, true} {
				t.Run(fmt.Sprintf("unchanged_topic_present=%t", topicPresent), func(t *testing.T) {
					t.Parallel()
					uncertainRemovalAfterCleanRead(t, absent, topicPresent)
				})
			}
		})
	}
}

func uncertainRemovalAfterCleanRead(t *testing.T, absent, topicPresent bool) {
	t.Helper()
	const (
		role      = "nonholder-removal-fence"
		claimant  = "ses_nonholder_removal"
		other     = "ses_clean_nonholder"
		machine   = "example-host"
		unrelated = "notifications.team.nonholder-removal"
	)
	reg, _, _, fake := clockedColdRegistry(t)
	fake.Set(time.Now().UTC())
	reg.timers = shownFakeClock{Fake: fake}
	start := fake.Now()
	outside, _ := coldRegistry(t, reg.roles().Conn())
	outside.now, outside.timers = fake.Now, shownFakeClock{Fake: fake}
	roleTopic := contracts.RoleTopicPrefix + role
	initial := Interest{
		SessionID: claimant, MachineID: machine, Dir: "/nonholder-removal",
		UpdatedAt: fake.Now().UnixMilli(), Topics: []string{unrelated},
		unknown: map[string]json.RawMessage{"future": json.RawMessage(`{"kept":true}`)},
	}
	encoded, err := encodeInterest(initial)
	if err != nil {
		t.Fatal(err)
	}
	base := reg.interests()
	if _, err := base.Legacy().Put(claimant, encoded); err != nil {
		t.Fatal(err)
	}
	application, cancelApplication := context.WithCancel(testwait.Context(t))
	defer cancelApplication()
	held := &delayedRemovalKV{
		KeyValue: base.Legacy(), leader: base, key: claimant, application: application,
		entered: make(chan delayedRemovalPending, 1), release: make(chan struct{}), returned: make(chan delayedRemovalResult, 1),
	}
	wrapped := &earlyTimedRemovalKV{
		delayedRemovalKV: held, timedOut: make(chan error, 1), clock: reg.timerClock(),
	}
	reg.watcher = kvwatch.New("interest registry", withTwin(wrapped, base), interestCache{reg})
	held.compensating = func(ctx context.Context, _ uint64) (natsgo.KeyValueEntry, error) {
		return base.NewestFromLeader(ctx, claimant)
	}
	type cleanRead struct {
		claim    RoleClaim
		deadline time.Time
		err      error
	}
	observed := make(chan cleanRead, 1)
	roles := reg.roles()
	roleReads := &cleanupReadKeyValue{afterGetKeyValue: &afterGetKeyValue{KeyValue: roles.Legacy(), leader: roles}}
	var ownershipRead atomic.Bool
	roleReads.read = func(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
		entry, err := roles.NewestFromLeader(ctx, key)
		if ownershipRead.CompareAndSwap(true, false) {
			observation := cleanRead{err: err}
			observation.deadline, _ = ctx.Deadline()
			if err == nil {
				observation.claim, observation.err = decodeReadRoleClaim(entry)
			} else if errors.Is(err, natsgo.ErrKeyNotFound) {
				observation.err = nil
			}
			if ctx.Err() != nil {
				observation.err = fmt.Errorf("the supposedly live ownership reread ended: %w", ctx.Err())
			}
			observed <- observation
		}
		return entry, err
	}
	reg.roleKV = withTwin(roleReads, roles)
	refusal := errors.New("the claim stopped before its role publish")
	sent := &beforeCleanupWrite{}
	done := make(chan error, 1)
	joined, writeJoined := false, false
	var once sync.Once
	release := func() { once.Do(func() { close(held.release) }) }
	outerEnd := fake.Now().Add(time.Minute)
	caller, cancelCaller := reg.timerClock().WithDeadline(context.Background(), outerEnd)
	defer cancelCaller()
	defer func() {
		release()
		if !joined {
			cancelCaller()
			fake.Set(outerEnd)
			testwait.ReceiveInCleanup(t, "the losing claim after releasing its removal", done)
		}
		if held.pending.Load() && !writeJoined {
			testwait.ReceiveInCleanup(t, "the outstanding removal CAS", held.returned)
		}
	}()
	go func() {
		_, _, err := reg.SetRoleWithPrevious(caller, RoleClaimRequest{
			SessionID: claimant, MachineID: machine, Role: role, ClientInstanceID: roleClaimInstance, Sent: sent,
			BeforeTry: func(context.Context, RoleClaim) error {
				if !absent {
					storeRoleClaim(t, roles.Legacy(), role, RoleClaim{
						HolderSessionID: other, ClientInstanceID: roleClaimSecondInstance,
						ClaimedAt: fake.Now().UnixMilli(), RenewedAt: fake.Now().UnixMilli(),
					})
				}
				sent.before = func() { held.armed.Store(true) }
				return refusal
			},
		})
		done <- err
	}()
	pending := testwait.Receive(t, "the outstanding real interest-removal CAS", held.entered)
	if pending.err != nil {
		t.Fatal(pending.err)
	}
	removed, err := boundInterest(claimant, pending.value)
	if err != nil || pending.revision == 0 || slices.Contains(removed.Topics, roleTopic) || !slices.Contains(removed.Topics, unrelated) {
		t.Fatalf("the pending update is not the targeted removal: %+v at %d, %v", removed, pending.revision, err)
	}
	preimage, preimageRevision, err := outside.FromLeader(application, claimant)
	if err != nil || preimageRevision != pending.revision || !slices.Contains(preimage.Topics, roleTopic) {
		t.Fatalf("the delayed CAS has no unchanged topic-present preimage: %+v at %d, %v; expected %d", preimage, preimageRevision, err, pending.revision)
	}
	if !topicPresent {
		if err := outside.removeInterestTopics(application, claimant, []string{roleTopic}, nil); err != nil {
			t.Fatal(err)
		}
		preimage, preimageRevision, err = outside.FromLeader(application, claimant)
		if err != nil || preimageRevision <= pending.revision || slices.Contains(preimage.Topics, roleTopic) {
			t.Fatalf("remove the topic before the clean nonholder read: %+v at %d, %v", preimage, preimageRevision, err)
		}
	}
	ownershipRead.Store(true)
	fake.AwaitArmedAt(t, "the early timeout while the ownership reread window remains live", start.Add(time.Second))
	fake.Set(start.Add(time.Second))
	if err := testwait.Receive(t, "the early send timeout before the reread deadline", wrapped.timedOut); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the removal did not end at its early send timeout: %v", err)
	}
	observation := testwait.Receive(t, "the clean live ownership reread", observed)
	if observation.err != nil || observation.claim.HolderSessionID == claimant ||
		(!absent && observation.claim.HolderSessionID != other) || (absent && observation.claim.HolderSessionID != "") ||
		!observation.deadline.After(fake.Now()) || !observation.deadline.After(pending.deadline) {
		t.Fatalf("the ownership reread is not clean and live after the early timeout: %+v; send deadline %s", observation, pending.deadline)
	}
	claimErr := testwait.Receive(t, "the losing claim after its clean nonholder reread", done)
	joined = true
	if !errors.Is(claimErr, refusal) {
		t.Errorf("the claim answered %v, want its pre-publish refusal %v", claimErr, refusal)
	}
	settled, settledRevision, err := outside.FromLeader(application, claimant)
	if err != nil || !reflect.DeepEqual(settled, preimage) ||
		(topicPresent && settledRevision <= pending.revision) || (!topicPresent && settledRevision != preimageRevision) {
		t.Errorf("clean nonholder compensation holds %+v at %d, %v; want %+v with fence=%t after revision %d", settled, settledRevision, err, preimage, topicPresent, pending.revision)
	}
	if !topicPresent {
		release()
		landed := testwait.Receive(t, "the removal fenced by the independently absent topic", held.returned)
		writeJoined = true
		if !errors.Is(landed.err, jetstream.ErrKeyRevisionMismatch) {
			t.Errorf("the already-absent topic did not fence the old CAS: %+v", landed)
		}
		return
	}
	_, winner, err := outside.SetRoleWithPrevious(application, RoleClaimRequest{
		SessionID: claimant, MachineID: machine, Role: role, ClientInstanceID: roleClaimSecondInstance,
	})
	if err != nil || winner.HolderSessionID != claimant || winner.GrantID == "" {
		t.Fatalf("the later same-session winner failed: %+v, %v", winner, err)
	}
	beforeLateWrite, beforeLateRevision, err := outside.FromLeader(application, claimant)
	if err != nil || beforeLateRevision != settledRevision || !reflect.DeepEqual(beforeLateWrite, preimage) {
		t.Fatalf("the later winner rewrote its unchanged topic-present row: %+v at %d, %v; want %+v at %d", beforeLateWrite, beforeLateRevision, err, preimage, settledRevision)
	}
	winnerEntry, err := outside.roles().NewestFromLeader(application, role)
	if err != nil {
		t.Fatal(err)
	}
	release()
	landed := testwait.Receive(t, "the late original-revision removal after the winner", held.returned)
	writeJoined = true
	if !errors.Is(landed.err, jetstream.ErrKeyRevisionMismatch) {
		t.Errorf("the clean nonholder read skipped the removal fence: CAS at %d answered %+v after winner %+v", pending.revision, landed, winner)
	}
	standing, err := outside.roles().NewestFromLeader(application, role)
	if err != nil || standing.Revision() != winnerEntry.Revision() || !bytes.Equal(standing.Value(), winnerEntry.Value()) {
		t.Errorf("the late interest removal changed the winner's role record: %v, %v", standing, err)
	}
	final, _, err := outside.FromLeader(application, claimant)
	if err != nil || !reflect.DeepEqual(final, preimage) || !slices.Contains(final.Topics, roleTopic) {
		t.Errorf("the late removal erased the later winner's topic or metadata: %+v, %v; want %+v", final, err, preimage)
	}
}
