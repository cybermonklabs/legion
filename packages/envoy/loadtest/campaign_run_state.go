package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

const (
	campaignRunStateKey = "dispatch-loadtest/state"

	campaignWordYield     = "yield"
	campaignWordFixRoom   = "fix-room"
	campaignWordResume    = "resume"
	campaignWordSwapGo    = "swap-go"
	campaignWordSwapSkip  = "swap-skip"
	campaignWordWarmupEnd = "warmup-end"
)

type campaignRunState struct {
	Question        int       `json:"question"`
	Step            string    `json:"step"`
	PausedSince     string    `json:"paused_since"`
	SwapAsked       string    `json:"swap_asked"`
	WarmupStartedAt time.Time `json:"warmup_started_at"`
	WarmupEndedAt   time.Time `json:"warmup_ended_at"`
	WarmupEndedBy   string    `json:"warmup_ended_by"`
	Instance        string    `json:"instance"`

	jobUID string
}

type campaignSeedPod struct {
	Pod  string `json:"pod"`
	Node string `json:"node"`
}

func seedPodsOf(state string) []campaignSeedPod {
	var s struct {
		SeedPods []campaignSeedPod `json:"seed_pods"`
	}
	if json.Unmarshal([]byte(state), &s) != nil {
		return nil
	}
	return s.SeedPods
}

func (c *campaign) keepSeedPods(pods []campaignSeedPod) error {
	kept := len(c.st.SeedPods)
	for _, p := range pods {
		if !slices.Contains(c.st.SeedPods, p) {
			c.st.SeedPods = append(c.st.SeedPods, p)
		}
	}
	if len(c.st.SeedPods) == kept {
		return nil
	}
	return c.save()
}

func (k kubeCampaignCluster) runState(ctx context.Context, name string) (campaignRunState, error) {
	out, err := k.kubectl(ctx, "get", "job", name, "--ignore-not-found", "-o", "json")
	if err != nil || out == "" {
		return campaignRunState{}, err
	}
	var job struct {
		Metadata struct {
			UID         string            `json:"uid"`
			Annotations map[string]string `json:"annotations"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal([]byte(out), &job); err != nil {
		return campaignRunState{}, fmt.Errorf("the Job %s: %w", name, err)
	}
	s := campaignRunState{jobUID: job.Metadata.UID}
	if json.Unmarshal([]byte(job.Metadata.Annotations[campaignRunStateKey]), &s) != nil || s.Question < 1 || !strings.HasPrefix(s.Instance, k.cfg.InstancePrefix+name+"-") {
		return campaignRunState{}, nil
	}
	return s, nil
}

func (k kubeCampaignCluster) say(ctx context.Context, name string, s campaignRunState, word string) error {
	manifest, err := json.Marshal(map[string]any{
		"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{
			"name": fmt.Sprintf("word-%s-%d-%s", name, s.Question, word), "namespace": k.cfg.Namespace,
			"labels":          map[string]string{"app.kubernetes.io/part-of": "dispatch-loadtest", "dispatch-loadtest/run": name, "dispatch-loadtest/role": "word"},
			"ownerReferences": []map[string]string{{"apiVersion": "batch/v1", "kind": "Job", "name": name, "uid": s.jobUID}},
		},
	})
	if err != nil {
		return err
	}
	_, err = k.kubectlWith(ctx, manifest, "create", "-f", "-")
	if err != nil && strings.Contains(err.Error(), "(AlreadyExists)") {
		return nil
	}
	return err
}

func (k kubeCampaignCluster) Yield(ctx context.Context, name string) (string, error) {
	return k.cutStep(ctx, name, campaignWordYield)
}

func (k kubeCampaignCluster) FixRoom(ctx context.Context, name string) (string, error) {
	return k.cutStep(ctx, name, campaignWordFixRoom)
}

func (k kubeCampaignCluster) cutStep(ctx context.Context, name, word string) (string, error) {
	s, err := k.runState(ctx, name)
	if err != nil || s.PausedSince != "" || s.SwapAsked != "" || (s.Step != campaignSwapStep && !strings.HasPrefix(s.Step, "prewarm-")) {
		return "", err
	}
	return s.Step, k.say(ctx, name, s, word)
}

func (k kubeCampaignCluster) Paused(ctx context.Context, name string) (bool, error) {
	s, err := k.runState(ctx, name)
	return s.PausedSince != "", err
}

func (k kubeCampaignCluster) Resume(ctx context.Context, name string) error {
	s, err := k.runState(ctx, name)
	if err != nil || s.PausedSince == "" {
		return err
	}
	return k.say(ctx, name, s, campaignWordResume)
}

func (k kubeCampaignCluster) SwapAsked(ctx context.Context, name string) (bool, error) {
	s, err := k.runState(ctx, name)
	return s.SwapAsked != "", err
}

func (k kubeCampaignCluster) SwapAnswer(ctx context.Context, name, answer string) error {
	s, err := k.runState(ctx, name)
	if err != nil || s.SwapAsked == "" {
		return err
	}
	word := campaignWordSwapSkip
	if answer == swapGo {
		word = campaignWordSwapGo
	}
	return k.say(ctx, name, s, word)
}

func (k kubeCampaignCluster) Warmup(ctx context.Context, name string) (campaignWarmupLook, error) {
	s, err := k.runState(ctx, name)
	return campaignWarmupLook{Step: s.Step, Instance: s.Instance, StartedAt: s.WarmupStartedAt, EndedAt: s.WarmupEndedAt, EndedBy: s.WarmupEndedBy}, err
}

func (k kubeCampaignCluster) EndWarmup(ctx context.Context, name string) error {
	s, err := k.runState(ctx, name)
	if err != nil || s.WarmupStartedAt.IsZero() || !s.WarmupEndedAt.IsZero() {
		return err
	}
	return k.say(ctx, name, s, campaignWordWarmupEnd)
}
