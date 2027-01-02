package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"
)

type kubeRecallObserve struct{ dir string }

func (k kubeRecallObserve) kube(ctx context.Context, r recallObserveRequest, input io.Reader, args ...string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, "kubectl", append([]string{"-n", r.Namespace}, args...)...)
	cmd.Stdin = input
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		return nil, errors.New("observation Kubernetes transport failed; recover the same original attempt")
	}
	return stdout.Bytes(), nil
}

func (k kubeRecallObserve) shell(ctx context.Context, r recallObserveRequest, operation string) error {
	r.ApprovedUntil, r.FrozenAt = r.ApprovedUntil.UTC(), r.FrozenAt.UTC()
	if err := writeRecallDispositionJSON(filepath.Join(k.dir, "transport.json"), r); err != nil {
		return err
	}
	args := []string{"recall", "--observe", "--observe-operation", operation, "--namespace", r.Namespace,
		"--name", r.Attempt, "--image", r.Image, "--check-stage", r.Stage, "--command-file", r.Command,
		"--check-version", r.ContentVersion, "--check-file-version", r.FileVersion, "--check-binary-sha", r.BinarySHA256,
		"--check-commit", r.Head, "--check-goarch", r.GOARCH, "--check-claim", r.claim(),
		"--check-claim-bytes", strconv.FormatInt(r.ClaimBytes, 10), "--check-storage-class", r.StorageClass,
		"--observe-request", filepath.Join(k.dir, "transport.json")}
	for _, input := range r.Inputs {
		args = append(args, "--check-input", input)
	}
	cmd := exec.CommandContext(ctx, r.ClusterSh, args...)
	cmd.Env = append(os.Environ(), "LOADTEST_RUN_NAME="+r.Attempt, "LOADTEST_CLUSTER_ROOT="+filepath.Join(k.dir, "cluster"), "LOADTEST_CLUSTER_LOADGEN="+r.Loadgen)
	if err := cmd.Run(); err != nil {
		return errors.New("observation shell transport failed; retain the original attempt")
	}
	return nil
}

func (k *kubeRecallObserve) phase(ctx context.Context, name string, r *recallObserveRequest) (recallObserveEvent, error) {
	var event recallObserveEvent
	if name != "staging_build" && name != "create_claim" {
		if _, err := k.claim(ctx, *r); err != nil {
			return event, err
		}
	}
	switch name {
	case "staging_build":
		if err := stageRecallObservation(ctx, k.dir, r); err != nil {
			return event, err
		}
		r.Seconds = map[string]float64{}
		for name, bound := range r.Bounds.values() {
			r.Seconds[name] = time.Duration(bound).Seconds()
		}
		if err := k.shell(ctx, *r, "contract"); err != nil {
			return event, err
		}
		event.Stage, event.BinarySHA256 = r.Stage, r.BinarySHA256
	case "create_claim":
		if r.ClaimUID != "" {
			return event, errors.New("original claim already pinned; creation cannot repeat")
		}
		if err := k.shell(ctx, *r, "create_claim"); err != nil {
			return event, err
		}
		claim, err := k.claim(ctx, *r)
		if err != nil {
			return event, err
		}
		event.ClaimUID = claim.Metadata.UID
	case "submit", "transfer", "readiness":
		return event, k.shell(ctx, *r, name)
	case "recover":
		terminal, err := k.waitTerminal(ctx, *r)
		event.Terminal = terminal
		return event, err
	case "terminal_persistence":
		terminal, err := k.waitTerminal(ctx, *r)
		if err != nil {
			return event, err
		}
		claim, err := k.claim(ctx, *r)
		if err != nil {
			return event, err
		}
		data, err := json.Marshal(terminal)
		if err != nil || len(data) > 8192 {
			return event, errors.New("observation terminal receipt exceeds annotation bound")
		}
		if _, err := k.kube(ctx, *r, nil, "annotate", "pvc", r.claim(), "dispatch-loadtest/observation-terminal="+string(data), "--overwrite", "--resource-version="+claim.Metadata.ResourceVersion); err != nil {
			return event, err
		}
		claim, err = k.claim(ctx, *r)
		if err != nil || claim.Metadata.Annotations["dispatch-loadtest/observation-terminal"] != string(data) {
			return event, errors.New("original claim terminal persistence readback failed; writer retained")
		}
		event.Terminal = terminal
	case "cleanup":
		terminal, err := k.waitTerminal(ctx, *r)
		if err != nil {
			return event, err
		}
		if terminal.JobUID != "" {
			options := map[string]any{"apiVersion": "v1", "kind": "DeleteOptions", "propagationPolicy": "Foreground", "preconditions": map[string]string{"uid": terminal.JobUID}}
			data, _ := json.Marshal(options)
			if _, err := k.kube(ctx, *r, bytes.NewReader(data), "delete", "--raw", "/apis/batch/v1/namespaces/"+r.Namespace+"/jobs/"+r.job(), "-f", "-"); err != nil {
				current, readErr := k.kube(ctx, *r, nil, "get", "job", r.job(), "--ignore-not-found", "-o", "json")
				if readErr != nil || len(bytes.TrimSpace(current)) != 0 {
					return event, err
				}
			}
		}
		if _, err := k.claim(ctx, *r); err != nil {
			return event, err
		}
		_, err = k.kube(ctx, *r, nil, "delete", "configmap", r.Attempt+"-observe-control", r.Attempt+"-observe-source", "--ignore-not-found", "--wait=false")
		return event, err
	default:
		return event, errors.New("unknown observation lifecycle interval")
	}
	return event, nil
}

type recallObserveClaim struct {
	Metadata struct {
		Name            string            `json:"name"`
		Namespace       string            `json:"namespace"`
		UID             string            `json:"uid"`
		ResourceVersion string            `json:"resourceVersion"`
		Labels          map[string]string `json:"labels"`
		Annotations     map[string]string `json:"annotations"`
		OwnerReferences []json.RawMessage `json:"ownerReferences"`
	} `json:"metadata"`
}

func (k kubeRecallObserve) claim(ctx context.Context, r recallObserveRequest) (recallObserveClaim, error) {
	var claim recallObserveClaim
	data, err := k.kube(ctx, r, nil, "get", "pvc", r.claim(), "-o", "json")
	if err != nil || json.Unmarshal(data, &claim) != nil {
		return claim, errors.New("cannot read original claim")
	}
	m := claim.Metadata
	if m.Name != r.claim() || m.Namespace != r.Namespace || m.UID == "" || m.ResourceVersion == "" || r.ClaimUID != "" && m.UID != r.ClaimUID || len(m.OwnerReferences) != 0 || m.Labels["app.kubernetes.io/part-of"] != "dispatch-loadtest" || m.Labels["dispatch-loadtest/run"] != r.Attempt || m.Labels["dispatch-loadtest/role"] != "recall-evidence" || m.Labels["dispatch-loadtest/recall-attempt"] != r.Attempt || m.Annotations["dispatch-loadtest/content-version"] != r.ContentVersion || m.Annotations["dispatch-loadtest/file-version"] != r.FileVersion || m.Annotations["dispatch-loadtest/binary-sha256"] != r.BinarySHA256 || m.Annotations["dispatch-loadtest/head-commit"] != r.Head || m.Annotations["dispatch-loadtest/main-commit"] != r.Main || m.Annotations["dispatch-loadtest/mode"] != "observation" {
		return claim, errors.New("original claim identity or UID differs; replacement refused")
	}
	return claim, nil
}

func (k kubeRecallObserve) claimUID(ctx context.Context, r recallObserveRequest) (string, error) {
	claim, err := k.claim(ctx, r)
	return claim.Metadata.UID, err
}

func (k kubeRecallObserve) waitTerminal(ctx context.Context, r recallObserveRequest) (*recallObserveTerminal, error) {
	for {
		claim, err := k.claim(ctx, r)
		if err != nil {
			return nil, err
		}
		if value := claim.Metadata.Annotations["dispatch-loadtest/observation-terminal"]; value != "" {
			var terminal recallObserveTerminal
			if decodeRecallDispositionJSON([]byte(value), &terminal) != nil || terminal.validate(r) != nil {
				return nil, errors.New("invalid original claim terminal receipt")
			}
			return &terminal, nil
		}
		data, err := k.kube(ctx, r, nil, "get", "job", r.job(), "--ignore-not-found", "-o", "json")
		if err != nil {
			return nil, err
		}
		terminal := &recallObserveTerminal{Schema: "recall-observation-terminal-v1", Attempt: r.Attempt, Claim: r.claim(), ClaimUID: r.ClaimUID, Job: r.job(), Condition: "Lost"}
		var job struct {
			Metadata struct {
				UID         string            `json:"uid"`
				Annotations map[string]string `json:"annotations"`
			} `json:"metadata"`
			Status struct {
				Conditions []struct {
					Type   string `json:"type"`
					Status string `json:"status"`
				} `json:"conditions"`
			} `json:"status"`
		}
		if len(bytes.TrimSpace(data)) != 0 {
			if json.Unmarshal(data, &job) != nil || job.Metadata.Annotations["dispatch-loadtest/claim-uid"] != r.ClaimUID {
				return nil, errors.New("writer Job does not bind original claim UID")
			}
			terminal.Condition = ""
			terminal.JobUID = job.Metadata.UID
			for _, condition := range job.Status.Conditions {
				if condition.Status == "True" && observationOneOf(condition.Type, "Complete", "Failed") {
					terminal.Condition = condition.Type
				}
			}
		}
		if terminal.Condition != "" {
			pods, err := k.kube(ctx, r, nil, "get", "pods", "-l", "job-name="+r.job(), "-o", "json")
			if err != nil {
				return nil, err
			}
			var list struct {
				Items []struct {
					Metadata struct {
						Name            string            `json:"name"`
						UID             string            `json:"uid"`
						Annotations     map[string]string `json:"annotations"`
						OwnerReferences []struct {
							UID string `json:"uid"`
						} `json:"ownerReferences"`
					} `json:"metadata"`
					Status struct {
						ContainerStatuses []struct {
							Name  string `json:"name"`
							State struct {
								Terminated *struct {
									ExitCode   int       `json:"exitCode"`
									StartedAt  time.Time `json:"startedAt"`
									FinishedAt time.Time `json:"finishedAt"`
								} `json:"terminated"`
							} `json:"state"`
						} `json:"containerStatuses"`
					} `json:"status"`
				} `json:"items"`
			}
			if json.Unmarshal(pods, &list) != nil || len(list.Items) > 1 {
				return nil, errors.New("ambiguous observation writer pod identity")
			}
			for _, pod := range list.Items {
				if pod.Metadata.Annotations["dispatch-loadtest/claim-uid"] != r.ClaimUID || len(pod.Metadata.OwnerReferences) != 1 || pod.Metadata.OwnerReferences[0].UID != terminal.JobUID {
					return nil, errors.New("writer pod is not owned by this original attempt")
				}
				terminal.Pod, terminal.PodUID = pod.Metadata.Name, pod.Metadata.UID
				for _, container := range pod.Status.ContainerStatuses {
					if container.Name == "observation" && container.State.Terminated != nil {
						exit := container.State.Terminated
						terminal.ExitStatus, terminal.StartedAt, terminal.EndedAt = &exit.ExitCode, exit.StartedAt, exit.FinishedAt
					}
				}
			}
			if _, err := k.claim(ctx, r); err != nil {
				return nil, err
			}
			return terminal, terminal.validate(r)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

func (k kubeRecallObserve) collect(ctx context.Context, r recallObserveRequest, dst string) (recallObserveCollection, error) {
	return k.collectObservation(ctx, r, dst)
}
