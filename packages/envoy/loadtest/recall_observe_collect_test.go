package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRecallObserveCollectorPreservesClaimAndBytes(t *testing.T) {
	r := observationTestRequest(t)
	r.ClaimUID = "original-claim"
	root := t.TempDir()
	remote := filepath.Join(root, "remote")
	if err := os.MkdirAll(filepath.Join(remote, "outcome"), 0o700); err != nil {
		t.Fatal(err)
	}
	retained := []byte("private observation output\n")
	if err := os.WriteFile(filepath.Join(remote, "outcome", "stdout"), retained, 0o600); err != nil {
		t.Fatal(err)
	}
	claim := map[string]any{"metadata": map[string]any{
		"name": r.claim(), "namespace": r.Namespace, "uid": r.ClaimUID, "resourceVersion": "7",
		"labels": map[string]string{
			"app.kubernetes.io/part-of": "dispatch-loadtest", "dispatch-loadtest/run": r.Attempt,
			"dispatch-loadtest/role": "recall-evidence", "dispatch-loadtest/recall-attempt": r.Attempt,
		},
		"annotations": map[string]string{
			"dispatch-loadtest/content-version": r.ContentVersion, "dispatch-loadtest/file-version": r.FileVersion,
			"dispatch-loadtest/binary-sha256": r.BinarySHA256, "dispatch-loadtest/head-commit": r.Head,
			"dispatch-loadtest/main-commit": r.Main, "dispatch-loadtest/mode": "observation",
		},
	}}
	if err := writeRecallDispositionJSON(filepath.Join(root, "claim.json"), claim); err != nil {
		t.Fatal(err)
	}
	program := `#!/usr/bin/env python3
import json, os, pathlib, subprocess, sys
root = pathlib.Path(os.environ['OBS_COLLECT_ROOT'])
a = sys.argv[1:]
if a[:2] != ['-n', 'example']:
    sys.exit(71)
a = a[2:]
pod = root / 'pod.json'
if a[:2] == ['get', 'pvc']:
    print((root / 'claim.json').read_text())
elif a[:2] == ['get', 'pod']:
    if pod.exists(): print(pod.read_text())
elif a[0] == 'create':
    doc = json.load(sys.stdin)
    spec = doc['spec']
    if doc['kind'] != 'Pod' or spec['automountServiceAccountToken'] or not spec['volumes'][0]['persistentVolumeClaim']['readOnly'] or not spec['containers'][0]['volumeMounts'][0]['readOnly']:
        sys.exit(72)
    if doc['metadata']['annotations']['dispatch-loadtest/claim-uid'] != 'original-claim':
        sys.exit(73)
    doc['metadata']['uid'] = 'collector-uid'
    pod.write_text(json.dumps(doc))
    print(json.dumps(doc))
elif a[0] == 'wait':
    if not pod.exists(): sys.exit(74)
elif a[0] == 'exec':
    command = a[a.index('--') + 1:]
    if command[:2] == ['/bin/sh', '-c']:
        command[2] = command[2].replace('/work/recall-private', str(root / 'remote'))
        sys.exit(subprocess.run(command).returncode)
    if command[0] == 'cat':
        source = root / 'remote' / command[1].removeprefix('/work/recall-private/')
        sys.stdout.buffer.write(source.read_bytes())
    else:
        sys.exit(75)
elif a[:2] == ['delete', '--raw']:
    options = json.load(sys.stdin)
    if options['preconditions']['uid'] != 'collector-uid': sys.exit(76)
    (root / 'deleted.json').write_text(json.dumps(options))
    pod.unlink()
else:
    sys.exit(77)
`
	if err := os.WriteFile(filepath.Join(root, "kubectl"), []byte(program), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", root+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("OBS_COLLECT_ROOT", root)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	dst := filepath.Join(root, "collected")
	receipt, err := (kubeRecallObserve{}).collectObservation(ctx, r, dst)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dst, "outcome", "stdout"))
	if err != nil || !bytes.Equal(got, retained) {
		t.Fatalf("collected bytes differ: %v", err)
	}
	if !receipt.Retained || receipt.ClaimUID != r.ClaimUID || len(receipt.Files) != 1 || receipt.Files[0].SHA256 != recallDispositionSHA256(retained) || receipt.Files[0].Bytes != int64(len(retained)) {
		t.Fatalf("collection receipt lost original claim or content identity: %+v", receipt)
	}
	if _, err := os.Stat(filepath.Join(root, "pod.json")); !os.IsNotExist(err) {
		t.Fatal("collector cleanup left its pod")
	}
	var deletion struct {
		Preconditions struct {
			UID string `json:"uid"`
		} `json:"preconditions"`
	}
	data, err := os.ReadFile(filepath.Join(root, "deleted.json"))
	if err != nil || json.Unmarshal(data, &deletion) != nil || deletion.Preconditions.UID != "collector-uid" {
		t.Fatal("collector cleanup did not fence its exact UID")
	}
	got, err = os.ReadFile(filepath.Join(remote, "outcome", "stdout"))
	if err != nil || !bytes.Equal(got, retained) {
		t.Fatal("collection changed retained source bytes")
	}
	if _, err := os.Stat(filepath.Join(root, "claim.json")); err != nil {
		t.Fatal("collection deleted the retained claim")
	}
}
