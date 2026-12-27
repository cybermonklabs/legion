package rolelease_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

type recordRead func(ctx context.Context, b rolelease.Bucket, generation uint64, role string) (rolelease.RoleRecord, error)

func publicAnswerRead(ctx context.Context, b rolelease.Bucket, generation uint64, role string) (rolelease.RoleRecord, error) {
	record, err := rolelease.ReadRoleRecord(ctx, b, generation, role)
	if err == nil && (record.State == rolelease.RecordPrepared || record.State == rolelease.RecordQuiesced) {
		record = rolelease.RoleRecord{Key: record.Key, State: rolelease.RecordAbsent}
	}
	return record, err
}

func putLease(t testing.TB, b *leasetest.Bucket, lease rolelease.Lease) uint64 {
	t.Helper()
	key, err := lease.Key()
	if err != nil {
		t.Fatal(err)
	}
	value, err := rolelease.EncodeLease(lease)
	if err != nil {
		t.Fatal(err)
	}
	return b.Put(key, value)
}

func prepared(id string, mover rolelease.Mover, deadline time.Time) *rolelease.Activating {
	return &rolelease.Activating{ActivationID: id, Deadline: rolelease.RecordTime(deadline), Mover: mover, Phase: rolelease.PhasePrepared}
}

func quiesced(id string, mover rolelease.Mover, deadline time.Time, evidence rolelease.Quiesced) *rolelease.Activating {
	a := prepared(id, mover, deadline)
	a.Phase, a.Quiesced = rolelease.PhaseQuiesced, &evidence
	return a
}

func vacantActive(generation uint64) *rolelease.Active {
	return &rolelease.Active{Pair: leasetest.Pair(generation, 0), Side: rolelease.SideListener, LegacyConservative: true, Projects: map[string]rolelease.ProjectState{}}
}

func TestActivationAwareRoleRecordReadPreservesPublicCompatibility(t *testing.T) {
	ctx := context.Background()
	const generation = 3
	key, err := rolelease.LeaseKey(generation, recRole)
	if err != nil {
		t.Fatal(err)
	}
	deadline := recAt(30 * time.Second)
	wantState := func(read recordRead, b *leasetest.Bucket, want rolelease.RecordState, revision uint64) (rolelease.RoleRecord, error) {
		record, err := read(ctx, b, generation, recRole)
		switch {
		case err != nil:
			return record, fmt.Errorf("the read answers %v, want state %s", err, want)
		case record.State != want || record.Key != key || record.Revision != revision:
			return record, fmt.Errorf("the read gives state %q, key %q at revision %d; want %q, %q at %d", record.State, record.Key, record.Revision, want, key, revision)
		}
		return record, nil
	}
	noLease := func(record rolelease.RoleRecord) error {
		answer, active := record.Public()
		if answer != rolelease.PublicNoLease || active != nil || record.Authority() != nil {
			return fmt.Errorf("a %s record answers %q with lease %v and authority %v; want no_lease with no lease and no authority", record.State, answer, active, record.Authority())
		}
		return nil
	}

	rows := []recRow[recordRead]{
		{"absent", func(read recordRead) error {
			record, err := wantState(read, leasetest.NewBucket(rolelease.LeaseBucket, nil), rolelease.RecordAbsent, 0)
			if err != nil {
				return err
			}
			return noLease(record)
		}},
		{"unconfirmed-not-found", func(read recordRead) error {
			b := leasetest.NewBucket(rolelease.LeaseBucket, nil)
			revision := putLease(t, b, rolelease.Lease{Generation: generation, Role: recRole, Active: vacantActive(generation)})
			b.NotFoundOnce(key)
			if record, err := read(ctx, b, generation, recRole); !errors.Is(err, rolelease.ErrAbsenceUnconfirmed) {
				return fmt.Errorf("one not-found answer for a live key reads as %+v, %v; want ErrAbsenceUnconfirmed", record, err)
			}
			_, err := wantState(read, b, rolelease.RecordActive, revision)
			return err
		}},
		{"aborted-activation", func(read recordRead) error {
			b := leasetest.NewBucket(rolelease.LeaseBucket, nil)
			revision := putLease(t, b, rolelease.Lease{Generation: generation, Role: recRole, Activating: prepared(recActivation, rolelease.MoverFirstUse, deadline)})
			if _, err := b.Apply(ctx, rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteMoveAbort}, rolelease.DeleteOp(key, revision))); err != nil {
				return err
			}
			record, err := wantState(read, b, rolelease.RecordAbsent, 0)
			if err != nil {
				return err
			}
			return noLease(record)
		}},
		{"activating", func(read recordRead) error {
			for _, activating := range []*rolelease.Activating{
				prepared(recActivation, rolelease.MoverFirstUse, deadline),
				quiesced(recActivation, rolelease.MoverOperator, deadline, drainEvidence()),
			} {
				b := leasetest.NewBucket(rolelease.LeaseBucket, nil)
				b.Skip(40)
				revision := putLease(t, b, rolelease.Lease{Generation: generation, Role: recRole, Activating: activating})
				want := rolelease.RecordPrepared
				if activating.Phase == rolelease.PhaseQuiesced {
					want = rolelease.RecordQuiesced
				}
				record, err := wantState(read, b, want, revision)
				if err != nil {
					return fmt.Errorf("compatibility: the internal read must keep %s apart from the public no_lease: %w", activating.Phase, err)
				}
				if record.Lease.Activating == nil || record.Lease.Activating.ActivationID != recActivation {
					return fmt.Errorf("the %s record holds %+v, not its Activating value", want, record.Lease)
				}
				if err := noLease(record); err != nil {
					return err
				}
				if record.Mutation() != rolelease.MutationUnavailable {
					return fmt.Errorf("a %s record gates a new mutation as %q, want unavailable", want, record.Mutation())
				}
			}
			return nil
		}},
		{"active", func(read recordRead) error {
			b := leasetest.NewBucket(rolelease.LeaseBucket, nil)
			active := vacantActive(generation)
			active.Pair = leasetest.Pair(generation, 4)
			revision := putLease(t, b, rolelease.Lease{Generation: generation, Role: recRole, Active: active})
			record, err := wantState(read, b, rolelease.RecordActive, revision)
			if err != nil {
				return err
			}
			answer, public := record.Public()
			if answer != rolelease.PublicLeased || public == nil || public.Pair != leasetest.Pair(generation, 4) {
				return fmt.Errorf("an Active record answers %q with %+v, want leased with pair %+v", answer, public, leasetest.Pair(generation, 4))
			}
			if authority := record.Authority(); authority == nil || authority.Pair != public.Pair || record.Mutation() != rolelease.MutationLeased {
				return fmt.Errorf("an Active record grants %+v and gates mutation as %q", authority, record.Mutation())
			}
			return nil
		}},
		{"undecided", func(read recordRead) error {
			mark := &rolelease.Undecided{StreamID: recStream, Sequence: 88}
			for _, active := range []*rolelease.Active{nil, vacantActive(generation)} {
				b := leasetest.NewBucket(rolelease.LeaseBucket, nil)
				b.Skip(40)
				revision := putLease(t, b, rolelease.Lease{Generation: generation, Role: recRole, Active: active, Undecided: mark})
				want := rolelease.RecordUndecided
				if active != nil {
					want = rolelease.RecordActive
				}
				record, err := wantState(read, b, want, revision)
				if err != nil {
					return err
				}
				if answer, public := record.Public(); answer != rolelease.PublicUnavailable || public != nil {
					return fmt.Errorf("a marked %s record answers %q with lease %v; want unavailable with none", record.State, answer, public)
				}
				if gate := record.Mutation(); gate != rolelease.MutationUnavailable {
					return fmt.Errorf("a marked %s record gates a new mutation as %q, want unavailable", record.State, gate)
				}
				if authority := record.Authority(); (authority != nil) != (active != nil) {
					return fmt.Errorf("a marked %s record grants the authority %+v", record.State, authority)
				}
				if record.Commits(recActivation) {
					return errors.New("a mark commits an activation")
				}
			}
			return nil
		}},
		{"decode-failure", func(read recordRead) error {
			b := leasetest.NewBucket(rolelease.LeaseBucket, nil)
			b.Put(key, []byte(`{"generation":3,"role":"INFRA.reviewer","activating":{"activation_id":"`+recActivation+`"}}`))
			record, err := read(ctx, b, generation, recRole)
			if err := recDecodeError(err, rolelease.KindLease); err != nil {
				return fmt.Errorf("a malformed lease value: %w", err)
			}
			if answer, active := record.Public(); answer == rolelease.PublicNoLease || active != nil || record.Authority() != nil || record.State != "" {
				return fmt.Errorf("a malformed lease value reads as state %q, public %q with %v and authority %v; want no record and no answer", record.State, answer, active, record.Authority())
			}
			return nil
		}},
		{"unreadable-subject", func(read recordRead) error {
			b := leasetest.NewBucket(rolelease.LeaseBucket, nil)
			b.Unreadable(key, true)
			if record, err := read(ctx, b, generation, recRole); !errors.Is(err, rolelease.ErrUnreadableSubject) || record.State != "" {
				return fmt.Errorf("an unreadable subject reads as %+v, %v; want ErrUnreadableSubject and no record", record, err)
			}
			return nil
		}},
	}
	faults := []recFault[recordRead]{
		{"substitute-the-public-answer-for-the-record", "activating", publicAnswerRead},
		{"take-a-marked-lease-for-an-open-one", "undecided", func(ctx context.Context, b rolelease.Bucket, generation uint64, role string) (rolelease.RoleRecord, error) {
			record, err := rolelease.ReadRoleRecord(ctx, b, generation, role)
			if record.Lease.Active != nil {
				record.Lease.Undecided = nil
			}
			return record, err
		}},
		{"take-a-bare-mark-for-no-lease", "undecided", func(ctx context.Context, b rolelease.Bucket, generation uint64, role string) (rolelease.RoleRecord, error) {
			record, err := rolelease.ReadRoleRecord(ctx, b, generation, role)
			if record.State == rolelease.RecordUndecided {
				record.State, record.Lease = rolelease.RecordAbsent, rolelease.Lease{}
			}
			return record, err
		}},
		{"count-a-bare-mark-as-a-lease", "undecided", func(ctx context.Context, b rolelease.Bucket, generation uint64, role string) (rolelease.RoleRecord, error) {
			record, err := rolelease.ReadRoleRecord(ctx, b, generation, role)
			if record.State == rolelease.RecordUndecided {
				record.State, record.Lease.Active = rolelease.RecordActive, vacantActive(generation)
			}
			return record, err
		}},
	}
	recRunRows(t, recordRead(rolelease.ReadRoleRecord), rows, faults)
}
