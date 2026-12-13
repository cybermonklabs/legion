package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/legion/tools/bazelci/bep"
	"github.com/sjawhar/legion/tools/bazelci/execlog"
)

func TestExecutedTargetsNamesThePassingSpawnsKey(t *testing.T) {
	s, err := bep.ReadFile(capturedFile("flaky", "bep.json"))
	if err != nil {
		t.Fatal(err)
	}
	log, err := execlog.ReadFile(capturedFile("flaky", "execution-log.binpb.zst"))
	if err != nil {
		t.Fatal(err)
	}
	targets, complete := executedTargets(s, log)
	if !complete || len(targets) != 1 || targets[0].Label != "//:flaky_test" || targets[0].Status != "FLAKY" || len(targets[0].Spawns) != 2 {
		t.Fatalf("targets %+v, complete %t", targets, complete)
	}
	for _, spawn := range targets[0].Spawns {
		if spawn.Key != "6b1078504f71446c82182b64936a87aa4194d1c685dcd528c4d0858c97d35d19" || spawn.CacheHit {
			t.Fatalf("spawn %+v, want the failed and passing attempts at the same key, executed", spawn)
		}
	}
}

func TestExecutedTargetsMarksACacheHit(t *testing.T) {
	root := filepath.Join("..", "..", "testdata", "artifacts", "retry", "results")
	log, err := execlog.ReadFile(filepath.Join(root, "execution-log.binpb.zst"))
	if err != nil {
		t.Fatal(err)
	}
	log.TestSpawns("//:flaky_test")[1].CacheHit = true
	s, err := bep.ReadFile(filepath.Join(root, "bep.json"))
	if err != nil {
		t.Fatal(err)
	}
	targets, complete := executedTargets(s, log)
	if !complete || len(targets) != 1 || len(targets[0].Spawns) != 2 || targets[0].Spawns[0].CacheHit || !targets[0].Spawns[1].CacheHit {
		t.Fatalf("cache marker lost: %+v, complete %t", targets, complete)
	}
}

func TestExecutedTargetsMissingOrRefusedLogSuppliesNoKeys(t *testing.T) {
	for _, fault := range []string{"missing", "unknown", "cut", "identity"} {
		t.Run(fault, func(t *testing.T) {
			s, err := bep.ReadFile(capturedFile("flaky", "bep.json"))
			if err != nil {
				t.Fatal(err)
			}
			log, err := execlog.ReadFile(capturedFile("flaky", "execution-log.binpb.zst"))
			if err != nil {
				t.Fatal(err)
			}
			switch fault {
			case "missing":
				log = nil
			case "unknown":
				log.Unknown = []string{"field 999"}
			case "cut":
				log.Cut = &execlog.Cut{}
			case "identity":
				log.Invocation.ID = "other"
			}
			targets, complete := executedTargets(s, log)
			if complete || len(targets) != 1 || len(targets[0].Spawns) != 0 {
				t.Fatalf("%s: %+v, complete %t", fault, targets, complete)
			}
		})
	}
}

func TestExecutedTargetsCommandWritesTheLegAndRefusesMissingEvidence(t *testing.T) {
	f := newWriterFixture(t, "flaky", "//:flaky_test\n")
	logpath := filepath.Join(f.leg, "ordinary", "execution-log.binpb.zst")
	fixtureCopy(t, capturedFile("flaky", "execution-log.binpb.zst"), logpath)
	for _, missing := range []bool{false, true} {
		if missing {
			if err := os.Remove(logpath); err != nil {
				t.Fatal(err)
			}
		}
		var stdout, stderr bytes.Buffer
		status := execute(t.Context(), []string{"bazel-replay", "executed-targets", "--leg", f.leg, "--part", f.part, "--out", f.out}, &stdout, &stderr)
		if status != 0 {
			t.Fatalf("exit %d: %s%s", status, &stdout, &stderr)
		}
		data, err := os.ReadFile(f.out)
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			Version  int  `json:"version"`
			Complete bool `json:"complete"`
			Targets  []struct {
				Label  string `json:"label"`
				Status string `json:"status"`
				Spawns []struct {
					Key      string `json:"key"`
					CacheHit bool   `json:"cache_hit"`
				} `json:"spawns"`
			} `json:"targets"`
		}
		if err := json.Unmarshal(data, &got); err != nil {
			t.Fatal(err)
		}
		if got.Version != 1 || got.Complete == missing || len(got.Targets) != 1 || got.Targets[0].Label != "//:flaky_test" || got.Targets[0].Status != "FLAKY" {
			t.Fatalf("wrote %s", data)
		}
		if missing && len(got.Targets[0].Spawns) != 0 {
			t.Fatalf("missing log supplied spawns: %s", data)
		}
		if !missing && (len(got.Targets[0].Spawns) != 2 || got.Targets[0].Spawns[1].CacheHit || got.Targets[0].Spawns[1].Key != "6b1078504f71446c82182b64936a87aa4194d1c685dcd528c4d0858c97d35d19") {
			t.Fatalf("passing spawn: %s", data)
		}
	}
}

func TestExecutedTargetsRefusesAPartLabelWithoutASummary(t *testing.T) {
	f := newWriterFixture(t, "flaky", "//:flaky_test\n//:unreported_test\n")
	fixtureCopy(t, capturedFile("flaky", "execution-log.binpb.zst"), filepath.Join(f.leg, "ordinary", "execution-log.binpb.zst"))
	var stdout, stderr bytes.Buffer
	status := execute(t.Context(), []string{"bazel-replay", "executed-targets", "--leg", f.leg, "--part", f.part, "--out", f.out}, &stdout, &stderr)
	if status != 0 {
		t.Fatalf("exit %d: %s%s", status, &stdout, &stderr)
	}
	data, err := os.ReadFile(f.out)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Version  int  `json:"version"`
		Complete bool `json:"complete"`
	}
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got.Version != 1 || got.Complete {
		t.Fatalf("missing summary: %s", data)
	}
}
