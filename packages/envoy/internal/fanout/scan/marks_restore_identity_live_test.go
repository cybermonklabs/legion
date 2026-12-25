//go:build natslive

package scan_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A missing identity record counts as a change, and never as a change of envoy_session_marks alone,
// so the reconcile deletes no record it cannot show a repair brought back: with marks-identity and
// fanout-identity both missing, as at a first start, with fanout-identity alone missing (a change of
// envoy_fanout) and with marks-identity alone missing (a change of both stores), a standing record
// with no copy gets its copy written and stays. By the ends rule, envoy_fanout's ends-identity
// missing beside a differing record in envoy_session_marks, or beside none, is a change of
// envoy_session_ends, whose restore wake is stored; beside an equal record it is no change and no
// restore wake is stored.
func TestAMissingIdentityRecordCountsAsAChange(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		missing []string
	}{
		{name: "both identity records missing", missing: []string{native.MarksIdentityKey, native.FanoutIdentityKey}},
		{name: "fanout-identity alone missing", missing: []string{native.FanoutIdentityKey}},
		{name: "marks-identity alone missing", missing: []string{native.MarksIdentityKey}},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := startMarksWorld(t, fanouttest.Options{})
			sid := w.sessionIn(t, "ses_missing_identity", 0)
			w.owned(t, sid, ctxN(1), 1)
			rec := standingRecord(w.notifications, 1, 1)
			revision := w.putMarkRecord(t, sid, rec)
			for _, key := range row.missing {
				bucket := native.FanoutBucket
				if key == native.FanoutIdentityKey {
					bucket = native.MarksBucket
				}
				w.deleteKey(t, bucket, key)
			}
			w.activate(t, 0, w.marksConfig("fanout-a", marksOn()), 0)
			c := testwait.Until(t, "the record's copy to be written", func() (native.MarkCopy, bool) {
				c, ok := w.copyOf(t, sid)
				return c, ok
			})
			if c.Record == nil || c.Record.Version != rec.Version || c.Record.N != rec.N {
				t.Errorf("the copy is %+v, want the standing record's copy", c)
			}
			if got, at, ok := w.record(t, sid); !ok || at != revision || got.Ended != nil {
				t.Errorf("the record is %+v at %d (found %t), want it standing at %d, not deleted", got, at, ok, revision)
			}
		})
	}

	for _, row := range []struct {
		name string
		// inMarks is envoy_session_marks' ends-identity: "differs", "missing" or "equal".
		inMarks string
		change  bool
	}{
		{"envoy_fanout's ends-identity missing beside a differing one", "differs", true},
		{"both ends-identity records missing", "missing", true},
		{"envoy_fanout's ends-identity missing beside an equal one", "equal", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := startMarksWorld(t, fanouttest.Options{})
			ends := w.streamIdentity(t, "KV_"+native.EndsBucket)
			w.deleteKey(t, native.FanoutBucket, native.EndsIdentityKey)
			switch row.inMarks {
			case "differs":
				value, err := native.EncodeIdentityRecord(native.IdentityRecord{StreamID: id.New()})
				if err != nil {
					t.Fatal(err)
				}
				w.put(t, native.MarksBucket, native.EndsIdentityKey, value)
			case "missing":
				w.deleteKey(t, native.MarksBucket, native.EndsIdentityKey)
			}
			w.startMarked(t, w.marksConfig("fanout-a", marksOn()))
			if row.change {
				testwait.Until(t, "the restore wake of envoy_session_ends' identity "+ends, func() (bool, bool) {
					ok := w.endsRestoreWake(t, ends)
					return ok, ok
				})
				return
			}
			testwait.Until(t, "envoy_fanout's ends-identity written again", func() (bool, bool) {
				_, ok := w.fanoutKey(t, native.EndsIdentityKey)
				return ok, ok
			})
			time.Sleep(2 * time.Second)
			if w.endsRestoreWake(t, ends) {
				t.Errorf("beside an equal record in envoy_session_marks a restore wake of envoy_session_ends is stored, want none")
			}
		})
	}
}

// endsRestoreWake reports whether the owner's lane holds a restore wake naming ends as
// envoy_session_ends' identity.
func (w *marksWorld) endsRestoreWake(t *testing.T, ends string) bool {
	t.Helper()
	for _, m := range w.lane(t) {
		if r := m.msg.MarksRestored; r != nil && r.Bucket == native.EndsBucket && r.StreamID == ends {
			return true
		}
	}
	return false
}

// A new identity of envoy_session_ends alone gates nothing, and the marks store adapter, which
// refuses every write once it reads an identity other than the one it opened with, opens again: a
// mark after the adapter's next identity read, bucketCheckEvery on, is applied and its record
// written.
func TestANewAdapterOpensAfterAnEndsOnlyNewIdentity(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_ends_renewed", 0)
	w.owned(t, sid, ctxN(1), 1)
	cfg := w.marksConfig("fanout-a", marksOn())
	clk := fanouttest.Ahead()
	cfg.Clock = clk
	w.startMarked(t, cfg)
	if answer := w.markAnswered(t, sid, 1, 1); answer.Applied == nil {
		t.Fatalf("the mark before the new identity is answered %+v, want applied", answer)
	}
	ends := id.New()
	fanouttest.RecreateBucket(t, w.ops, native.EndsBucket, 0, ends, "recreate-ends-"+ends)
	fanouttest.ProvisionEndReaders(t, w.ops, 1)
	clk.Advance(2 * time.Minute)
	if answer := w.markAnswered(t, sid, 1, 2); answer.Applied == nil {
		t.Fatalf("the mark after the new identity of envoy_session_ends is answered %+v, want applied", answer)
	}
	if rec, _, ok := w.record(t, sid); !ok || rec.N != 2 {
		t.Errorf("the record is %+v (found %t), want it standing at N 2", rec, ok)
	}
}
