package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

const testStateKubectl = `#!/usr/bin/env bash
shift 2
case "$*" in
"get job c9502-w1-r1 --ignore-not-found -o json" | "get job c9502-w1-r1 -o json") cat "${0%/*}/job" ;;
"create -f -")
  printf '%s\n' "$(cat)" >>"${0%/*}/sent"
  [ ! -e "${0%/*}/exists" ] || { echo 'Error from server (AlreadyExists): error when creating "STDIN": configmaps "a word" already exists' >&2; exit 1; } ;;
*) echo "error: no call of a campaign for a run's state: $*" >&2; exit 1 ;;
esac
`

type stateKubectl struct {
	t   *testing.T
	dir string
	kubeCampaignCluster
}

func newStateKubectl(t *testing.T) stateKubectl {
	t.Helper()
	s := stateKubectl{t: t, dir: t.TempDir(), kubeCampaignCluster: kubeCampaignCluster{cfg: campaignConfig{Namespace: "example", InstancePrefix: "example-scratch-"}}}
	if err := os.WriteFile(filepath.Join(s.dir, "kubectl"), []byte(testStateKubectl), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", s.dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return s
}

func (s stateKubectl) says(state string) {
	s.t.Helper()
	job := ""
	if state != "no job" {
		b, err := json.Marshal(map[string]any{"metadata": map[string]any{"uid": "11111111-2222-3333-4444-555555555555", "annotations": map[string]string{campaignRunStateKey: state}}})
		if err != nil {
			s.t.Fatal(err)
		}
		job = string(b)
	}
	if err := os.WriteFile(filepath.Join(s.dir, "job"), []byte(job), 0o600); err != nil {
		s.t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(s.dir, "sent")); err != nil && !os.IsNotExist(err) {
		s.t.Fatal(err)
	}
}

func (s stateKubectl) sent() string {
	b, err := os.ReadFile(filepath.Join(s.dir, "sent"))
	if err != nil && !os.IsNotExist(err) {
		s.t.Fatal(err)
	}
	return strings.TrimSpace(string(b))
}

func testWord(question int, word string) string {
	return fmt.Sprintf(`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"labels":{"app.kubernetes.io/part-of":"dispatch-loadtest","dispatch-loadtest/role":"word","dispatch-loadtest/run":"c9502-w1-r1"},`+
		`"name":"word-c9502-w1-r1-%d-%s","namespace":"example","ownerReferences":[{"apiVersion":"batch/v1","kind":"Job","name":"c9502-w1-r1","uid":"11111111-2222-3333-4444-555555555555"}]}}`, question, word)
}

func TestCampaignAnswersARunsOpenQuestionWithOneWordOfItsJob(t *testing.T) {
	const run, instance = "c9502-w1-r1", `"instance": "example-scratch-c9502-w1-r1-ab12c"`
	s := newStateKubectl(t)
	asks := map[string]func() (string, error){
		"yield":    func() (string, error) { return s.Yield(t.Context(), run) },
		"fix room": func() (string, error) { return s.FixRoom(t.Context(), run) },
		"resume":   func() (string, error) { return "", s.Resume(t.Context(), run) },
		"swap go":  func() (string, error) { return "", s.SwapAnswer(t.Context(), run, swapGo) },
		"swap skip": func() (string, error) {
			return "", s.SwapAnswer(t.Context(), run, swapSkip+": a run waits for a place")
		},
		"warm-up end": func() (string, error) { return "", s.EndWarmup(t.Context(), run) },
	}
	for _, test := range []struct {
		state string
		steps map[string]string
		words map[string]string
	}{
		{`{"question": 4, "step": "prewarm-restart", ` + instance + `}`, map[string]string{"yield": "prewarm-restart", "fix room": "prewarm-restart"},
			map[string]string{"yield": testWord(4, "yield"), "fix room": testWord(4, "fix-room")}},
		{`{"question": 7, "step": "swap-index", ` + instance + `}`, map[string]string{"yield": "swap-index", "fix room": "swap-index"},
			map[string]string{"yield": testWord(7, "yield"), "fix room": testWord(7, "fix-room")}},
		{`{"question": 6, "step": "swap-index", "swap_asked": "2026-12-22T10:00:00Z", ` + instance + `}`, nil,
			map[string]string{"swap go": testWord(6, "swap-go"), "swap skip": testWord(6, "swap-skip")}},
		{`{"question": 3, "step": "shape", "paused_since": "2026-12-22T10:00:00Z", "warmup_started_at": "2026-12-22T08:00:00Z", "warmup_ended_at": "2026-12-22T08:40:00Z", "warmup_ended_by": "file", ` + instance + `}`, nil,
			map[string]string{"resume": testWord(3, "resume")}},
		{`{"question": 2, "step": "shape", "warmup_started_at": "2026-12-22T08:00:00.125000Z", ` + instance + `}`, nil,
			map[string]string{"warm-up end": testWord(2, "warmup-end")}},
		{`{"question": 1, "step": "shape", ` + instance + `}`, nil, nil},
		{`{"question": 4, "step": "prewarm-restart", "paused_since": "2026-12-22T10:00:00Z", "swap_asked": "2026-12-22T10:00:00Z", "warmup_started_at": "2026-12-22T08:00:00Z", "instance": "example-scratch-c9502-w1-r2-ab12c"}`, nil, nil},
		{`{"question": 0, "step": "prewarm-restart", "paused_since": "2026-12-22T10:00:00Z", ` + instance + `}`, nil, nil},
		{`{"question": 1e99, "step": "prewarm-restart", "paused_since": "2026-12-22T10:00:00Z", ` + instance + `}`, nil, nil},
		{`{"question": 2, "step": "shape", "warmup_started_at": "long ago", ` + instance + `}`, nil, nil},
		{"garbage", nil, nil},
		{"", nil, nil},
		{"no job", nil, nil},
	} {
		for name, ask := range asks {
			s.says(test.state)
			if step, err := ask(); err != nil || step != test.steps[name] || s.sent() != test.words[name] {
				t.Errorf("the state %s and %s: step %q, %v, sent\n%s\nwant step %q and\n%s", test.state, name, step, err, s.sent(), test.steps[name], test.words[name])
			}
		}
	}

	s.says(`{"question": 3, "step": "shape", "paused_since": "2026-12-22T10:00:00Z", ` + instance + `}`)
	if err := os.WriteFile(filepath.Join(s.dir, "exists"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Resume(t.Context(), run); err != nil {
		t.Errorf("a word that the run was sent before gave %v, want it taken as sent", err)
	}
}

func TestCampaignReadsARunsWarmupAndPauseInItsState(t *testing.T) {
	const run = "c9502-w1-r1"
	s := newStateKubectl(t)
	s.says(`{"question": 3, "step": "shape", "paused_since": "2026-12-22T10:00:00Z", "swap_asked": "2026-12-22T10:01:00Z", "warmup_started_at": "2026-12-22T08:00:00.125000Z", "warmup_ended_at": "2026-12-22T08:40:00Z", "warmup_ended_by": "file", "instance": "example-scratch-c9502-w1-r1-ab12c"}`)
	want := campaignWarmupLook{Step: "shape", Instance: "example-scratch-c9502-w1-r1-ab12c", StartedAt: time.Date(2026, 12, 22, 8, 0, 0, 125e6, time.UTC), EndedAt: time.Date(2026, 12, 22, 8, 40, 0, 0, time.UTC), EndedBy: "file"}
	look, err := s.Warmup(t.Context(), run)
	paused, pausedErr := s.Paused(t.Context(), run)
	asked, askedErr := s.SwapAsked(t.Context(), run)
	if look != want || !paused || !asked || err != nil || pausedErr != nil || askedErr != nil {
		t.Errorf("the state reads as %+v (%v), paused %t (%v), swap asked %t (%v), want %+v, both", look, err, paused, pausedErr, asked, askedErr, want)
	}
	for _, state := range []string{"garbage", "no job"} {
		s.says(state)
		look, err := s.Warmup(t.Context(), run)
		paused, pausedErr := s.Paused(t.Context(), run)
		asked, askedErr := s.SwapAsked(t.Context(), run)
		if look != (campaignWarmupLook{}) || paused || asked || err != nil || pausedErr != nil || askedErr != nil {
			t.Errorf("the state %q reads as %+v (%v), paused %t (%v), swap asked %t (%v), want none of them", state, look, err, paused, pausedErr, asked, askedErr)
		}
	}
}

func TestCampaignReadsThePodsThatTookTheSeedsImageInARunsState(t *testing.T) {
	const run = "c9502-w1-r1"
	s := newStateKubectl(t)
	for _, c := range []struct {
		state string
		want  []campaignSeedPod
	}{
		{`{"seed_image": "` + testSeedImage + `", "seed_pods": [{"pod": "c9502-d1-c1-restore-q8x4m", "node": "node-3"}, {"pod": "c9502-d1-c1-restore-v2w9k", "node": "node-1"}]}`,
			[]campaignSeedPod{{Pod: "c9502-d1-c1-restore-q8x4m", Node: "node-3"}, {Pod: "c9502-d1-c1-restore-v2w9k", Node: "node-1"}}},
		{`{"question": 1, "step": "shape"}`, nil},
		{"garbage", nil},
	} {
		s.says(c.state)
		status, err := s.Status(t.Context(), run)
		if err != nil || status.State != jobRunning || !slices.Equal(status.SeedPods, c.want) {
			t.Errorf("the Job with the state %s reads as %+v (%v), want it running with the pods %v", c.state, status, err, c.want)
		}
	}
}

type lyingCampaignCluster struct {
	*fakeCampaignCluster
	lies int
}

func (l *lyingCampaignCluster) Paused(context.Context, string) (bool, error) {
	l.lies++
	return true, nil
}

func (l *lyingCampaignCluster) Resume(ctx context.Context, name string) error {
	if !l.paused(l.jobs[name]) {
		return nil
	}
	return l.fakeCampaignCluster.Resume(ctx, name)
}

func (l *lyingCampaignCluster) Yield(ctx context.Context, name string) (string, error) {
	l.lies++
	_, err := l.fakeCampaignCluster.Yield(ctx, name)
	return "prewarm-none", err
}

func (l *lyingCampaignCluster) Warmup(context.Context, string) (campaignWarmupLook, error) {
	l.lies++
	at := l.clock.now()
	return campaignWarmupLook{Step: campaignMeasuredStep, Instance: "example-scratch-none", StartedAt: at.Add(-3 * time.Hour), EndedAt: at.Add(-150 * time.Minute), EndedBy: "none"}, nil
}

func TestCampaignTakesNoVerdictFromWhatARunsStateSays(t *testing.T) {
	t.Parallel()
	verdicts := func(lie bool) map[string]string {
		tc := newTestCampaign(t, map[string][]string{"n4-48/first": {"fail"}})
		lying := &lyingCampaignCluster{fakeCampaignCluster: tc.cluster}
		var kube campaignCluster = tc.cluster
		if lie {
			kube = lying
		}
		if err := tc.runOn(kube, tc.tools, tc.start...); err != nil {
			t.Fatalf("the campaign ended with %v (states that lie: %t); it printed:\n%s", err, lie, &tc.out)
		}
		if lie != (lying.lies > 0) {
			t.Fatalf("the campaign read %d states that lie, want some only where they do (%t)", lying.lies, lie)
		}
		st := tc.stateNow()
		sum, _, err := readStepFile[shapesSummary](filepath.Join(st.Reports[len(st.Reports)-1], shapesReportFile), "report", "a shapes report", false)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{"named": st.Outcome.Named}
		for _, s := range sum.Shapes {
			out[s.Name] = fmt.Sprintf("%d passes, %d fails, stopped %q", s.CountedPasses, s.CountedFails, s.Stopped)
			for _, r := range s.Runs {
				lines, err := json.Marshal(r.Lines)
				if err != nil {
					t.Fatal(err)
				}
				out[s.Name+"/"+string(r.Record.Kind)] = fmt.Sprintf("%v void %t late %t: %s", r.Counted, r.Void, r.Late, lines)
			}
		}
		return out
	}
	honest, lied := verdicts(false), verdicts(true)
	if len(honest) < 10 || !reflect.DeepEqual(honest, lied) {
		for _, name := range sortedKeys(honest) {
			if honest[name] != lied[name] {
				t.Errorf("%s: %s with honest states, %s with states that lie", name, honest[name], lied[name])
			}
		}
		t.Fatalf("a campaign with states that lie gave %d verdicts, one with honest states %d, want the same at least 10", len(lied), len(honest))
	}
}
