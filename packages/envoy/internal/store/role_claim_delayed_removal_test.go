package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type delayedRemovalPending struct {
	key      string
	value    []byte
	revision uint64
	deadline time.Time
	err      error
}

type delayedRemovalResult struct {
	revision uint64
	err      error
}

type delayedRemovalKV struct {
	natsgo.KeyValue
	leader       bus.KeyValue
	key          string
	application  context.Context
	armed        atomic.Bool
	pending      atomic.Bool
	expected     atomic.Uint64
	read         atomic.Bool
	entered      chan delayedRemovalPending
	release      chan struct{}
	returned     chan delayedRemovalResult
	compensating func(context.Context, uint64) (natsgo.KeyValueEntry, error)
}

func (kv *delayedRemovalKV) NewestFromLeader(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
	if key == kv.key && kv.pending.Load() && kv.read.CompareAndSwap(false, true) {
		return kv.compensating(ctx, kv.expected.Load())
	}
	return kv.leader.NewestFromLeader(ctx, key)
}

func (kv *delayedRemovalKV) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &delayedRemovalJS{KeyValue: inner, kv: kv}
}

type delayedRemovalJS struct {
	jetstream.KeyValue
	kv *delayedRemovalKV
}

func (j *delayedRemovalJS) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	kv := j.kv
	if key != kv.key || !kv.armed.CompareAndSwap(true, false) {
		return j.KeyValue.Update(ctx, key, value, revision)
	}
	deadline, bounded := ctx.Deadline()
	var scheduleErr error
	if !bounded {
		scheduleErr = errors.New("the removal update has no deadline")
	}
	kv.expected.Store(revision)
	kv.pending.Store(true)
	kv.entered <- delayedRemovalPending{
		key: key, value: bytes.Clone(value), revision: revision, deadline: deadline, err: scheduleErr,
	}
	var landed uint64
	var err error
	select {
	case <-kv.release:
		landed, err = j.KeyValue.Update(kv.application, key, value, revision)
	case <-kv.application.Done():
		err = kv.application.Err()
	}
	kv.returned <- delayedRemovalResult{revision: landed, err: err}
	return landed, err
}

func TestDelayedClaimCleanupCannotEraseTheWinnersTopicAfterCompensation(t *testing.T) {
	t.Parallel()
	const role, claimant = "delayed-removal", "ses_delayed_removal"
	const unrelated = "notifications.team.delayed-removal"
	roleTopic := contracts.RoleTopicPrefix + role
	reg, _, _, fake := clockedColdRegistry(t)
	fake.Set(time.Now().UTC())
	reg.timers = shownFakeClock{Fake: fake}
	logs, logger := ownLogs()
	reg.log = logger
	outside, _ := coldRegistry(t, reg.roles().Conn())
	outside.now, outside.timers = fake.Now, shownFakeClock{Fake: fake}
	application, cancelApplication := context.WithCancel(context.Background())
	defer cancelApplication()
	initial := Interest{
		SessionID: claimant, MachineID: "example-host", Dir: "/delayed-removal",
		UpdatedAt: fake.Now().UnixMilli(), Topics: []string{unrelated},
		unknown: map[string]json.RawMessage{"future": json.RawMessage(`{"kept":true}`)},
	}
	value, err := encodeInterest(initial)
	if err != nil {
		t.Fatal(err)
	}
	base := reg.interests()
	if _, err := base.Legacy().Put(claimant, value); err != nil {
		t.Fatalf("register the claimant: %v", err)
	}
	held := &delayedRemovalKV{
		KeyValue: base.Legacy(), leader: base, key: claimant, application: application,
		entered: make(chan delayedRemovalPending, 1), release: make(chan struct{}),
		returned: make(chan delayedRemovalResult, 1),
	}
	reg.watcher = kvwatch.New("interest registry", withTwin(held, base), interestCache{reg})
	type compensationRead struct {
		winner RoleClaim
		claim  natsgo.KeyValueEntry
		row    Interest
		err    error
	}
	observed := make(chan compensationRead, 1)
	held.compensating = func(ctx context.Context, expected uint64) (entry natsgo.KeyValueEntry, err error) {
		var observation compensationRead
		defer func() {
			observation.err = err
			observed <- observation
		}()
		preimage, revision, err := outside.FromLeader(application, claimant)
		if err != nil || revision != expected || !slices.Contains(preimage.Topics, roleTopic) {
			return nil, fmt.Errorf("the pending removal's preimage changed: %+v at %d, %v; want revision %d with its role topic", preimage, revision, err, expected)
		}
		_, observation.winner, err = outside.SetRoleWithPrevious(application, RoleClaimRequest{
			SessionID: claimant, MachineID: "example-host", Role: role, ClientInstanceID: roleClaimSecondInstance,
		})
		if err != nil {
			return nil, err
		}
		preimage, revision, err = outside.FromLeader(application, claimant)
		if err != nil || revision != expected || !slices.Contains(preimage.Topics, roleTopic) {
			return nil, fmt.Errorf("the winner changed the pending removal's preimage: %+v at %d, %v; want unchanged revision %d", preimage, revision, err, expected)
		}
		observation.row = preimage
		observation.claim, err = outside.roles().NewestFromLeader(application, role)
		if err != nil {
			return nil, err
		}
		return base.NewestFromLeader(ctx, claimant)
	}
	outerEnd := fake.Now().Add(time.Minute)
	caller, cancelCaller := reg.timerClock().WithDeadline(context.Background(), outerEnd)
	defer cancelCaller()
	refusal := errors.New("the losing claim stopped before its role write")
	sent := &beforeCleanupWrite{}
	done := make(chan error, 1)
	claimJoined, writeJoined := false, false
	var release sync.Once
	unhold := func() { release.Do(func() { close(held.release) }) }
	defer func() {
		unhold()
		if !claimJoined {
			cancelCaller()
			fake.Set(outerEnd)
			testwait.ReceiveInCleanup(t, "the losing claim after releasing its delayed removal", done)
		}
		if held.pending.Load() && !writeJoined {
			testwait.ReceiveInCleanup(t, "the delayed real removal CAS", held.returned)
		}
	}()
	go func() {
		_, _, err := reg.SetRoleWithPrevious(caller, RoleClaimRequest{
			SessionID: claimant, MachineID: "example-host", Role: role, ClientInstanceID: roleClaimInstance, Sent: sent,
			BeforeTry: func(context.Context, RoleClaim) error {
				sent.before = func() { held.armed.Store(true) }
				return refusal
			},
		})
		done <- err
	}()
	pending := testwait.Receive(t, "the cleanup removal before application", held.entered)
	if pending.err != nil {
		t.Fatal(pending.err)
	}
	removed, err := boundInterest(claimant, pending.value)
	if err != nil || pending.key != claimant || pending.revision == 0 || slices.Contains(removed.Topics, roleTopic) || !slices.Contains(removed.Topics, unrelated) {
		t.Fatalf("the pending CAS is not the focused topic removal: %+v at %d, %v", removed, pending.revision, err)
	}
	removalEnd := pending.deadline.Add(bus.NoStreamMargin)
	fake.AwaitArmedAt(t, "the cleanup removal's bound", removalEnd)
	fake.Set(removalEnd)
	claimErr := testwait.Receive(t, "the losing claim after compensation", done)
	claimJoined = true
	if !errors.Is(claimErr, refusal) {
		t.Fatalf("the losing claim answered %v, want its original refusal %v", claimErr, refusal)
	}
	if text := logs.String(); !strings.Contains(text, "registry role claim that wrote nothing left its claimant's role topic") ||
		!strings.Contains(text, context.DeadlineExceeded.Error()) {
		t.Errorf("the uncertain removal's original failure was not logged: %s", text)
	}
	observation := testwait.Receive(t, "the compensation preimage and same-session winner", observed)
	if observation.err != nil {
		t.Fatal(observation.err)
	}
	settled, settledRevision, err := outside.FromLeader(application, claimant)
	if err != nil || settledRevision <= pending.revision || !reflect.DeepEqual(settled, observation.row) {
		t.Errorf("compensation did not preserve and fence the topic-present preimage: %+v at %d, %v; want %+v after %d", settled, settledRevision, err, observation.row, pending.revision)
	}
	unhold()
	landed := testwait.Receive(t, "the delayed original-revision removal CAS", held.returned)
	writeJoined = true
	if !errors.Is(landed.err, jetstream.ErrKeyRevisionMismatch) {
		t.Errorf("the delayed CAS expected revision %d after compensation at %d, but answered revision %d, %v", pending.revision, settledRevision, landed.revision, landed.err)
	}
	standing, err := outside.roles().NewestFromLeader(application, role)
	if err != nil || standing.Revision() != observation.claim.Revision() || !bytes.Equal(standing.Value(), observation.claim.Value()) {
		t.Errorf("the delayed interest CAS changed the winner's claim: %v, %v", standing, err)
	}
	final, _, err := outside.FromLeader(application, claimant)
	if err != nil || !reflect.DeepEqual(final, observation.row) {
		t.Errorf("the delayed CAS changed the winner's registration: %+v, %v; want %+v", final, err, observation.row)
	}
}
