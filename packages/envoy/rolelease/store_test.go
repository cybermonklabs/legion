package rolelease_test

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/rolelease"
)

func TestAWriteDescriptionTakesItsClassFromItsKinds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, kind := range rolelease.WriteKinds() {
			if class := kind.Class(); class != rolelease.Ordinary && class != rolelease.Settling {
				t.Errorf("write kind %q has class %q", kind, class)
			}
		}
		for _, row := range []struct {
			name  string
			kinds []rolelease.WriteKind
			want  rolelease.Class
		}{
			{"an input claim refused at a full store answers its caller", []rolelease.WriteKind{rolelease.WriteInputClaim}, rolelease.Ordinary},
			{"an expiry's floor and pending slot wait until they land", []rolelease.WriteKind{rolelease.WriteFloor, rolelease.WritePendingSlot}, rolelease.Settling},
			{"a move's abort batch waits until it lands", []rolelease.WriteKind{rolelease.WriteMoveAbort}, rolelease.Settling},
			{"a batch that mixes both classes is ordinary", []rolelease.WriteKind{rolelease.WriteNewAdmission, rolelease.WriteIndexKey}, rolelease.Ordinary},
			{"a batch of no kind is ordinary", nil, rolelease.Ordinary},
			{"a move's stamp put is outside the registry and has no class", []rolelease.WriteKind{rolelease.WriteGenerationStamp}, ""},
			{"a batch that holds a write outside the registry has no class", []rolelease.WriteKind{rolelease.WriteSuccessionDelete, rolelease.WriteSuccessionEnd}, ""},
			{"a write of a kind this package does not declare has no class", []rolelease.WriteKind{"no-such-kind"}, ""},
		} {
			batch := rolelease.NewBatch(rolelease.LeaseBucket, row.kinds, rolelease.UpdateOp("lease.3.reviewer", []byte("{}"), 41))
			if batch.Class != row.want || rolelease.ClassOf(row.kinds...) != row.want {
				t.Errorf("%s: the batch states class %q; want %q", row.name, batch.Class, row.want)
			}
		}

		created := time.Date(2026, 12, 24, 10, 0, 0, 7, time.UTC)
		copied := rolelease.NewSendCopy("notifications.envoy.mailbox.role.PROJ.reviewer", "copy-1", nil, []byte("body"), created)
		if copied.Kind != rolelease.WriteSendCopy || copied.Class != rolelease.Settling || !copied.StopAt.Equal(created.Add(72*time.Hour)) {
			t.Errorf("a send copy is described as %s, %s, stop %s; want send_copy, settling, stop at %s", copied.Kind, copied.Class, copied.StopAt, created.Add(72*time.Hour))
		}
		notice := rolelease.NewPublish(rolelease.WriteDeadLetter, "notifications.envoy.dead.role.PROJ.reviewer", "dead-1", nil, []byte("body"))
		if notice.Class != rolelease.Settling || !notice.StopAt.IsZero() {
			t.Errorf("a role dead-letter record is described as %s with stop %s; want settling with no stop", notice.Class, notice.StopAt)
		}
		expect := notice.WithExpectedLastSubjectSequence(0)
		if expect.ExpectLastSubjectSequence == nil || *expect.ExpectLastSubjectSequence != 0 || notice.ExpectLastSubjectSequence != nil {
			t.Errorf("the expected-sequence condition reads %v on the conditioned copy and %v on the original", expect.ExpectLastSubjectSequence, notice.ExpectLastSubjectSequence)
		}
		mixed := rolelease.NewBatch(rolelease.LeaseBucket, []rolelease.WriteKind{rolelease.WriteForwardCreation, rolelease.WriteIndexKey})
		for _, w := range []rolelease.Write{copied, mixed} {
			class, kinds := w.Describe()
			if want, _ := w.(rolelease.Batch); len(want.Kinds) > 0 && (class != rolelease.Ordinary || len(kinds) != 2) {
				t.Errorf("the mixed batch describes itself as %s %v", class, kinds)
			}
			if _, isCopy := w.(rolelease.Publish); isCopy && (class != rolelease.Settling || len(kinds) != 1 || kinds[0] != rolelease.WriteSendCopy) {
				t.Errorf("the send copy describes itself as %s %v", class, kinds)
			}
		}
	})
}
