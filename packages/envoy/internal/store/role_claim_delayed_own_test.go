package store

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type pendingOwnClaim struct {
	key      string
	value    []byte
	revision uint64
	deadline time.Time
}

type delayedOwnClaimKV struct {
	natsgo.KeyValue
	application context.Context
	entered     chan pendingOwnClaim
	release     chan struct{}
	returned    chan struct {
		revision uint64
		err      error
	}
}

func (kv *delayedOwnClaimKV) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &delayedOwnClaimJS{KeyValue: inner, kv: kv}
}

type delayedOwnClaimJS struct {
	jetstream.KeyValue
	kv *delayedOwnClaimKV
}

func (j *delayedOwnClaimJS) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	kv := j.kv
	deadline, ok := ctx.Deadline()
	if !ok {
		return 0, errors.New("the claim update carried no deadline")
	}
	kv.entered <- pendingOwnClaim{
		key:      key,
		value:    slices.Clone(value),
		revision: revision,
		deadline: deadline,
	}
	var res struct {
		revision uint64
		err      error
	}
	select {
	case <-kv.release:
		res.revision, res.err = j.KeyValue.Update(kv.application, key, value, revision)
	case <-kv.application.Done():
		res.err = kv.application.Err()
	}
	kv.returned <- res
	return res.revision, res.err
}

func TestADelayedOwnClaimCommitRetainsItsRoleTopicAfterCleanup(t *testing.T) {
	t.Parallel()
	for _, seed := range []struct {
		name   string
		holder string
		winner bool
	}{
		{name: "absent"},
		{name: "same revision", holder: "ses_delayed_old"},
		{name: "newer different holder fences the write", winner: true},
	} {
		t.Run(seed.name, func(t *testing.T) {
			t.Parallel()
			delayedOwnClaimAfterCleanup(t, seed.holder, seed.winner)
		})
	}
}

func delayedOwnClaimAfterCleanup(t *testing.T, seed string, winner bool) {
	t.Helper()
	const (
		role      = "delayed-own-claim"
		claimant  = "ses_delayed_own_claimant"
		machine   = "example-host"
		unrelated = "notifications.team.delayed-own-claim"
	)
	roleTopic := contracts.RoleTopicPrefix + role
	reg, _, _, fake := clockedColdRegistry(t)
	fake.Set(time.Now().UTC())
	reg.timers = shownFakeClock{Fake: fake}

	if _, err := reg.Upsert(Interest{SessionID: claimant, MachineID: machine, Dir: "/delayed-own"}, []string{unrelated}); err != nil {
		t.Fatalf("register claimant interests: %v", err)
	}
	if seed != "" {
		value, err := encodeRoleClaim(RoleClaim{
			HolderSessionID: seed, ClientInstanceID: roleClaimSecondInstance,
			ClaimedAt: fake.Now().UnixMilli(), RenewedAt: fake.Now().UnixMilli(),
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := reg.roles().Legacy().Put(role, value); err != nil {
			t.Fatalf("seed the role's prior revision: %v", err)
		}
	}

	application, cancelApplication := context.WithCancel(context.Background())
	defer cancelApplication()

	base := reg.roles()
	held := &delayedOwnClaimKV{
		KeyValue:    base.Legacy(),
		application: application,
		entered:     make(chan pendingOwnClaim, 1),
		release:     make(chan struct{}),
		returned: make(chan struct {
			revision uint64
			err      error
		}, 1),
	}
	reg.roleKV = withTwin(held, base)
	released := false
	release := func() {
		if !released {
			released = true
			close(held.release)
		}
	}
	defer release()

	outerEnd := fake.Now().Add(time.Minute)
	caller, cancelCaller := reg.timerClock().WithDeadline(context.Background(), outerEnd)
	defer cancelCaller()

	done := make(chan error, 1)
	go func() {
		_, _, err := reg.SetRoleWithPrevious(caller, RoleClaimRequest{
			SessionID:        claimant,
			MachineID:        machine,
			Role:             role,
			ClientInstanceID: roleClaimInstance,
		})
		done <- err
	}()

	pending := testwait.Receive(t, "the delayed role claim update before application", held.entered)
	attempt, err := DecodeRoleClaim(pending.value)
	if err != nil || pending.key != role || (seed == "" && pending.revision != 0) || (seed != "" && pending.revision == 0) ||
		attempt.HolderSessionID != claimant || attempt.ClientInstanceID != roleClaimInstance {
		t.Fatalf("the pending write is not the claimant's expected-revision attempt: %+v, %+v, %v", pending, attempt, err)
	}
	if winner {
		value, err := encodeRoleClaim(RoleClaim{
			HolderSessionID: "ses_delayed_winner", ClientInstanceID: roleClaimSecondInstance,
			GrantID: "distinct-winner", ClaimedAt: fake.Now().UnixMilli(), RenewedAt: fake.Now().UnixMilli(),
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := base.Legacy().Put(role, value); err != nil {
			t.Fatalf("fence the delayed attempt with another session's claim: %v", err)
		}
	}
	writeEnd := pending.deadline.Add(bus.NoStreamMargin)
	fake.AwaitArmedAt(t, "the delayed claim's deadline", writeEnd)
	fake.Set(writeEnd)

	claimErr := testwait.Receive(t, "the claim operation after BoundedOn abandons the unanswered write", done)
	if claimErr == nil {
		t.Fatal("claim unexpectedly returned success for an unanswered write")
	}

	release()
	landed := testwait.Receive(t, "the delayed role claim update after cleanup", held.returned)
	if winner {
		if !errors.Is(landed.err, jetstream.ErrKeyRevisionMismatch) {
			t.Fatalf("the newer role revision did not fence expected %d: revision %d, %v", pending.revision, landed.revision, landed.err)
		}
	} else if landed.err != nil {
		t.Fatalf("delayed role claim update failed: %v", landed.err)
	}

	standing, err := base.ReadFromLeader(testwait.Context(t), role)
	if err != nil || standing.Kind != bus.LeaderPut || (!winner && standing.Revision != landed.revision) ||
		(winner && standing.Revision <= pending.revision) {
		t.Fatalf("read the role after the delayed attempt: %+v, %v", standing, err)
	}
	committed, err := DecodeRoleClaim(standing.Value)
	if err != nil || (!winner && (committed.GrantID != attempt.GrantID || committed.HolderSessionID != claimant)) ||
		(winner && committed.HolderSessionID != "ses_delayed_winner") {
		t.Fatalf("the role does not match the scheduled winner: %+v, %v; delayed attempt %+v", committed, err, attempt)
	}

	row, _, err := reg.RefreshAtLeader(testwait.Context(t), claimant)
	if err != nil || slices.Contains(row.Topics, roleTopic) == winner || !slices.Contains(row.Topics, unrelated) {
		t.Fatalf("cleanup did not retain exactly the unfenced attempt's topic (fenced=%t): %+v, %v", winner, row, err)
	}
}
