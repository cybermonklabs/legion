package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The judge leaves both of its bounds, the copy's build from its source's snapshot and the run's
// start from the copy's ready time, unmeasured on the copy.json of a copy of a restored seed, as on
// any seed's. The same source recorded as a dump has both measured.
func TestTheJudgeLeavesBothBoundsUnmeasuredOnACopyOfARestoredSeed(t *testing.T) {
	t.Parallel()
	judged := func(src copySource) []measure {
		t.Helper()
		ready := src.BuildStartedAt.Add(3 * time.Hour)
		b, err := json.Marshal(copyRecord{Schema: copySchema, Multiple: 1, Source: src, ReadyAt: &ready})
		if err != nil {
			t.Fatal(err)
		}
		step := t.TempDir()
		if err := os.WriteFile(filepath.Join(step, copyRecordFile), b, 0o600); err != nil {
			t.Fatal(err)
		}
		facts, err := readStepCopyFacts(step)
		if err != nil {
			t.Fatal(err)
		}
		in := tenfoldLoad()
		in.Copy = facts
		return runJudgeMeasures(in)
	}
	src := testRestoredSeedSource(t)
	seed := judged(src)
	for _, id := range []string{measureCopySnapshotToBuild, measureRunReadyToStart} {
		if m := measureByID(t, seed, id); m.State != measureUnmeasured || m.Value != nil || m.Reason != seedHoldsNoDump {
			t.Errorf("a copy of a restored seed: %s is %+v, want unmeasured because a seed holds no dump", id, m)
		}
	}
	src.Kind = copySourceDump
	dump := judged(src)
	for _, id := range []string{measureCopySnapshotToBuild, measureRunReadyToStart} {
		if m := measureByID(t, dump, id); m.Value == nil {
			t.Errorf("the same source recorded as a dump: %s is %+v, want it measured", id, m)
		}
	}
}
