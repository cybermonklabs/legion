package main

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The parts of a run whose files the judge reads, by the names summary.json's parts gives them
// (summary.Parts): loadgen run records its own from its flags and each part the harness around it
// names with -step-parts. A part the run ran whose file the step lacks makes its lines unmeasured
// (unwrittenPartLines), so a file that was never written reads as no pass; a part the run did not
// run has no line.
const (
	partProbe         = "probe"
	partGitHubFake    = "github_fake"
	partMerges        = "merges"
	partEffects       = "effects"
	partPodRestarts   = "pod_restarts"
	partPGStatements  = "pg_statements"
	partHubStore      = "hub_store"
	partPRSubscribers = "pr_subscribers"
	partLayout        = "layout"
	partRollout       = "rollout"
	partBackground    = "background"
	partPhase         = "phase"
	partWebhooks      = "webhooks"
	partStandIns      = "stand_ins"
	partAttribution   = "attribution"
	partBusStream     = "bus_stream"
)

// harnessParts are the parts the harness around loadgen run runs, which -step-parts names.
var harnessParts = []string{partPodRestarts, partPGStatements, partHubStore, partPRSubscribers,
	partLayout, partRollout, partBackground, partPhase, partWebhooks, partStandIns, partAttribution, partBusStream}

// podsWindowStartFile and podsWindowEndFile are the run's pods as the Kubernetes API lists them
// (kubectl get pods -o json) at the window's start and at its end, before any Dispatch process is
// stopped for its final lines: the pod_restarts part's files.
const (
	podsWindowStartFile = "pods-window-start.json"
	podsWindowEndFile   = "pods-window-end.json"
)

// hubStoreFile is the hub_store part's file: each hub pod's claim and its peak use from up to the
// window's end, as the cluster copy's store watch read them (cluster.sh hub_store_json).
const hubStoreFile = "hub-store.json"

// busStreamFile is the bus_stream part's file: the run's bus stream's info, as the copy's NATS
// answered `nats stream info ENVOY_NOTIFICATIONS --json` once the copy was up (cluster.sh
// replay_bus_stream).
const busStreamFile = "bus-stream.json"

// measureBusStream is the bus_stream part's line, reported: the stream's name, whether its
// configuration allows atomic batch publishes and its dispatch.stream-generation metadata.
const measureBusStream = "bus.stream"

// stepPartFiles are the files each part writes into the step directory.
var stepPartFiles = map[string][]string{
	partProbe:         {probeFile},
	partGitHubFake:    {githubFakeFile},
	partMerges:        {mergesFile},
	partEffects:       {effectsInputFile},
	partPodRestarts:   {podsWindowStartFile, podsWindowEndFile},
	partPGStatements:  {pgStatementsFileName},
	partHubStore:      {hubStoreFile},
	partPRSubscribers: {prSubscribersFile},
	partLayout:        {layoutFileName},
	partRollout:       {rolloutFileName},
	partBackground:    {backgroundStartFile, backgroundEndFile},
	partPhase:         {prewindowFile},
	partWebhooks:      {webhooksFile},
	partStandIns:      {standInsFileName},
	partAttribution:   {attributionPassesFile},
	partBusStream:     {busStreamFile},
}

// measurePartFormat is the line of a part whose file holds no line of its own, or none the judge
// can name without it: part.layout.
const measurePartFormat = "part.%s"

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
// window's (githubFakeWindow.Error), which judge-input sets in their place. A part whose file feeds
// a section of the report and no line, or lines the judge names only from the file (each stand-in
// the run started), has one gated line of its own (measurePartFormat).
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
	case partHubStore:
		out := make([]measure, 0, len(hubStorePods))
		for _, pod := range hubStorePods {
			out = append(out, measure{ID: fmt.Sprintf(measureHubStorePeakFormat, pod), Unit: unitGiB, State: measureUnmeasured, Reason: reason})
		}
		return out
	case partAttribution:
		return []measure{{ID: measureAttributionPass, Unit: unitCount, State: measureUnmeasured, Reason: reason},
			{ID: measureAttributionLane, Unit: unitCount, State: measureUnmeasured, Reason: reason},
			{ID: measureAttributionSendP50, Unit: unitSeconds, State: measureUnmeasured, Reason: reason},
			{ID: measureAttributionCommitToAck, Unit: unitSeconds, State: measureUnmeasured, Reason: reason}}
	case partBusStream:
		return []measure{{ID: measureBusStream, State: measureUnmeasured, Reason: reason}}
	case partLayout, partRollout, partBackground, partPhase, partWebhooks, partStandIns:
		return []measure{{ID: fmt.Sprintf(measurePartFormat, part), Gated: true, State: measureUnmeasured, Reason: reason}}
	}
	return nil
}

// busStreamGenerationKey is the bus stream's metadata key that names its generation, as
// cievents/load.sh reads it.
const busStreamGenerationKey = "dispatch.stream-generation"

// busStreamReading is what judge-input reads of busStreamFile: the stream's name, whether its
// configuration allows fast batch publishes (AllowBatched) and atomic batch publishes, and its
// generation (busStreamGenerationKey), each of the last three nil where the configuration holds
// none; and whether up --bus-allow-batched set allow_batched (AllowBatchedBySetup), which
// replay-mix writes beside the stream info as allow_batched_set_by_setup.
type busStreamReading struct {
	Name                string  `json:"name"`
	AllowBatched        *bool   `json:"allow_batched,omitempty"`
	AllowBatchedBySetup bool    `json:"allow_batched_set_by_setup,omitempty"`
	AllowAtomic         *bool   `json:"allow_atomic,omitempty"`
	Generation          *string `json:"stream_generation,omitempty"`
}

// readStepBusStream reads the step's busStreamFile, nil for a step that holds none.
func readStepBusStream(step string) (*busStreamReading, error) {
	info, found, err := readStepFile[struct {
		Config *struct {
			Name         string            `json:"name"`
			AllowBatched *bool             `json:"allow_batched"`
			AllowAtomic  *bool             `json:"allow_atomic"`
			Metadata     map[string]string `json:"metadata"`
		} `json:"config"`
		AllowBatchedBySetup bool `json:"allow_batched_set_by_setup"`
	}](filepath.Join(step, busStreamFile), "bus stream info", "a stream info", true)
	if err != nil || !found {
		return nil, err
	}
	if info.Config == nil || info.Config.Name == "" {
		return nil, fmt.Errorf("%s holds no stream configuration", busStreamFile)
	}
	r := &busStreamReading{Name: info.Config.Name, AllowBatched: info.Config.AllowBatched,
		AllowBatchedBySetup: info.AllowBatchedBySetup, AllowAtomic: info.Config.AllowAtomic}
	if g, ok := info.Config.Metadata[busStreamGenerationKey]; ok {
		r.Generation = &g
	}
	return r, nil
}

// busStreamMeasure is the bus_stream part's line, reported: it names the stream, its allow_batched
// and how it was set (by the run's setup, or as the stream was made), its allow_atomic and its
// generation, each absent where its configuration holds none.
func busStreamMeasure(r busStreamReading) measure {
	flag := func(b *bool) string {
		if b == nil {
			return "absent"
		}
		return strconv.FormatBool(*b)
	}
	how, generation := "as made", "absent"
	if r.AllowBatchedBySetup {
		how = "set by the run's setup"
	}
	if r.Generation != nil {
		generation = *r.Generation
	}
	return measure{ID: measureBusStream, State: measurePass,
		Reason: fmt.Sprintf("the bus stream %s as the copy's NATS gave it once the copy was up: allow_batched %s, %s; allow_atomic %s; %s %s",
			r.Name, flag(r.AllowBatched), how, flag(r.AllowAtomic), busStreamGenerationKey, generation)}
}

// hubStorePods are the cluster copy's hub pods, the StatefulSet nats of cluster/nats-values.yaml,
// each of which has a hub_store line.
var hubStorePods = []string{"nats-0", "nats-1", "nats-2"}

// measureHubStorePeakFormat is a hub pod's hub_store line: nats.store.nats-0.peak.
const measureHubStorePeakFormat = "nats.store.%s.peak"

// hubStoreRecord is hubStoreFile: the store watch's stop line, as a percent of a claim, how often it
// read each pod, the claims' sizing, and each hub pod's claim and peak.
type hubStoreRecord struct {
	StopPct     float64         `json:"stop_pct"`
	PollSeconds int             `json:"poll_seconds"`
	Sizing      *hubStoreSizing `json:"sizing,omitempty"`
	Pods        []hubStorePod   `json:"pods"`
}

// hubStoreSizing is how the run's hub claims were sized: the topology's measured writes at
// multiple 1, the run's two multiples, its pre-window phase, warm-up and window in seconds, the
// bytes they write into each replica, and the claim each pod was given.
type hubStoreSizing struct {
	WriteBytesPerSecond int64   `json:"write_bytes_per_second"`
	RateMultiple        float64 `json:"rate_multiple"`
	BackgroundMultiple  float64 `json:"background_multiple"`
	PhaseSeconds        int64   `json:"phase_seconds"`
	WarmupSeconds       int64   `json:"warmup_seconds"`
	WindowSeconds       int64   `json:"window_seconds"`
	NeedBytes           int64   `json:"need_bytes"`
	ClaimBytes          int64   `json:"claim_bytes"`
}

// hubStorePod is one hub pod of hubStoreFile: its claim's size, as df read its data volume, its
// highest use and when that was read, how many reads gave a number and how many failed, with the
// last failure's words; a pod no read reached has no size and no peak.
type hubStorePod struct {
	Pod           string `json:"pod"`
	SizeBytes     *int64 `json:"size_bytes"`
	PeakUsedBytes *int64 `json:"peak_used_bytes"`
	PeakAt        string `json:"peak_at,omitempty"`
	Readings      int    `json:"readings"`
	Errors        int    `json:"errors"`
	LastError     string `json:"last_error,omitempty"`
}

// hubStoreMeasures are the hub_store part's lines, one for each of hubStorePods, reported and not
// gated: the claim's peak use in GiB against StopPct of the claim, the line past which the store
// watch stops the run, so a run that reached its window's end stayed under it; a pod with no
// reading is unmeasured, naming its failed reads.
func hubStoreMeasures(r hubStoreRecord) []measure {
	byPod := make(map[string]hubStorePod, len(r.Pods))
	for _, p := range r.Pods {
		byPod[p.Pod] = p
	}
	out := make([]measure, 0, len(hubStorePods))
	for _, pod := range hubStorePods {
		id := fmt.Sprintf(measureHubStorePeakFormat, pod)
		p := byPod[pod]
		if p.SizeBytes == nil || p.PeakUsedBytes == nil || *p.SizeBytes <= 0 {
			reason := fmt.Sprintf("%s holds no reading of %s's data volume", hubStoreFile, pod)
			if p.Errors > 0 {
				reason += fmt.Sprintf(": its %d reads failed, the last: %s", p.Errors, p.LastError)
			}
			out = append(out, measure{ID: id, Unit: unitGiB, State: measureUnmeasured, Reason: reason})
			continue
		}
		size, peak := gibOf(float64(*p.SizeBytes)), gibOf(float64(*p.PeakUsedBytes))
		m := atMostMeasure(id, peak, r.StopPct/100*size, unitGiB)
		m.Gated = false
		m.Reason = fmt.Sprintf("peak %.1f GiB of the %.1f GiB claim (%.1f%%) at %s; the store watch stops the run once a claim passes %g%%",
			peak, size, 100*peak/size, p.PeakAt, r.StopPct)
		if s := r.Sizing; s != nil {
			m.Reason += fmt.Sprintf("; the claim, %.0f GiB, was sized for the run's writes, %d B/s × (%g × (%d + %d s) + %g × %d s of pre-window phase) = %.1f GiB",
				gibOf(float64(s.ClaimBytes)), s.WriteBytesPerSecond, s.RateMultiple, s.WarmupSeconds, s.WindowSeconds, s.BackgroundMultiple, s.PhaseSeconds, gibOf(float64(s.NeedBytes)))
		}
		out = append(out, m)
	}
	return out
}

// podRestarts are the restarts of the run's containers over the window, from its pods at the
// window's start and at its end: Restarts in all, each container that restarted, and the pods of the
// start gone by the end (rolled, drained or killed), whose restarts after the start are not read.
// Unread says why there are none to count where the step holds one listing alone.
type podRestarts struct {
	Restarts         int                `json:"restarts"`
	Containers       []containerRestart `json:"containers,omitempty"`
	Gone             []string           `json:"gone,omitempty"`
	Unread           string             `json:"unread,omitempty"`
	DeletionEvidence string             `json:"deletion_evidence,omitempty"`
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

type kubePodList struct {
	Metadata struct {
		ResourceVersion string `json:"resourceVersion"`
	} `json:"metadata"`
	Items []kubePod `json:"items"`
}

type kubePod struct {
	Metadata struct {
		Name   string            `json:"name"`
		UID    string            `json:"uid"`
		Labels map[string]string `json:"labels"`
	} `json:"metadata"`
	Status struct {
		ContainerStatuses []kubeContainerStatus `json:"containerStatuses"`
	} `json:"status"`
}

type kubeContainerStatus struct {
	Name         string `json:"name"`
	ImageID      string `json:"imageID"`
	RestartCount int    `json:"restartCount"`
	LastState    struct {
		Terminated *struct {
			Reason string `json:"reason"`
		} `json:"terminated"`
	} `json:"lastState"`
}

func podRestartsOf(start, end kubePodList) podRestarts {
	before := map[[3]string]int{}
	for _, p := range start.Items {
		for _, c := range p.Status.ContainerStatuses {
			before[[3]string{p.Metadata.Name, p.Metadata.UID, c.Name}] = c.RestartCount
		}
	}
	var out podRestarts
	ended := map[[2]string]kubePod{}
	for _, p := range end.Items {
		ended[[2]string{p.Metadata.Name, p.Metadata.UID}] = p
		for _, c := range p.Status.ContainerStatuses {
			n := c.RestartCount - before[[3]string{p.Metadata.Name, p.Metadata.UID, c.Name}]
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
		last, held := ended[[2]string{p.Metadata.Name, p.Metadata.UID}]
		if !held || !podStatusesComplete(p, last) {
			out.Gone = append(out.Gone, p.Metadata.Name)
		}
	}
	return out
}

// measure is pods.restarts, gated at most 0, naming each container that restarted and each pod
// gone before the window's end: a fail where a container restarted, else unmeasured where a pod
// went before the end, whose restarts after the start no listing holds, or where the step holds one
// listing alone.
func (r podRestarts) measure() measure {
	limit := 0.0
	m := measure{ID: measurePodsRestarts, Unit: unitCount, Limit: &limit, Comparison: compareAtMost, Gated: true, State: measureUnmeasured}
	if r.Unread != "" {
		m.Reason = r.Unread
		return m
	}
	var parts []string
	for _, c := range r.Containers {
		parts = append(parts, fmt.Sprintf("%s/%s %d (%s)", c.Pod, c.Container, c.Restarts, cmp.Or(c.Reason, "no reason")))
	}
	if len(r.Gone) > 0 {
		parts = append(parts, fmt.Sprintf("gone before the window's end, so their restarts after its start are not read: %s", strings.Join(r.Gone, ", ")))
	}
	if r.DeletionEvidence != "" {
		parts = append(parts, r.DeletionEvidence)
	}
	m.Reason = strings.Join(parts, "; ")
	v := float64(r.Restarts)
	switch {
	case r.Restarts > 0:
		m.Value, m.State = &v, measureFail
	case len(r.Gone) == 0:
		m.Value, m.State = &v, measurePass
	}
	return m
}

// readStepPodRestarts reads the step's two pod listings into the restarts over the window; nil for
// a step that holds neither, and unread, naming the missing one, for a step that holds one alone.
func readStepPodRestarts(step string, ws, we time.Time) (*podRestarts, error) {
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
		return &podRestarts{Unread: fmt.Sprintf("the step holds %s and no %s, so its restarts have no start", podsWindowEndFile, podsWindowStartFile)}, nil
	case !endFound:
		return &podRestarts{Unread: fmt.Sprintf("the step holds %s and no %s, so its restarts have no end", podsWindowStartFile, podsWindowEndFile)}, nil
	}
	if len(start.Items) == 0 {
		return nil, fmt.Errorf("%s holds no pod, so its restarts cannot be read", podsWindowStartFile)
	}
	r := restartsWithDeletedPods(step, start, end, ws, we)
	return &r, nil
}
