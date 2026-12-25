package delivery

import "testing"

// TestDeliveryRelayRowsControlsFailWithTheNotOlderGuardOff (T5) is the control of T1 and T4: with
// the not-older guard of this release's run writes off (runNotOlder empty), T1's check fails in
// each of its rows, and T4's check fails in each row where this release writes a stale earlier
// attempt second, so neither test passes without the guard.
//
//nolint:paralleltest // it empties the package variable runNotOlder, the guard of every run write of this release in the process, so it runs in the serial phase, where no other test writes a run. Its rows run beside each other.
func TestDeliveryRelayRowsControlsFailWithTheNotOlderGuardOff(t *testing.T) {
	guard := runNotOlder
	runNotOlder = ""
	t.Cleanup(func() { runNotOlder = guard })
	for _, row := range staleLowerRows() {
		if row.held < 2 {
			continue
		}
		t.Run("T1 "+row.name, func(t *testing.T) {
			t.Parallel()
			if newChecksRig(t).staleLowerCompletion(row) == "" {
				t.Fatal("with the not-older guard off, T1's check passes: it cannot see a stale earlier completion written over a later one")
			}
		})
	}
	for _, pair := range relayRowsPairs() {
		if pair.relation.second >= pair.relation.first || !pair.second.isNew {
			continue
		}
		t.Run("T4 "+pair.name, func(t *testing.T) {
			t.Parallel()
			if newChecksRig(t).writePair(pair) == "" {
				t.Fatal("with the not-older guard off, T4's check passes: it cannot see this release write a stale earlier attempt")
			}
		})
	}
}

// TestDeliveryRelayRowsControlsFailWithAMarkCoveringEveryAttempt (T5) is the control of T3: with a
// jobs-unfetchable mark skipping every attempt of its run (unfetchableMarkSkips true), as before this
// release, T3's check fails in each of its rows but the controls and the row where attempt 2 is
// stored before the mark, which the mark's own attempt condition keeps off attempt 2.
//
//nolint:paralleltest // it sets the package variable unfetchableMarkSkips, which every skip set of this release's poll in the process reads, so it runs in the serial phase, where no other test polls. Its rows run beside each other.
func TestDeliveryRelayRowsControlsFailWithAMarkCoveringEveryAttempt(t *testing.T) {
	skips := unfetchableMarkSkips
	unfetchableMarkSkips = "true"
	t.Cleanup(func() { unfetchableMarkSkips = skips })
	for _, row := range unfetchableRows() {
		if row.control || row.race {
			continue
		}
		t.Run("T3 "+row.name, func(t *testing.T) {
			t.Parallel()
			rig := newChecksRig(t)
			if rig.unfetchableMismatch(row, row.lastPass(rig)) == "" {
				t.Fatal("with a mark covering every attempt, T3's check passes: it cannot see a mark of another attempt skip attempt 2's jobs")
			}
		})
	}
}
