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
	partCILane        = "ci_lane"
	partSharedProof   = "shared_proof"
)

var harnessParts = []string{partPodRestarts, partPGStatements, partHubStore, partPRSubscribers,
	partLayout, partRollout, partBackground, partPhase, partWebhooks, partStandIns, partAttribution, partBusStream, partCILane, partOutbox, partSharedProof}

const (
	podsWindowStartFile = "pods-window-start.json"
	podsWindowEndFile   = "pods-window-end.json"
)

const hubStoreFile = "hub-store.json"

const busStreamFile = "bus-stream.json"

const measureBusStream = "bus.stream"

const ciLaneFile = "ci-lane.json"

const measureCILaneMode = "ci_lane.mode"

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
	partCILane:        {ciLaneFile},
	partOutbox:        {outboxHealthzFile, outboxWatchFile},
	partSharedProof:   {attributionPassesFile, outboxOldestFile, outboxSamplerFile, outboxPopulationFile, natsRTTFile},
}

const measurePartFormat = "part.%s"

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

const listenerSessionsMetric = "envoy_active_sessions"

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

func unwrittenFiles(step, part string) []string {
	files := stepPartFiles[part]
	if part == partPhase && prewindowStepStopRan(step) {
		files = append(slices.Clip(files), prewindowRoomsFile)
	}
	var missing []string
	for _, f := range files {
		if _, err := os.Stat(filepath.Join(step, f)); err != nil {
			missing = append(missing, f)
		}
	}
	return missing
}

func prewindowStepStopRan(step string) bool {
	rec, found, err := readStepFile[prewindowRecord](filepath.Join(step, prewindowFile), "pre-window phase", "a pre-window phase file", true)
	return err == nil && found && prewindowStopRan(rec.Cutoff, len(rec.Pods))
}

func unwrittenPartLines(part, reason string) []measure {
	gated := func(id, unit string, limit float64) measure {
		l := limit
		return measure{ID: id, Unit: unit, Limit: &l, Comparison: compareAtMost, Gated: true, State: measureUnmeasured, Reason: reason}
	}
	reported := func(id, unit string, limit float64) measure {
		m := gated(id, unit, limit)
		m.Gated = false
		return m
	}
	switch part {
	case partProbe:
		r := newProbeResults()
		for _, f := range probeFamilies() {
			r.get(f).Unmeasured = reason
		}
		return r.measures()
	case partMerges:
		return []measure{reported(measureHubDirtyAgeP99, unitSeconds, hubDirtyAgeLimit), reported(measureHubRecomputeP95, unitSeconds, hubRecomputeP95Limit),
			reported(measureHubRecomputeP99, unitSeconds, hubRecomputeP99Limit), reported(measureHubMergesUnacked, unitCount, 0)}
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
		return append([]measure{{ID: measureAttributionPass, Unit: unitCount, State: measureUnmeasured, Reason: reason},
			{ID: measureAttributionLane, Unit: unitCount, State: measureUnmeasured, Reason: reason},
			{ID: measureAttributionSendP50, Unit: unitSeconds, State: measureUnmeasured, Reason: reason},
			{ID: measureAttributionCommitToAck, Unit: unitSeconds, State: measureUnmeasured, Reason: reason}}, attributionBurstMeasures(nil)...)
	case partBusStream:
		return []measure{{ID: measureBusStream, State: measureUnmeasured, Reason: reason}}
	case partCILane:
		return []measure{{ID: measureCILaneMode, State: measureUnmeasured, Reason: reason}}
	case partOutbox:
		out := []measure{{ID: measureOutboxHealthz, State: measureUnmeasured, Reason: reason}}
		for _, outcome := range outboxWindowOutcomes {
			out = append(out, measure{ID: fmt.Sprintf(measureOutboxWindowsFormat, outcome), Unit: unitCount, State: measureUnmeasured, Reason: reason})
		}
		return append(out, measure{ID: measureOutboxUnsentRunMax, Unit: unitSeconds, State: measureUnmeasured, Reason: reason},
			measure{ID: measureOutboxUnsentOverLine, Unit: unitCount, State: measureUnmeasured, Reason: reason},
			measure{ID: measureOutboxDump, Unit: unitCount, State: measureUnmeasured, Reason: reason})
	case partLayout, partRollout, partBackground, partPhase, partWebhooks, partStandIns, partSharedProof:
		return []measure{{ID: fmt.Sprintf(measurePartFormat, part), Gated: true, State: measureUnmeasured, Reason: reason}}
	}
	return nil
}

const busStreamGenerationKey = "dispatch.stream-generation"

const outboxLaneWindowSetting = "DISPATCH_OUTBOX_LANE_WINDOW"

type busStreamReading struct {
	Name                    string         `json:"name"`
	AllowBatched            *bool          `json:"allow_batched,omitempty"`
	AllowBatchedBySetup     bool           `json:"allow_batched_set_by_setup,omitempty"`
	AllowAtomic             *bool          `json:"allow_atomic,omitempty"`
	Generation              *string        `json:"stream_generation,omitempty"`
	OutboxLaneWindowBySetup *int           `json:"outbox_lane_window_set_by_setup,omitempty"`
	DispatchPods            []busStreamPod `json:"dispatch_pods,omitempty"`
}

type busStreamPod struct {
	Pod              string  `json:"pod"`
	OutboxLaneWindow *string `json:"outbox_lane_window,omitempty"`
}

func readStepBusStream(step string) (*busStreamReading, error) {
	info, found, err := readStepFile[struct {
		Config *struct {
			Name         string            `json:"name"`
			AllowBatched *bool             `json:"allow_batched"`
			AllowAtomic  *bool             `json:"allow_atomic"`
			Metadata     map[string]string `json:"metadata"`
		} `json:"config"`
		AllowBatchedBySetup     bool           `json:"allow_batched_set_by_setup"`
		OutboxLaneWindowBySetup *int           `json:"outbox_lane_window_set_by_setup"`
		DispatchPods            []busStreamPod `json:"dispatch_pods"`
	}](filepath.Join(step, busStreamFile), "bus stream info", "a stream info", true)
	if err != nil || !found {
		return nil, err
	}
	if info.Config == nil || info.Config.Name == "" {
		return nil, fmt.Errorf("%s holds no stream configuration", busStreamFile)
	}
	r := &busStreamReading{Name: info.Config.Name, AllowBatched: info.Config.AllowBatched,
		AllowBatchedBySetup: info.AllowBatchedBySetup, AllowAtomic: info.Config.AllowAtomic,
		OutboxLaneWindowBySetup: info.OutboxLaneWindowBySetup, DispatchPods: info.DispatchPods}
	if g, ok := info.Config.Metadata[busStreamGenerationKey]; ok {
		r.Generation = &g
	}
	return r, nil
}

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
	window := "no " + outboxLaneWindowSetting
	if r.OutboxLaneWindowBySetup != nil {
		window = fmt.Sprintf("%s %d", outboxLaneWindowSetting, *r.OutboxLaneWindowBySetup)
	}
	pods := "no pod read"
	if len(r.DispatchPods) > 0 {
		each := make([]string, 0, len(r.DispatchPods))
		for _, p := range r.DispatchPods {
			value := "unset"
			if p.OutboxLaneWindow != nil {
				value = *p.OutboxLaneWindow
			}
			each = append(each, p.Pod+" "+value)
		}
		pods = strings.Join(each, ", ")
	}
	return measure{ID: measureBusStream, State: measurePass,
		Reason: fmt.Sprintf("the bus stream %s as the copy's NATS gave it once the copy was up: allow_batched %s, %s; allow_atomic %s; %s %s; the run's setup set %s, and each Dispatch pod has: %s",
			r.Name, flag(r.AllowBatched), how, flag(r.AllowAtomic), busStreamGenerationKey, generation, window, pods)}
}

type ciLaneRecord struct {
	Copied    *ciLaneControl  `json:"copied"`
	Switched  bool            `json:"switched"`
	Why       string          `json:"why,omitempty"`
	Suspended *int64          `json:"suspended,omitempty"`
	Activated *int64          `json:"activated,omitempty"`
	Backfill  *ciLaneBackfill `json:"backfill,omitempty"`
	Window    *ciLaneWindow   `json:"window,omitempty"`
}

type ciLaneControl struct {
	Generation int64  `json:"generation"`
	Op         string `json:"op"`
	Serving    bool   `json:"serving"`
}

type ciLaneBackfill struct {
	StartedAt          time.Time `json:"started_at"`
	EndedAt            time.Time `json:"ended_at"`
	HeadsListed        int64     `json:"heads_listed"`
	HeadsWritten       int64     `json:"heads_written"`
	ObjectsPublished   int64     `json:"objects_published"`
	LastLine           string    `json:"last_line,omitempty"`
	Spacing            string    `json:"spacing"`
	FakeCoreLimit      int64     `json:"fake_core_limit"`
	FakeCoreLimitAfter int64     `json:"fake_core_limit_after"`
	Commit             string    `json:"commit"`
	Image              string    `json:"image"`
	Pod                string    `json:"pod"`
	MeasuredCommit     string    `json:"measured_commit"`
	Head               string    `json:"head"`
}

type ciLaneWindow struct {
	At        time.Time `json:"at"`
	Mode      string    `json:"mode"`
	CheckRuns *bool     `json:"check_runs"`
}

func readStepCILane(step string) (*ciLaneRecord, error) {
	r, found, err := readStepFile[ciLaneRecord](filepath.Join(step, ciLaneFile), "CI lane record", "a CI lane record", true)
	if err != nil || !found {
		return nil, err
	}
	switch {
	case r.Window == nil || r.Window.At.IsZero():
		return nil, fmt.Errorf("%s holds no read of the lane as the window opened", ciLaneFile)
	case r.Window.Mode != "legacy" && r.Window.Mode != "serving":
		return nil, fmt.Errorf("%s gives the lane's mode at the window as %q, neither legacy nor serving", ciLaneFile, r.Window.Mode)
	case r.Switched && (r.Why == "" || r.Activated == nil || r.Backfill == nil || r.Backfill.StartedAt.IsZero() || r.Backfill.EndedAt.IsZero()):
		return nil, fmt.Errorf("%s says the run switched the lane and holds no reason, activation or backfill with its start and end", ciLaneFile)
	case r.Switched && (r.Backfill.Spacing == "" || r.Backfill.FakeCoreLimit <= 0 || r.Backfill.FakeCoreLimitAfter <= 0):
		return nil, fmt.Errorf("%s says the run switched the lane and holds no spacing of the backfill's calls or no core rate limit the GitHub fake answered during and after it", ciLaneFile)
	case r.Switched && (r.Backfill.Commit == "" || r.Backfill.Image == "" || r.Backfill.Pod == "" || r.Backfill.MeasuredCommit == ""):
		return nil, fmt.Errorf("%s says the run switched the lane and names no commit, image or pod of the backfill's envoy-dispatch, or no commit of the measured build", ciLaneFile)
	case r.Switched && r.Backfill.Commit != r.Backfill.MeasuredCommit && r.Backfill.Head == "":
		return nil, fmt.Errorf("%s says the backfill ran from commit %s, not the measured build's, and names no head whose spacing hook that commit carries", ciLaneFile, r.Backfill.Commit)
	}
	return &r, nil
}

func ciLaneMeasure(r ciLaneRecord) measure {
	m := measure{ID: measureCILaneMode, State: measurePass}
	mode := fmt.Sprintf("%s at the window (%s)", r.Window.Mode, r.Window.At.UTC().Format(time.RFC3339))
	chose := "legacy"
	if r.Switched {
		chose = "serving"
	}
	if r.Window.Mode != chose {
		m.State, m.Gated = measureFail, true
		m.Reason = fmt.Sprintf("%s, and the run's setup left the lane %s (switched %t): the window measured another mode than the run set up", mode, chose, r.Switched)
		return m
	}
	switch {
	case r.Switched:
		b := r.Backfill
		suspended := ""
		if r.Suspended != nil {
			suspended = fmt.Sprintf("suspended the copy's activation at generation %d, ", *r.Suspended)
		}
		build := fmt.Sprintf("the measured build's own envoy-dispatch (commit %s, image %s) in its pod %s", b.Commit, b.Image, b.Pod)
		if b.Commit != b.MeasuredCommit {
			build = fmt.Sprintf("envoy-dispatch of backfill commit %s (image %s), the measured build's commit %s plus head %s's spacing hook, in a pod of its own, %s", b.Commit, b.Image, b.MeasuredCommit, b.Head, b.Pod)
		}
		written := float64(b.HeadsWritten)
		m.Value, m.Unit = &written, unitCount
		m.Reason = fmt.Sprintf("%s; the run switched it (%s): %sactivated generation %d, ran the full backfill from %s to %s (%s, counted in %s) with %s, "+
			"each installation's calls at least %s apart against the GitHub fake's core rate limit of %d (%d again after it), "+
			"which wrote %d heads of the %d it listed (%d objects published), and served it",
			mode, r.Why, suspended, *r.Activated, b.StartedAt.UTC().Format(time.RFC3339), b.EndedAt.UTC().Format(time.RFC3339),
			b.EndedAt.Sub(b.StartedAt), measureRunReadyToStart, build, b.Spacing, b.FakeCoreLimit, b.FakeCoreLimitAfter,
			b.HeadsWritten, b.HeadsListed, b.ObjectsPublished)
	case r.Copied == nil:
		m.Reason = mode + "; the run did not switch it: the build holds no CI lane (no ci_lane_serving), so its results routes read GitHub"
	default:
		m.Reason = fmt.Sprintf("%s; the run did not switch it: the copy's latest control as restored is generation %d (%s), serving %t",
			mode, r.Copied.Generation, r.Copied.Op, r.Copied.Serving)
	}
	return m
}

var hubStorePods = []string{"nats-0", "nats-1", "nats-2"}

const measureHubStorePeakFormat = "nats.store.%s.peak"

type hubStoreRecord struct {
	StopPct     float64         `json:"stop_pct"`
	PollSeconds int             `json:"poll_seconds"`
	Sizing      *hubStoreSizing `json:"sizing,omitempty"`
	Pods        []hubStorePod   `json:"pods"`
}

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

type hubStorePod struct {
	Pod           string `json:"pod"`
	SizeBytes     *int64 `json:"size_bytes"`
	PeakUsedBytes *int64 `json:"peak_used_bytes"`
	PeakAt        string `json:"peak_at,omitempty"`
	Readings      int    `json:"readings"`
	Errors        int    `json:"errors"`
	LastError     string `json:"last_error,omitempty"`
}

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

type podRestarts struct {
	Restarts         int                `json:"restarts"`
	Containers       []containerRestart `json:"containers,omitempty"`
	Gone             []string           `json:"gone,omitempty"`
	Unread           string             `json:"unread,omitempty"`
	DeletionEvidence string             `json:"deletion_evidence,omitempty"`
}

type containerRestart struct {
	Pod       string `json:"pod"`
	Container string `json:"container"`
	Restarts  int    `json:"restarts"`
	Reason    string `json:"reason,omitempty"`
}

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
