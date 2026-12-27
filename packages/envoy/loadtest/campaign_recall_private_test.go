package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestRecallPreparedFilesBindBothIdentities(t *testing.T) {
	dir := t.TempDir()
	var inputs []string
	for _, name := range campaignPreparedFiles {
		testRecallWrite(t, filepath.Join(dir, name), []byte(name+"\n"), 0o600)
		if name != "meaning-recall-check.sh" {
			inputs = append(inputs, filepath.Join(dir, name))
		}
	}
	command := filepath.Join(dir, "meaning-recall-check.sh")
	content, files, err := preparedRecallFiles(command, inputs)
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.New()
	for _, name := range []string{"meaning-recall-check.md", "meaning-recall-check.sh", "api__meaning_recall_check_test.go", "meaning_recall_contract_test.go.txt"} {
		_, _ = hash.Write([]byte(name + "\n"))
	}
	if content != hex.EncodeToString(hash.Sum(nil)) || content == recallVersionHash(files) {
		t.Fatal("ordered content identity was replaced by the filename-map identity")
	}
	v := &campaignRecallVersion{Files: files, ContentVersion: content}
	proof := campaignCheckProof{Version: files, ContentVersion: content, Inputs: recallVersionInputs(false, v)}
	if err := checkProof(proof, false, v); err != nil {
		t.Fatal(err)
	}
	testRecallWrite(t, inputs[0], []byte("mutated original bytes\n"), 0o600)
	changed, changedFiles, err := preparedRecallFiles(command, inputs)
	if err != nil || changed == content || recallVersionHash(changedFiles) == recallVersionHash(files) {
		t.Fatal("mutating an original did not change both source identities")
	}
	if err := checkProof(proof, false, &campaignRecallVersion{Files: changedFiles, ContentVersion: changed}); err == nil {
		t.Fatal("the original dry run proved mutated source")
	}
	for _, bad := range [][]string{inputs[:2], append(append([]string{}, inputs...), inputs[0])} {
		if _, _, err := preparedRecallFiles(command, bad); err == nil {
			t.Fatal("accepted an incomplete or duplicated source-key set")
		}
	}
	proof.ContentVersion = recallVersionHash(files)
	if err := checkProof(proof, false, v); err == nil {
		t.Fatal("accepted the campaign map hash as the ordered content version")
	}
	moved := append([]string{}, inputs...)
	moved[0] = filepath.Join(t.TempDir(), filepath.Base(inputs[0]))
	testRecallWrite(t, moved[0], []byte("different sibling content\n"), 0o600)
	if _, _, err := preparedRecallFiles(command, moved); err == nil {
		t.Fatal("accepted an input outside the unchanged launcher's source directory")
	}
}

func testRecallWrite(t *testing.T, path string, data []byte, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, mode); err != nil {
		t.Fatal(err)
	}
}

const testPrivateRecallLauncher = `#!/usr/bin/env bash
set -u
if [ "$SCENARIO" = early-refusal ]; then echo 'REFUSED|input|CB_RECALL_FROZEN_AT'; exit 3; fi
mkdir -m 700 "$CB_RECALL_OUT" || exit 2
printf '{"kind":"identity","value":{"head":"%s","main":"%s","version":"%s","hashes":%s,"binary_sha256":"%s"}}\n' "$CB_RECALL_HEAD_SHA" "$CB_RECALL_MAIN_SHA" "$VERSION" "$HASHES" "$CB_RECALL_BINARY_SHA256" >"$CB_RECALL_OUT/evidence.jsonl"
printf 'PRIVATE_CANARY_STDOUT\n'
printf 'PRIVATE_CANARY_STDERR\n' >&2
if [ "$SCENARIO" = readiness-stop ]; then echo 'STOPPED|not_ready|meaning_vectors_fill'; exit 4; fi
if [ "$SCENARIO" = sessions ]; then
  printf '%s\n' "$CB_RECALL_COPY_DSN" >"$CB_RECALL_OUT/dsn"
  cp "${CB_RECALL_OUT%/output}/outcome/monitor.json" "$CB_RECALL_OUT/monitor-before" 2>/dev/null
  printf 'M|head|%s|main|%s|multiple|1|version|%s\nV|pass\nE|wall_seconds|1|exit|0|version|%s\n' "$CB_RECALL_HEAD_SHA" "$CB_RECALL_MAIN_SHA" "$VERSION" "$VERSION"
  date +%s.%N >"$CB_RECALL_OUT/check-ended"
  exit 0
fi
if [ "$SCENARIO" = cancel ] || [ "$SCENARIO" = deadline ]; then
  [ "$SCENARIO" != deadline ] || trap '' TERM
  printf '%s\n' "$$" >"$CB_RECALL_OUT/pid"
  sleep 2
  exit 99
fi
if [ "$SCENARIO" = limit ] || [ "$SCENARIO" = limit-not-stopped ]; then
  printf '%s\n' "$$" >"$CB_RECALL_OUT/pid"
  date +%s.%N >"$CB_RECALL_OUT/check-started"
  printf 'M|head|%s|main|%s|multiple|1|version|%s\n' "$CB_RECALL_HEAD_SHA" "$CB_RECALL_MAIN_SHA" "$VERSION"
  for unit in 1 2 3; do printf 'U|issue|case_%s|every|1.0|0.5|0.0\n' "$unit"; done
  if [ "$SCENARIO" = limit ]; then
    trap 'date +%s.%N >"$CB_RECALL_OUT/interrupted"; sleep 1; printf "U|issue|case_4|every|1.0|0.5|0.0\n"; for unit in connections setup issue_none_every_1; do printf "O|unit|%s|setup|rank|0|state|completed|seconds|1.000000|reason|\n" "$unit"; done; printf "O|unit|issue_none_every_2|search|rank|0|state|incomplete|seconds|1.000000|reason|canceled\nO|unit|report|report|rank|0|state|unstarted|seconds|0.000000|reason|\nO|summary|incomplete|measurement_only|version|%s\nE|wall_seconds|3|exit|5|version|%s\n" "$VERSION" "$VERSION"; echo PRIVATE_CANARY_CLEANUP >&2; exit 5' TERM
  else
    trap 'date +%s.%N >"$CB_RECALL_OUT/interrupted"' TERM
  fi
  while [ "$SECONDS" -lt 15 ]; do sleep 0.1; done
  printf 'V|pass\nE|wall_seconds|15|exit|0|version|%s\n' "$VERSION"
  exit 0
fi
for kind in snapshot queries counted exact form; do printf '{"kind":"%s","value":"PRIVATE_CANARY_ROW_VECTOR"}\n' "$kind" >>"$CB_RECALL_OUT/evidence.jsonl"; done
printf 'M|head|%s|main|%s|multiple|1|version|%s\n' "$CB_RECALL_HEAD_SHA" "$CB_RECALL_MAIN_SHA" "$VERSION"
verdict=pass
case "$SCENARIO" in miss|invalid|no_proof) verdict=$SCENARIO ;; esac
printf 'V|%s\nE|wall_seconds|1|exit|0|version|%s\n' "$verdict" "$VERSION"
`

type testRecallPod struct {
	cmd     *exec.Cmd
	output  *bytes.Buffer
	root    string
	control string
	private string
	env     string
	version string
}

const testRecallApplication = "a56-run:de63bfecbe9e3822"

func startTestRecallPod(t *testing.T, scenario, limit string) testRecallPod {
	t.Helper()
	script, err := exec.Command("bash", "-c", `source cluster/recall.sh; printf '%s' "$RECALL_PREPARED_SH"`).Output()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	source, stage, control, check, private := filepath.Join(root, "source"), filepath.Join(root, "stage"), filepath.Join(root, "control"), filepath.Join(root, "check"), filepath.Join(root, "claim")
	var inputs []string
	for _, name := range campaignPreparedFiles {
		data := []byte(name + "\n")
		if name == "meaning-recall-check.sh" {
			data = []byte(testPrivateRecallLauncher)
		}
		testRecallWrite(t, filepath.Join(source, name), data, 0o600)
		if name != "meaning-recall-check.sh" {
			inputs = append(inputs, filepath.Join(source, name))
		}
	}
	version, files, err := preparedRecallFiles(filepath.Join(source, "meaning-recall-check.sh"), inputs)
	if err != nil {
		t.Fatal(err)
	}
	head, main := strings.Repeat("a", 40), strings.Repeat("b", 40)
	for name, data := range map[string]string{"meaning-recall.test": "synthetic executable\n", "recall-head.txt": head, "recall-main.txt": main, "recall-version.txt": version + "  -", "recall-binary.sha256": "synthetic receipt\n"} {
		testRecallWrite(t, filepath.Join(stage, name), []byte(data), 0o600)
	}
	binary, _ := sha256File(filepath.Join(stage, "meaning-recall.test"))
	hashes, _ := json.Marshal(files)
	env := fmt.Sprintf("CB_RECALL_OUT=%s\nCB_RECALL_FILES=%s\nCB_RECALL_HEAD_SHA=%s\nCB_RECALL_MAIN_SHA=%s\nCB_RECALL_BINARY_SHA256=%s\nVERSION=%s\nHASHES=%s\nSCENARIO=%s\n", filepath.Join(private, "output"), source, head, main, binary, version, hashes, scenario)
	testRecallWrite(t, filepath.Join(control, "recall.env"), []byte(env), 0o600)
	if limit != "" {
		testRecallWrite(t, filepath.Join(control, "recall.limit"), []byte(limit+"\n"), 0o600)
	}
	testRecallWrite(t, filepath.Join(control, "recall.sessions"), []byte(`{"schema":"recall-sessions-request-v1","attempt":"lt-prepared-rc1","application":"`+testRecallApplication+
		`","target":{"instance":"prepared-instance","address":"192.0.2.1","production_address":"192.0.2.9","instance_prefix":"prepared-","neighbour_prefix":"nbr_"},"seconds":30}`+"\n"), 0o600)
	loadgen := filepath.Join(root, "loadgen")
	testRecallWrite(t, loadgen, []byte(`#!/bin/bash
printf '%s PGHOST=%s PGUSER=%s PGDATABASE=%s %s\n' "$(date +%s.%N)" "$PGHOST" "$PGUSER" "$PGDATABASE" "$*" >>"`+filepath.Join(root, "loadgen.calls")+`"
printf '{"schema":"fake-confirmation"}\n' >"`+filepath.Join(private, "outcome", "monitor.json")+`"
`), 0o700)
	if scenario != "pod-loss" && scenario != "prestart-cancel" {
		testRecallWrite(t, filepath.Join(check, "ready"), nil, 0o600)
	}
	cmd := exec.Command("bash", "-c", string(script))
	cmd.Env = append(os.Environ(), "RECALL_STAGE="+stage, "RECALL_SOURCE="+source, "RECALL_PRIVATE="+private, "RECALL_CONTROL="+control, "RECALL_CHECK="+check, "RECALL_LOADGEN="+loadgen, "DSN_HOST=192.0.2.1", "DSN_PORT=5432", "DSN_USER=copy", "DSN_PASSWORD=synthetic")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	output := &bytes.Buffer{}
	cmd.Stdout, cmd.Stderr = output, output
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if data, err := os.ReadFile(filepath.Join(private, "output", "pid")); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil {
				_ = syscall.Kill(-pid, syscall.SIGKILL)
			}
		}
	})
	return testRecallPod{cmd: cmd, output: output, root: root, control: control, private: private, env: env, version: version}
}

func TestRecallPreparedPodLifecycle(t *testing.T) {
	for _, scenario := range []string{"success", "miss", "invalid", "no_proof", "early-refusal", "readiness-stop", "cancel", "deadline", "pod-loss", "prestart-cancel"} {
		t.Run(scenario, func(t *testing.T) {
			pod := startTestRecallPod(t, scenario, "")
			cmd, output, private := pod.cmd, pod.output, pod.private
			if scenario == "cancel" || scenario == "deadline" || scenario == "pod-loss" || scenario == "prestart-cancel" {
				marker := filepath.Join(private, "output", "pid")
				if scenario == "pod-loss" || scenario == "prestart-cancel" {
					marker = filepath.Join(private, "outcome", "started")
				}
				testwait.Eventually(t, "synthetic pod reached its interrupted phase", func() bool {
					_, err := os.Stat(marker)
					return err == nil
				})
				if scenario == "cancel" || scenario == "prestart-cancel" {
					_ = cmd.Process.Signal(syscall.SIGTERM)
				} else {
					if scenario == "deadline" {
						_ = cmd.Process.Signal(syscall.SIGTERM)
						testwait.Eventually(t, "wrapper received the deadline TERM", func() bool {
							data, err := os.ReadFile(filepath.Join(private, "outcome", "signal"))
							return err == nil && strings.TrimSpace(string(data)) == "TERM"
						})
					}
					_ = cmd.Process.Kill()
				}
			}
			err := cmd.Wait()
			completed := scenario == "success" || scenario == "miss" || scenario == "invalid" || scenario == "no_proof"
			if completed && err != nil {
				t.Fatalf("%s: %v: %s", scenario, err, output)
			}
			if !completed && err == nil {
				t.Fatal("the interrupted or refused check succeeded")
			}
			if strings.Contains(output.String(), "PRIVATE_CANARY") {
				t.Fatal("private output reached the pod log")
			}
			evidence := filepath.Join(private, "output", "evidence.jsonl")
			_, statErr := os.Stat(evidence)
			if scenario == "early-refusal" || scenario == "pod-loss" || scenario == "prestart-cancel" {
				if !os.IsNotExist(statErr) {
					t.Fatal("fabricated early evidence")
				}
			} else if statErr != nil {
				t.Fatal("lost produced private evidence")
			}
			if scenario == "prestart-cancel" {
				code, err := os.ReadFile(filepath.Join(private, "outcome", "exit"))
				if err != nil || strings.TrimSpace(string(code)) != "143" {
					t.Fatalf("cancellation before launch lost its actual exit receipt: exit=%q read=%v output=%s", code, err, output)
				}
			}
			if completed {
				verdict := scenario
				if scenario == "success" {
					verdict = "pass"
				}
				if !strings.Contains(output.String(), "V|"+verdict+"\n") {
					t.Fatal("safe protocol verdict was lost")
				}
				for _, name := range []string{"source/meaning-recall-check.sh", "executable/meaning-recall.test", "outcome/stdout", "outcome/stderr", "outcome/exit"} {
					if _, err := os.Stat(filepath.Join(private, name)); err != nil {
						t.Fatal(err)
					}
				}
			}
			if err := filepath.WalkDir(private, func(path string, entry os.DirEntry, err error) error {
				if err != nil {
					return err
				}
				info, err := entry.Info()
				if err != nil {
					return err
				}
				want := os.FileMode(0o600)
				if entry.IsDir() {
					want = 0o700
				}
				if info.Mode().Perm() != want {
					return fmt.Errorf("%s: mode %o, want %o", path, info.Mode().Perm(), want)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

type testRecallLimit struct {
	Seconds     int  `json:"seconds"`
	Elapsed     int  `json:"elapsed"`
	StopSeconds int  `json:"stop_seconds"`
	StopElapsed int  `json:"stop_elapsed"`
	Stopped     bool `json:"stopped"`
	Units       int  `json:"units"`
}

func testRecallOutcome(t *testing.T, log string, code int, env, version string) (outcome, reason string, limit *testRecallLimit) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "recall.log")
	testRecallWrite(t, path, []byte(log), 0o600)
	out, err := exec.Command("bash", "-c", `source cluster/scratch.sh; recall_outcome "$1" "$2" "" "$3" yes "" "$4"`, "recall-outcome", path, strconv.Itoa(code), env, version).Output()
	if err != nil {
		t.Fatalf("recall_outcome: %v", err)
	}
	var rec struct {
		Outcome string           `json:"outcome"`
		Reason  string           `json:"reason"`
		Limit   *testRecallLimit `json:"limit"`
	}
	if err := json.Unmarshal(out, &rec); err != nil {
		t.Fatalf("recall_outcome wrote %s: %v", out, err)
	}
	return rec.Outcome, rec.Reason, rec.Limit
}

func testRecallSeconds(t *testing.T, path string) float64 {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	seconds, err := strconv.ParseFloat(strings.TrimSpace(string(data)), 64)
	if err != nil {
		t.Fatal(err)
	}
	return seconds
}

func TestRecallPreparedCheckLimit(t *testing.T) {
	for _, tc := range []struct {
		scenario, limit string
		exit            int
		want            testRecallLimit
	}{
		{scenario: "limit", limit: "2 5", exit: 5, want: testRecallLimit{Seconds: 2, StopSeconds: 5, Stopped: true, Units: 3}},
		{scenario: "limit-not-stopped", limit: "2 2", exit: 137, want: testRecallLimit{Seconds: 2, StopSeconds: 2, Units: 0}},
		{scenario: "success", limit: "30 5"},
	} {
		t.Run(tc.scenario, func(t *testing.T) {
			began := time.Now()
			pod := startTestRecallPod(t, tc.scenario, tc.limit)
			err := pod.cmd.Wait()
			took := time.Since(began)
			code := 0
			if exit := (*exec.ExitError)(nil); errors.As(err, &exit) {
				code = exit.ExitCode()
			} else if err != nil {
				t.Fatal(err)
			}
			public := pod.output.String()
			if code != tc.exit {
				t.Fatalf("the writer exited %d, want the check's %d; it printed:\n%s", code, tc.exit, public)
			}
			if strings.Contains(public, "PRIVATE_CANARY") {
				t.Fatal("private output reached the pod log")
			}
			read := func(name string) string {
				t.Helper()
				data, err := os.ReadFile(filepath.Join(pod.private, name))
				if err != nil {
					t.Fatalf("the writer did not retain %s: %v", name, err)
				}
				return string(data)
			}
			for _, name := range []string{"outcome/started", "outcome/ended", "outcome/free_bytes", "output/evidence.jsonl"} {
				read(name)
			}
			if got := strings.TrimSpace(read("outcome/exit")); got != strconv.Itoa(tc.exit) {
				t.Errorf("the exit receipt is %q, want the check's %d", got, tc.exit)
			}
			if !strings.Contains(read("outcome/stdout"), "PRIVATE_CANARY_STDOUT") || !strings.Contains(read("outcome/stderr"), "PRIVATE_CANARY_STDERR") {
				t.Error("the raw stdout or stderr was not retained privately")
			}
			var limits []string
			for _, line := range strings.Split(public, "\n") {
				if strings.HasPrefix(line, "LIMIT|") {
					limits = append(limits, line)
				}
			}
			outcome, reason, limit := testRecallOutcome(t, public, code, pod.env, pod.version)
			if tc.scenario == "success" {
				if len(limits) != 0 || outcome != "pass" || limit != nil {
					t.Errorf("a check that ended before its limit printed %q and was recorded %s (%s), limit %+v; want no LIMIT line and its pass", limits, outcome, reason, limit)
				}
				if !strings.Contains(read("outcome/artifacts"), "absent outcome/signal") {
					t.Error("a check that ended before its limit left a limit record")
				}
				if took > 20*time.Second {
					t.Errorf("the writer took %s for a check that ended at once, held by its 30 s limit", took)
				}
				return
			}
			if at := testRecallSeconds(t, filepath.Join(pod.private, "output", "interrupted")) - testRecallSeconds(t, filepath.Join(pod.private, "output", "check-started")); at < 1.5 || at > 3 {
				t.Errorf("the check received SIGINT %.2f s after it started, want it at its 2 s limit", at)
			}
			if len(limits) != 1 {
				t.Fatalf("the public log holds %d LIMIT lines, want one; it printed:\n%s", len(limits), public)
			}
			fields := strings.Split(limits[0], "|")
			if len(fields) != 13 {
				t.Fatalf("the LIMIT line %q does not have six named numbers", limits[0])
			}
			named := map[string]int{}
			for i := 1; i+1 < len(fields); i += 2 {
				n, err := strconv.Atoi(fields[i+1])
				if err != nil {
					t.Fatalf("the LIMIT line %q holds a value that is not a whole number: %v", limits[0], err)
				}
				named[fields[i]] = n
			}
			got := testRecallLimit{Seconds: named["seconds"], Elapsed: named["elapsed"], StopSeconds: named["stop_seconds"], StopElapsed: named["stop_elapsed"], Stopped: named["stopped"] == 1, Units: named["units"]}
			if got.Seconds != tc.want.Seconds || got.StopSeconds != tc.want.StopSeconds || got.Stopped != tc.want.Stopped || got.Units != tc.want.Units {
				t.Errorf("the LIMIT line is %q, want limit %d s, stop reserve %d s, stopped %t and %d completed units", limits[0], tc.want.Seconds, tc.want.StopSeconds, tc.want.Stopped, tc.want.Units)
			}
			if got.StopElapsed < 1 || got.StopElapsed > tc.want.StopSeconds+2 || got.Elapsed < 3 || got.Elapsed > got.Seconds+got.StopElapsed+2 {
				t.Errorf("the LIMIT line %q records a stop wait of %d s and a check of %d s, want the wait within its %d s bound and the check's limit plus that wait", limits[0], got.StopElapsed, got.Elapsed, tc.want.StopSeconds)
			}
			if took > 12*time.Second {
				t.Errorf("the writer took %s, past its limit and the bound before SIGKILL", took)
			}
			interrupted := testRecallSeconds(t, filepath.Join(pod.private, "output", "interrupted"))
			if killedAfter := float64(began.Add(took).UnixNano())/1e9 - interrupted; !tc.want.Stopped && killedAfter < float64(tc.want.StopSeconds) {
				t.Errorf("the writer ended %.2f s after the check's SIGTERM, so its SIGKILL came before the %d s bound", killedAfter, tc.want.StopSeconds)
			}
			signal := read("outcome/signal")
			if !strings.Contains(signal, "TERM\n") || strings.Contains(signal, "INT\n") || !strings.Contains(signal, limits[0]+"\n") || !strings.Contains(read("outcome/artifacts"), "present outcome/signal") {
				t.Errorf("the private limit record is %q, want the TERM it sent and the LIMIT line, listed in the inventory", signal)
			}
			if tc.want.Stopped {
				cleanup := []string{"U|issue|case_4|every|1.0|0.5|0.0", "E|wall_seconds|3|exit|5|version|" + pod.version}
				for _, line := range cleanup {
					if !strings.Contains(public, line+"\n") || !strings.Contains(read("outcome/stdout"), line+"\n") {
						t.Errorf("the record %q that the check printed while it stopped was lost: the writer did not wait for the check", line)
					}
				}
				if !strings.Contains(read("outcome/stderr"), "PRIVATE_CANARY_CLEANUP") {
					t.Error("the stopping check's raw stderr was not retained")
				}
				if strings.Contains(signal, "KILL") {
					t.Error("a check that stopped within its bound was sent SIGKILL")
				}
			} else if !strings.Contains(signal, "KILL\n") {
				t.Errorf("the private limit record is %q, want the SIGKILL sent once the bound ran out", signal)
			}
			if strings.Contains(public, "V|") {
				t.Error("a check cancelled at its limit printed a verdict")
			}
			if outcome != "incomplete_at_limit" || limit == nil || *limit != got {
				t.Fatalf("recall_outcome recorded %s (%s) with limit %+v, want incomplete_at_limit with the LIMIT line's %+v", outcome, reason, limit, got)
			}
			for _, part := range []string{fmt.Sprintf("limit of %d s", got.Seconds), fmt.Sprintf("%d s from its start", got.Elapsed), fmt.Sprintf("%d completed units", got.Units)} {
				if !strings.Contains(reason, part) {
					t.Errorf("the reason %q does not name %q", reason, part)
				}
			}
		})
	}
}

func TestRecallPreparedTagsTheCheckSessionsAndConfirmsThemAfterItEnds(t *testing.T) {
	pod := startTestRecallPod(t, "sessions", "")
	if err := pod.cmd.Wait(); err != nil {
		t.Fatalf("the writer of a passing check failed: %v: %s", err, pod.output)
	}
	read := func(path string) string {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	if dsn := read(filepath.Join(pod.private, "output", "dsn")); !strings.Contains(dsn, "application_name='"+testRecallApplication+"'") {
		t.Errorf("the check connected with %q, want its attempt's application_name %s", strings.ReplaceAll(dsn, "synthetic", "<password>"), testRecallApplication)
	}
	if before := read(filepath.Join(pod.private, "output", "monitor-before")); !strings.Contains(before, testRecallApplication) {
		t.Errorf("the claim held %q when the check started, want the attempt's tag %s recorded before it", before, testRecallApplication)
	}
	calls := strings.Split(strings.TrimSpace(read(filepath.Join(pod.root, "loadgen.calls"))), "\n")
	want := fmt.Sprintf("PGHOST=192.0.2.1 PGUSER=copy PGDATABASE=dispatch recall-sessions -request %s -private %s", filepath.Join(pod.control, "recall.sessions"), pod.private)
	if len(calls) != 1 || !strings.HasSuffix(calls[0], " "+want) {
		t.Fatalf("the writer confirmed the check's sessions with %q, want one %q through the scratch login", calls, want)
	}
	at, err := strconv.ParseFloat(strings.Fields(calls[0])[0], 64)
	if err != nil {
		t.Fatal(err)
	}
	if ended := testRecallSeconds(t, filepath.Join(pod.private, "output", "check-ended")); at < ended {
		t.Errorf("the writer confirmed the check's sessions at %.3f, before the check ended at %.3f", at, ended)
	}
	if !strings.Contains(read(filepath.Join(pod.private, "outcome", "artifacts")), "present outcome/monitor.json") {
		t.Error("the session receipt is missing from the claim's inventory")
	}
}

func TestRecallPrivateCollectionControls(t *testing.T) {
	for _, scenario := range []string{"success", "absent", "collector-failure", "stream-interruption", "full", "hash-mismatch"} {
		t.Run(scenario, func(t *testing.T) {
			root := t.TempDir()
			claim := filepath.Join(root, "claim")
			private := []byte("{\"kind\":\"identity\",\"value\":{}}\n{\"kind\":\"queries\",\"value\":\"PRIVATE_CANARY_ROW_VECTOR\"}\n")
			if scenario != "absent" {
				testRecallWrite(t, filepath.Join(claim, "output", "evidence.jsonl"), private, 0o600)
			}
			testRecallWrite(t, filepath.Join(claim, "outcome", "stderr"), []byte("PRIVATE_CANARY_STDERR\n"), 0o600)
			bin := filepath.Join(root, "bin")
			calls := filepath.Join(root, "calls")
			fake := `#!/bin/bash
printf '%s\n' "$*" >>"$RECALL_CALLS"
case " $* " in
 *" create -f - " ) cat >/dev/null; exit 0 ;;
 *" delete pod "* ) exit 0 ;;
 *" wait "* ) [ "$RECALL_SCENARIO" != collector-failure ]; exit $? ;;
 *" exec "* )
   case " $* " in
     *" recall-stat "* )
       printf 'space %s\n' "$([ "$RECALL_SCENARIO" = full ] && echo 0 || echo 1024)"
       for path in outcome/stderr output/evidence.jsonl; do
         [ -f "$RECALL_CLAIM/$path" ] || continue
         sum=$(sha256sum "$RECALL_CLAIM/$path"); sum=${sum%% *}
         [ "$RECALL_SCENARIO" != hash-mismatch ] || sum=ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff
         printf 'file %s %s %s\n' "$path" "$(wc -c <"$RECALL_CLAIM/$path")" "$sum"
       done ;;
     *" cat "* )
       path=${!#}; path=${path#/work/recall-private/}
       cat "$RECALL_CLAIM/$path"
       [ "$RECALL_SCENARIO" != stream-interruption ] || exit 1 ;;
     *) exit 2 ;;
   esac ;;
 *) exit 2 ;;
esac
`
			testRecallWrite(t, filepath.Join(bin, "kubectl"), []byte(fake), 0o700)
			t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
			t.Setenv("RECALL_CLAIM", claim)
			t.Setenv("RECALL_CALLS", calls)
			t.Setenv("RECALL_SCENARIO", scenario)
			k := kubeCampaignCluster{cfg: campaignConfig{Namespace: "example", Repo: filepath.Join(root, "repository"), Image: "example.invalid/loadtest@sha256:" + strings.Repeat("0", 64)}, dir: root}
			dst := filepath.Join(root, "private", "attempt")
			receipt, err := k.collectRecall(context.Background(), "attempt-evidence", dst)
			bad := scenario == "collector-failure" || scenario == "stream-interruption" || scenario == "hash-mismatch"
			if bad != (err != nil) {
				t.Fatalf("collection receipt %+v: %v", receipt, err)
			}
			if bad {
				t.Setenv("RECALL_SCENARIO", "success")
				receipt, err = k.collectRecall(context.Background(), "attempt-evidence", dst)
				if err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "absent" {
				if !receipt.Absent {
					t.Fatal("early absence was not recorded")
				}
			} else {
				got, err := os.ReadFile(filepath.Join(dst, "output", "evidence.jsonl"))
				if err != nil || !bytes.Equal(got, private) || receipt.Rows != 2 || receipt.Bytes != int64(len(private)) {
					t.Fatal("collected private bytes or receipt changed")
				}
				info, _ := os.Stat(filepath.Join(dst, "output", "evidence.jsonl"))
				if info.Mode().Perm() != 0o600 {
					t.Fatal("private file mode is not 0600")
				}
			}
			if scenario == "full" && (!receipt.Full || receipt.qualifies()) {
				t.Fatal("a full claim can qualify")
			}
			public, _ := json.Marshal(receipt)
			log, _ := os.ReadFile(calls)
			if strings.Contains(string(public)+string(log), "PRIVATE_CANARY") || strings.Contains(string(log), "delete pvc") || strings.Contains(string(log), "job-files") {
				t.Fatal("private bytes disclosed, framed, or claim deleted")
			}
		})
	}
}
