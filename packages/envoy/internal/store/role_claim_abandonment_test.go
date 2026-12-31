package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type heldClaimGuardRead struct {
	bus.Requester
	application context.Context
	tries       context.Context
	held        atomic.Bool
	entered     chan context.Context
	release     chan struct{}
	returned    chan struct{}
}

func (r *heldClaimGuardRead) RequestWithContext(ctx context.Context, subject string, data []byte) (*natsgo.Msg, error) {
	answer, err := r.Requester.RequestWithContext(ctx, subject, data)
	if err != nil || !r.held.CompareAndSwap(false, true) {
		return answer, err
	}
	r.entered <- r.tries
	select {
	case <-r.release:
	case <-r.application.Done():
		err = r.application.Err()
	}
	close(r.returned)
	return answer, err
}

type claimBoundaryAnswer struct {
	claim RoleClaim
	err   error
}

func TestAClaimThatSendsNothingDoesNotAdoptACleanupGrant(t *testing.T) {
	t.Parallel()
	for _, boundary := range []string{"connection wait without callback", "abandoned guard before publish", "below send margin"} {
		t.Run(boundary, func(t *testing.T) {
			t.Parallel()
			for _, conditional := range []bool{false, true} {
				t.Run(fmt.Sprintf("conditional=%t", conditional), func(t *testing.T) {
					t.Parallel()
					for _, sameProcess := range []bool{false, true} {
						t.Run(fmt.Sprintf("same_process_winner=%t", sameProcess), func(t *testing.T) {
							t.Parallel()
							claimWithoutPublication(t, boundary, conditional, sameProcess)
						})
					}
				})
			}
		})
	}
}

func claimWithoutPublication(t *testing.T, boundary string, conditional, sameProcess bool) {
	t.Helper()
	const (
		role      = "no-publication"
		claimant  = "ses_no_publication"
		other     = "ses_no_publication_winner"
		seed      = "ses_no_publication_seed"
		machine   = "example-host"
		unrelated = "notifications.team.no-publication"
	)
	url := testnats.URL(t)
	writes := testnats.StartUnansweredRelayOn(t, url, "$KV."+bus.RoleClaimBucket+"."+role)
	defer writes.Restore()
	client := bustest.HeldClient(t, writes.URL(), bus.WithReconnectWait(10*time.Millisecond))
	reg, _ := coldRegistry(t, bustest.Fixture(client.Connection()))
	direct := testnats.Connect(t, url)
	t.Cleanup(direct.Close)
	outside, _ := coldRegistry(t, direct)
	fake := clocktest.New(time.Now().UTC())
	reg.now, reg.timers = fake.Now, shownFakeClock{Fake: fake}
	outside.now, outside.timers = fake.Now, shownFakeClock{Fake: fake}
	roleTopic := contracts.RoleTopicPrefix + role
	topics := []string{unrelated}
	if boundary == "below send margin" {
		topics = append(topics, roleTopic)
	}
	if _, err := reg.Upsert(Interest{SessionID: claimant, MachineID: machine, Dir: "/no-publication"}, topics); err != nil {
		t.Fatal(err)
	}
	registerBeforeClaim(t, outside, other, machine)
	var required uint64
	if boundary == "below send margin" {
		storeRoleClaim(t, outside.roles().Legacy(), role, RoleClaim{
			HolderSessionID: seed, ClientInstanceID: roleClaimSecondInstance,
			ClaimedAt: fake.Now().UnixMilli(), RenewedAt: fake.Now().UnixMilli(),
		})
		required = storedRoleClaim(t, outside, role).Revision
	}
	outerEnd := fake.Now().Add(time.Minute)
	if boundary == "below send margin" {
		outerEnd = fake.Now().Add(3 * time.Second)
	}
	caller, cancelCaller := reg.timerClock().WithDeadline(context.Background(), outerEnd)
	defer cancelCaller()
	entered := make(chan context.Context, 1)
	resume := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(resume) }) }
	defer release()
	var guard *heldClaimGuardRead
	if boundary == "abandoned guard before publish" {
		stream, subject := claimSubject(role)
		guard = &heldClaimGuardRead{
			Requester:   &claimGuardFixture{conn: direct, stream: stream, subject: subject},
			application: testwait.Context(t), entered: entered, release: resume, returned: make(chan struct{}),
		}
		reg.subjectGuard.Requests = guard
	}
	done := make(chan claimBoundaryAnswer, 1)
	joined := false
	defer func() {
		release()
		writes.Restore()
		if !joined {
			cancelCaller()
			fake.Set(outerEnd)
			testwait.ReceiveInCleanup(t, "the claim at the no-publication boundary", done)
		}
	}()
	go func() {
		req := RoleClaimRequest{
			SessionID: claimant, MachineID: machine, Role: role, ClientInstanceID: roleClaimInstance,
			Soft: true, Supersedable: []string{seed},
		}
		if conditional {
			req.IfClaimRevision = &required
		}
		req.BeforeTry = func(tries context.Context, _ RoleClaim) error {
			switch boundary {
			case "connection wait without callback":
				writes.Cut()
				testwait.Until(t, "the role connection to enter reconnection before the bounded write", func() (string, bool) {
					status := client.Connection().Status()
					return status.String(), status == natsgo.RECONNECTING
				})
				entered <- tries
			case "abandoned guard before publish":
				guard.tries = tries
			case "below send margin":
				entered <- tries
				select {
				case <-resume:
				case <-testwait.Context(t).Done():
					return errors.New("the submargin schedule was not released")
				}
				deadline, bounded := tries.Deadline()
				if !bounded {
					return errors.New("the submargin claim has no tries deadline")
				}
				testwait.Until(t, "the actual send deadline to be inside NoStreamMargin while the fake-clock caller remains live", func() (time.Duration, bool) {
					left := time.Until(deadline)
					return left, left < bus.NoStreamMargin/2
				})
				fake.Set(deadline.Add(-bus.NoStreamMargin / 4))
				if tries.Err() != nil {
					return fmt.Errorf("the submargin caller ended before send admission: %w", tries.Err())
				}
			}
			return nil
		}
		_, claim, err := reg.SetRoleWithPrevious(caller, req)
		done <- claimBoundaryAnswer{claim: claim, err: err}
	}()
	tries := testwait.Receive(t, "the claim before publication", entered)
	prelisted, _, err := outside.RefreshAtLeader(testwait.Context(t), claimant)
	if err != nil || !slices.Contains(prelisted.Topics, roleTopic) {
		t.Fatalf("the boundary precedes topic prelisting: %+v, %v", prelisted, err)
	}
	winnerSession := other
	if sameProcess {
		winnerSession = claimant
	}
	_, winner, err := outside.SetRoleWithPrevious(testwait.Context(t), RoleClaimRequest{
		SessionID: winnerSession, MachineID: machine, Role: role, ClientInstanceID: roleClaimInstance,
	})
	if err != nil || winner.GrantID == "" || winner.Revision <= required {
		t.Fatalf("store the independent cleanup grant: %+v, %v", winner, err)
	}
	if boundary == "below send margin" {
		release()
	} else {
		triesEnd, bounded := tries.Deadline()
		if !bounded {
			t.Fatal("the staged claim has no tries deadline")
		}
		fake.AwaitArmedAt(t, "the claim's tries deadline", triesEnd)
		fake.Set(triesEnd)
		if boundary == "connection wait without callback" {
			fake.AwaitArmedCountAt(t, "the detached cleanup window after the connection wait", outerEnd, 2)
			writes.Restore()
		}
	}
	answer := testwait.Receive(t, "the no-publication claim's answer", done)
	joined = true
	var held *ErrRoleHeld
	var mismatch *ErrRoleClaimRevisionMismatch
	if !errors.Is(answer.err, context.DeadlineExceeded) || errors.As(answer.err, &held) || errors.As(answer.err, &mismatch) || bus.IsCASConflict(answer.err) {
		t.Errorf("the claim sent no publication but answered %+v, %v; want its deadline failure, not another grant or holder conflict", answer.claim, answer.err)
	}
	if answer.claim.HolderSessionID != "" || answer.claim.GrantID != "" || answer.claim.Revision != 0 {
		t.Errorf("the claim that sent nothing returned the independent grant: %+v", answer.claim)
	}
	if guard != nil {
		release()
		testwait.Receive(t, "the abandoned real guard snapshot after the claim answered", guard.returned)
	}
	standing, err := outside.RoleClaimFromLeader(testwait.Context(t), role)
	if err != nil || standing.GrantID != winner.GrantID || standing.Revision != winner.Revision || standing.HolderSessionID != winnerSession {
		t.Errorf("the failed claim changed the independent grant: %+v, %v; want %+v", standing, err, winner)
	}
	if sent := writes.Sent(); sent != 0 {
		t.Errorf("the claim at %s published %d role writes, want none", boundary, sent)
	}
	row, _, err := outside.RefreshAtLeader(testwait.Context(t), claimant)
	if err != nil || row.MachineID != machine || row.Dir != "/no-publication" ||
		!slices.Contains(row.Topics, unrelated) || slices.Contains(row.Topics, roleTopic) != sameProcess {
		t.Errorf("the no-publication cleanup changed the wrong interests: %+v, %v; same-process winner %t", row, err, sameProcess)
	}
}
