package outbox

import (
	"errors"
	"testing"
)

func TestReviewASecondEventBehindAnUnreadFirst(t *testing.T) {
	t.Parallel()
	for name, fails := range map[string]error{
		"no time left in the pass": errOwnSubjectLater,
		"control: the read failed": errors.New("the read failed"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newOwnSubjectRig(t, "TT-1")
			rig.reader.fails = fails
			first, second := rig.says(t, "TT-1"), rig.says(t, "TT-1")
			result, err := scanBatch(t.Context(), rig.outbox.deps, unfenced{}, rig.outbox.instance)
			if err != nil {
				t.Fatal(err)
			}
			for what, id := range map[string]int64{"first": first, "second": second} {
				attempts, due := nextAttempt(t, rig.database, id)
				t.Logf("%s event: %d attempts, next try %v", what, attempts, due)
				if due == nil {
					t.Errorf("the %s event has no next try: it was released, not held", what)
				}
			}
			t.Logf("the batch is blocked: %t; sent to: %d", result.blocked, len(rig.publisher.all()))
			if result.blocked {
				t.Error("the batch ends the scan, as for a NATS that is unreachable")
			}
		})
	}
}
