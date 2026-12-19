package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	lagFamily     = "envoy_dispatch_ci_intake_lag_messages"
	oldestFamily  = "envoy_dispatch_ci_intake_oldest_pending_seconds"
	applyFamily   = "envoy_dispatch_ci_intake_apply_seconds"
	cpuFamily     = "process_cpu_seconds_total"
	sampleTimeout = 30 * time.Second
)

// phaseSpan is one phase of the phases file: its name and its start and end, in Unix milliseconds.
type phaseSpan struct {
	Name       string `json:"name"`
	Start, End int64
}

// readPhases reads intake.sh's phases file: "phase start <name> <ms>", "phase end <name> <ms>" and
// "<event> <ms>" lines (dispatch start, backlog seeded, drained), the last value of each event kept.
func readPhases(path string) ([]phaseSpan, map[string]int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	var phases []phaseSpan
	events := map[string]int64{}
	lines := bufio.NewScanner(f)
	for lines.Scan() {
		fields := strings.Fields(lines.Text())
		if len(fields) < 2 {
			continue
		}
		ms, err := strconv.ParseInt(fields[len(fields)-1], 10, 64)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %q: %w", path, lines.Text(), err)
		}
		if fields[0] == "phase" && len(fields) == 4 {
			switch fields[1] {
			case "start":
				phases = append(phases, phaseSpan{Name: fields[2], Start: ms})
			case "end":
				for i := range phases {
					if phases[i].Name == fields[2] && phases[i].End == 0 {
						phases[i].End = ms
					}
				}
			}
			continue
		}
		events[strings.Join(fields[:len(fields)-1], " ")] = ms
	}
	return phases, events, lines.Err()
}

func readSamples(path string) ([]sampleLine, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []sampleLine
	lines := bufio.NewScanner(f)
	lines.Buffer(make([]byte, 0, 1<<20), 16<<20)
	for lines.Scan() {
		var s sampleLine
		if err := json.Unmarshal(lines.Bytes(), &s); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		out = append(out, s)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].T < out[j].T })
	return out, lines.Err()
}

// at is the first sample at or after ms within sampleTimeout, or nil.
func at(samples []sampleLine, ms int64) *sampleLine {
	i := sort.Search(len(samples), func(i int) bool { return samples[i].T >= ms })
	if i < len(samples) && samples[i].T-ms <= sampleTimeout.Milliseconds() {
		return &samples[i]
	}
	return nil
}

// bucketCounts is a histogram family's cumulative counts by upper bound, summed over its other
// labels, of the series whose labels hold every pair of labels (`k="v"`).
func bucketCounts(metrics map[string]float64, family string, want ...string) map[float64]float64 {
	out := map[float64]float64{}
	for series, v := range metrics {
		name, labels, _ := strings.Cut(series, "{")
		if name != family+"_bucket" || !hasLabels(labels, want) {
			continue
		}
		_, rest, ok := strings.Cut(labels, `le="`)
		if !ok {
			continue
		}
		bound, _, _ := strings.Cut(rest, `"`)
		le, err := strconv.ParseFloat(bound, 64)
		if err != nil {
			continue
		}
		out[le] += v
	}
	return out
}

func hasLabels(set string, labels []string) bool {
	for _, l := range labels {
		if !strings.Contains(set, l) {
			return false
		}
	}
	return true
}

// quantile is histogram_quantile over the difference of two cumulative bucket sets: q's value by
// linear interpolation inside its bucket, +Inf where it falls past the largest finite bound, and NaN
// with no observation.
func quantile(q float64, before, after map[float64]float64) float64 {
	bounds := make([]float64, 0, len(after))
	for le := range after {
		bounds = append(bounds, le)
	}
	slices.Sort(bounds)
	if len(bounds) == 0 {
		return math.NaN()
	}
	total := after[bounds[len(bounds)-1]] - before[bounds[len(bounds)-1]]
	if total <= 0 {
		return math.NaN()
	}
	rank, lower, below := q*total, 0.0, 0.0
	for _, le := range bounds {
		count := after[le] - before[le]
		if count >= rank {
			if math.IsInf(le, 1) {
				return math.Inf(1)
			}
			if count == below {
				return le
			}
			return lower + (le-lower)*(rank-below)/(count-below)
		}
		lower, below = le, count
	}
	return math.Inf(1)
}

// phaseReport is one phase's figures, each over the phase's samples: the messages the stream took
// and the messages dispatch-ci acknowledged a second, the batches applied and their p50, p99 and mean
// seconds, Dispatch's CPU, the database's commits and inserted rows a second, and the most lag.
type phaseReport struct {
	Name           string  `json:"name"`
	Seconds        float64 `json:"seconds"`
	StreamRate     float64 `json:"stream_msgs_per_s"`
	AppliedRate    float64 `json:"applied_msgs_per_s"`
	Batches        float64 `json:"batches"`
	BatchP50       float64 `json:"batch_p50_s"`
	BatchP99       float64 `json:"batch_p99_s"`
	P99PastLast    bool    `json:"batch_p99_past_last_bucket,omitempty"`
	FullBatches    float64 `json:"full_batches"`
	FullBatchP99   float64 `json:"full_batch_p99_s"`
	BatchMean      float64 `json:"batch_mean_s"`
	DispatchCPU    float64 `json:"dispatch_cpu_cores"`
	DBCommits      float64 `json:"db_commits_per_s"`
	DBInserts      float64 `json:"db_rows_inserted_per_s"`
	MaxLag         float64 `json:"max_lag_messages"`
	MaxPending     uint64  `json:"max_consumer_num_pending"`
	MaxOldestAge   float64 `json:"max_oldest_unacked_s"`
	SamplesMissing bool    `json:"samples_missing,omitempty"`
}

// minuteRow is the lag table's row for one minute of the run.
type minuteRow struct {
	Minute        int     `json:"minute"`
	Phase         string  `json:"phase"`
	Lag           float64 `json:"lag_messages"`
	LagKnown      bool    `json:"lag_known"`
	NumPending    uint64  `json:"consumer_num_pending"`
	NumAckPending int     `json:"consumer_num_ack_pending"`
	OldestPending float64 `json:"oldest_pending_s"`
	OldestUnacked float64 `json:"oldest_unacked_s"`
	AckFloor      uint64  `json:"ack_floor"`
	StreamLast    uint64  `json:"stream_last_seq"`
}

// runReport is report's JSON (-out).
type runReport struct {
	Phases []phaseReport `json:"phases"`
	Lag    []minuteRow   `json:"lag_by_minute"`
	// The 10x rule: seconds from the peak phase's end to the first sample where the lag gauge and
	// dispatch-ci's num_pending both read 0; -1 where no sample did.
	Peak           string  `json:"peak,omitempty"`
	CatchUpSeconds float64 `json:"catch_up_s"`
	CatchUpRate    float64 `json:"catch_up_applied_msgs_per_s"`
	PeakVerdict    string  `json:"peak_verdict,omitempty"`
	// The backlog rule: seconds from Dispatch's first delivery to the acknowledgement floor passing
	// the backlog's last sequence, and the most live lag meanwhile.
	BacklogLastSeq  uint64   `json:"backlog_last_seq,omitempty"`
	BindMS          int64    `json:"bind_ms,omitempty"`
	ParkSeconds     float64  `json:"park_s,omitempty"`
	ParkRate        float64  `json:"park_msgs_per_s,omitempty"`
	MaxLiveLag      float64  `json:"max_live_lag_s,omitempty"`
	ParkVerdict     string   `json:"park_verdict,omitempty"`
	LiveLagVerdict  string   `json:"live_lag_verdict,omitempty"`
	Samples         int      `json:"samples"`
	SamplesWithLag  int      `json:"samples_with_lag_gauge"`
	SampleErrors    int      `json:"samples_with_a_failed_read"`
	FirstSampleErrs []string `json:"first_sample_errors,omitempty"`
}

func gauge(s *sampleLine, family string) (float64, bool) {
	if s == nil {
		return 0, false
	}
	return metricValue(s.Metrics, family)
}

func phaseOf(phases []phaseSpan, ms int64) string {
	for _, p := range phases {
		if ms >= p.Start && (p.End == 0 || ms < p.End) {
			return p.Name
		}
	}
	return ""
}

// buildReport computes runReport from the samples and the phases; peak names the phase the 10x rule
// reads, backlogLast the backlog's last sequence (0: no backlog), within each rule's bound.
func buildReport(samples []sampleLine, phases []phaseSpan, peak string, backlogLast uint64, within time.Duration, parkWithin time.Duration) runReport {
	r := runReport{Samples: len(samples), CatchUpSeconds: -1, Peak: peak, BacklogLastSeq: backlogLast}
	for i := range samples {
		s := &samples[i]
		if _, ok := gauge(s, lagFamily); ok {
			r.SamplesWithLag++
		}
		if s.MetricsErr != "" || s.ConsumerErr != "" || s.StreamErr != "" || s.DBErr != "" {
			r.SampleErrors++
			if len(r.FirstSampleErrs) < 5 {
				r.FirstSampleErrs = append(r.FirstSampleErrs, strings.TrimSpace(fmt.Sprintf("%d %s %s %s %s", s.T, s.MetricsErr, s.ConsumerErr, s.StreamErr, s.DBErr)))
			}
		}
	}
	for _, p := range phases {
		pr := phaseReport{Name: p.Name}
		first, last := at(samples, p.Start), at(samples, p.End)
		if p.End == 0 || first == nil || last == nil || first.Consumer == nil || last.Consumer == nil || first.Stream == nil || last.Stream == nil {
			pr.SamplesMissing = true
			r.Phases = append(r.Phases, pr)
			continue
		}
		dt := float64(last.T-first.T) / 1000
		pr.Seconds = dt
		pr.StreamRate = float64(last.Stream.LastSeq-first.Stream.LastSeq) / dt
		pr.AppliedRate = float64(last.Consumer.AckFloorStreamSeq-first.Consumer.AckFloorStreamSeq) / dt
		c0, _ := metricValue(first.Metrics, applyFamily+"_count")
		c1, _ := metricValue(last.Metrics, applyFamily+"_count")
		s0, _ := metricValue(first.Metrics, applyFamily+"_sum")
		s1, _ := metricValue(last.Metrics, applyFamily+"_sum")
		pr.Batches = c1 - c0
		if pr.Batches > 0 {
			pr.BatchMean = (s1 - s0) / pr.Batches
		}
		b0, b1 := bucketCounts(first.Metrics, applyFamily), bucketCounts(last.Metrics, applyFamily)
		pr.BatchP50, _ = boundedQuantile(0.5, b0, b1)
		pr.BatchP99, pr.P99PastLast = boundedQuantile(0.99, b0, b1)
		// The intake counts a batch under its size class (delivery.ciBatchSize); "100" is a full
		// batch, the size a backlog applies at.
		f0, f1 := bucketCounts(first.Metrics, applyFamily, `size="100"`), bucketCounts(last.Metrics, applyFamily, `size="100"`)
		pr.FullBatchP99, _ = boundedQuantile(0.99, f0, f1)
		if inf := math.Inf(1); len(f1) > 0 {
			pr.FullBatches = f1[inf] - f0[inf]
		}
		// Dispatch's CPU: /proc's reading of its process (sample -pid), else process_cpu_seconds_total.
		pr.DispatchCPU = (last.ProcCPU - first.ProcCPU) / dt
		if first.ProcCPU == 0 {
			cpu0, _ := gauge(first, cpuFamily)
			cpu1, _ := gauge(last, cpuFamily)
			pr.DispatchCPU = (cpu1 - cpu0) / dt
		}
		if first.DB != nil && last.DB != nil {
			pr.DBCommits = float64(last.DB.XactCommit-first.DB.XactCommit) / dt
			pr.DBInserts = float64(last.DB.TupInserted-first.DB.TupInserted) / dt
		}
		for i := range samples {
			s := &samples[i]
			if s.T < first.T || s.T > last.T {
				continue
			}
			if lag, ok := gauge(s, lagFamily); ok {
				pr.MaxLag = math.Max(pr.MaxLag, lag)
			}
			if s.Consumer != nil {
				pr.MaxPending = max(pr.MaxPending, s.Consumer.NumPending)
			}
			if s.OldestUnackedMS > 0 {
				pr.MaxOldestAge = math.Max(pr.MaxOldestAge, float64(s.T-s.OldestUnackedMS)/1000)
			}
		}
		r.Phases = append(r.Phases, pr)
	}
	if len(samples) > 0 && len(phases) > 0 {
		start := phases[0].Start
		for m := 0; ; m++ {
			ms := start + int64(m)*60_000
			if ms > samples[len(samples)-1].T {
				break
			}
			s := at(samples, ms)
			row := minuteRow{Minute: m, Phase: phaseOf(phases, ms)}
			if s != nil {
				row.Lag, row.LagKnown = gauge(s, lagFamily)
				row.OldestPending, _ = gauge(s, oldestFamily)
				if s.Consumer != nil {
					row.NumPending, row.NumAckPending, row.AckFloor = s.Consumer.NumPending, s.Consumer.NumAckPending, s.Consumer.AckFloorStreamSeq
				}
				if s.Stream != nil {
					row.StreamLast = s.Stream.LastSeq
				}
				if s.OldestUnackedMS > 0 {
					row.OldestUnacked = float64(s.T-s.OldestUnackedMS) / 1000
				}
			}
			r.Lag = append(r.Lag, row)
		}
	}
	if peak != "" {
		r.PeakVerdict = "UNKNOWN"
		for _, p := range phases {
			if p.Name != peak || p.End == 0 {
				continue
			}
			end := at(samples, p.End)
			if end == nil {
				break
			}
			r.PeakVerdict = "FAIL"
			for i := range samples {
				s := &samples[i]
				if s.T < p.End || s.Consumer == nil {
					continue
				}
				if lag, ok := gauge(s, lagFamily); ok && lag == 0 && s.Consumer.NumPending == 0 {
					r.CatchUpSeconds = float64(s.T-p.End) / 1000
					if r.CatchUpSeconds > 0 && end.Consumer != nil {
						r.CatchUpRate = float64(s.Consumer.AckFloorStreamSeq-end.Consumer.AckFloorStreamSeq) / r.CatchUpSeconds
					}
					if r.CatchUpSeconds <= within.Seconds() {
						r.PeakVerdict = "PASS"
					}
					break
				}
			}
		}
	}
	if backlogLast > 0 {
		r.ParkVerdict, r.LiveLagVerdict = "UNKNOWN", "UNKNOWN"
		for i := range samples {
			s := &samples[i]
			if s.Consumer != nil && s.Consumer.DeliveredStreamSeq > 0 && r.BindMS == 0 {
				r.BindMS = s.T
			}
			if s.OldestLiveUnackedMS > 0 && r.BindMS > 0 {
				r.MaxLiveLag = math.Max(r.MaxLiveLag, float64(s.T-s.OldestLiveUnackedMS)/1000)
			}
			if r.BindMS > 0 && r.ParkSeconds == 0 && s.Consumer != nil && s.Consumer.AckFloorStreamSeq >= backlogLast {
				r.ParkSeconds = float64(s.T-r.BindMS) / 1000
				r.ParkRate = float64(backlogLast) / r.ParkSeconds
			}
		}
		if r.BindMS > 0 {
			r.ParkVerdict = "FAIL"
			if r.ParkSeconds > 0 && r.ParkSeconds <= parkWithin.Seconds() {
				r.ParkVerdict = "PASS"
			}
			r.LiveLagVerdict = "FAIL"
			if r.ParkSeconds > 0 && r.MaxLiveLag < within.Seconds() {
				r.LiveLagVerdict = "PASS"
			}
		}
	}
	return r
}

// boundedQuantile is quantile as JSON can hold it: -1 with no observation, and the largest finite
// bound with past true where q falls beyond it.
func boundedQuantile(q float64, before, after map[float64]float64) (float64, bool) {
	v := quantile(q, before, after)
	switch {
	case math.IsNaN(v):
		return -1, false
	case math.IsInf(v, 1):
		largest := 0.0
		for le := range after {
			if !math.IsInf(le, 1) {
				largest = math.Max(largest, le)
			}
		}
		return largest, true
	}
	return v, false
}

func number(v float64) string {
	if math.IsNaN(v) {
		return "n/a"
	}
	if math.IsInf(v, 1) {
		return "+Inf"
	}
	return strconv.FormatFloat(v, 'f', 3, 64)
}

// report reads -samples and -phases and writes runReport to -out, printing each phase, the lag
// every minute and each rule's verdict.
func report(args []string) error {
	fs := flag.NewFlagSet("report", flag.ExitOnError)
	samplesPath := fs.String("samples", "", "sample's file")
	phasesPath := fs.String("phases", "", "intake.sh's phases file")
	outPath := fs.String("out", "", "the report file")
	peak := fs.String("peak", "", "the phase whose end the 10x rule reads from")
	backlogLast := fs.Uint64("backlog-last-seq", 0, "the backlog's last sequence")
	within := fs.Duration("within", 10*time.Minute, "the catch-up and live-lag bound")
	parkWithin := fs.Duration("park-within", time.Hour, "the backlog's park bound")
	_ = fs.Parse(args)
	if *samplesPath == "" || *phasesPath == "" || *outPath == "" {
		return errors.New("-samples, -phases and -out are required")
	}
	samples, err := readSamples(*samplesPath)
	if err != nil {
		return err
	}
	phases, _, err := readPhases(*phasesPath)
	if err != nil {
		return err
	}
	r := buildReport(samples, phases, *peak, *backlogLast, *within, *parkWithin)
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(*outPath, b, 0o644); err != nil {
		return err
	}
	fmt.Printf("report: %d samples, %d with the lag gauge, %d with a failed read %q\n", r.Samples, r.SamplesWithLag, r.SampleErrors, r.FirstSampleErrs)
	for _, p := range r.Phases {
		if p.SamplesMissing {
			fmt.Printf("report: phase %s: samples missing\n", p.Name)
			continue
		}
		p99 := number(p.BatchP99)
		if p.P99PastLast {
			p99 = "above " + p99
		}
		fmt.Printf("report: phase %s: %.0f s, stream %.1f/s, applied %.1f/s, %.0f batches p50 %s s p99 %s s mean %s s, %.0f full batches p99 %s s, dispatch %.2f cores, db %.0f commits/s %.0f rows inserted/s, max lag %.0f, max num_pending %d, max oldest unacked %.0f s\n",
			p.Name, p.Seconds, p.StreamRate, p.AppliedRate, p.Batches, number(p.BatchP50), p99, number(p.BatchMean), p.FullBatches, number(p.FullBatchP99),
			p.DispatchCPU, p.DBCommits, p.DBInserts, p.MaxLag, p.MaxPending, p.MaxOldestAge)
	}
	fmt.Println("report: minute | phase | lag gauge | num_pending | num_ack_pending | oldest_pending_s | oldest_unacked_s | ack floor | stream last")
	for _, row := range r.Lag {
		lag := "n/a"
		if row.LagKnown {
			lag = strconv.FormatFloat(row.Lag, 'f', 0, 64)
		}
		fmt.Printf("report: %3d | %s | %s | %d | %d | %.0f | %.0f | %d | %d\n", row.Minute, row.Phase, lag, row.NumPending, row.NumAckPending, row.OldestPending, row.OldestUnacked, row.AckFloor, row.StreamLast)
	}
	if r.Peak != "" {
		fmt.Printf("report: after %s: lag 0 after %.0f s (catch-up %.1f applied/s): %s\n", r.Peak, r.CatchUpSeconds, r.CatchUpRate, r.PeakVerdict)
	}
	if r.BacklogLastSeq > 0 {
		fmt.Printf("report: backlog to seq %d: parked %.0f s after the bind (%.1f/s): %s; most live lag %.0f s: %s\n",
			r.BacklogLastSeq, r.ParkSeconds, r.ParkRate, r.ParkVerdict, r.MaxLiveLag, r.LiveLagVerdict)
	}
	return nil
}
