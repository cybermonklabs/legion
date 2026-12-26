package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRecallObserveBackendReceiptBindsPrivateEvidence(t *testing.T) {
	for _, scenario := range []string{"omitted", "altered", "cache", "work", "source"} {
		t.Run(scenario, func(t *testing.T) {
			r := observationTestRequest(t)
			f := observationTestFake(r)
			if scenario == "omitted" || scenario == "altered" {
				backend := observationTestBackend(r)
				row, err := json.Marshal(map[string]any{"kind": "observation_backend_identity", "value": backend})
				if err != nil {
					t.Fatal(err)
				}
				f.source["output/evidence.jsonl"] = append(f.source["output/evidence.jsonl"], append(row, '\n')...)
				if scenario == "altered" {
					backend.BackendStart = backend.BackendStart.Add(time.Second)
					now := time.Now().UTC()
					monitor := recallObserveMonitor{Schema: "recall-observation-monitor-v1", Attempt: r.Attempt, ClaimUID: "claim-original", StartedAt: now, EndedAt: now, Summary: recallObserveBackendReceipt{Schema: "recall-observation-backends-v1", Attempt: r.Attempt, Terminal: 1}, Backends: []recallObservePrivateBackend{{Backend: backend, State: "terminal"}}}
					data, err := json.Marshal(monitor)
					if err != nil {
						t.Fatal(err)
					}
					f.source["outcome/monitor.json"] = data
				}
			} else {
				var row struct {
					Kind  string         `json:"kind"`
					Value map[string]any `json:"value"`
				}
				if err := json.Unmarshal(bytes.TrimSpace(f.source["output/evidence.jsonl"]), &row); err != nil {
					t.Fatal(err)
				}
				switch scenario {
				case "cache":
					row.Value["cache_state"] = "warm_asserted"
				case "work":
					row.Value["work_seconds"] = 1
				case "source":
					row.Value["hashes"] = map[string]string{}
				}
				data, err := json.Marshal(row)
				if err != nil {
					t.Fatal(err)
				}
				f.source["output/evidence.jsonl"] = append(data, '\n')
			}
			rec, err := recallObserve(context.Background(), t.TempDir(), r, false, f, &bytes.Buffer{})
			if err == nil || rec.HostResumePermitted || !rec.ClaimRetained {
				t.Fatalf("unbound evidence cleared host hold: %+v %v", rec, err)
			}
		})
	}
}

func TestRecallObserveCollectionRejectsTraversalAndSymlinkParents(t *testing.T) {
	for _, scenario := range []string{"traversal", "parent-symlink", "file-symlink"} {
		t.Run(scenario, func(t *testing.T) {
			root, outside := t.TempDir(), t.TempDir()
			data := []byte("private bytes")
			if err := os.WriteFile(filepath.Join(outside, "stdout"), data, 0600); err != nil {
				t.Fatal(err)
			}
			name := "outcome/stdout"
			switch scenario {
			case "traversal":
				name = "outcome/../stdout"
			case "parent-symlink":
				if err := os.Symlink(outside, filepath.Join(root, "outcome")); err != nil {
					t.Fatal(err)
				}
			case "file-symlink":
				if err := os.Mkdir(filepath.Join(root, "outcome"), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(filepath.Join(outside, "stdout"), filepath.Join(root, name)); err != nil {
					t.Fatal(err)
				}
			}
			files := []recallCollectedFile{{Name: name, Bytes: int64(len(data)), SHA256: recallDispositionSHA256(data)}}
			if verifyRecallObserveFiles(root, files) == nil {
				t.Fatal("unsafe artifact path accepted")
			}
		})
	}
}

func TestRecallObservePublicGrammarRejectsPrivateTokens(t *testing.T) {
	r := observationTestRequest(t)
	for _, line := range []string{
		"O|unit|private_row_canary|setup|rank|0|state|completed|seconds|0|reason|",
		"O|unit|connections|setup|rank|0|state|incomplete|seconds|0|reason|private_row_canary",
		"O|unit|connections|setup|rank|0|state|completed|seconds|NaN|reason|",
		"O|unit|connections|setup|rank|0|state|completed|seconds|0|reason|\nO|count|connections|private_row_canary|1",
	} {
		code := 5
		if _, err := parseRecallObserveProtocol(strings.NewReader(line+"\n"), r.ContentVersion, &code); err == nil {
			t.Fatalf("private/invalid token accepted: %s", line)
		}
	}
}

func TestRecallObserveBoundUsesApprovedLifetime(t *testing.T) {
	r := observationTestRequest(t)
	r.ApprovedUntil = time.Now().Add(time.Second)
	ctx, cancel := recallObserveBounded(context.Background(), r, time.Hour)
	defer cancel()
	deadline, ok := ctx.Deadline()
	if !ok || !deadline.Equal(r.ApprovedUntil) {
		t.Fatalf("interval exceeded approved lifetime: %v", deadline)
	}
	r.ApprovedUntil = time.Now().Add(-time.Second)
	ctx, cancel = recallObserveBounded(context.Background(), r, time.Hour)
	defer cancel()
	if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatal("expired recovery context remained live")
	}
}

func TestRecallObserveReadinessFailureIsNotProducerExit(t *testing.T) {
	r := observationTestRequest(t)
	f := observationTestFake(r)
	*f.terminal.ExitStatus = 5
	f.terminal.Condition = "Failed"
	f.source = map[string][]byte{"outcome/setup-exit": []byte("readiness 1\n"), "outcome/ready.log": []byte("not ready")}
	rec, err := recallObserve(context.Background(), t.TempDir(), r, false, f, &bytes.Buffer{})
	var status exitStatusError
	if !errors.As(err, &status) || status.status != 5 || rec.HostResumePermitted || !rec.EvidenceAbsent || rec.Protocol.Outcome != "" {
		t.Fatalf("readiness became producer outcome: %+v %v", rec, err)
	}
}

func TestRecallObserveCollectionRecoveryAfterHostExpiry(t *testing.T) {
	r := observationTestRequest(t)
	f := observationTestFake(r)
	f.collectionErr = errors.New("collector interrupted")
	dir := t.TempDir()
	if _, err := recallObserve(context.Background(), dir, r, false, f, &bytes.Buffer{}); err == nil {
		t.Fatal("interrupted collection succeeded")
	}
	var journal recallObserveJournal
	if _, err := readRecallDispositionJSON(filepath.Join(dir, "journal.json"), &journal); err != nil {
		t.Fatal(err)
	}
	expired := time.Now().Add(-time.Second).UTC()
	journal.Request.ApprovedUntil = expired
	journal.Receipt.ApprovedUntil = expired
	journal.Receipt.Terminal.Condition = "Lost"
	journal.Receipt.Terminal.ExitStatus = nil
	if err := writeRecallDispositionJSON(filepath.Join(dir, "journal.json"), journal); err != nil {
		t.Fatal(err)
	}
	delete(f.source, "outcome/monitor.json")
	f.terminal.Condition = "Lost"
	f.collectionErr = nil
	before := len(f.calls)
	rec, err := recallObserve(context.Background(), dir, recallObserveRequest{}, true, f, &bytes.Buffer{})
	var status exitStatusError
	if !errors.As(err, &status) || status.status != 5 || rec.Collection == nil || rec.HostResumePermitted || rec.BackendsUnknown == 0 {
		t.Fatalf("post-expiry collection did not preserve loss: %+v %v", rec, err)
	}
	if rec.Intervals["collection"].Status != "completed" || rec.Intervals["collection"].Source != "manager_recovery" || !rec.ApprovedUntil.Equal(expired) {
		t.Fatalf("recovery fabricated lifetime or timing: %+v", rec)
	}
	if len(f.calls[before:]) != 1 || f.calls[before] != "collect" {
		t.Fatalf("post-expiry recovery did more than collection: %v", f.calls[before:])
	}
}

func TestRecallObserveProducerCleanupFailureRemainsIncomplete(t *testing.T) {
	r := observationTestRequest(t)
	code := 5
	input := "O|unit|connections|setup|rank|0|state|completed|seconds|0|reason|\nO|count|connections|rows|0\nO|summary|manifest_finished|measurement_only|version|" + r.ContentVersion + "\nO|end|wall_seconds|1|exit|5|version|" + r.ContentVersion + "\n"
	protocol, err := parseRecallObserveProtocol(strings.NewReader(input), r.ContentVersion, &code)
	if err != nil || protocol.Outcome != "incomplete" {
		t.Fatalf("late retained-output failure lost actual exit: %+v %v", protocol, err)
	}
}
