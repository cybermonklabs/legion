package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRecallObserveWriterTransport(t *testing.T) {
	get := exec.Command("bash", "-c", `source cluster/recall.sh; printf '%s' "$RECALL_OBSERVE_SH"`)
	script, err := get.Output()
	if err != nil {
		t.Fatal(err)
	}
	grammar, err := exec.Command("bash", "-c", `source cluster/recall.sh; printf '%s' "$RECALL_OBSERVE_AWK"`).Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []string{"valid", "refused", "incomplete", "readiness"} {
		t.Run(scenario, func(t *testing.T) {
			root := t.TempDir()
			source, stage, control, check, private := filepath.Join(root, "source"), filepath.Join(root, "stage"), filepath.Join(root, "control"), filepath.Join(root, "check"), filepath.Join(root, "claim")
			write := func(path, text string) {
				t.Helper()
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(text), 0600); err != nil {
					t.Fatal(err)
				}
			}
			backend := filepath.Join(root, "loadgen")
			if err := os.WriteFile(backend, []byte("#!/bin/sh\n[ \"$1\" = recall-observe ] && [ \"$2\" = -writer-backend ] || exit 77\nexit 0\n"), 0700); err != nil {
				t.Fatal(err)
			}
			launcher := `#!/bin/bash
[ "$1" = observe ] || exit 77
printf '%s\n' "$CB_RECALL_OBSERVATION_ATTEMPT/$CB_RECALL_OBSERVATION_CACHE/$CB_RECALL_OBSERVE_DEADLINE" >"$CB_RECALL_OUT.inputs"
printf 'PRIVATE_CANARY_STDOUT\n'
printf 'PRIVATE_CANARY_STDERR\n' >&2
printf 'O|unit|private_row_canary|setup|rank|0|state|completed|seconds|0|reason|\n'
printf 'O|unit|connections|setup|rank|0|state|incomplete|seconds|0|reason|private_row_canary\n'
if [ "$SCENARIO" = refused ]; then printf 'REFUSED|input|CB_RECALL_FROZEN_AT\n';exit 3;fi
mkdir -m 700 "$CB_RECALL_OUT"
printf '{"kind":"observation_identity","value":"PRIVATE_BACKEND_IDENTITY"}\n' >"$CB_RECALL_OUT/evidence.jsonl"
state=completed outcome=manifest_finished code=0 count=0
if [ "$SCENARIO" = incomplete ];then state=incomplete;outcome=incomplete;code=5;count=unknown;fi
printf 'O|unit|connections|setup|rank|0|state|%s|seconds|0|reason|\nO|count|connections|rows|%s\n' "$state" "$count"
printf 'O|summary|%s|measurement_only|version|%s\nO|end|wall_seconds|0|exit|%s|version|%s\n' "$outcome" "$VERSION" "$code" "$VERSION"
exit "$code"
`
			for _, name := range campaignPreparedFiles {
				text := name + "\n"
				if name == "meaning-recall-check.sh" {
					text = launcher
				}
				write(filepath.Join(source, name), text)
			}
			for _, name := range []string{"meaning-recall.test", "recall-head.txt", "recall-main.txt", "recall-version.txt", "recall-binary.sha256"} {
				write(filepath.Join(stage, name), name+"\n")
			}
			version := strings.Repeat("a", 64)
			write(filepath.Join(control, "observe.env"), fmt.Sprintf("CB_RECALL_OUT=%s\nCB_RECALL_OBSERVATION_ATTEMPT=transport-1\nCB_RECALL_OBSERVATION_CACHE=unknown\nCB_RECALL_OBSERVE_DEADLINE=0.1\nOBS_TRANSFER_SECONDS=5\nOBS_READINESS_SECONDS=5\nOBS_WORK_SECONDS=1\nOBS_STOP_SECONDS=1\nOBS_ESCALATION_SECONDS=2\nOBS_BACKEND_SECONDS=5\nOBS_PERSISTENCE_SECONDS=2\nOBS_APPROVED_EPOCH=%d\nOBS_CLAIM_UID=claim-original\nOBS_POD_UID=pod-original\nSCENARIO=%s\nVERSION=%s\n", filepath.Join(private, "output"), time.Now().Add(time.Minute).Unix(), scenario, version))
			r := observationTestRequest(t)
			r.Attempt = "transport-1"
			r.ClaimUID = "claim-original"
			if err := writeRecallDispositionJSON(filepath.Join(control, "observe.request"), r); err != nil {
				t.Fatal(err)
			}
			ready := "exit 0\n"
			if scenario == "readiness" {
				ready = "exit 1\n"
			}
			write(filepath.Join(control, "observe.ready"), ready)
			write(filepath.Join(control, "observe.public"), string(grammar))
			write(filepath.Join(check, "ready"), "")
			cmd := exec.Command("bash", "-c", string(script))
			cmd.Env = append(os.Environ(), "RECALL_STAGE="+stage, "RECALL_SOURCE="+source, "RECALL_PRIVATE="+private, "RECALL_CONTROL="+control, "RECALL_CHECK="+check, "RECALL_LOADGEN="+backend, "DSN_HOST=192.0.2.1", "DSN_PORT=5432", "DSN_USER=scratch", "DSN_PASSWORD=synthetic")
			output, err := cmd.CombinedOutput()
			want := 0
			if scenario == "refused" {
				want = 3
			}
			if scenario == "incomplete" || scenario == "readiness" {
				want = 5
			}
			code := 0
			if err != nil {
				var exit *exec.ExitError
				if !errors.As(err, &exit) {
					t.Fatal(err)
				}
				code = exit.ExitCode()
			}
			if code != want {
				t.Fatalf("exit=%d want=%d: %s", code, want, output)
			}
			if bytes.Contains(output, []byte("PRIVATE_")) || bytes.Contains(output, []byte("private_row_canary")) || bytes.Contains(output, []byte("V|")) || bytes.Contains(output, []byte("E|")) {
				t.Fatalf("private or qualifying output transported: %s", output)
			}
			actual, readErr := os.ReadFile(filepath.Join(private, "outcome/exit"))
			if scenario == "readiness" {
				if !os.IsNotExist(readErr) {
					t.Fatalf("readiness invented producer exit: %s %v", actual, readErr)
				}
				if _, err := os.Stat(filepath.Join(private, "outcome/setup-exit")); err != nil {
					t.Fatal("readiness setup failure missing")
				}
			} else if readErr != nil || strings.TrimSpace(string(actual)) != fmt.Sprint(want) {
				t.Fatal("actual exit not retained")
			}
			if scenario == "refused" || scenario == "readiness" {
				if _, err := os.Stat(filepath.Join(private, "output/evidence.jsonl")); !os.IsNotExist(err) {
					t.Fatal("preread failure invented evidence")
				}
			} else if !bytes.Contains(output, []byte("O|end|")) {
				t.Fatal("observation O transport missing")
			}
			if _, err := os.Stat(filepath.Join(private, "outcome/intervals.json")); err != nil {
				t.Fatal("writer interval records absent")
			}
		})
	}
}
