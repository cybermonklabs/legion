package main

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// The parts of a run whose files the judge reads, by the names summary.json's parts gives them
// (summary.Parts): loadgen run records its own from its flags and each part the harness around it
// names with -step-parts. A part the run ran whose file the step lacks makes its lines unmeasured
// (unwrittenPartLines), so a file that was never written reads as no pass; a part the run did not
// run has no line.
const (
	partProbe        = "probe"
	partGitHubFake   = "github_fake"
	partMerges       = "merges"
	partEffects      = "effects"
	partPodRestarts  = "pod_restarts"
	partPGStatements = "pg_statements"
)

// harnessParts are the parts the harness around loadgen run runs, which -step-parts names.
var harnessParts = []string{partPodRestarts, partPGStatements}

// podsWindowStartFile and podsWindowEndFile are the run's pods as the Kubernetes API lists them
// (kubectl get pods -o json) at the window's start and at its end, before any Dispatch process is
// stopped for its final lines: the pod_restarts part's files.
const (
	podsWindowStartFile = "pods-window-start.json"
	podsWindowEndFile   = "pods-window-end.json"
)

// stepPartFiles are the files each part writes into the step directory.
var stepPartFiles = map[string][]string{
	partProbe:        {probeFile},
	partGitHubFake:   {githubFakeFile},
	partMerges:       {mergesFile},
	partEffects:      {effectsInputFile},
	partPodRestarts:  {podsWindowStartFile, podsWindowEndFile},
	partPGStatements: {pgStatementsFileName},
}

// parseStepParts reads -step-parts, a comma-separated list of harnessParts, refusing any other name.
func parseStepParts(text string) ([]string, error) {
	var out []string
	for name := range strings.SplitSeq(text, ",") {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		if !slices.Contains(harnessParts, name) {
			return nil, fmt.Errorf("-step-parts names %q, which is none of %s", name, strings.Join(harnessParts, ", "))
		}
		if !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out, nil
}

// parts are the parts summary.json records for the run: its own, from its flags (a saved mix's
// effects, the probe, the GitHub fake, the merges driver), and those -step-parts names.
func (cfg runConfig) parts() []string {
	var out []string
	for _, own := range []struct {
		part string
		ran  bool
	}{
		{partEffects, cfg.mixReplay != nil},
		{partProbe, cfg.probe != ""},
		{partGitHubFake, cfg.githubFake != ""},
		{partMerges, cfg.merges.perDay > 0},
	} {
		if own.ran {
			out = append(out, own.part)
		}
	}
	return append(out, cfg.stepParts...)
}

// listenerSessionsMetric is the listener's gauge of the live sessions it lists, the series
// production's mix reads its sessions from (mixSessionsMetric).
const listenerSessionsMetric = "envoy_active_sessions"

// readListenerSessions is listenerSessionsMetric on base's /metrics, an error where the listener
// writes no sample of it: it writes none while its session list cannot be served.
func readListenerSessions(base string) (*int64, error) {
	series, err := scrapeMetricsPrefix(base, listenerSessionsMetric)
	if err != nil {
		return nil, err
	}
	v, ok := series[listenerSessionsMetric]
	if !ok {
		return nil, fmt.Errorf("the listener's /metrics holds no %s sample", listenerSessionsMetric)
	}
	return new(int64(v)), nil
}

// unwrittenFiles are the files of part the step lacks.
func unwrittenFiles(step, part string) []string {
	var missing []string
	for _, f := range stepPartFiles[part] {
		if _, err := os.Stat(filepath.Join(step, f)); err != nil {
			missing = append(missing, f)
		}
	}
	return missing
}

// unwrittenPartLines are the lines of part, which the run ran and whose file the step lacks, each
// unmeasured for reason: gated where the part's own line is. The GitHub fake's lines are its
// window's (githubFakeWindow.Error), which judge-input sets in their place.
func unwrittenPartLines(part, reason string) []measure {
	gated := func(id, unit string, limit float64) measure {
		l := limit
		return measure{ID: id, Unit: unit, Limit: &l, Comparison: compareAtMost, Gated: true, State: measureUnmeasured, Reason: reason}
	}
	switch part {
	case partProbe:
		r := newProbeResults()
		for _, f := range probeFamilies() {
			r.get(f).Unmeasured = reason
		}
		return r.measures()
	case partMerges:
		return []measure{gated(measureHubDirtyAgeP99, unitSeconds, hubDirtyAgeLimit), gated(measureHubRecomputeP95, unitSeconds, hubRecomputeP95Limit),
			gated(measureHubRecomputeP99, unitSeconds, hubRecomputeP99Limit), gated(measureHubMergesUnacked, unitCount, 0)}
	case partEffects:
		return effectsUnwritten(reason)
	case partPodRestarts:
		return []measure{gated(measurePodsRestarts, unitCount, 0)}
	case partPGStatements:
		return []measure{{ID: measureDBLockWaits, Unit: unitCount, State: measureUnmeasured, Reason: reason}}
	}
	return nil
}

// podRestarts are the restarts of the run's containers over the window, from its pods at the
// window's start and at its end: Restarts in all, each container that restarted, and the pods of the
// start gone by the end (rolled, drained or killed), whose restarts after the start are not read.
type podRestarts struct {
	Restarts   int                `json:"restarts"`
	Containers []containerRestart `json:"containers,omitempty"`
	Gone       []string           `json:"gone,omitempty"`
}

// containerRestart is one container that restarted in the window: its pod, its name, how often, and
// the reason its last run ended (OOMKilled for a container killed for memory).
type containerRestart struct {
	Pod       string `json:"pod"`
	Container string `json:"container"`
	Restarts  int    `json:"restarts"`
	Reason    string `json:"reason,omitempty"`
}

// oomKilledReason is the termination reason the kubelet gives a container killed for memory.
const oomKilledReason = "OOMKilled"

// kubePodList is what the judge reads of kubectl get pods -o json: each pod's name and each of its
// containers' restart count and the reason its last run ended.
type kubePodList struct {
	Items []struct {
		Metadata struct {
			Name string `json:"name"`
		} `json:"metadata"`
		Status struct {
			ContainerStatuses []struct {
				Name         string `json:"name"`
				RestartCount int    `json:"restartCount"`
				LastState    struct {
					Terminated *struct {
						Reason string `json:"reason"`
					} `json:"terminated"`
				} `json:"lastState"`
			} `json:"containerStatuses"`
		} `json:"status"`
	} `json:"items"`
}

// podRestartsOf counts each container's restarts between the two listings: its count at the end
// less its count at the start, the whole count for a pod the start did not list (one that started
// in the window).
func podRestartsOf(start, end kubePodList) podRestarts {
	before := map[[2]string]int{}
	for _, p := range start.Items {
		for _, c := range p.Status.ContainerStatuses {
			before[[2]string{p.Metadata.Name, c.Name}] = c.RestartCount
		}
	}
	var out podRestarts
	ended := map[string]bool{}
	for _, p := range end.Items {
		ended[p.Metadata.Name] = true
		for _, c := range p.Status.ContainerStatuses {
			n := c.RestartCount - before[[2]string{p.Metadata.Name, c.Name}]
			if n <= 0 {
				continue
			}
			r := containerRestart{Pod: p.Metadata.Name, Container: c.Name, Restarts: n}
			if t := c.LastState.Terminated; t != nil {
				r.Reason = t.Reason
			}
			out.Restarts += n
			out.Containers = append(out.Containers, r)
		}
	}
	for _, p := range start.Items {
		if !ended[p.Metadata.Name] {
			out.Gone = append(out.Gone, p.Metadata.Name)
		}
	}
	return out
}

// measure is pods.restarts, gated at most 0, naming each container that restarted and each pod
// gone before the window's end.
func (r podRestarts) measure() measure {
	v, limit := float64(r.Restarts), 0.0
	m := measure{ID: measurePodsRestarts, Value: &v, Unit: unitCount, Limit: &limit, Comparison: compareAtMost, Gated: true, State: measurePass}
	if r.Restarts > 0 {
		m.State = measureFail
	}
	var parts []string
	for _, c := range r.Containers {
		parts = append(parts, fmt.Sprintf("%s/%s %d (%s)", c.Pod, c.Container, c.Restarts, cmp.Or(c.Reason, "no reason")))
	}
	if len(r.Gone) > 0 {
		parts = append(parts, fmt.Sprintf("gone before the window's end, so not read after its start: %s", strings.Join(r.Gone, ", ")))
	}
	m.Reason = strings.Join(parts, "; ")
	return m
}

// readStepPodRestarts reads the step's two pod listings into the restarts over the window; nil for
// a step that holds neither, and an error naming the one a step holds alone.
func readStepPodRestarts(step string) (*podRestarts, error) {
	start, startFound, err := readStepFile[kubePodList](filepath.Join(step, podsWindowStartFile), "pods at the window's start", "a pod listing", true)
	if err != nil {
		return nil, err
	}
	end, endFound, err := readStepFile[kubePodList](filepath.Join(step, podsWindowEndFile), "pods at the window's end", "a pod listing", true)
	if err != nil {
		return nil, err
	}
	switch {
	case !startFound && !endFound:
		return nil, nil
	case !startFound:
		return nil, fmt.Errorf("the step holds %s and no %s, so its restarts have no start", podsWindowEndFile, podsWindowStartFile)
	case !endFound:
		return nil, fmt.Errorf("the step holds %s and no %s, so its restarts have no end", podsWindowStartFile, podsWindowEndFile)
	}
	r := podRestartsOf(start, end)
	return &r, nil
}
