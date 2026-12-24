//go:build natslive

package service_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/api/option"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/marksobject"
	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// standingOf is a standing record of the rig's owner at N 1 of binding 1, marked at.
func (w *marksWorld) standingOf(at time.Time) native.MarkRecord {
	return native.MarkRecord{
		Owner: nativeaccounts.RigOwner, Actor: fanouttest.OwnerActor, BindingGeneration: 1, N: 1, PublicationID: strings.Repeat("d", 32),
		Lane: native.OwnerWakePrefix + nativeaccounts.RigOwner, Source: native.MarkPosition{StreamID: w.notifications, Seq: 1},
		MarkedAt: at, StoredVisibility: &native.Visibility{Known: true, Projects: []string{project}},
		Version: 1, Term: native.MarkTerm{Counter: 1, StreamID: "FANOUT1"},
	}
}

// plantRecord puts rec as sid's record and its copy as the operator.
func (w *marksWorld) plantRecord(t *testing.T, sid string, rec native.MarkRecord) {
	t.Helper()
	w.put(t, native.MarksBucket, native.MarkRecordKeyPrefix+sid, encoded(t, "a record")(native.EncodeMarkRecord(rec)))
	w.put(t, native.FanoutBucket, native.MarkCopyKeyPrefix+sid, encoded(t, "a copy")(native.EncodeMarkCopy(native.MarkCopy{Record: &rec})))
}

// awaitStanding waits until the replica's standing-mark reader answers exactly want, in session
// order.
func awaitStanding(t *testing.T, what string, s *service.Service, want []service.StandingMark) {
	t.Helper()
	slices.SortFunc(want, func(a, b service.StandingMark) int { return strings.Compare(a.SID, b.SID) })
	testwait.Until(t, what, func() ([]service.StandingMark, bool) {
		got, err := s.StandingMarks()
		if err != nil {
			t.Fatalf("%s: the standing-mark reader answered %v", what, err)
		}
		return got, slices.EqualFunc(got, want, func(a, b service.StandingMark) bool { return a.SID == b.SID && a.MarkedAt.Equal(b.MarkedAt) })
	})
}

// The replica's standing-mark reader, the hook the service registers, lists every standing mark of
// the partitions it runs, each with its record's marked_at: two standing records of two partitions
// from the start, an ended record and a deleted record's tombstone left out, and a mark the owner
// then applies with its record's marked_at. After a restart, a raise's write-back is listed once,
// with the older N's marked_at its standing record keeps, and a create's write-back, which no record
// stands for, is not listed.
func TestTheStandingMarkHookListsEveryStandingMark(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	t.Run("standing records and an applied mark", func(t *testing.T) {
		w := startMarksWorld(t, 2, fanouttest.Options{})
		first, second := w.sessionIn(t, "ses_hook_first", 0), w.sessionIn(t, "ses_hook_second", 1)
		ended, deleted, applied := w.sessionIn(t, "ses_hook_ended", 0), w.sessionIn(t, "ses_hook_deleted", 1), w.sessionIn(t, "ses_hook_applied", 0)
		w.plantRecord(t, first, w.standingOf(t0))
		w.plantRecord(t, second, w.standingOf(t0.Add(time.Hour)))
		endedRecord := w.standingOf(t0.Add(2 * time.Hour))
		endedRecord.Ended = &native.MarkEnded{Case: native.MarkEndCaseA, N: 1, Applied: native.MarkPosition{StreamID: w.notifications, Seq: 2}, At: t0.Add(3 * time.Hour), Snapshot: native.MarkPosition{StreamID: "RECORDS1", Seq: 1}}
		endedRecord.Version = 2
		w.plantRecord(t, ended, endedRecord)
		w.put(t, native.FanoutBucket, native.MarkCopyKeyPrefix+deleted, encoded(t, "a tombstone")(native.EncodeMarkCopy(native.MarkCopy{Tombstone: &native.MarkTombstone{
			Owner: nativeaccounts.RigOwner, Actor: fanouttest.OwnerActor, BindingGeneration: 1, Case: native.MarkEndCaseA, N: 1,
			DeletedAt: t0.Add(4 * time.Hour), Version: 3, Term: native.MarkTerm{Counter: 1, StreamID: "FANOUT1"},
		}})))
		c := w.owned(t, applied, ctxN(1), 1)
		caller := newTurnCaller()
		opts := w.marksOptions("replica-a")
		opts.HoldHooks.Turn = caller.turn
		r := w.run(t, 0, opts, nil)
		w.awaitGate(t, r, caller)
		w.awaitRegistered(t, c)
		want := []service.StandingMark{{SID: first, MarkedAt: t0}, {SID: second, MarkedAt: t0.Add(time.Hour)}}
		awaitStanding(t, "the planted standing records", r.Service, want)

		id, _ := w.mark(t, applied, 1, 1)
		if answer := w.awaitAnswer(t, applied, id); answer.Applied == nil {
			t.Fatalf("the mark of %s is answered %+v, want applied", applied, answer)
		}
		rec := w.awaitRecord(t, applied, 1)
		awaitStanding(t, "the applied mark beside the planted records", r.Service, append(want, service.StandingMark{SID: applied, MarkedAt: rec.MarkedAt}))
	})

	t.Run("write-backs after a restart", func(t *testing.T) {
		w := startMarksWorld(t, 1, fanouttest.Options{})
		stand := fanouttest.NewMarksObject(t)
		object, err := marksobject.New("gs://marks-on/stack", option.WithEndpoint(stand.URL()+"/storage/v1/"), option.WithoutAuthentication())
		if err != nil {
			t.Fatalf("the marks-on object reader: %v", err)
		}
		t.Cleanup(func() { _ = object.Close() })
		object.Pace(clocktest.New(t0), time.Hour)
		raised, created := w.sessionIn(t, "ses_hook_raised", 0), w.sessionIn(t, "ses_hook_created", 0)
		opts := w.marksOptions("replica-a")
		opts.Marks.Object = object
		first := w.run(t, 0, opts, nil)
		w.awaitOwned(t, first.Service, "the first replica to run partition 0")
		first.drain(t)

		earlier := native.MarkTerm{Counter: 1, StreamID: w.streamIdentity(t, "KV_"+native.FanoutBucket)}
		older := w.standingOf(t0.Add(6 * time.Hour))
		older.Term = earlier
		w.put(t, native.MarksBucket, native.MarkRecordKeyPrefix+raised, encoded(t, "the older record")(native.EncodeMarkRecord(older)))
		raise := older
		raise.N, raise.MarkedAt, raise.Version = 2, t0.Add(7*time.Hour), 2
		w.put(t, native.FanoutBucket, native.MarkCopyKeyPrefix+raised, encoded(t, "the raise's copy")(native.EncodeMarkCopy(native.MarkCopy{Record: &raise})))
		create := w.standingOf(t0.Add(8 * time.Hour))
		create.Term = earlier
		w.put(t, native.FanoutBucket, native.MarkCopyKeyPrefix+created, encoded(t, "the create's copy")(native.EncodeMarkCopy(native.MarkCopy{Record: &create})))

		opts = w.marksOptions("replica-b")
		opts.Marks.Object = object
		r := w.run(t, 0, opts, nil)
		testwait.Until(t, "both copies written back pending", func() ([]bool, bool) {
			var pending []bool
			for _, sid := range []string{raised, created} {
				c, ok := w.copyOf(t, sid)
				pending = append(pending, ok && c.Pending != nil)
			}
			return pending, pending[0] && pending[1]
		})
		awaitStanding(t, "the raise's write-back alone, with the older N's marked_at", r.Service, []service.StandingMark{{SID: raised, MarkedAt: older.MarkedAt}})
	})
}
