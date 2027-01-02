package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

func report(args []string, stdout io.Writer) int {
	flags := flag.NewFlagSet("report", flag.ContinueOnError)
	flags.SetOutput(stdout)
	samplesPath := flags.String("samples", "", "the sampler's samples, one JSON object a line")
	phasesPath := flags.String("phases", "", "the run's marks: name, event and time, tab separated")
	backlogPath := flags.String("backlog", "", "the offline backlog's JSON: messages, by_kind, last_sequence")
	limit := flags.Int64("stream-max-bytes", 0, "the stream's byte limit")
	headsPath := flags.String("heads", "", "the heads that each phase sends, as window writes them")
	viewsPath := flags.String("views", "", "the merge window's views at the end: the pull request's number and the time of its last write, tab separated")
	ordinary := flags.Int64("ordinary-per-second", 0, "how many CI events a second the 1x phase sends")
	tripPath := flags.String("round-trips", "", "the round trips that trip measured")
	out := flags.String("out", "", "where the report's JSON goes")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if *samplesPath == "" || *phasesPath == "" || *backlogPath == "" || *limit <= 0 || *headsPath == "" || *viewsPath == "" || *ordinary <= 0 || *tripPath == "" || *out == "" {
		fmt.Fprintln(stdout, "UNKNOWN: report needs -samples, -phases, -backlog, -stream-max-bytes, -heads, -views, -ordinary-per-second, -round-trips and -out")
		return 2
	}
	var result reportResult
	load := loadSent{ordinary: *ordinary}
	var err error
	if load.runs, err = readHeads(*headsPath); err == nil {
		load.views, err = readViews(*viewsPath)
	}
	if err == nil {
		result, err = reduce(*samplesPath, *phasesPath, *backlogPath, *limit, load)
	}
	if err == nil {
		result.RoundTrips, err = readRoundTrips(*tripPath)
	}
	var unknown unknownError
	if errors.As(err, &unknown) {
		fmt.Fprintln(stdout, "UNKNOWN: "+string(unknown))
		return 2
	}
	if err != nil {
		fmt.Fprintln(stdout, "UNKNOWN: "+err.Error())
		return 2
	}
	body, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		fmt.Fprintln(stdout, "UNKNOWN: "+err.Error())
		return 2
	}
	if err := os.WriteFile(*out, append(body, '\n'), 0o644); err != nil {
		fmt.Fprintln(stdout, "UNKNOWN: "+err.Error())
		return 2
	}
	summary := result
	summary.LagCurve = nil
	printed, _ := json.MarshalIndent(summary, "", "  ")
	fmt.Fprintln(stdout, string(printed))
	for _, verdict := range result.Verdicts {
		if verdict != "PASS" {
			return 1
		}
	}
	return 0
}

type unknownError string

func (e unknownError) Error() string { return string(e) }

type sample struct {
	Time     string `json:"time"`
	Phase    string `json:"phase"`
	Metrics  string `json:"metrics"`
	Consumer struct {
		NumPending    *int64 `json:"num_pending"`
		NumAckPending *int64 `json:"num_ack_pending"`
		AckFloor      struct {
			StreamSeq int64 `json:"stream_seq"`
		} `json:"ack_floor"`
	} `json:"consumer"`
	Stream struct {
		Bytes   *int64 `json:"bytes"`
		LastSeq *int64 `json:"last_seq"`
	} `json:"stream"`
	Live *liveSnapshot `json:"live"`
	at   time.Time
}

type liveSnapshot struct {
	Count         int64   `json:"count"`
	Pending       int64   `json:"pending"`
	OldestSeconds float64 `json:"oldest_seconds"`
}

type backlogFile struct {
	Messages     int64            `json:"messages"`
	ByKind       map[string]int64 `json:"by_kind"`
	LastSequence int64            `json:"last_sequence"`
}

type phaseFigures struct {
	Seconds          float64        `json:"seconds"`
	AppliedPerSecond float64        `json:"applied_per_second"`
	ParkedPerSecond  float64        `json:"parked_per_second"`
	BatchP99         map[string]any `json:"batch_p99"`
	HeadsSent        int64          `json:"heads_sent"`
	LeastViews       int64          `json:"least_views"`
	ViewsWritten     int64          `json:"views_written"`
	ViewWaits        *viewWaits     `json:"view_waits"`
	MostWaiting      int64          `json:"most_waiting"`
}

type viewWaits struct {
	Noted   float64 `json:"noted"`
	Counted float64 `json:"counted"`
	Over10s float64 `json:"over_10s"`
}

type lagPoint struct {
	Time                 string        `json:"time"`
	Phase                string        `json:"phase"`
	LagMessages          float64       `json:"lag_messages"`
	OldestPendingSeconds float64       `json:"oldest_pending_seconds"`
	NumPending           *int64        `json:"num_pending"`
	NumAckPending        *int64        `json:"num_ack_pending"`
	StreamBytes          *int64        `json:"stream_bytes"`
	Live                 *liveSnapshot `json:"live"`
}

type rebind struct {
	BacklogMessages          int64            `json:"backlog_messages"`
	BacklogByKind            map[string]int64 `json:"backlog_by_kind"`
	BacklogLastSequence      int64            `json:"backlog_last_sequence"`
	DrainSeconds             *float64         `json:"drain_seconds"`
	SampledMaxLiveLagSeconds float64          `json:"sampled_max_live_lag_seconds"`
}

type reportResult struct {
	Phases             map[string]phaseFigures `json:"phases"`
	LagCurve           []lagPoint              `json:"lag_curve,omitempty"`
	Verdicts           map[string]string       `json:"verdicts"`
	StreamBytesMax     int64                   `json:"stream_bytes_max"`
	StreamFillMax      float64                 `json:"stream_fill_max"`
	PeakCatchupSeconds *float64                `json:"peak_catchup_seconds"`
	MostWaitingAfter   *int64                  `json:"most_waiting_after_catchup"`
	Rebind             rebind                  `json:"rebind"`
	RoundTrips         []roundTrip             `json:"round_trips"`
	NotedHeads         *notedHeads             `json:"noted_heads"`
}

type noted struct {
	Heads         float64 `json:"heads"`
	OldestSeconds float64 `json:"oldest_seconds"`
}

type notedHeads struct {
	Peak noted `json:"peak"`
	End  noted `json:"end"`
}

func leastViews(heads int64) int64 { return (7*heads + 9) / 10 }

type loadSent struct {
	runs     map[string]sentRun
	views    []viewWritten
	ordinary int64
}

type sentRun struct{ first, heads, pulls int64 }

type viewWritten struct {
	number int64
	at     time.Time
}

func readHeads(path string) (map[string]sentRun, error) {
	body, err := os.ReadFile(path)
	if err != nil {
		return nil, unknownError("the heads that each phase sends cannot be read: " + err.Error())
	}
	sent := map[string]sentRun{}
	for line := range strings.Lines(string(body)) {
		var phase string
		var run sentRun
		if n, err := fmt.Sscanf(line, "%s\t%d\t%d\t%d", &phase, &run.first, &run.heads, &run.pulls); err != nil || n != 4 {
			return nil, unknownError(fmt.Sprintf("%q names no phase with its first head, its heads and those with a pull request", line))
		}
		sent[phase] = run
	}
	return sent, nil
}

func readViews(path string) ([]viewWritten, error) {
	body, err := os.ReadFile(path)
	if err != nil {
		return nil, unknownError("the merge window's views cannot be read: " + err.Error())
	}
	var views []viewWritten
	for line := range strings.Lines(string(body)) {
		number, stamp, _ := strings.Cut(strings.TrimSpace(line), "\t")
		view := viewWritten{}
		if view.number, err = strconv.ParseInt(number, 10, 64); err == nil {
			view.at, err = stampOf(stamp)
		}
		if err != nil {
			return nil, unknownError(fmt.Sprintf("%q is no pull request's number with the time of its view: %v", line, err))
		}
		views = append(views, view)
	}
	return views, nil
}

func (l loadSent) viewsWritten(run sentRun, start, end time.Time) (written int64) {
	for _, view := range l.views {
		if head := view.number - 1; head >= run.first && head < run.first+run.heads && !view.at.Before(start) && !view.at.After(end) {
			written++
		}
	}
	return written
}

func readRoundTrips(path string) ([]roundTrip, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, unknownError("the measured round trips cannot be read: " + err.Error())
	}
	defer file.Close()
	var measured []roundTrip
	for lines := json.NewDecoder(file); ; {
		var one roundTrip
		if err := lines.Decode(&one); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, unknownError("the measured round trips are not JSON: " + err.Error())
		}
		measured = append(measured, one)
	}
	if len(measured) == 0 {
		return nil, unknownError("no round trip was measured")
	}
	return measured, nil
}

func notedBy(samples []sample) *notedHeads {
	var held *notedHeads
	for _, s := range samples {
		heads, ok := metric(s.Metrics, "envoy_dispatch_ci_intake_noted_heads")
		if !ok {
			continue
		}
		oldest, _ := metric(s.Metrics, "envoy_dispatch_ci_intake_oldest_noted_head_seconds")
		if held == nil {
			held = &notedHeads{}
		}
		held.Peak = noted{Heads: max(held.Peak.Heads, heads), OldestSeconds: max(held.Peak.OldestSeconds, oldest)}
		held.End = noted{Heads: heads, OldestSeconds: oldest}
	}
	return held
}

func waitsBetween(before, after string) *viewWaits {
	const name = "envoy_dispatch_ci_intake_view_wait_seconds"
	left, right := buckets(before, name), buckets(after, name)
	if _, held := right[10]; !held {
		return nil
	}
	counted := right[math.Inf(1)] - left[math.Inf(1)]
	const gauge = "envoy_dispatch_ci_intake_noted_heads"
	first, okFirst := metric(before, gauge)
	last, okLast := metric(after, gauge)
	if !okFirst || !okLast {
		return nil
	}
	return &viewWaits{Noted: counted + last - first, Counted: counted, Over10s: counted - (right[10] - left[10])}
}

const (
	caughtUpVerdict = "caught_up_within_10m_of_10x"
	catchUpSamples  = 3
)

func (s sample) waiting() (events int64) {
	for _, n := range []*int64{s.Consumer.NumPending, s.Consumer.NumAckPending} {
		if n != nil {
			events += *n
		}
	}
	return events
}

func stampOf(s string) (time.Time, error) { return time.Parse(time.RFC3339Nano, s) }

func reduce(samplesPath, phasesPath, backlogPath string, limit int64, load loadSent) (reportResult, error) {
	samples, err := readSamples(samplesPath)
	if err != nil {
		return reportResult{}, err
	}
	if len(samples) == 0 {
		return reportResult{}, unknownError("no sample")
	}
	marks, err := readMarks(phasesPath)
	if err != nil {
		return reportResult{}, err
	}
	body, err := os.ReadFile(backlogPath)
	if err != nil {
		return reportResult{}, unknownError("the offline backlog cannot be read: " + err.Error())
	}
	var backlog backlogFile
	if err := json.Unmarshal(body, &backlog); err != nil {
		return reportResult{}, unknownError("the offline backlog is not JSON: " + err.Error())
	}
	mark := func(name, event string) (time.Time, error) {
		t, ok := marks[[2]string{name, event}]
		if !ok {
			return time.Time{}, unknownError(fmt.Sprintf("no %s %s mark", name, event))
		}
		return t, nil
	}

	result := reportResult{Phases: map[string]phaseFigures{}, Verdicts: map[string]string{}, NotedHeads: notedBy(samples)}
	viewed := true
	for _, p := range [][2]string{{"1x", "1x"}, {"10x", "10x"}, {"1x-after", "1x-after"}, {"live", "live-sampled"}} {
		name := p[0]
		start, err := mark(p[1], "start")
		if err != nil {
			return reportResult{}, err
		}
		end, err := mark(name, "end")
		if err != nil {
			return reportResult{}, err
		}
		var in []sample
		for _, s := range samples {
			if !s.at.Before(start) && !s.at.After(end) && s.Phase == name {
				in = append(in, s)
			}
		}
		if len(in) < 2 || in[0].at.Sub(start) > 30*time.Second || end.Sub(in[len(in)-1].at) > 30*time.Second ||
			gapAbove(in, 30*time.Second) {
			return reportResult{}, unknownError(fmt.Sprintf("the samples of phase %s leave a gap above 30 s", name))
		}
		first, last := in[0], in[len(in)-1]
		elapsed := last.at.Sub(first.at).Seconds()
		figures := phaseFigures{Seconds: elapsed}
		for _, c := range []struct {
			metric string
			into   *float64
		}{{"envoy_dispatch_ci_intake_applied_total", &figures.AppliedPerSecond}, {"envoy_dispatch_ci_intake_parked_total", &figures.ParkedPerSecond}} {
			before, okBefore := counter(first.Metrics, c.metric)
			after, okAfter := counter(last.Metrics, c.metric)
			if !okBefore || !okAfter || after < before {
				return reportResult{}, unknownError(fmt.Sprintf("%s is missing or went back in phase %s", c.metric, name))
			}
			*c.into = (after - before) / elapsed
		}
		figures.BatchP99 = p99(first.Metrics, last.Metrics)
		figures.ViewWaits = waitsBetween(first.Metrics, last.Metrics)
		if figures.BatchP99 == nil {
			return reportResult{}, unknownError(fmt.Sprintf("the apply histogram is missing or empty in phase %s", name))
		}
		runs := []string{name}
		if name == "live" {
			runs = []string{"offline", "live"}
			if start, err = mark("rebind", "start"); err != nil {
				return reportResult{}, err
			}
		}
		for _, name := range runs {
			run := load.runs[name]
			if run.pulls <= 0 {
				return reportResult{}, unknownError(fmt.Sprintf("nothing says how many heads the run %s sends", name))
			}
			figures.HeadsSent += run.pulls
			figures.ViewsWritten += load.viewsWritten(run, start, end)
		}
		for _, s := range in {
			figures.MostWaiting = max(figures.MostWaiting, s.waiting())
		}
		figures.LeastViews = leastViews(figures.HeadsSent)
		result.Phases[name] = figures
		viewed = viewed && figures.ViewWaits != nil && figures.ViewWaits.Counted >= float64(figures.LeastViews) && figures.ViewsWritten >= figures.LeastViews
	}
	result.Verdicts["window_views_in_each_phase"] = verdict(viewed)

	for _, s := range samples {
		lag, okLag := metric(s.Metrics, "envoy_dispatch_ci_intake_lag_messages")
		age, okAge := metric(s.Metrics, "envoy_dispatch_ci_intake_oldest_pending_seconds")
		if !okLag || !okAge {
			return reportResult{}, unknownError(fmt.Sprintf("a sample at %s holds no lag metric", s.Time))
		}
		if s.Stream.Bytes == nil {
			return reportResult{}, unknownError(fmt.Sprintf("a sample at %s holds no stream size", s.Time))
		}
		result.LagCurve = append(result.LagCurve, lagPoint{Time: s.Time, Phase: s.Phase, LagMessages: lag, OldestPendingSeconds: age,
			NumPending: s.Consumer.NumPending, NumAckPending: s.Consumer.NumAckPending, StreamBytes: s.Stream.Bytes, Live: s.Live})
		result.StreamBytesMax = max(result.StreamBytesMax, *s.Stream.Bytes)
	}
	result.StreamFillMax = float64(result.StreamBytesMax) / float64(limit)

	peak, err := mark("10x", "end")
	if err != nil {
		return reportResult{}, err
	}
	result.Verdicts[caughtUpVerdict] = "FAIL"
	var lastOf10x *int64
	var caught time.Time
	inRow := 0
	for _, s := range samples {
		if s.at.Before(peak) || s.at.After(peak.Add(10*time.Minute)) {
			continue
		}
		bound, okBound := metric(s.Metrics, "envoy_dispatch_ci_intake_bound")
		if !okBound || s.Consumer.NumPending == nil || s.Consumer.NumAckPending == nil {
			return reportResult{}, unknownError(fmt.Sprintf("a sample at %s, within 10 minutes of the 10x end, holds no bound gauge, no broker pending count or no acknowledgement-pending count", s.Time))
		}
		if lastOf10x == nil {
			if lastOf10x = s.Stream.LastSeq; lastOf10x == nil {
				return reportResult{}, unknownError(fmt.Sprintf("the sample at %s, the first after the 10x end, does not hold the stream's last sequence", s.Time))
			}
		}
		lag, _ := metric(s.Metrics, "envoy_dispatch_ci_intake_lag_messages")
		if bound != 1 || s.Consumer.AckFloor.StreamSeq < *lastOf10x || lag > float64(load.ordinary) || s.waiting() > load.ordinary {
			inRow = 0
			continue
		}
		if inRow++; inRow == 1 {
			caught = s.at
		}
		if inRow == catchUpSamples {
			seconds := caught.Sub(peak).Seconds()
			result.PeakCatchupSeconds = &seconds
			result.Verdicts[caughtUpVerdict] = "PASS"
			break
		}
	}
	if result.PeakCatchupSeconds != nil {
		var most int64
		for _, s := range samples {
			if s.Phase == "1x-after" && !s.at.Before(caught) {
				most = max(most, s.waiting())
			}
		}
		result.MostWaitingAfter = &most
	}

	bind, err := mark("rebind", "start")
	if err != nil {
		return reportResult{}, err
	}
	liveEnd, err := mark("live", "end")
	if err != nil {
		return reportResult{}, err
	}
	var live []sample
	for _, s := range samples {
		if s.Phase == "live" && !s.at.Before(bind) {
			live = append(live, s)
		}
	}
	until := liveEnd
	var drain *float64
	for _, s := range live {
		if s.Consumer.AckFloor.StreamSeq >= backlog.LastSequence {
			seconds := s.at.Sub(bind).Seconds()
			drain, until = &seconds, s.at
			break
		}
	}
	var ages []float64
	for i, s := range live {
		if s.at.After(until) {
			break
		}
		if s.Live == nil {
			if i > 0 {
				return reportResult{}, unknownError("a live sample of the rebind holds no live snapshot")
			}
			continue
		}
		ages = append(ages, s.Live.OldestSeconds)
	}
	if len(ages) == 0 {
		return reportResult{}, unknownError("no live snapshot during the rebind")
	}
	result.Rebind = rebind{BacklogMessages: backlog.Messages, BacklogByKind: backlog.ByKind, BacklogLastSequence: backlog.LastSequence,
		DrainSeconds: drain, SampledMaxLiveLagSeconds: slices.Max(ages)}
	result.Verdicts["rebind_drained_within_1h"] = verdict(drain != nil && *drain <= 3600)
	result.Verdicts["rebind_live_lag_under_10m"] = verdict(slices.Max(ages) < 600)
	return result, nil
}

func verdict(pass bool) string {
	if pass {
		return "PASS"
	}
	return "FAIL"
}

func gapAbove(in []sample, limit time.Duration) bool {
	for i := 1; i < len(in); i++ {
		if in[i].at.Sub(in[i-1].at) > limit {
			return true
		}
	}
	return false
}

func readSamples(path string) ([]sample, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, unknownError("the samples cannot be read: " + err.Error())
	}
	defer file.Close()
	var samples []sample
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 1<<20), 64<<20)
	for scanner.Scan() {
		if strings.TrimSpace(scanner.Text()) == "" {
			continue
		}
		var s sample
		if err := json.Unmarshal(scanner.Bytes(), &s); err != nil {
			return nil, unknownError("a sample is not JSON: " + err.Error())
		}
		if s.at, err = stampOf(s.Time); err != nil {
			return nil, unknownError(fmt.Sprintf("a sample's time %q: %v", s.Time, err))
		}
		samples = append(samples, s)
	}
	if err := scanner.Err(); err != nil {
		return nil, unknownError("the samples cannot be read: " + err.Error())
	}
	slices.SortStableFunc(samples, func(a, b sample) int { return a.at.Compare(b.at) })
	return samples, nil
}

func readMarks(path string) (map[[2]string]time.Time, error) {
	body, err := os.ReadFile(path)
	if err != nil {
		return nil, unknownError("the marks cannot be read: " + err.Error())
	}
	marks := map[[2]string]time.Time{}
	for _, line := range strings.Split(strings.TrimRight(string(body), "\n"), "\n") {
		if line == "" {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) != 3 {
			return nil, unknownError(fmt.Sprintf("a mark %q is not name, event and time", line))
		}
		t, err := stampOf(fields[2])
		if err != nil {
			return nil, unknownError(fmt.Sprintf("a mark's time %q: %v", fields[2], err))
		}
		marks[[2]string{fields[0], fields[1]}] = t
	}
	return marks, nil
}

func metric(text, name string) (float64, bool) {
	sum, found := 0.0, false
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 || strings.SplitN(fields[0], "{", 2)[0] != name {
			continue
		}
		v, err := strconv.ParseFloat(fields[1], 64)
		if err != nil {
			continue
		}
		sum, found = sum+v, true
	}
	return sum, found
}

func counter(text, name string) (float64, bool) {
	if v, ok := metric(text, name); ok {
		return v, true
	}
	if strings.Contains(text, "# TYPE "+name+" ") {
		return 0, true
	}
	return 0, false
}

var bucketBound = regexp.MustCompile(`le="([^"]+)"`)

func buckets(text, name string) map[float64]float64 {
	out := map[float64]float64{}
	for _, line := range strings.Split(text, "\n") {
		if !strings.HasPrefix(line, name+"_bucket{") {
			continue
		}
		fields := strings.Fields(line)
		match := bucketBound.FindStringSubmatch(fields[0])
		if len(fields) < 2 || match == nil {
			continue
		}
		bound, err := strconv.ParseFloat(match[1], 64)
		value, err2 := strconv.ParseFloat(fields[1], 64)
		if err != nil || err2 != nil {
			continue
		}
		out[bound] += value
	}
	return out
}

func p99(before, after string) map[string]any {
	const name = "envoy_dispatch_ci_intake_apply_seconds"
	left, right := buckets(before, name), buckets(after, name)
	inf := math.Inf(1)
	if _, ok := right[inf]; !ok {
		return nil
	}
	counts := map[float64]float64{}
	for bound, count := range right {
		counts[bound] = count - left[bound]
		if counts[bound] < 0 {
			return nil
		}
	}
	if counts[inf] <= 0 {
		return nil
	}
	bounds := make([]float64, 0, len(counts))
	for bound := range counts {
		bounds = append(bounds, bound)
	}
	slices.Sort(bounds)
	rank, prevBound, prevCount := 0.99*counts[inf], 0.0, 0.0
	for _, bound := range bounds {
		if counts[bound] >= rank {
			if math.IsInf(bound, 1) {
				return map[string]any{"above_seconds": prevBound}
			}
			return map[string]any{"seconds": prevBound + (bound-prevBound)*(rank-prevCount)/(counts[bound]-prevCount)}
		}
		prevBound, prevCount = bound, counts[bound]
	}
	return nil
}
