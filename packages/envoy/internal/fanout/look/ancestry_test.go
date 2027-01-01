package look

import (
	"math"
	"testing"
)

func TestBoundJudgesEachPartOfAnIdentityByItself(t *testing.T) {
	a := Ancestry{Now: Identity{"s2", "l2"}, StreamBefore: "s1", StreamThrough: 40, LossBefore: "l1", LossThrough: 30}
	for _, row := range []struct {
		name    string
		of      Identity
		through uint64
		known   bool
	}{
		{"the present identity", Identity{"s2", "l2"}, math.MaxUint64, true},
		{"the loss value changed", Identity{"s2", "l1"}, 30, true},
		{"the stream changed", Identity{"s1", "l2"}, 40, true},
		{"both changed", Identity{"s1", "l1"}, 30, true},
		{"an older loss value", Identity{"s2", "l0"}, 0, false},
		{"an older stream under a known loss value", Identity{"s0", "l1"}, 0, false},
		{"no loss value", Identity{"s2", ""}, 0, false},
	} {
		if through, known := a.Bound(row.of); through != row.through || known != row.known {
			t.Errorf("%s: bound %d, known %v; want %d, %v", row.name, through, known, row.through, row.known)
		}
	}
	first := Ancestry{Now: Identity{"s1", "l1"}}
	if through, known := first.Bound(Identity{"s1", ""}); through != 0 || known {
		t.Errorf("an identity without a loss value, before any loss: bound %d, known %v; want 0, false", through, known)
	}
}

func TestAnIdentityIsReadBackAsWritten(t *testing.T) {
	for _, identity := range []Identity{{"stream", "0123456789abcdef0123456789abcdef"}, {"a.stream-id_1", "00"}} {
		if read, ok := ParseIdentity(identity.String()); !ok || read != identity {
			t.Errorf("%q reads as %+v, %v", identity.String(), read, ok)
		}
	}
	for _, text := range []string{"", "stream", ".loss", "stream."} {
		if read, ok := ParseIdentity(text); ok {
			t.Errorf("%q reads as the identity %+v, want none", text, read)
		}
	}
}
