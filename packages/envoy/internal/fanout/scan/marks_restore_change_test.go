package scan

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A copy that an earlier process flagged restored still reads: it gives its session the view of the
// record it holds.
func TestACopyFlaggedRestoredGivesItsRecordsView(t *testing.T) {
	t.Parallel()
	rec := native.MarkRecord{
		Owner: "legion", Actor: "actor-1", N: 1, PublicationID: strings.Repeat("a", 32),
		Lane: native.OwnerWakePrefix + "legion", Source: native.MarkPosition{StreamID: "NOTIFY1", Seq: 1},
		MarkedAt: time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC), Version: 1, Term: native.MarkTerm{Counter: 1, StreamID: "FANOUT1"},
	}
	value, err := native.EncodeMarkCopy(native.MarkCopy{Record: &rec, Restored: "MARKS2"})
	if err != nil {
		t.Fatalf("encode the flagged copy: %v", err)
	}
	c, err := native.DecodeMarkCopy(value)
	if err != nil {
		t.Fatalf("decode the flagged copy: %v", err)
	}
	if got, want := copyView(c), protocol.MarkView(protocol.Standing{Record: rec}); !reflect.DeepEqual(got, want) {
		t.Errorf("the flagged copy gives the view %+v, want %+v", got, want)
	}
}

func TestTheReconcileChangeDecisionTable(t *testing.T) {
	t.Parallel()
	const marks, oldMarks, fanout, oldFanout = "MARKS2", "MARKS1", "FANOUT2", "FANOUT1"
	now := native.MarkIdentities{Marks: marks, Fanout: fanout}
	for _, row := range []struct {
		name        string
		recorded    native.MarkIdentities
		fanoutUnder string
		want        string
	}{
		{"both records name the current identities: no change", native.MarkIdentities{Marks: marks, Fanout: fanout}, "", ""},
		{"marks-identity differs: envoy_session_marks alone", native.MarkIdentities{Marks: oldMarks, Fanout: fanout}, "", native.MarkHeldChangeMarks},
		{"fanout-identity differs: envoy_fanout alone", native.MarkIdentities{Marks: marks, Fanout: oldFanout}, "", native.MarkHeldChangeFanout},
		{"both records differ: both", native.MarkIdentities{Marks: oldMarks, Fanout: oldFanout}, "", native.MarkHeldChangeBoth},
		{"both records missing, as at a first start: both", native.MarkIdentities{}, "", native.MarkHeldChangeBoth},
		{"marks-identity missing beside a current fanout-identity: both", native.MarkIdentities{Fanout: fanout}, "", native.MarkHeldChangeBoth},
		{"fanout-identity missing alone: envoy_fanout alone", native.MarkIdentities{Marks: marks}, "", native.MarkHeldChangeFanout},

		{"CR75: fanout-identity written under the current marks identity beside a differing marks-identity and fanout-identity: envoy_fanout alone",
			native.MarkIdentities{Marks: oldMarks, Fanout: oldFanout}, marks, native.MarkHeldChangeFanout},
		{"fanout-identity written under the current marks identity beside a differing marks-identity, fanout-identity current: no change",
			native.MarkIdentities{Marks: oldMarks, Fanout: fanout}, marks, ""},
		{"fanout-identity written under an old marks identity beside a differing marks-identity: both, as today",
			native.MarkIdentities{Marks: oldMarks, Fanout: oldFanout}, oldMarks, native.MarkHeldChangeBoth},
		{"fanout-identity written under an old marks identity beside a differing marks-identity, fanout-identity current: envoy_session_marks alone, as today",
			native.MarkIdentities{Marks: oldMarks, Fanout: fanout}, oldMarks, native.MarkHeldChangeMarks},
		{"fanout-identity of an older release, naming no marks identity, beside a differing marks-identity: both, as today",
			native.MarkIdentities{Marks: oldMarks, Fanout: oldFanout}, "", native.MarkHeldChangeBoth},
		{"marks-identity missing, as on the purge path, beside fanout-identity written under the current marks identity: both",
			native.MarkIdentities{Fanout: fanout}, marks, native.MarkHeldChangeBoth},
		{"marks-identity missing beside a differing fanout-identity written under the current marks identity: both",
			native.MarkIdentities{Fanout: oldFanout}, marks, native.MarkHeldChangeBoth},
	} {
		t.Run(row.name, func(t *testing.T) {
			ids := identities{now: now, recorded: row.recorded, fanoutUnder: row.fanoutUnder}
			if got := ids.changed(); got != row.want {
				t.Errorf("changed() = %q, want %q", got, row.want)
			}
		})
	}
}

// A session held under each change gets a markheld.<sid> whose identities agree with the change, so
// it encodes: under envoy_fanout alone, a marks-identity that differs while fanout-identity was
// written under the current marks identity names that store unchanged.
func TestAHeldSessionsStoredChangeAgreesWithItsIdentities(t *testing.T) {
	t.Parallel()
	const marks, oldMarks, fanout, oldFanout = "MARKS2", "MARKS1", "FANOUT2", "FANOUT1"
	now := native.MarkIdentities{Marks: marks, Fanout: fanout}
	for _, row := range []struct {
		name        string
		recorded    native.MarkIdentities
		fanoutUnder string
		want        native.MarkIdentities
	}{
		{"envoy_session_marks alone", native.MarkIdentities{Marks: oldMarks, Fanout: fanout}, "", native.MarkIdentities{Marks: oldMarks, Fanout: fanout}},
		{"envoy_fanout alone", native.MarkIdentities{Marks: marks, Fanout: oldFanout}, "", native.MarkIdentities{Marks: marks, Fanout: oldFanout}},
		{"both", native.MarkIdentities{Marks: oldMarks, Fanout: oldFanout}, "", native.MarkIdentities{Marks: oldMarks, Fanout: oldFanout}},
		{"both, marks-identity missing beside a current fanout-identity", native.MarkIdentities{Fanout: fanout}, "", native.MarkIdentities{}},
		{"CR75: envoy_fanout alone, marks-identity differing and fanout-identity written under the current marks identity",
			native.MarkIdentities{Marks: oldMarks, Fanout: oldFanout}, marks, native.MarkIdentities{Marks: marks, Fanout: oldFanout}},
	} {
		t.Run(row.name, func(t *testing.T) {
			ids := identities{now: now, recorded: row.recorded, fanoutUnder: row.fanoutUnder}
			changed := ids.changed()
			held := native.MarkHeld{Changed: changed, Before: ids.heldBefore(changed), After: now}
			if changed == native.MarkHeldChangeFanout {
				held.FanoutRecord = native.MarkFanoutRecordAbsent
			}
			if held.Before != row.want {
				t.Errorf("under %q the earlier side is %+v, want %+v", changed, held.Before, row.want)
			}
			if _, err := native.EncodeMarkHeld(held); err != nil {
				t.Errorf("markheld %+v does not encode: %v", held, err)
			}
		})
	}
}
