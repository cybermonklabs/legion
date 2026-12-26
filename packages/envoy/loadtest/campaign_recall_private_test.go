package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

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
if [ "$SCENARIO" = cancel ] || [ "$SCENARIO" = deadline ]; then
  [ "$SCENARIO" != deadline ] || trap '' TERM
  printf '%s\n' "$$" >"$CB_RECALL_OUT/pid"
  sleep 2
  exit 99
fi
for kind in snapshot queries counted exact form; do printf '{"kind":"%s","value":"PRIVATE_CANARY_ROW_VECTOR"}\n' "$kind" >>"$CB_RECALL_OUT/evidence.jsonl"; done
printf 'M|head|%s|main|%s|multiple|1|version|%s\n' "$CB_RECALL_HEAD_SHA" "$CB_RECALL_MAIN_SHA" "$VERSION"
verdict=pass
case "$SCENARIO" in miss|invalid|no_proof) verdict=$SCENARIO ;; esac
printf 'V|%s\nE|wall_seconds|1|exit|0|version|%s\n' "$verdict" "$VERSION"
`

func TestRecallPreparedPodLifecycle(t *testing.T) {
	get := exec.Command("bash", "-c", `source cluster/recall.sh; printf '%s' "$RECALL_PREPARED_SH"`)
	script, err := get.Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []string{"success", "miss", "invalid", "no_proof", "early-refusal", "readiness-stop", "cancel", "deadline", "pod-loss", "prestart-cancel"} {
		t.Run(scenario, func(t *testing.T) {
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
			env := fmt.Sprintf("CB_RECALL_OUT=%s\nCB_RECALL_HEAD_SHA=%s\nCB_RECALL_MAIN_SHA=%s\nCB_RECALL_BINARY_SHA256=%s\nVERSION=%s\nHASHES=%s\nSCENARIO=%s\n", filepath.Join(private, "output"), head, main, binary, version, hashes, scenario)
			testRecallWrite(t, filepath.Join(control, "recall.env"), []byte(env), 0o600)
			if scenario != "pod-loss" && scenario != "prestart-cancel" {
				testRecallWrite(t, filepath.Join(check, "ready"), nil, 0o600)
			}
			cmd := exec.Command("bash", "-c", string(script))
			cmd.Env = append(os.Environ(), "RECALL_STAGE="+stage, "RECALL_SOURCE="+source, "RECALL_PRIVATE="+private, "RECALL_CONTROL="+control, "RECALL_CHECK="+check, "DSN_HOST=192.0.2.1", "DSN_PORT=5432", "DSN_USER=copy", "DSN_PASSWORD=synthetic")
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			var output bytes.Buffer
			cmd.Stdout, cmd.Stderr = &output, &output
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
			err = cmd.Wait()
			completed := scenario == "success" || scenario == "miss" || scenario == "invalid" || scenario == "no_proof"
			if completed && err != nil {
				t.Fatalf("%s: %v: %s", scenario, err, &output)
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
					t.Fatalf("cancellation before launch lost its actual exit receipt: exit=%q read=%v output=%s", code, err, &output)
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
