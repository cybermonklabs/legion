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

// report reduces load.sh's samples into its report (README.md, "The report"): each phase's apply and
// park rates and batch p99, the lag curve, the 10x catch-up and the rebind, with three verdicts.
// Histograms and counters are cumulative, so a phase's figures are its last sample less its first.
// A missing sample, metric or snapshot is UNKNOWN, never a zero: report prints "UNKNOWN: <why>",
// writes no report and answers 2. It answers 1 when a verdict fails and 0 when every verdict passes.
func report(args []string, stdout io.Writer) int {
	flags := flag.NewFlagSet("report", flag.ContinueOnError)
	flags.SetOutput(stdout)
	samplesPath := flags.String("samples", "", "the sampler's samples, one JSON object a line")
	phasesPath := flags.String("phases", "", "the run's marks: name, event and time, tab separated")
	backlogPath := flags.String("backlog", "", "the offline backlog's JSON: messages, by_kind, last_sequence")
	limit := flags.Int64("stream-max-bytes", 0, "the stream's byte limit")
	out := flags.String("out", "", "where the report's JSON goes")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if *samplesPath == "" || *phasesPath == "" || *backlogPath == "" || *limit <= 0 || *out == "" {
		fmt.Fprintln(stdout, "UNKNOWN: report needs -samples, -phases, -backlog, -stream-max-bytes and -out")
		return 2
	}
	result, err := reduce(*samplesPath, *phasesPath, *backlogPath, *limit)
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

// unknownError is a reason the report cannot judge the run.
type unknownError string

func (e unknownError) Error() string { return string(e) }

// sample is one line of the sampler's output.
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
		Bytes *int64 `json:"bytes"`
	} `json:"stream"`
	Live *liveSnapshot `json:"live"`
	at   time.Time
}

// liveSnapshot is load.sh's reading, after the rebind, of the live CI deliveries Dispatch has
// neither applied nor parked: how many were sent, how many are pending, and the oldest's age.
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
	Rebind             rebind                  `json:"rebind"`
}

// stampOf reads load.sh's RFC 3339 stamps, nanoseconds or fewer.
func stampOf(s string) (time.Time, error) { return time.Parse(time.RFC3339Nano, s) }

func reduce(samplesPath, phasesPath, backlogPath string, limit int64) (reportResult, error) {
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

	result := reportResult{Phases: map[string]phaseFigures{}, Verdicts: map[string]string{}}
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
		if figures.BatchP99 == nil {
			return reportResult{}, unknownError(fmt.Sprintf("the apply histogram is missing or empty in phase %s", name))
		}
		result.Phases[name] = figures
	}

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
	// A sample proves the catch-up only where the intake holds dispatch-ci (bound 1) and the broker
	// reads nothing pending and nothing awaiting an acknowledgement: an intake that loses its hold
	// writes a lag of 0 and bound 0 with work still pending (delivery/ci_event_intake.go).
	result.Verdicts["lag_zero_within_10m_of_10x"] = "FAIL"
	for _, s := range samples {
		if s.at.Before(peak) || s.at.After(peak.Add(10*time.Minute)) {
			continue
		}
		bound, okBound := metric(s.Metrics, "envoy_dispatch_ci_intake_bound")
		if !okBound || s.Consumer.NumPending == nil || s.Consumer.NumAckPending == nil {
			return reportResult{}, unknownError(fmt.Sprintf("a sample at %s, within 10 minutes of the 10x end, holds no bound gauge, no broker pending count or no acknowledgement-pending count", s.Time))
		}
		lag, _ := metric(s.Metrics, "envoy_dispatch_ci_intake_lag_messages")
		if lag == 0 && bound == 1 && *s.Consumer.NumPending == 0 && *s.Consumer.NumAckPending == 0 {
			seconds := s.at.Sub(peak).Seconds()
			result.PeakCatchupSeconds = &seconds
			result.Verdicts["lag_zero_within_10m_of_10x"] = "PASS"
			break
		}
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

// gapAbove reports whether two samples next to each other are further apart than limit.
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

// metric sums every sample of name in text, any labels; false where text holds none.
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

// counter is metric, with a counter declared (# TYPE) and not yet sampled read as 0.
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

// buckets are the apply histogram's cumulative counts by upper bound, +Inf as math.Inf(1).
func buckets(text string) map[float64]float64 {
	out := map[float64]float64{}
	for _, line := range strings.Split(text, "\n") {
		if !strings.HasPrefix(line, "envoy_dispatch_ci_intake_apply_seconds_bucket{") {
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

// p99 is the 99th percentile of the applies between two samples, interpolated in its bucket, or
// {"above_seconds": b} where it falls in the +Inf bucket above b; nil where the histogram is missing,
// went back or holds no apply.
func p99(before, after string) map[string]any {
	left, right := buckets(before), buckets(after)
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
