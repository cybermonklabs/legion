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
	s := capturedStream(t, "flaky")
	log, err := execlog.ReadFile(capturedFile("flaky", "execution-log.binpb.zst"))
	if err != nil {
		t.Fatal(err)
	}
	targets, complete := executedTargets(s, log)
	if !complete || len(targets) != 1 || targets[0].Label != "//:flaky_test" || targets[0].Status != "FLAKY" || len(targets[0].Spawns) != 2 {
		t.Fatalf("targets %+v, complete %t; want both actual test spawns, no XML generation", targets, complete)
	}
	for _, spawn := range targets[0].Spawns {
		if spawn.Key != "6b1078504f71446c82182b64936a87aa4194d1c685dcd528c4d0858c97d35d19" || spawn.CacheHit {
			t.Fatalf("spawn %+v, want the failed and passing retry at the same recorded key, executed", spawn)
		}
	}
}

func TestExecutedTargetsMarksACacheHit(t *testing.T) {
	log, err := execlog.ReadFile(filepath.Join("..", "..", "testdata", "artifacts", "retry", "results", "execution-log.binpb.zst"))
	if err != nil {
		t.Fatal(err)
	}
	log.TestSpawns("//:flaky_test")[1].CacheHit = true
	s, err := bep.ReadFile(filepath.Join("..", "..", "testdata", "artifacts", "retry", "results", "bep.json"))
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
			s := capturedStream(t, "flaky")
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

func TestExecutedTargetsCommandWritesEveryGroupAndRefusesMissingEvidence(t *testing.T) {
	root := workspaceOf(t, "BUILD.bazel")
	o := jobOptions(t, root, "", testGroup{configuration: "flaky", events: capturedFile("flaky", "bep.json")})
	raw, err := os.ReadFile(capturedFile("flaky", "execution-log.binpb.zst"))
	if err != nil {
		t.Fatal(err)
	}
	logpath := filepath.Join(o.keep, "flaky-0000", "execution-log.binpb.zst")
	if err := os.WriteFile(logpath, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, missing := range []bool{false, true} {
		if missing {
			if err := os.Remove(logpath); err != nil {
				t.Fatal(err)
			}
		}
		var stdout, stderr bytes.Buffer
		status := execute(t.Context(), []string{"bazel-replay", "executed-targets", "--plan", o.plan, "--job", o.job, "--entry", o.entry, "--keep", o.keep, "--out", o.out}, &stdout, &stderr)
		if status != 0 {
			t.Fatalf("exit %d: %s%s", status, &stdout, &stderr)
		}
		data, err := os.ReadFile(o.out)
		if err != nil {
			t.Fatal(err)
		}
		var got executedTargetsFile
		if err := json.Unmarshal(data, &got); err != nil {
			t.Fatal(err)
		}
		if got.Version != 1 || got.Complete == missing || len(got.Targets) != 1 {
			t.Fatalf("wrote %s", data)
		}
	}
}
