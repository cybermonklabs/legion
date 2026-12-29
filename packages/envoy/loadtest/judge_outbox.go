package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/outbox"
)

const (
	partOutbox        = "outbox"
	outboxHealthzFile = "outbox-healthz.json"
	outboxWatchFile   = "outbox-watch.jsonl"
	outboxDumpFile    = "outbox-dump.json"
)

const (
	measureOutboxHealthz        = "outbox.healthz"
	measureOutboxWindowsFormat  = "outbox.windows.%s"
	measureOutboxUnsentRunMax   = "outbox.oldest_unsent.run_max"
	measureOutboxUnsentOverLine = "outbox.oldest_unsent.over_60s"
	measureOutboxDump           = "outbox.dump"
)

const outboxWindowsMetric = "envoy_dispatch_outbox_windows_total"

const outboxLongSeconds = 60

var outboxWindowOutcomes = []string{"batch", "stopped", "one_at_a_time"}

type outboxHealthzRecord struct {
	LaneWindow *int               `json:"lane_window"`
	Checked    bool               `json:"checked"`
	Pods       []outboxHealthzPod `json:"pods"`
	Problems   []string           `json:"problems"`
}

type outboxHealthzPod struct {
	Pod             string                     `json:"pod"`
	Status          int                        `json:"status"`
	Healthz         map[string]json.RawMessage `json:"healthz"`
	Error           *string                    `json:"error"`
	NoFastBatchLine bool                       `json:"no_fast_batch_line"`
}

type outboxWatchSample struct {
	At            int64              `json:"at"`
	Pod           string             `json:"pod"`
	OldestUnsent  *float64           `json:"oldest_unsent_seconds"`
	Sent          *float64           `json:"sent"`
	EventsUpdated *float64           `json:"events_updated"`
	Windows       map[string]float64 `json:"windows"`
	Series        map[string]float64 `json:"series,omitempty"`
	Error         string             `json:"error"`
}

type outboxReading struct {
	Healthz       outboxHealthzRecord `json:"healthz"`
	Unsent        outboxUnsentRun     `json:"oldest_unsent"`
	Windows       []outboxWindowCount `json:"windows"`
	WindowsReason string              `json:"windows_reason,omitempty"`
	Samples       []outboxProofSample `json:"destination_reads,omitempty"`
	Dump          *outboxDumpRecord   `json:"dump,omitempty"`
}

type outboxDumpRecord struct {
	Why struct {
		OldestUnsent   float64 `json:"oldest_unsent_seconds"`
		Sent           float64 `json:"sent"`
		UnchangedSince int64   `json:"unchanged_since"`
		At             int64   `json:"at"`
	} `json:"why"`
	Holder *struct {
		Pod      string  `json:"pod"`
		Instance *string `json:"instance"`
	} `json:"holder"`
	Pods []struct {
		Pod  string  `json:"pod"`
		Role string  `json:"role"`
		At   string  `json:"at"`
		Sent bool    `json:"sent"`
		Log  *string `json:"log"`
	} `json:"pods"`
}

type outboxUnsentRun struct {
	Rounds       int             `json:"rounds"`
	Samples      int             `json:"samples"`
	FromDatabase int             `json:"from_database,omitempty"`
	From         time.Time       `json:"from"`
	To           time.Time       `json:"to"`
	Max          *float64        `json:"max,omitempty"`
	MaxAt        time.Time       `json:"max_at"`
	Gap          float64         `json:"longest_gap_seconds"`
	GapFrom      time.Time       `json:"longest_gap_from"`
	Long         []outboxEpisode `json:"long_values,omitempty"`
	LongGaps     []outboxEpisode `json:"long_gaps,omitempty"`
}

type outboxEpisode struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
	Peak float64   `json:"peak"`
}

type outboxWindowCount struct {
	Outcome string  `json:"outcome"`
	Start   float64 `json:"start"`
	End     float64 `json:"end"`
}

func readStepOutbox(step string, procs []dispatchProcess, ws, we time.Time) (*outboxReading, error) {
	healthz, found, err := readStepFile[outboxHealthzRecord](filepath.Join(step, outboxHealthzFile), "outbox /healthz reading", "an outbox /healthz reading", true)
	if err != nil || !found {
		return nil, err
	}
	samples, found, err := readOutboxWatch(filepath.Join(step, outboxWatchFile))
	if err != nil || !found {
		return nil, err
	}
	r := &outboxReading{Healthz: healthz, Unsent: outboxUnsentOf(samples)}
	r.Samples = outboxProofSamples(procs)
	for _, s := range samples {
		if s.Series != nil {
			r.Samples = append(r.Samples, outboxProofSample{At: time.Unix(s.At, 0).UTC(), Pod: s.Pod, Series: s.Series})
		}
	}
	r.Windows, r.WindowsReason = outboxWindowsOf(procs, ws, we)
	dump, found, err := readStepFile[outboxDumpRecord](filepath.Join(step, outboxDumpFile), "outbox dump", "an outbox dump", true)
	if err != nil {
		return nil, err
	}
	if found {
		r.Dump = &dump
	}
	return r, nil
}

func readOutboxWatch(path string) ([]outboxWatchSample, bool, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("the run's outbox watch: %w", err)
	}
	defer func() { _ = f.Close() }()
	var out []outboxWatchSample
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for line := 1; scanner.Scan(); line++ {
		if len(strings.TrimSpace(scanner.Text())) == 0 {
			continue
		}
		var s outboxWatchSample
		if err := json.Unmarshal(scanner.Bytes(), &s); err != nil {
			return nil, false, fmt.Errorf("%s line %d is no outbox sample: %w", outboxWatchFile, line, err)
		}
		out = append(out, s)
	}
	if err := scanner.Err(); err != nil {
		return nil, false, fmt.Errorf("the run's outbox watch: %w", err)
	}
	return out, true, nil
}

func outboxUnsentOf(samples []outboxWatchSample) outboxUnsentRun {
	var r outboxUnsentRun
	type point struct {
		at    time.Time
		value float64
	}
	byRound := map[int64]*point{}
	var rounds []int64
	for _, s := range samples {
		if _, seen := byRound[s.At]; !seen {
			byRound[s.At] = nil
			rounds = append(rounds, s.At)
		}
		if s.OldestUnsent == nil {
			continue
		}
		if s.EventsUpdated != nil {
			r.FromDatabase++
		}
		if p := byRound[s.At]; p == nil || *s.OldestUnsent > p.value {
			byRound[s.At] = &point{at: time.Unix(s.At, 0).UTC(), value: *s.OldestUnsent}
		}
	}
	slices.Sort(rounds)
	r.Rounds = len(rounds)
	var points []point
	for _, at := range rounds {
		if p := byRound[at]; p != nil {
			points = append(points, *p)
		}
	}
	r.Samples = len(points)
	if len(points) == 0 {
		return r
	}
	r.From, r.To = points[0].at, points[len(points)-1].at
	var open *outboxEpisode
	for i, p := range points {
		if r.Max == nil || p.value > *r.Max {
			r.Max, r.MaxAt = new(p.value), p.at
		}
		if i > 0 {
			gap := p.at.Sub(points[i-1].at).Seconds()
			if gap > r.Gap {
				r.Gap, r.GapFrom = gap, points[i-1].at
			}
			if gap >= outboxLongSeconds {
				r.LongGaps = append(r.LongGaps, outboxEpisode{From: points[i-1].at, To: p.at, Peak: gap})
			}
		}
		switch {
		case p.value >= outboxLongSeconds && open == nil:
			open = &outboxEpisode{From: p.at, To: p.at, Peak: p.value}
		case p.value >= outboxLongSeconds:
			open.To, open.Peak = p.at, max(open.Peak, p.value)
		case open != nil:
			r.Long = append(r.Long, *open)
			open = nil
		}
	}
	if open != nil {
		r.Long = append(r.Long, *open)
	}
	return r
}

func outboxWindowsOf(procs []dispatchProcess, ws, we time.Time) ([]outboxWindowCount, string) {
	counts := map[string]*outboxWindowCount{}
	for _, outcome := range outboxWindowOutcomes {
		counts[outcome] = &outboxWindowCount{Outcome: outcome}
	}
	exported := false
	add := func(series map[string]float64, end bool) {
		for key, v := range series {
			name, labels := splitMetricKey(key)
			c := counts[labels["outcome"]]
			if name != outboxWindowsMetric || c == nil {
				continue
			}
			exported = true
			if end {
				c.End += v
			} else {
				c.Start += v
			}
		}
	}
	for _, p := range procs {
		var good []processScrape
		for _, s := range p.Scrapes {
			if s.Series != nil {
				good = append(good, s)
			}
		}
		completedBy := func(t time.Time) int {
			at := -1
			for i, s := range good {
				if !s.CompletedAt.IsZero() && !s.CompletedAt.Before(s.At) && !s.CompletedAt.After(t) {
					at = i
				}
			}
			return at
		}
		if p.StartTime.IsZero() || p.StartTime.Before(ws) {
			from := completedBy(ws)
			if from < 0 {
				return nil, "the process at " + p.Address + " has no scrape known to have completed at or before the window's start"
			}
			add(good[from].Series, false)
		}
		end := completedBy(we)
		after := slices.ContainsFunc(good, func(s processScrape) bool { return s.At.After(we) })
		switch {
		case p.Final != nil && !after:
			add(p.Final.Series, true)
		case end >= 0:
			add(good[end].Series, true)
		default:
			return nil, "the process at " + p.Address + " has no scrape known to have completed at or before the window's end"
		}
	}
	if !exported {
		return nil, "no Dispatch process's scrape holds " + outboxWindowsMetric + ", which a build older than the lane window does not export"
	}
	out := make([]outboxWindowCount, 0, len(outboxWindowOutcomes))
	for _, outcome := range outboxWindowOutcomes {
		out = append(out, *counts[outcome])
	}
	return out, ""
}

func outboxMeasures(r outboxReading) []measure {
	out := []measure{outboxHealthzMeasure(r.Healthz)}
	for _, outcome := range outboxWindowOutcomes {
		id := fmt.Sprintf(measureOutboxWindowsFormat, outcome)
		i := slices.IndexFunc(r.Windows, func(c outboxWindowCount) bool { return c.Outcome == outcome })
		if i < 0 {
			out = append(out, measure{ID: id, Unit: unitCount, State: measureUnmeasured, Reason: r.WindowsReason})
			continue
		}
		c := r.Windows[i]
		delta := c.End - c.Start
		out = append(out, measure{ID: id, Value: &delta, Unit: unitCount, State: measurePass,
			Reason: fmt.Sprintf("%s{outcome=%q} summed over each Dispatch process's scrape: %s at the window's start, %s at its end, %s in the window",
				outboxWindowsMetric, outcome, outboxNumber(c.Start), outboxNumber(c.End), outboxNumber(delta))})
	}
	out = append(out, outboxUnsentMeasures(r.Unsent)...)
	return append(out, outboxDumpMeasure(r.Dump))
}

func outboxDumpMeasure(d *outboxDumpRecord) measure {
	if d == nil {
		zero := 0.0
		return measure{ID: measureOutboxDump, Value: &zero, Unit: unitCount, State: measurePass,
			Reason: fmt.Sprintf("no Dispatch pod was dumped in this step: it holds no %s, which the run writes once, at the first read of each Dispatch pod's outbox series that finds the oldest unsent event %d s old or more and the sends unchanged for %d s",
				outboxDumpFile, outboxLongSeconds, outboxLongSeconds)}
	}
	holder := ", no pod's log naming a holder"
	if d.Holder != nil {
		holder = " and the holder " + d.Holder.Pod
		if d.Holder.Instance != nil {
			holder += " (instance " + *d.Holder.Instance + ")"
		}
		holder += " last"
	}
	pods := make([]string, 0, len(d.Pods))
	for _, p := range d.Pods {
		read := fmt.Sprintf("%s, the %s, at %s", p.Pod, p.Role, p.At)
		switch {
		case !p.Sent:
			read += ", the SIGQUIT not delivered"
		case p.Log != nil:
			read += ", its goroutines in " + *p.Log
		default:
			read += ", no log of its dumped container read"
		}
		pods = append(pods, read)
	}
	n := float64(len(d.Pods))
	return measure{ID: measureOutboxDump, Value: &n, Unit: unitCount, State: measurePass,
		Reason: fmt.Sprintf("the outbox stood still, its oldest unsent event %s s old and its sends unchanged at %s since %s, so each Dispatch pod's envoy-dispatch was sent SIGQUIT, standbys first%s: %s",
			outboxNumber(d.Why.OldestUnsent), outboxNumber(d.Why.Sent), time.Unix(d.Why.UnchangedSince, 0).UTC().Format(time.RFC3339), holder, strings.Join(pods, "; "))}
}

func outboxHealthzMeasure(h outboxHealthzRecord) measure {
	field := func(p outboxHealthzPod, name string) string {
		raw, ok := p.Healthz[name]
		if !ok {
			return name + " absent"
		}
		return name + " " + string(raw)
	}
	pods := make([]string, 0, len(h.Pods))
	for _, p := range h.Pods {
		if p.Healthz == nil {
			why := "unreadable"
			if p.Error != nil {
				why = *p.Error
			}
			pods = append(pods, p.Pod+" no answer ("+why+")")
			continue
		}
		read := fmt.Sprintf("%s %d %s, %s, %s", p.Pod, p.Status, field(p, "ok"), field(p, "outbox_inbox"), field(p, "outbox_one_at_a_time"))
		if p.NoFastBatchLine {
			read += ", its log holds the line that the stream takes no fast batch"
		}
		pods = append(pods, read)
	}
	if len(pods) == 0 {
		pods = append(pods, "no Dispatch pod read")
	}
	check := "the run set no --outbox-lane-window, so nothing was checked"
	switch {
	case h.Checked && h.LaneWindow != nil && len(h.Problems) == 0:
		check = fmt.Sprintf("checked at DISPATCH_OUTBOX_LANE_WINDOW %d: passed", *h.LaneWindow)
	case h.Checked && h.LaneWindow != nil:
		check = fmt.Sprintf("checked at DISPATCH_OUTBOX_LANE_WINDOW %d: stopped the run: %s", *h.LaneWindow, strings.Join(h.Problems, "; "))
	}
	return measure{ID: measureOutboxHealthz, State: measurePass,
		Reason: "each Dispatch pod's /healthz before any load: " + strings.Join(pods, "; ") + "; " + check}
}

func outboxUnsentMeasures(u outboxUnsentRun) []measure {
	read := fmt.Sprintf("%s, read every Dispatch pod's /metrics from before the pre-window phase to the window's end (%s)", outbox.OldestUnsentMetric, outboxWatchFile)
	if u.FromDatabase > 0 {
		read += fmt.Sprintf(", and in %d rounds, where no pod served it, the same age read from the database", u.FromDatabase)
	}
	if u.Samples == 0 {
		why := fmt.Sprintf("%s: no round of its %d read a value", read, u.Rounds)
		return []measure{
			{ID: measureOutboxUnsentRunMax, Unit: unitSeconds, State: measureUnmeasured, Reason: why},
			{ID: measureOutboxUnsentOverLine, Unit: unitCount, State: measureUnmeasured, Reason: why},
		}
	}
	stamp := func(t time.Time) string { return t.Format(time.RFC3339) }
	gap := "no two samples"
	if u.Samples > 1 {
		gap = fmt.Sprintf("%s s from %s", outboxNumber(u.Gap), stamp(u.GapFrom))
	}
	maxLine := measure{ID: measureOutboxUnsentRunMax, Value: u.Max, Unit: unitSeconds, State: measurePass,
		Reason: fmt.Sprintf("%s: %d samples in %d rounds from %s to %s; the most %s s at %s; the longest gap between two samples %s",
			read, u.Samples, u.Rounds, stamp(u.From), stamp(u.To), outboxNumber(*u.Max), stamp(u.MaxAt), gap)}
	var named []string
	for _, e := range u.Long {
		named = append(named, fmt.Sprintf("%s s or more from %s to %s, at most %s s", strconv.Itoa(outboxLongSeconds), stamp(e.From), stamp(e.To), outboxNumber(e.Peak)))
	}
	for _, e := range u.LongGaps {
		named = append(named, fmt.Sprintf("a gap of %s s from %s to %s", outboxNumber(e.Peak), stamp(e.From), stamp(e.To)))
	}
	count := float64(len(named))
	reason := fmt.Sprintf("no value and no gap between two samples of %d s or more", outboxLongSeconds)
	if len(named) > 0 {
		reason = strings.Join(named, "; ")
	}
	return []measure{maxLine, {ID: measureOutboxUnsentOverLine, Value: &count, Unit: unitCount, State: measurePass,
		Reason: fmt.Sprintf("%s: %s", read, reason)}}
}

func outboxNumber(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }
