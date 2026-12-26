package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

func observationTestRequest(t *testing.T) recallObserveRequest {
	t.Helper()
	now := time.Now().UTC()
	files := map[string]string{}
	for _, name := range campaignPreparedFiles {
		files[name] = strings.Repeat("c", 64)
	}
	return recallObserveRequest{
		Schema: "recall-observe-request-v1", Attempt: "observation-1", Namespace: "example",
		Image: "example.invalid/loadtest@sha256:" + strings.Repeat("d", 64), GOARCH: "amd64",
		Repo: filepath.Join(t.TempDir(), "repo"), Command: "/original/meaning-recall-check.sh",
		BuildLock: filepath.Join(t.TempDir(), "build.lock"), Head: strings.Repeat("a", 40), Main: strings.Repeat("b", 40),
		ContentVersion: strings.Repeat("c", 64), FileVersion: recallVersionHash(files), SourceFiles: files,
		Stage: "/absolute/stage", BinarySHA256: strings.Repeat("f", 64),
		Instance:          recallObserveInstance{Name: "scratch-observe", Address: "192.0.2.1", Secret: "scratch-login", Tier: "db-custom-N4-48-393216", Edition: "ENTERPRISE", DiskType: "HYPERDISK_BALANCED", DiskGB: 6426, IOPS: 70000, Throughput: 1200},
		ProductionAddress: "192.0.2.2", InstancePrefix: "scratch-", NeighbourPrefix: "nbr_",
		FrozenAt: now.Add(-time.Hour), ApprovedUntil: now.Add(6 * time.Hour), Cache: "unknown", ClaimBytes: 30 << 30, EvidenceBytes: 20 << 30, Bounds: defaultRecallObserveBounds(),
	}
}

type observationFakeCluster struct {
	calls              []string
	terminal           recallObserveTerminal
	backends           []recallObserveBackend
	activities         []*recallObserveBackend
	activityErr        error
	collectionErr      error
	phaseError         string
	source             map[string][]byte
	corrupt            string
	wrongBytes         bool
	claimReplaced      bool
	replacementTouched bool
}

func (f *observationFakeCluster) claimUID(context.Context, recallObserveRequest) (string, error) {
	if f.claimReplaced {
		return "claim-replaced", nil
	}
	return "claim-original", nil
}

func (f *observationFakeCluster) phase(ctx context.Context, phase string, r *recallObserveRequest) (recallObserveEvent, error) {
	f.calls = append(f.calls, phase)
	if err := ctx.Err(); err != nil {
		return recallObserveEvent{}, err
	}
	if f.claimReplaced {
		f.replacementTouched = true
	}
	if phase == f.phaseError {
		return recallObserveEvent{}, errors.New("injected persistence failure")
	}
	switch phase {
	case "staging_build":
		return recallObserveEvent{Stage: r.Stage, BinarySHA256: r.BinarySHA256}, nil
	case "create_claim":
		return recallObserveEvent{ClaimUID: "claim-original"}, nil
	case "observation_work", "recover", "cooperative_stop":
		f.terminal.ClaimUID = r.ClaimUID
		return recallObserveEvent{Terminal: &f.terminal}, nil
	case "backend_confirmation":
		return recallObserveEvent{Terminal: &f.terminal}, nil
	}
	return recallObserveEvent{}, nil
}

func (f *observationFakeCluster) activity(_ context.Context, _ recallObserveRequest, _ recallObserveBackend) (*recallObserveBackend, error) {
	f.calls = append(f.calls, "activity")
	if f.activityErr != nil {
		return nil, f.activityErr
	}
	if len(f.activities) == 0 {
		return nil, nil
	}
	next := f.activities[0]
	f.activities = f.activities[1:]
	return next, nil
}

func (f *observationFakeCluster) signal(_ context.Context, _ recallObserveRequest, b recallObserveBackend, terminate bool) (bool, error) {
	if b.PID != 42 || b.BackendStart.IsZero() || b.Database != "dispatch" || b.User != "scratch" || b.Application != "a56-observe:fixture:holder" {
		return false, errors.New("unsafe signal")
	}
	f.calls = append(f.calls, map[bool]string{false: "cancel", true: "terminate"}[terminate])
	return true, nil
}

func (f *observationFakeCluster) collect(ctx context.Context, r recallObserveRequest, dst string) (recallObserveCollection, error) {
	f.calls = append(f.calls, "collect")
	if err := ctx.Err(); err != nil {
		return recallObserveCollection{}, err
	}
	if f.claimReplaced {
		f.replacementTouched = true
	}
	if f.collectionErr != nil {
		return recallObserveCollection{}, f.collectionErr
	}
	if _, exists := f.source["outcome/monitor.json"]; !exists && f.terminal.Condition != "Lost" && f.source["outcome/exit"] != nil {
		now := time.Now().UTC()
		monitor := recallObserveMonitor{Schema: "recall-observation-monitor-v1", Attempt: r.Attempt, ClaimUID: "claim-original", StartedAt: now, EndedAt: now, Summary: recallObserveBackendReceipt{Schema: "recall-observation-backends-v1", Attempt: r.Attempt, ConfirmedAt: now}}
		data, err := json.Marshal(monitor)
		if err != nil {
			return recallObserveCollection{}, err
		}
		f.source["outcome/monitor.json"] = data
	}
	rec := recallObserveCollection{Schema: "recall-observation-collection-v1", Claim: r.claim(), ClaimUID: "claim-original", Retained: true}
	names := []string{}
	for name := range f.source {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		data := f.source[name]
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dst, name)), 0o700); err != nil {
			return rec, err
		}
		if err := os.WriteFile(filepath.Join(dst, name), data, 0o600); err != nil {
			return rec, err
		}
		file := recallCollectedFile{Name: name, Bytes: int64(len(data)), SHA256: recallDispositionSHA256(data)}
		if name == f.corrupt {
			if f.wrongBytes {
				file.Bytes++
			} else {
				file.SHA256 = strings.Repeat("0", 64)
			}
		}
		rec.Files = append(rec.Files, file)
	}
	return rec, nil
}

func observationTestBackend(r recallObserveRequest) recallObserveBackend {
	return recallObserveBackend{Attempt: r.Attempt, Role: "holder", Instance: r.Instance.Name, Address: r.Instance.Address, PID: 42, BackendStart: r.FrozenAt, Database: "dispatch", User: "scratch", Application: "a56-observe:fixture:holder"}
}

func observationTestFake(r recallObserveRequest) *observationFakeCluster {
	code := 0
	identity, _ := json.Marshal(map[string]any{"kind": "observation_identity", "value": map[string]any{"schema": "a56-observation-v1", "mode": "measurement_only", "attempt": r.Attempt, "head": r.Head, "main": r.Main, "version": r.ContentVersion, "hashes": r.SourceFiles, "binary_sha256": r.BinarySHA256, "multiple": "10", "cache_state": r.Cache, "work_seconds": time.Duration(r.Bounds.Work).Seconds(), "prepare_complete": false}})
	return &observationFakeCluster{
		terminal: recallObserveTerminal{Schema: "recall-observation-terminal-v1", Attempt: r.Attempt, Claim: r.claim(), Job: r.job(), JobUID: "writer-uid", Pod: "writer-pod", PodUID: "pod-uid", Condition: "Complete", ExitStatus: &code, StartedAt: r.FrozenAt.Add(time.Minute), EndedAt: r.FrozenAt.Add(2 * time.Minute)},
		source: map[string][]byte{
			"output/evidence.jsonl": append(identity, '\n'),
			"outcome/stdout":        []byte(fmt.Sprintf("O|unit|document_ordinary_filter_sample|setup|rank|0|state|completed|seconds|0.1|reason|\nO|count|document_ordinary_filter_sample|rows|3\nO|unit|document_author_sample|setup|rank|1|state|unavailable|seconds|0|reason|ordinary_author_sample_missing\nO|count|document_author_sample|rows|unknown\nO|summary|manifest_finished_with_unavailable_units|measurement_only|version|%s\nO|end|wall_seconds|1|exit|0|version|%s\nPRIVATE_CANARY\n", r.ContentVersion, r.ContentVersion)),
			"outcome/stderr":        []byte("PRIVATE_CANARY\n"), "outcome/exit": []byte("0\n"),
		},
	}
}
