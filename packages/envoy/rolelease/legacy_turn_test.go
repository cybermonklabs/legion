package rolelease_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/rolelease/leasetest"
)

type endingTurn func(rolelease.EndingRead, time.Time) rolelease.TurnDecision

func (decide endingTurn) with(change func(in *rolelease.EndingRead, now *time.Time)) endingTurn {
	return func(in rolelease.EndingRead, now time.Time) rolelease.TurnDecision {
		in.Fence.Messages, in.Leases.Entries = slices.Clone(in.Fence.Messages), slices.Clone(in.Leases.Entries)
		change(&in, &now)
		return decide(in, now)
	}
}

func fenceOf(turns ...rolelease.RoleTurn) rolelease.FenceLog {
	log := rolelease.FenceLog{Read: true, Role: recRole, Subject: classFenceSubject, StreamID: recOtherStream}
	for n, turn := range turns {
		log.Messages = append(log.Messages, rolelease.StoredTurn{RoleTurn: turn, Sequence: 40 + uint64(n), StoredAt: recNow})
	}
	return log
}

func heldLeases(t testing.TB, leases ...rolelease.Lease) rolelease.Listing {
	t.Helper()
	b := leasetest.NewBucket(rolelease.LeaseBucket, nil)
	b.Skip(60)
	for _, lease := range leases {
		putLease(t, b, lease)
	}
	listing, err := b.List(context.Background(), rolelease.EndingFilters(recRole)...)
	if err != nil {
		t.Fatal(err)
	}
	return listing
}

func TestAClosedRoleStillEndsItsKeptMessages(t *testing.T) {
	mark := &rolelease.Undecided{StreamID: recStream, Sequence: 88}
	active := func(generation uint64, undecided *rolelease.Undecided) rolelease.Lease {
		return rolelease.Lease{Generation: generation, Role: recRole, Active: vacantActive(generation), Undecided: undecided}
	}
	bare := func(generation uint64) rolelease.Lease {
		return rolelease.Lease{Generation: generation, Role: recRole, Undecided: mark}
	}
	guard := rolelease.Lease{Generation: 5, Role: recRole, Activating: &rolelease.Activating{
		ActivationID: recOtherMove, Phase: rolelease.PhaseGuard, GuardedAt: rolelease.RecordTime(recNow), Recovery: &rolelease.RecoveryRef{Generation: 5, RecoveryID: "advance-5"},
	}}
	moving := func(generation uint64) rolelease.Lease {
		return rolelease.Lease{Generation: generation, Role: recRole, Activating: new(s3ListenerFree(recActivation, 7))}
	}
	unknown := rolelease.RoleTurn{Kind: rolelease.TurnUnknown, Generation: 5}
	commit := rolelease.RoleTurn{Kind: rolelease.TurnCommit, Generation: 5}
	fence := rolelease.FenceTurn(rolelease.FenceRecovery, recOtherMove)
	take := rolelease.RoleTurn{Kind: rolelease.TurnTake, Writer: "listener-a", Duration: 2 * time.Second}
	release := func(sequence uint64) rolelease.RoleTurn {
		return rolelease.RoleTurn{Kind: rolelease.TurnRelease, Writer: "listener-a", Releases: sequence}
	}

	noKey := confirmedAbsent(rolelease.RebuiltClosedKey, 40)
	keyStands := rolelease.OldPathRead{Closing: closingAt(t, 5, 50), Stamp: stampAt(t, servingAt(4), 30, 51)}
	stampMoves := rolelease.OldPathRead{Closing: noKey, Stamp: stampAt(t, movingAt(5), 45, 51)}
	open := rolelease.OldPathRead{Closing: noKey, Stamp: stampAt(t, servingAt(5), 45, 51)}

	windowRuns, windowPassed, beforeLast, lastHour := recNow.Add(time.Hour), recNow.Add(3*time.Hour), recNow.Add(71*time.Hour-time.Second), recNow.Add(71*time.Hour)
	reading := func(path rolelease.OldPathRead, log rolelease.FenceLog, leases ...rolelease.Lease) rolelease.EndingRead {
		return rolelease.EndingRead{
			Path: path, Fence: log, Leases: heldLeases(t, leases...), Age: 72 * time.Hour,
			Kept: rolelease.StoredCopy{StreamID: recOtherStream, Sequence: 30, StoredAt: recNow, KeepUntil: windowPassed},
			Lane: rolelease.LaneCursor{StreamID: recOtherStream, Passed: 29},
		}
	}
	type at struct {
		now    time.Time
		admits bool
	}
	expect := func(decide endingTurn, name string, in rolelease.EndingRead, times ...at) error {
		var errs []error
		for _, c := range times {
			want := rolelease.TurnDecision{}
			if c.admits {
				want = rolelease.TurnDecision{Admit: true, ExpectLastSequence: in.Fence.Last().Sequence}
			}
			got := decide(in, c.now)
			errs = append(errs, s3Expect(got == want, "%s: %s after the message was kept the turn is %+v, want %+v", name, c.now.Sub(recNow), got, want))
		}
		return errors.Join(errs...)
	}
	windowAlone := []at{{windowRuns, false}, {windowPassed, true}, {lastHour, true}}
	lastAlone := []at{{windowPassed, false}, {beforeLast, false}, {lastHour, true}}
	never := []at{{windowPassed, false}, {lastHour, false}}

	rows := []recRow[endingTurn]{
		{"a-role-that-nothing-marks", func(decide endingTurn) error {
			handed, claimed := reading(keyStands, fenceOf()), reading(keyStands, fenceOf())
			handed.Lane.Passed, claimed.Lane.Claimed = 30, true
			return errors.Join(
				expect(decide, "the key stands", reading(keyStands, fenceOf()), windowAlone...),
				expect(decide, "the stamp moves", reading(stampMoves, fenceOf(take, release(40))), windowAlone...),
				expect(decide, "its lane passed it", handed, never...),
				expect(decide, "a claim of its lane is in flight", claimed, never...),
				expect(decide, "the path is open", reading(open, fenceOf()), never...),
			)
		}},
		{"a-lease-or-a-commit-mark", func(decide endingTurn) error {
			return errors.Join(
				expect(decide, "an Active lease", reading(keyStands, fenceOf(), active(4, nil)), never...),
				expect(decide, "an Active lease that is undecided", reading(keyStands, fenceOf(), active(4, mark)), never...),
				expect(decide, "an Active lease that is undecided, on the open path", reading(open, fenceOf(), active(5, mark)), never...),
				expect(decide, "a commit mark is last", reading(stampMoves, fenceOf(commit)), never...),
				expect(decide, "a commit mark below the recovery's fence", reading(stampMoves, fenceOf(commit, fence), guard), never...),
			)
		}},
		{"a-role-that-nobody-can-decide", func(decide endingTurn) error {
			return errors.Join(
				expect(decide, "an unknown mark is last", reading(keyStands, fenceOf(unknown)), lastAlone...),
				expect(decide, "an unknown mark below the recovery's fence, beside its guard", reading(stampMoves, fenceOf(unknown, fence), guard), lastAlone...),
				expect(decide, "an unknown mark below another message's last-hour turn", reading(keyStands, fenceOf(unknown, take, release(41))), lastAlone...),
				expect(decide, "a bare undecided mark on the closed path", reading(stampMoves, fenceOf(), bare(5)), lastAlone...),
				expect(decide, "a bare undecided mark on the open path, its unknown mark aged out", reading(open, fenceOf(), bare(5)), lastAlone...),
			)
		}},
		{"each-generation-while-the-stamp-moves", func(decide endingTurn) error {
			return errors.Join(
				expect(decide, "an Active lease in the generation before", reading(stampMoves, fenceOf(), active(4, nil)), never...),
				expect(decide, "a bare undecided mark in the generation before", reading(stampMoves, fenceOf(), bare(4)), lastAlone...),
				expect(decide, "an Activating value in the generation before", reading(stampMoves, fenceOf(), moving(4)), windowAlone...),
				expect(decide, "a serving stamp, and a lease that its generation left behind", reading(keyStands, fenceOf(), active(3, nil)), windowAlone...),
			)
		}},
		{"an-ended-mark", func(decide endingTurn) error {
			return errors.Join(
				expect(decide, "a second recovery after the release", reading(stampMoves, fenceOf(unknown, release(40), fence), guard), windowAlone...),
				expect(decide, "the release of another message", reading(stampMoves, fenceOf(unknown, take, release(41), fence), guard), lastAlone...),
				expect(decide, "the second recovery's own mark", reading(stampMoves, fenceOf(unknown, release(40), unknown)), lastAlone...),
			)
		}},
		{"an-activating-value", func(decide endingTurn) error {
			return errors.Join(
				expect(decide, "a recovery's guard", reading(stampMoves, fenceOf(fence), guard), windowAlone...),
				expect(decide, "a backup's move", reading(keyStands, fenceOf(), moving(4)), windowAlone...),
				expect(decide, "a move on the open path", reading(open, fenceOf(unknown), moving(5)), never...),
			)
		}},
		{"evidence-that-shows-nothing", func(decide endingTurn) error {
			var errs []error
			for name, change := range map[string]func(in *rolelease.EndingRead){
				"an unread fence subject":              func(in *rolelease.EndingRead) { in.Fence.Read = false },
				"another role's fence subject":         func(in *rolelease.EndingRead) { in.Fence.Subject = "notifications.envoy.kept.fence.INFRA.tester" },
				"a listing behind the tail":            func(in *rolelease.EndingRead) { in.Leases.Tail++ },
				"a listing that no lease was asked of": func(in *rolelease.EndingRead) { in.Leases.Filters = []string{rolelease.StampKey} },
				"a listing from before the key": func(in *rolelease.EndingRead) {
					in.Path.Closing = closingAt(t, 5, 70)
					in.Path.Stamp.Entry.UpTo = 71
				},
				"a lease that does not decode": func(in *rolelease.EndingRead) {
					in.Leases.Entries = []rolelease.Entry{{Key: "lease.4." + recRole, Value: []byte("{}"), Revision: 12}}
				},
				"a message of another stream":  func(in *rolelease.EndingRead) { in.Kept.StreamID = recStream },
				"a cursor of another stream":   func(in *rolelease.EndingRead) { in.Lane.StreamID = recStream },
				"a message with no window end": func(in *rolelease.EndingRead) { in.Kept.KeepUntil = time.Time{} },
				"a stream with no age":         func(in *rolelease.EndingRead) { in.Age = 0 },
			} {
				in := reading(keyStands, fenceOf())
				change(&in)
				errs = append(errs, expect(decide, name, in, never...))
			}
			live := fenceOf(take)
			live.Messages[0].StoredAt = lastHour.Add(-time.Second)
			return errors.Join(append(errs, expect(decide, "a live turn", reading(keyStands, live), at{lastHour, false}, at{lastHour.Add(time.Second), true}))...)
		}},
	}

	real := endingTurn(rolelease.DecideEndingTurn)
	edits := func(change func(lease *rolelease.Lease) bool) func(in *rolelease.EndingRead, now *time.Time) {
		return func(in *rolelease.EndingRead, _ *time.Time) {
			in.Leases.Entries = slices.DeleteFunc(in.Leases.Entries, func(e rolelease.Entry) bool {
				lease, err := rolelease.DecodeLease(e.Key, e.Value)
				return err == nil && !change(&lease)
			})
			for n, e := range in.Leases.Entries {
				if lease, err := rolelease.DecodeLease(e.Key, e.Value); err == nil && change(&lease) {
					in.Leases.Entries[n].Value, _ = rolelease.EncodeLease(lease)
				}
			}
		}
	}
	without := func(drop func(m rolelease.StoredTurn) bool) func(in *rolelease.EndingRead, now *time.Time) {
		return func(in *rolelease.EndingRead, _ *time.Time) {
			in.Fence.Messages = slices.DeleteFunc(in.Fence.Messages, drop)
		}
	}
	refuses := func(over func(lease rolelease.Lease) bool) endingTurn {
		return func(in rolelease.EndingRead, now time.Time) rolelease.TurnDecision {
			for _, e := range in.Leases.Entries {
				if lease, err := rolelease.DecodeLease(e.Key, e.Value); err == nil && over(lease) {
					return rolelease.TurnDecision{}
				}
			}
			return rolelease.DecideEndingTurn(in, now)
		}
	}
	recRunRows(t, real, rows, []recFault[endingTurn]{
		{"end-a-message-whose-window-runs", "a-role-that-nothing-marks", real.with(func(in *rolelease.EndingRead, _ *time.Time) { in.Kept.KeepUntil = in.Kept.StoredAt })},
		{"end-a-message-that-was-handed-over", "a-role-that-nothing-marks", real.with(func(in *rolelease.EndingRead, _ *time.Time) { in.Lane.Passed, in.Lane.Claimed = 0, false })},
		{"admit-the-last-hour-turn-over-an-undecided-lease", "a-lease-or-a-commit-mark", real.with(edits(func(lease *rolelease.Lease) bool {
			if lease.Undecided != nil {
				lease.Active = nil
			}
			return true
		}))},
		{"take-the-last-hour-turn-over-an-active-lease", "a-lease-or-a-commit-mark", real.with(edits(func(lease *rolelease.Lease) bool { return lease.Active == nil }))},
		{"go-by-the-last-message-alone", "a-role-that-nobody-can-decide", real.with(func(in *rolelease.EndingRead, _ *time.Time) {
			if n := len(in.Fence.Messages); n > 0 {
				in.Fence.Messages = in.Fence.Messages[n-1:]
			}
		})},
		{"give-the-window-passed-turn-to-an-unknown-mark", "a-role-that-nobody-can-decide", real.with(without(func(m rolelease.StoredTurn) bool { return m.Kind == rolelease.TurnUnknown }))},
		{"refuse-both-turns-beside-a-guard", "a-role-that-nobody-can-decide", refuses(func(lease rolelease.Lease) bool { return lease.Activating != nil })},
		{"count-an-undecided-record-as-a-lease", "a-role-that-nobody-can-decide", refuses(func(lease rolelease.Lease) bool { return lease.Undecided != nil })},
		{"read-the-stamps-generation-alone", "each-generation-while-the-stamp-moves", real.with(func(in *rolelease.EndingRead, _ *time.Time) {
			prefix := fmt.Sprintf("lease.%d.", rolelease.DecideOldPath(in.Path).Generation)
			in.Leases.Entries = slices.DeleteFunc(in.Leases.Entries, func(e rolelease.Entry) bool { return e.Key != prefix+recRole })
		})},
		{"let-a-mark-outlast-its-release", "an-ended-mark", real.with(without(func(m rolelease.StoredTurn) bool { return m.Kind == rolelease.TurnRelease }))},
		{"let-any-release-end-the-mark", "an-ended-mark", real.with(func(in *rolelease.EndingRead, _ *time.Time) {
			for n, m := range in.Fence.Messages {
				if m.Kind == rolelease.TurnRelease {
					in.Fence.Messages[n].Releases = in.Fence.Messages[0].Sequence
				}
			}
		})},
		{"stop-at-a-backups-activating-value", "an-activating-value", refuses(func(lease rolelease.Lease) bool {
			return lease.Activating != nil && lease.Activating.Phase != rolelease.PhaseGuard
		})},
		{"take-a-listing-from-before-the-key", "evidence-that-shows-nothing", real.with(func(in *rolelease.EndingRead, _ *time.Time) { in.Leases.LastSequence, in.Leases.Tail = 1000, 1000 })},
		{"take-an-unread-fence-for-an-empty-one", "evidence-that-shows-nothing", real.with(func(in *rolelease.EndingRead, _ *time.Time) { in.Fence.Read = true })},
	})
}

func undecidedRecord(active bool) rolelease.RoleRecord {
	record := rolelease.RoleRecord{State: rolelease.RecordUndecided, Revision: 9, Lease: rolelease.Lease{Generation: 3, Role: recRole, Undecided: &rolelease.Undecided{StreamID: recStream, Sequence: 88}}}
	if active {
		record.State, record.Lease.Active = rolelease.RecordActive, vacantActive(3)
	}
	var err error
	if record.Key, err = record.Lease.Key(); err != nil {
		panic(err)
	}
	return record
}

func TestAnUndecidedRoleTakesNoLegacyAction(t *testing.T) {
	type admit func(route rolelease.LegacyRoute) (rolelease.Batch, error)
	route := func(active bool) rolelease.LegacyRoute {
		record := undecidedRecord(active)
		value, err := rolelease.EncodeLease(record.Lease)
		if err != nil {
			t.Fatal(err)
		}
		return rolelease.LegacyRoute{Lease: readOf(rolelease.Entry{Key: record.Key, Value: value, Revision: record.Revision})}
	}
	real := admit(func(route rolelease.LegacyRoute) (rolelease.Batch, error) {
		_, batch, err := rolelease.AdmitLegacyAction(s3Key(1), s3Legacy("pub-1", rolelease.ActionKeep), route, nil)
		return batch, err
	})
	refused := func(admit admit, active bool) error {
		batch, err := admit(route(active))
		return s2Expect(errors.Is(err, rolelease.ErrConflictingPreparation) && len(batch.Ops) == 0, "an admission writes %d keys and answers %v, want ErrConflictingPreparation", len(batch.Ops), err)
	}
	recRunRows(t, real, []recRow[admit]{
		{"a-bare-mark", func(admit admit) error { return refused(admit, false) }},
		{"a-mark-beside-a-lease", func(admit admit) error { return refused(admit, true) }},
	}, []recFault[admit]{
		{"admit-over-a-bare-mark", "a-bare-mark", func(route rolelease.LegacyRoute) (rolelease.Batch, error) {
			route.Lease = rolelease.LeaseRead{Key: route.Lease.Key, Absent: true}
			return real(route)
		}},
		{"answer-an-undecided-lease-as-a-serving-one", "a-mark-beside-a-lease", func(route rolelease.LegacyRoute) (rolelease.Batch, error) {
			lease, err := rolelease.DecodeLease(route.Lease.Key, route.Lease.Entry.Value)
			if err != nil {
				return rolelease.Batch{}, err
			}
			lease.Undecided = nil
			if route.Lease.Entry.Value, err = rolelease.EncodeLease(lease); err != nil {
				return rolelease.Batch{}, err
			}
			return real(route)
		}},
	})
}
