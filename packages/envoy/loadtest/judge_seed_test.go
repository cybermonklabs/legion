package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The judge gives no dump's age on the copy.json of a copy of a restored seed, as on any seed's, and
// gives the hours from the copy's ready time to the run's start. The same source recorded as a dump
// has both.
func TestTheJudgeGivesNoDumpsAgeOnACopyOfARestoredSeed(t *testing.T) {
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
	ungatedUnmeasured(t, seed, measureCopySnapshotToBuild, seedHoldsNoDump)
	if m := measureByID(t, seed, measureRunReadyToStart); m.Value == nil {
		t.Errorf("a copy of a restored seed: %s is %+v, want it measured from the copy's ready time", measureRunReadyToStart, m)
	}
	src.Kind = copySourceDump
	dump := judged(src)
	for _, id := range []string{measureCopySnapshotToBuild, measureRunReadyToStart} {
		if m := measureByID(t, dump, id); m.Value == nil {
			t.Errorf("the same source recorded as a dump: %s is %+v, want it measured", id, m)
		}
	}
}
