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
		ReadLease: absentLease,
	}, s
}

func leaseKey(t *testing.T, role string) string {
	t.Helper()
	key, err := rolelease.LeaseKey(3, role)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func absentLease(_ context.Context, role string) (rolelease.LeaseRead, error) {
	key, err := rolelease.LeaseKey(3, role)
	if err != nil {
		return rolelease.LeaseRead{}, err
	}
	return rolelease.LeaseRead{Key: key, Absent: true, UpTo: 9}, nil
}

func storedLease(t *testing.T, lease rolelease.Lease) rolelease.LeaseRead {
	t.Helper()
	key := leaseKey(t, lease.Role)
	value, err := rolelease.EncodeLease(lease)
	if err != nil {
		t.Fatal(err)
	}
	return rolelease.LeaseRead{Key: key, Found: true, Entry: rolelease.Entry{Key: key, Value: value, Revision: 9}}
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
	r.ReadLease = func(ctx context.Context, role string) (rolelease.LeaseRead, error) {
		reads++
		if reads == 1 {
			p, err := rolelease.RoleTurnWrite(FenceSubject(role), rolelease.RoleTurn{Kind: rolelease.TurnFence, ActivationID: "22222222222222222222222222222222"}, 0)
			if err != nil {
				return rolelease.LeaseRead{}, err
			}
			if _, err = s.Publish(ctx, p); err != nil {
				return rolelease.LeaseRead{}, err
			}
		}
		return absentLease(ctx, role)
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
	active := storedLease(t, rolelease.Lease{Generation: 3, Role: "controller", Active: &rolelease.Active{
		Pair: rolelease.Pair{Generation: 3}, Side: rolelease.SideListener,
	}})
	r.ReadLease = func(context.Context, string) (rolelease.LeaseRead, error) { return active, nil }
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

func TestTurnTakesOnlyAConfirmedAbsenceOfItsOwnRolesLease(t *testing.T) {
	r, s := turnFixture(t)
	ctx := testwait.Context(t)
	const role = "controller"
	key := leaseKey(t, role)
	var undecodable *rolelease.DecodeError
	is := func(want error) func(error) bool {
		return func(err error) bool { return errors.Is(err, want) }
	}
	decode := func(err error) bool { return errors.As(err, &undecodable) }
	for _, row := range []struct {
		name    string
		read    rolelease.LeaseRead
		refused func(error) bool
	}{
		{"no read at all", rolelease.LeaseRead{}, decode},
		{"an unconfirmed absence", rolelease.LeaseRead{Key: key, UpTo: 9}, is(rolelease.ErrAbsenceUnconfirmed)},
		{"an unreadable lease", rolelease.LeaseRead{Key: key, Unreadable: true}, is(rolelease.ErrUnreadableSubject)},
		{"a lease that does not decode", rolelease.LeaseRead{Key: key, Found: true, Entry: rolelease.Entry{Key: key, Value: []byte("{}"), Revision: 9}}, decode},
		{"another role's absence", rolelease.LeaseRead{Key: leaseKey(t, "INFRA.controller"), Absent: true, UpTo: 9}, func(err error) bool {
			return err != nil && !errors.Is(err, ErrLeased) && !errors.Is(err, context.DeadlineExceeded)
		}},
		{"an activating lease", storedLease(t, rolelease.Lease{Generation: 3, Role: role, Activating: &rolelease.Activating{
			ActivationID: "55555555555555555555555555555555", Deadline: rolelease.RecordTime(time.Now().UTC().Add(time.Minute)),
			Mover: rolelease.MoverOperator, Phase: rolelease.PhasePrepared,
		}}), is(ErrLeased)},
	} {
		r.ReadLease = func(context.Context, string) (rolelease.LeaseRead, error) { return row.read, nil }
		if turn, err := r.Acquire(ctx, role); turn != nil || !row.refused(err) {
			t.Errorf("acquisition over %s = %+v, %v", row.name, turn, err)
		}
		if last, err := s.Last(ctx, FenceSubject(role)); !errors.Is(err, rolelease.ErrNotFound) {
			t.Fatalf("acquisition over %s wrote the fence: %+v, %v", row.name, last, err)
		}
	}

	r.ReadLease = func(context.Context, string) (rolelease.LeaseRead, error) {
		return rolelease.LeaseRead{Key: key, Found: true, Entry: rolelease.Entry{Key: key, Deleted: true, Revision: 9}}, nil
	}
	turn, err := r.Acquire(ctx, role)
	if err != nil {
		t.Fatalf("acquisition over a deleted lease = %v", err)
	}
	mark, err := rolelease.RoleTurnWrite(FenceSubject(role), rolelease.RoleTurn{Kind: rolelease.TurnCommit, ActivationID: "66666666666666666666666666666666"}, turn.Sequence)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Publish(ctx, mark); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Acquire(ctx, role); !errors.Is(err, ErrLeased) {
		t.Fatalf("acquisition over a commit mark whose lease is gone = %v, want ErrLeased", err)
	}
}

func TestTurnBeforeAnyGenerationNeedsAWholeEmptyListing(t *testing.T) {
	r, s := turnFixture(t)
	ctx := testwait.Context(t)
	const role = "controller"
	r.ReadLease = func(context.Context, string) (rolelease.LeaseRead, error) { return rolelease.LeaseRead{}, ErrNoStamp }
	if _, err := r.Acquire(ctx, role); !errors.Is(err, ErrNoStamp) {
		t.Fatalf("a turn with no listing to read = %v, want ErrNoStamp", err)
	}
	filters := rolelease.BeforeStampFilters(role)
	empty := rolelease.Listing{Filters: filters, LastSequence: 7, Tail: 7}
	for _, row := range []struct {
		name  string
		first rolelease.Listing
	}{
		{"one that ends before the leader's tail", rolelease.Listing{Filters: filters, LastSequence: 6, Tail: 7}},
		{"one that was not asked for the leases", rolelease.Listing{Filters: filters[:1], LastSequence: 7, Tail: 7}},
		{"one that holds a stamp written since", rolelease.Listing{Filters: filters, LastSequence: 7, Tail: 7, Entries: []rolelease.Entry{{Key: rolelease.StampKey}}}},
	} {
		fence, err := s.Last(ctx, FenceSubject(role))
		if err != nil && !errors.Is(err, rolelease.ErrNotFound) {
			t.Fatal(err)
		}
		listed := 0
		r.ListBeforeStamp = func(context.Context, string) (rolelease.Listing, error) {
			if listed++; listed > 1 {
				return empty, nil
			}
			return row.first, nil
		}
		turn, err := r.Acquire(ctx, role)
		if err != nil || listed != 2 || turn.Sequence <= fence.Sequence {
			t.Fatalf("a turn over %s = %+v after %d listings, %v; want it refused once and admitted over the whole empty one", row.name, turn, listed, err)
		}
		if err := turn.Release(ctx); err != nil {
			t.Fatal(err)
		}
	}
	key := leaseKey(t, role)
	r.ListBeforeStamp = func(context.Context, string) (rolelease.Listing, error) {
		return rolelease.Listing{Filters: filters, LastSequence: 7, Tail: 7, Entries: []rolelease.Entry{{Key: key, Deleted: true}}}, nil
	}
	if turn, err := r.Acquire(ctx, role); turn != nil || !errors.Is(err, ErrNoStamp) {
		t.Fatalf("a turn over a lease that outlived its stamp = %+v, %v; want ErrNoStamp", turn, err)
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
