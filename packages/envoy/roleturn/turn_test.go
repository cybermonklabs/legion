package roleturn

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

type turnStore struct{ js nats.JetStreamContext }

func (s turnStore) Last(ctx context.Context, subject string) (rolelease.MailboxCopy, error) {
	m, err := s.js.GetLastMsg(bus.Stream, subject, nats.Context(ctx))
	if errors.Is(err, nats.ErrMsgNotFound) {
		return rolelease.MailboxCopy{}, rolelease.ErrNotFound
	}
	if err != nil {
		return rolelease.MailboxCopy{}, err
	}
	return rolelease.MailboxCopy{Sequence: m.Sequence, StoredAt: m.Time, Subject: m.Subject, Body: m.Data}, nil
}

func (s turnStore) Publish(ctx context.Context, p rolelease.Publish) (rolelease.Published, error) {
	h := nats.Header(p.Headers.Map())
	if h == nil {
		h = make(nats.Header, 1)
	}
	if p.ExpectLastSubjectSequence != nil {
		h.Set(nats.ExpectedLastSubjSeqHdr, strconv.FormatUint(*p.ExpectLastSubjectSequence, 10))
	}
	a, err := s.js.PublishMsg(&nats.Msg{Subject: p.Subject, Header: h, Data: p.Body}, nats.Context(ctx))
	if err != nil {
		return rolelease.Published{}, err
	}
	return rolelease.Published{Sequence: a.Sequence, Duplicate: a.Duplicate}, nil
}

func turnFixture(t *testing.T) (Runner, turnStore) {
	t.Helper()
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = js.AddStream(&nats.StreamConfig{
		Name:     bus.Stream,
		Subjects: []string{"notifications.>"},
		Storage:  nats.MemoryStorage,
	}); err != nil {
		t.Fatal(err)
	}
	s := turnStore{js: js}
	return Runner{
		Mailbox:   s,
		Writer:    "listener-test",
		Duration:  time.Second,
		ReadLease: func(context.Context, string) (*rolelease.Lease, error) { return nil, nil },
	}, s
}

func TestLaterFenceRejectsEveryPayloadOfEarlierTurn(t *testing.T) {
	r, s := turnFixture(t)
	ctx := testwait.Context(t)
	turn, err := r.Acquire(ctx, "INFRA.controller")
	if err != nil {
		t.Fatal(err)
	}
	fence, err := rolelease.RoleTurnWrite(
		"notifications.envoy.kept.fence.INFRA.controller",
		rolelease.RoleTurn{Kind: rolelease.TurnFence, ActivationID: "11111111111111111111111111111111"},
		turn.Sequence,
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Publish(ctx, fence); err != nil {
		t.Fatal(err)
	}
	_, err = turn.Publish(ctx, rolelease.NewPublish(rolelease.WriteSendCopy, "notifications.agent.ses_target", "", nil, []byte("payload")))
	if !bus.IsCASConflict(err) {
		t.Fatalf("late payload error = %v, want a real CAS conflict", err)
	}
	last, err := s.Last(ctx, "notifications.agent.ses_target")
	if !errors.Is(err, rolelease.ErrNotFound) {
		t.Fatalf("late payload stored: %+v, %v", last, err)
	}
	if err := turn.Release(ctx); !bus.IsCASConflict(err) {
		t.Fatalf("stale release = %v, want CAS conflict", err)
	}
}

func TestTurnRereadsFenceBeforeLeaseAfterCASConflict(t *testing.T) {
	r, s := turnFixture(t)
	ctx := testwait.Context(t)
	reads := 0
	r.ReadLease = func(ctx context.Context, role string) (*rolelease.Lease, error) {
		reads++
		if reads == 1 {
			p, err := rolelease.RoleTurnWrite(FenceSubject(role), rolelease.RoleTurn{Kind: rolelease.TurnFence, ActivationID: "22222222222222222222222222222222"}, 0)
			if err != nil {
				return nil, err
			}
			_, err = s.Publish(ctx, p)
			return nil, err
		}
		return nil, nil
	}
	turn, err := r.Acquire(ctx, "controller")
	if err != nil {
		t.Fatal(err)
	}
	defer turn.Release(ctx)
	if reads != 2 || turn.Sequence != 2 {
		t.Fatalf("lease reads %d, turn %d; want fresh fence/lease read and turn 2", reads, turn.Sequence)
	}
	h := turn.Headers(native.Headers{{Name: native.HeaderNatsExpectedLastSubjectSequence, Value: "999"}})
	values := h.Map()
	if values[native.HeaderNatsExpectedLastSubjectSequence][0] != "2" ||
		values[native.HeaderNatsExpectedLastSubjectSequenceSubject][0] != "notifications.envoy.kept.fence.controller" {
		t.Fatalf("payload fence = %v", values)
	}
}

func TestTurnCancellationAndLeaseRefusalStoreNoPayload(t *testing.T) {
	r, s := turnFixture(t)
	ctx := testwait.Context(t)
	turn, err := r.Acquire(ctx, "controller")
	if err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := r.Acquire(cancelled, "controller"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled acquisition = %v", err)
	}
	if err := turn.Release(ctx); err != nil {
		t.Fatal(err)
	}
	r.ReadLease = func(context.Context, string) (*rolelease.Lease, error) {
		return &rolelease.Lease{Active: &rolelease.Active{}}, nil
	}
	if _, err := r.Acquire(ctx, "controller"); !errors.Is(err, ErrLeased) {
		t.Fatalf("active lease acquisition = %v", err)
	}
	last, err := s.Last(ctx, "notifications.envoy.kept.fence.controller")
	if err != nil || last.Sequence != 2 {
		t.Fatalf("refused turn appended: %+v, %v", last, err)
	}
	if _, err := r.Acquire(ctx, "bad.*"); err == nil {
		t.Fatal("wildcard role took a turn")
	}
}

type failingReleaseMailbox struct {
	Mailbox
	err error
}

func (m failingReleaseMailbox) Publish(ctx context.Context, p rolelease.Publish) (rolelease.Published, error) {
	if p.Kind == rolelease.WriteTurnRelease {
		return rolelease.Published{}, m.err
	}
	return m.Mailbox.Publish(ctx, p)
}

func TestRunSurfacesReleaseFailureAndIgnoresSupersededReleaseConflict(t *testing.T) {
	r, s := turnFixture(t)
	ctx := testwait.Context(t)

	sentinel := errors.New("transport drop on release")
	failing := r
	failing.Mailbox = failingReleaseMailbox{Mailbox: s, err: sentinel}
	err := failing.Run(ctx, "INFRA.release-err", func(context.Context, *Turn) error { return nil })
	if !errors.Is(err, ErrReleaseFailed) || !errors.Is(err, sentinel) {
		t.Fatalf("Run release error = %v, want ErrReleaseFailed wrapping %v", err, sentinel)
	}

	err = r.Run(ctx, "INFRA.release-cas", func(stepCtx context.Context, turn *Turn) error {
		fence, fenceErr := rolelease.RoleTurnWrite(
			FenceSubject("INFRA.release-cas"),
			rolelease.RoleTurn{Kind: rolelease.TurnFence, ActivationID: "33333333333333333333333333333333"},
			turn.Sequence,
		)
		if fenceErr != nil {
			return fenceErr
		}
		_, fenceErr = s.Publish(stepCtx, fence)
		return fenceErr
	})
	if err != nil {
		t.Fatalf("Run after superseded release CAS = %v, want nil", err)
	}
}
