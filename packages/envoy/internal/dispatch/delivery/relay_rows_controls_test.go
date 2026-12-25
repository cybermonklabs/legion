package delivery

import "testing"

func orderOffChecksRig(t *testing.T) *checksRig {
	t.Helper()
	rig := newChecksRig(t)
	if _, err := rig.pool.Exec(rig.ctx, `drop trigger delivery_runs_keep_newer_check_run on delivery_runs`); err != nil {
		t.Fatalf("drop delivery_runs_keep_newer_check_run from the test's own database: %v", err)
	}
	return rig
}

// TestDeliveryRelayRowsControlsFailWithTheCheckRunOrderOff (T5) is the control of T1 and T4: with
// the order of PR-checks run writes off, this release's (checkRunNewer empty) and the database's
// (delivery_runs_keep_newer_check_run dropped from each row's own database), T1's check fails in
// each row that stores attempt 3, and T4's check fails in each row where this release or the
// release before writes a stale earlier attempt second, so neither test passes without the order.
// The previous build's five-minute listing keeps its not-older guard (runNotOlder), so its rows are
// not among them.
//
//nolint:paralleltest // it empties the package variable checkRunNewer, the order of every PR-checks run write of this release in the process, so it runs in the serial phase, where no other test writes a run. Its rows run beside each other, each on its own database.
func TestDeliveryRelayRowsControlsFailWithTheCheckRunOrderOff(t *testing.T) {
	order := checkRunNewer
	checkRunNewer = ""
	t.Cleanup(func() { checkRunNewer = order })
	for _, row := range staleLowerRows() {
		if row.held < 2 {
			continue
		}
		t.Run("T1 "+row.name, func(t *testing.T) {
			t.Parallel()
			if orderOffChecksRig(t).staleLowerCompletion(row) == "" {
				t.Fatal("with the order off, T1's check passes: it cannot see a stale earlier completion written over a later one")
			}
		})
	}
	for _, pair := range relayRowsPairs() {
		if pair.relation.second >= pair.relation.first || pair.second.name == previousPollWriter.name {
			continue
		}
		t.Run("T4 "+pair.name, func(t *testing.T) {
			t.Parallel()
			if orderOffChecksRig(t).writePair(pair) == "" {
				t.Fatal("with the order off, T4's check passes: it cannot see a stale earlier attempt written over a later one")
			}
		})
	}
}

// TestDeliveryRelayRowsControlsFailWithAMarkCoveringEveryAttempt (T5) is the control of T3: with a
// jobs-unfetchable mark skipping every attempt of its run (unfetchableMarkSkips true), as the
// release before's mark does, T3's check fails in each of its rows but the controls and the row
// where this release's intake stores attempt 2 before the mark, which the mark's own attempt
// condition keeps off attempt 2.
//
//nolint:paralleltest // it sets the package variable unfetchableMarkSkips, which every jobs skip set in the process reads (ListRunIDsSkippingJobs), so it runs in the serial phase, where no other test lists a run. Its rows run beside each other.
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
