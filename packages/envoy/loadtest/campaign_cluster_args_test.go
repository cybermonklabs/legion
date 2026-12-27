package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const testClusterKubectl = `#!/usr/bin/env bash
printf '%s\n' "$*" >>"${BASH_SOURCE[0]}.log"
case " $* " in *" create "*) exit 1 ;; esac
`

func TestClusterShTakesTheArgumentsOfEachCampaignJob(t *testing.T) {
	root := t.TempDir()
	file := func(name string, mode os.FileMode, v any) string {
		b, ok := v.(string)
		if !ok {
			raw, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			b = string(raw)
		}
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(b), mode); err != nil {
			t.Fatal(err)
		}
		return path
	}
	mix, err := filepath.Abs("testdata/mix/mix-fixture.json")
	if err != nil {
		t.Fatal(err)
	}
	up := []string{"--storage-class", "example-rwo", "--pg-major", "18", "--listener-image", "example.invalid/listener" + testDigest,
		"--github-fake", "0", "--github-fake-image", "example.invalid/loadtest" + testDigest,
		"--legion-sample", file("legion-sample.json", 0o600, map[string]any{"day": "2026-11-30", "from": "2026-11-30T04:00:00Z", "to": "2026-12-01T04:00:00Z", "source": "a test", "lines": []string{
			`time=2026-11-30T06:48:10.282Z msg="legion intake: whole read" project=LGA stateSeq=1 stateId=bb4cda9d-d956-4711-ad84-e7f7067fd033 bytes=930500 duration=1.29s ok=true`}})}
	for _, name := range []string{"chat", "gateway", "broker", "merge-window", "identity", "file-store"} {
		up = append(up, "--"+name+"-no-record", "the test's day has no record")
	}
	replay := []string{"--mix", mix, "--rate-multiple", "10", "--session-multiple", "10", "--mix-hour", "22", "--merges-per-day", "1450",
		"--webhook-no-record", "the test's day has no record", "--embed-no-record", "the test's day has no record",
		"--stub-embed-latency", "250ms", "--stub-embed-documents-latency", "300ms"}
	tc := newTestCampaign(t, nil)
	if err := tc.run(append(dropFlags(tc.start, "-up-args", "-replay-args"),
		"-up-args", file("up-args.json", 0o600, up), "-replay-args", file("replay-args.json", 0o600, replay))...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	jobs := map[string][]string{}
	for _, name := range tc.cluster.creates {
		j := tc.cluster.jobs[name]
		key := strings.TrimSpace(j.role + " " + string(j.kind))
		if _, ok := jobs[key]; !ok && j.role != campaignRoleRecall {
			jobs[key] = j.args
		}
	}
	for _, want := range []string{campaignRolePrepare, campaignRoleDerive, "shape first", "shape second", "shape control"} {
		if !slices.Contains(jobs[want], "--dispatch-commit") {
			t.Errorf("the campaign made no %s Job that names its build's commit: %q", want, jobs[want])
		}
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	loadgen := file("bin/loadgen", 0o755, "#!/bin/sh\n"+testLoadgenEnv+"=1 exec '"+binary+"' \"$@\"\n")
	now := time.Now().UTC().Truncate(time.Second)
	var copied map[string]any
	if b, err := os.ReadFile("testdata/mix/copy.json"); err != nil {
		t.Fatal(err)
	} else if err := json.Unmarshal(b, &copied); err != nil {
		t.Fatal(err)
	}
	copied["ready_at"], copied["source"] = stampUTC(now.Add(-10*time.Minute)), map[string]any{"kind": "dump",
		"snapshot_time": stampUTC(now.Add(-3 * time.Hour)), "build_started_at": stampUTC(now.Add(-2 * time.Hour))}
	reuse := file("copy.json", 0o600, copied)
	run := func(t *testing.T, args []string) (string, bool) {
		kubectl := filepath.Join(t.TempDir(), "kubectl")
		if err := os.WriteFile(kubectl, []byte(testClusterKubectl), 0o755); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("bash", append([]string{"cluster/cluster.sh"}, args...)...)
		cmd.Env = append(os.Environ(), "PATH="+filepath.Dir(kubectl)+":"+os.Getenv("PATH"), "LOADTEST_CLUSTER_IN_CLUSTER=1", "LOADTEST_CLUSTER_ROOT="+t.TempDir(),
			"LOADTEST_CLUSTER_LOADGEN="+loadgen, "LOADTEST_CLUSTER_FIXTUREBUCKETS="+loadgen, "LOADTEST_IMAGE=example.invalid/loadtest"+testDigest,
			"LOADTEST_RUN_NAME=example-run", "LOADTEST_JOB_DEADLINE_SECONDS=126000", "LEGION_ISSUE=EXAMPLE-2", "POD_UID=0198c3a2-7d4e-7b61-9f0a-5c2e8d4b1a37")
		out, err := cmd.CombinedOutput()
		if err == nil {
			t.Fatalf("cluster.sh went past a create that kubectl refused:\n%s", out)
		}
		log, err := os.ReadFile(kubectl + ".log")
		if err != nil {
			t.Fatal(err)
		}
		return string(out), bytes.Contains(log, []byte(" create "))
	}
	for key, made := range jobs {
		args := slices.Clone(made)
		for flag, at := range map[string]time.Time{"--delete-after": now.Add(30 * time.Hour), "--start-by": now.Add(12 * time.Hour)} {
			if i := slices.Index(args, flag); i >= 0 {
				args[i+1] = stampUTC(at)
			}
		}
		if i := slices.Index(args, "--reuse-copy"); i >= 0 {
			args[i+1] = reuse
		}
		t.Run(key, func(t *testing.T) {
			t.Parallel()
			if out, created := run(t, args); !created || !strings.Contains(out, "kubectl create of the tool's Job") {
				t.Errorf("cluster.sh did not get to its first create with the campaign's arguments %q:\n%s", args, out)
			}
			if !slices.Contains(args, "--dispatch-commit") {
				return
			}
			if out, created := run(t, dropFlags(args, "--dispatch-commit")); created || !strings.Contains(out, "--dispatch-commit is required") || !strings.Contains(out, "no scratch instance was made") {
				t.Errorf("without --dispatch-commit cluster.sh created %t, want it to refuse before its first create:\n%s", created, out)
			}
		})
	}
}
