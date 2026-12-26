package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const recallObserveSourceStat = `cd /work/recall-private || exit 2
for file in source/meaning-recall-check.md source/meaning-recall-check.sh source/api__meaning_recall_check_test.go source/meaning_recall_contract_test.go.txt executable/meaning-recall.test executable/recall-head.txt executable/recall-main.txt executable/recall-version.txt executable/recall-binary.sha256 outcome/stdout outcome/stderr outcome/exit outcome/started outcome/ended outcome/signal outcome/ready.log outcome/free_bytes outcome/monitor.json outcome/artifacts outcome/intervals.json outcome/setup-exit outcome/writer-identity.json output/evidence.jsonl; do
  [ -e "$file" ] || continue
  [ -f "$file" ] && [ ! -L "$file" ] || exit 2
  sum=$(sha256sum "$file") || exit 2
  printf 'file %s %s %s\n' "$file" "$(wc -c <"$file")" "${sum%% *}"
done`

func (k kubeRecallObserve) collectObservation(ctx context.Context, r recallObserveRequest, dst string) (receipt recallObserveCollection, result error) {
	receipt = recallObserveCollection{Schema: "recall-observation-collection-v1", Claim: r.claim(), ClaimUID: r.ClaimUID, Retained: true}
	if _, err := k.claim(ctx, r); err != nil {
		return receipt, err
	}
	if err := privateRecallOutsideRepo(dst, r.Repo); err != nil {
		return receipt, err
	}
	if err := os.MkdirAll(dst, 0700); err != nil {
		return receipt, err
	}
	if err := os.Chmod(dst, 0700); err != nil {
		return receipt, err
	}
	pod := r.claim() + "-collector"
	manifest, err := recallPodManifest(r.Namespace, pod, r.Image, r.claim())
	if err != nil {
		return receipt, err
	}
	var doc map[string]any
	if yaml.Unmarshal(manifest, &doc) != nil {
		return receipt, errors.New("collector template cannot be decoded")
	}
	meta := doc["metadata"].(map[string]any)
	annotations, _ := meta["annotations"].(map[string]any)
	if annotations == nil {
		annotations = map[string]any{}
		meta["annotations"] = annotations
	}
	annotations["dispatch-loadtest/claim-uid"] = r.ClaimUID
	manifest, err = json.Marshal(doc)
	if err != nil {
		return receipt, err
	}
	old, err := k.kube(ctx, r, nil, "get", "pod", pod, "--ignore-not-found", "-o", "json")
	if err != nil {
		return receipt, err
	}
	if len(bytes.TrimSpace(old)) != 0 {
		var previous struct {
			Metadata struct {
				UID         string            `json:"uid"`
				Annotations map[string]string `json:"annotations"`
			} `json:"metadata"`
		}
		if json.Unmarshal(old, &previous) != nil || previous.Metadata.UID == "" || previous.Metadata.Annotations["dispatch-loadtest/claim-uid"] != r.ClaimUID {
			return receipt, errors.New("collector name belongs to another original claim")
		}
		if err := k.deleteObservationPod(ctx, r, pod, previous.Metadata.UID); err != nil {
			return receipt, err
		}
	}
	if _, err := k.claim(ctx, r); err != nil {
		return receipt, err
	}
	created, err := k.kube(ctx, r, bytes.NewReader(manifest), "create", "-f", "-", "-o", "json")
	if err != nil {
		return receipt, err
	}
	var collector struct {
		Metadata struct {
			UID string `json:"uid"`
		} `json:"metadata"`
	}
	if json.Unmarshal(created, &collector) != nil || collector.Metadata.UID == "" {
		return receipt, errors.New("created collector has no exact UID")
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if _, err := k.claim(cleanup, r); err != nil {
			result = errors.Join(result, err)
			return
		}
		result = errors.Join(result, k.deleteObservationPod(cleanup, r, pod, collector.Metadata.UID))
	}()
	if _, err := k.kube(ctx, r, nil, "wait", "--for=condition=Ready", "pod/"+pod, "--timeout=600s"); err != nil {
		return receipt, err
	}
	if _, err := k.claim(ctx, r); err != nil {
		return receipt, err
	}
	stat, err := k.kube(ctx, r, nil, "exec", pod, "-c", "collector", "--", "/bin/sh", "-c", recallObserveSourceStat, "observation-stat")
	if err != nil {
		return receipt, err
	}
	copyCluster := kubeCampaignCluster{cfg: campaignConfig{Namespace: r.Namespace, Image: r.Image, Repo: r.Repo}}
	seen := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(string(stat)), "\n") {
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 4 || fields[0] != "file" || !recallObserveArtifactPath.MatchString(fields[1]) || strings.Contains(fields[1], "..") || seen[fields[1]] || !recallArtifactHash.MatchString(fields[3]) {
			return receipt, errors.New("invalid private observation inventory")
		}
		seen[fields[1]] = true
		size, err := strconv.ParseInt(fields[2], 10, 64)
		if err != nil || size < 0 {
			return receipt, errors.New("invalid private observation byte count")
		}
		parent := filepath.Join(dst, filepath.Dir(fields[1]))
		if err := os.MkdirAll(parent, 0700); err != nil {
			return receipt, err
		}
		if err := verifyRecallObserveFiles(dst, nil); err != nil {
			return receipt, err
		}
		info, err := os.Lstat(parent)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return receipt, errors.New("private collection parent is not a real directory")
		}
		if _, err := k.claim(ctx, r); err != nil {
			return receipt, err
		}
		file := recallCollectedFile{Name: fields[1], Bytes: size, SHA256: fields[3]}
		if err := copyCluster.collectRecallFile(ctx, pod, dst, file); err != nil {
			return receipt, err
		}
		if _, err := k.claim(ctx, r); err != nil {
			return receipt, err
		}
		receipt.Files = append(receipt.Files, file)
	}
	if err := verifyRecallObserveFiles(filepath.Clean(dst), receipt.Files); err != nil {
		return receipt, err
	}
	receipt.CollectedAt = time.Now().UTC()
	return receipt, nil
}

func (k kubeRecallObserve) deleteObservationPod(ctx context.Context, r recallObserveRequest, name, uid string) error {
	if _, err := k.claim(ctx, r); err != nil {
		return err
	}
	body, _ := json.Marshal(map[string]any{"apiVersion": "v1", "kind": "DeleteOptions", "preconditions": map[string]string{"uid": uid}})
	_, err := k.kube(ctx, r, bytes.NewReader(body), "delete", "--raw", "/api/v1/namespaces/"+r.Namespace+"/pods/"+name, "-f", "-")
	return err
}
