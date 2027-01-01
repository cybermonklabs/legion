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

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type earlyTimedRemovalKV struct {
	*delayedRemovalKV
	timedOut    chan error
	clock       clock.Clock
	beforeFence func()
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
		if key == j.kv.key && j.kv.pending.Load() && j.kv.beforeFence != nil {
			j.kv.beforeFence()
		}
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
					uncertainRemovalAfterCleanRead(t, absent, topicPresent, "")
				})
			}
		})
	}
}

func TestAnUncertainRemovalRechecksOwnershipAfterObservingAbsentMembership(t *testing.T) {
	t.Parallel()
	for _, schedule := range []string{
		"winner before membership read",
		"winner after fence loses",
		"continuing nonholder",
		"other-session holder",
		"unreadable ownership recheck",
		"short positive recheck reserve",
		"stalled ownership recheck with short reserve",
		"no recheck reserve",
	} {
		t.Run(schedule, func(t *testing.T) {
			t.Parallel()
			uncertainRemovalAfterCleanRead(t, schedule != "other-session holder", true, schedule)
		})
	}
}

func uncertainRemovalAfterCleanRead(t *testing.T, absent, topicPresent bool, schedule string) {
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
	held := &delayedRemovalKV{
		KeyValue: base.Legacy(), leader: base, key: claimant, application: application,
		entered: make(chan delayedRemovalPending, 1), release: make(chan struct{}), returned: make(chan delayedRemovalResult, 1),
	}
	wrapped := &earlyTimedRemovalKV{
		delayedRemovalKV: held, timedOut: make(chan error, 1), clock: reg.timerClock(),
	}
	reg.watcher = kvwatch.New("interest registry", withTwin(wrapped, base), interestCache{reg})
	compensating := make(chan struct{}, 1)
	continueCompensation := make(chan struct{})
	var resumeOnce sync.Once
	resumeCompensation := func() { resumeOnce.Do(func() { close(continueCompensation) }) }
	defer resumeCompensation()
	held.compensating = func(ctx context.Context, _ uint64) (natsgo.KeyValueEntry, error) {
		if schedule != "" && schedule != "winner after fence loses" {
			compensating <- struct{}{}
			<-continueCompensation
		}
		return base.NewestFromLeader(ctx, claimant)
	}
	if schedule == "winner after fence loses" {
		var once sync.Once
		wrapped.beforeFence = func() {
			once.Do(func() {
				compensating <- struct{}{}
				<-continueCompensation
			})
		}
	}
	type cleanRead struct {
		claim    RoleClaim
		deadline time.Time
		err      error
	}
	observed := make(chan cleanRead, 1)
	roles := reg.roles()
	counters := metrics.New()
	stream, subject := claimSubject(role)
	reg.subjectGuard.Unreadable = bus.RegisterUnreadableSubjects(counters)
	reg.subjectGuard.RegisterUnreadableSeries(stream, roleClaimWriter)
	guard := &claimGuardFixture{conn: roles.Conn(), stream: stream, subject: subject}
	reg.subjectGuard.Requests = guard
	roleReads := &cleanupReadKeyValue{afterGetKeyValue: &afterGetKeyValue{KeyValue: roles.Legacy(), leader: roles}}
	var ownershipRead atomic.Bool
	var recheckReads atomic.Int64
	var afterRemoval atomic.Bool
	type recheckRead struct {
		ctx context.Context
		at  time.Time
		err error
	}
	rechecked := make(chan recheckRead, 1)
	recheckEnded := make(chan struct{}, 1)
	recheckJoined := false
	roleReads.read = func(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
		if afterRemoval.Load() {
			if recheckReads.Add(1) == 1 {
				defer func() { recheckEnded <- struct{}{} }()
				rechecked <- recheckRead{ctx: ctx, at: fake.Now(), err: ctx.Err()}
			}
			switch schedule {
			case "unreadable ownership recheck":
				guard.mu.Lock()
				guard.answers = map[string][]string{
					claimStreamInfo: {claimLeaderInfo(t, stream, subject)},
					claimMessageGet: {claimNoMessage},
				}
				guard.mu.Unlock()
				return nil, natsgo.ErrKeyNotFound
			case "stalled ownership recheck with short reserve":
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-application.Done():
					return nil, application.Err()
				}
			}
		}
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
		resumeCompensation()
		release()
		cancelApplication()
		if !joined {
			cancelCaller()
			fake.Set(outerEnd)
			testwait.ReceiveInCleanup(t, "the losing claim after releasing its removal", done)
		}
		if held.pending.Load() && !writeJoined {
			testwait.ReceiveInCleanup(t, "the outstanding removal CAS", held.returned)
		}
		if recheckReads.Load() != 0 && !recheckJoined {
			testwait.ReceiveInCleanup(t, "the actual post-absence ownership recheck", recheckEnded)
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
		if _, err := outside.removeInterestTopics(application, claimant, []string{roleTopic}, nil); err != nil {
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
	if schedule != "" {
		testwait.Receive(t, "the compensation membership read or fence after the clean ownership read", compensating)
		var winner RoleClaim
		var winnerEntry natsgo.KeyValueEntry
		if schedule != "continuing nonholder" && schedule != "other-session holder" {
			_, winner, err = outside.SetRoleWithPrevious(application, RoleClaimRequest{
				SessionID: claimant, MachineID: machine, Role: role, ClientInstanceID: roleClaimSecondInstance,
			})
			if err != nil || winner.HolderSessionID != claimant || winner.GrantID == "" {
				t.Fatalf("the same-session winner before the delayed removal: %+v, %v", winner, err)
			}
			skipped, revision, err := outside.FromLeader(application, claimant)
			if err != nil || revision != pending.revision || !reflect.DeepEqual(skipped, preimage) {
				t.Fatalf("the winner did not skip the unchanged topic-present row: %+v at %d, %v; want %+v at %d", skipped, revision, err, preimage, pending.revision)
			}
		}
		if schedule != "continuing nonholder" {
			winnerEntry, err = outside.roles().NewestFromLeader(application, role)
			if err != nil {
				t.Fatal(err)
			}
		}
		release()
		landed := testwait.Receive(t, "the pending removal committed before compensation decides about absence", held.returned)
		writeJoined = true
		if landed.err != nil || landed.revision <= pending.revision {
			t.Fatalf("the delayed removal did not commit: %+v", landed)
		}
		removedRow, removedRevision, err := outside.FromLeader(application, claimant)
		if err != nil || removedRevision != landed.revision || slices.Contains(removedRow.Topics, roleTopic) {
			t.Fatalf("the delayed removal did not leave absent membership: %+v at %d, %v", removedRow, removedRevision, err)
		}
		switch schedule {
		case "short positive recheck reserve", "stalled ownership recheck with short reserve":
			fake.Set(outerEnd.Add(-240 * time.Millisecond))
		case "no recheck reserve":
			fake.Set(outerEnd.Add(-2 * bus.NoStreamMargin))
		}
		afterRemoval.Store(true)
		resumeCompensation()
		var claimErr error
		if schedule != "no recheck reserve" {
			var read recheckRead
			select {
			case read = <-rechecked:
			case claimErr = <-done:
				joined = true
				select {
				case read = <-rechecked:
				default:
					t.Fatalf("the losing claim returned before its post-absence ownership recheck: %v", claimErr)
				}
			}
			readEnd, bounded := read.ctx.Deadline()
			if read.err != nil || !bounded || !readEnd.After(read.at) ||
				readEnd.Sub(read.at) > time.Second || outerEnd.Sub(readEnd) <= 2*bus.NoStreamMargin {
				t.Errorf("the post-absence ownership recheck at %s has deadline %s (bounded %t), error %v; want a live read of at most one second leaving more than two send margins before cleanup ends at %s",
					read.at, readEnd, bounded, read.err, outerEnd)
			}
			if schedule == "stalled ownership recheck with short reserve" {
				if !bounded {
					t.Fatal("the stalled post-absence ownership recheck has no deadline")
				}
				fake.AwaitArmedAt(t, "the post-absence ownership recheck's own deadline", readEnd)
				fake.Set(readEnd)
				if !errors.Is(read.ctx.Err(), context.DeadlineExceeded) {
					t.Errorf("the stalled ownership recheck did not expire at its own deadline: %v", read.ctx.Err())
				}
			}
		}
		if !joined {
			claimErr = testwait.Receive(t, "the losing claim after its post-absence ownership decision", done)
			joined = true
		}
		if recheckReads.Load() != 0 {
			testwait.Receive(t, "the actual post-absence ownership recheck to return", recheckEnded)
			recheckJoined = true
		}
		if !errors.Is(claimErr, refusal) {
			t.Errorf("the claim lost its original refusal: %v", claimErr)
		}
		cleanupEnd, bounded := caller.Deadline()
		if !bounded || !cleanupEnd.Equal(outerEnd) || caller.Err() != nil || !fake.Now().Before(outerEnd) {
			t.Errorf("post-absence cleanup extended or exhausted its original deadline %s: deadline %s (bounded %t), now %s, error %v",
				outerEnd, cleanupEnd, bounded, fake.Now(), caller.Err())
		}
		if count, exported := claimSeries(t, counters, stream, roleClaimWriter); !exported || count != 0 {
			t.Errorf("post-absence cleanup changed the unreadable-subject counter: %d, exported %t; want an exported zero", count, exported)
		}
		final, finalRevision, err := outside.FromLeader(application, claimant)
		want := removedRow
		restored := schedule == "winner before membership read" || schedule == "winner after fence loses" || schedule == "short positive recheck reserve"
		if restored {
			want.Topics = slices.Clone(preimage.Topics)
		}
		if err != nil || !reflect.DeepEqual(final, want) || (restored && finalRevision <= removedRevision) || (!restored && finalRevision != removedRevision) {
			t.Errorf("post-absence compensation holds %+v at %d, %v; want %+v with restore=%t after %d", final, finalRevision, err, want, restored, removedRevision)
		}
		wantReads := int64(1)
		if schedule == "no recheck reserve" {
			wantReads = 0
		}
		if reads := recheckReads.Load(); reads != wantReads {
			t.Errorf("post-absence ownership rechecks = %d, want %d", reads, wantReads)
		}
		if winnerEntry != nil {
			standing, err := outside.roles().NewestFromLeader(application, role)
			if err != nil || standing.Revision() != winnerEntry.Revision() || !bytes.Equal(standing.Value(), winnerEntry.Value()) {
				t.Errorf("compensation changed the winner's role record: %v, %v", standing, err)
			}
		}
		return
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
