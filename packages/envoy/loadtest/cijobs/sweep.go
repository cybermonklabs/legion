package cijobs

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
)

// ReadingWindow is half open: From is included and To is excluded.
type ReadingWindow struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
}

func (w ReadingWindow) valid() bool { return !w.From.IsZero() && w.To.After(w.From) }

// A nil Value means unknown, never an observed zero.
type ReadingValue struct {
	Value   *float64      `json:"value"`
	Mark    string        `json:"mark"`
	Window  ReadingWindow `json:"window"`
	Source  string        `json:"source"`
	Command string        `json:"command"`
	Basis   string        `json:"basis"`
}
type SweepLogEntry struct {
	Timestamp   time.Time `json:"timestamp"`
	TextPayload string    `json:"textPayload"`
	Resource    struct {
		Labels map[string]string `json:"labels"`
	} `json:"resource"`
}
type SweepObservation struct {
	At              time.Time `json:"at"`
	Since           time.Time `json:"since,omitzero"`
	Failed          bool      `json:"failed"`
	LookbackSeconds float64   `json:"lookback_seconds"`
	RequestLower    float64   `json:"request_lower"`
	RequestUpper    float64   `json:"request_upper"`
}
type SweepSequence struct {
	Pod   string  `json:"pod"`
	Start float64 `json:"start"`
	End   float64 `json:"end"`
	Delta float64 `json:"delta"`
}
type SweepEvidence struct {
	Name    string          `json:"path"`
	Size    int64           `json:"size"`
	SHA256  string          `json:"sha256"`
	Method  string          `json:"method"`
	Call    string          `json:"call"`
	Request json.RawMessage `json:"request,omitempty"`
	Status  int             `json:"status"`
}
type SweepReadings struct {
	Version                int           `json:"version"`
	Window                 ReadingWindow `json:"window"`
	Complete               bool          `json:"complete"`
	Causes                 []string      `json:"incompleteness_causes"`
	SummarySweeps          int           `json:"summary_sweeps"`
	FailedSweeps           int           `json:"failed_sweeps"`
	DuplicateLines         int           `json:"duplicate_lines"`
	IgnoredLines           int           `json:"ignored_lines"`
	SummaryRequestLower    float64       `json:"summary_request_lower"`
	SummaryRequestUpper    float64       `json:"summary_request_upper"`
	SummaryRangeProvenance ReadingValue  `json:"summary_range_provenance"`
	// BusiestSummaryRequestUpper is an observation beside the cap, never the failed-sweep basis.
	BusiestSummaryRequestUpper *float64     `json:"busiest_summary_request_upper"`
	SweepRequestCap            int          `json:"sweep_request_cap"`
	FailedRequests             ReadingValue `json:"failed_requests"`
	// FailedModelSharePercent is the failed-sweep model's part of the redelivery-request axis.
	FailedModelSharePercent *float64           `json:"failed_model_share_percent"`
	RedeliveryRequests      ReadingValue       `json:"redelivery_requests"`
	ProfileRedeliveryBasis  string             `json:"profile_redelivery_basis"`
	FailureShare            ReadingValue       `json:"failure_share"`
	RelayDeliveries         ReadingValue       `json:"relay_deliveries"`
	Writes                  ReadingValue       `json:"writes"`
	ListRequests            ReadingValue       `json:"list_requests"`
	MeanGapSeconds          *float64           `json:"mean_gap_seconds"`
	SteadyLookbackSeconds   int                `json:"steady_lookback_seconds"`
	FirstLookbackSeconds    int                `json:"first_lookback_seconds"`
	Observations            []SweepObservation `json:"observations"`
	Sequences               []SweepSequence    `json:"sequences"`
	Evidence                []SweepEvidence    `json:"evidence"`
}

// SweepInputs contains parsed source answers, before any estimate is made.
type SweepInputs struct {
	Window                       ReadingWindow
	Logs                         []SweepLogEntry
	StartSequences, EndSequences map[string]float64
	RelayDeliveries              float64
	RelayPoints                  int
	Sources                      []string
	Command                      string
}

// SweepRequestCap is the production sweep's request cap. In
// packages/envoy/internal/dispatch/redeliver/sweep.go, defaultRequests is 300 and
// Sweeper.MaxRequests "caps redelivery requests per sweep; zero is 300". Only sweep_test.go sets
// MaxRequests in this repository. That package is not imported here.
const SweepRequestCap = 300

// ProfileRedeliveryBasis names the profile's redelivery-request axis: an upper end.
const ProfileRedeliveryBasis = "summary upper bound plus each failed sweep at the sweep's request cap (MODEL)"

// failedSweepBasis states why each failed sweep counts the cap: failed lines report no requests,
// and the sweep stops asking at its cap, so failed sweeps × cap is an upper end the code proves.
const failedSweepBasis = "Each failed sweep counts the sweep's own request cap, an upper end the code proves; failed lines do not report their requests. " +
	"packages/envoy/internal/dispatch/redeliver/sweep.go: defaultRequests = 300, and Sweeper.MaxRequests " +
	`"caps redelivery requests per sweep; zero is 300". A read of this repository finds MaxRequests set only in sweep_test.go, so Dispatch runs with the 300 default.`

// SummarizeSweep follows the production summary outcomes. A GUID can be requested again by
// a later sweep; only copied log entries are deduplicated, never requests across sweeps.
func SummarizeSweep(in SweepInputs) (SweepReadings, error) {
	r := SweepReadings{Version: 1, Window: in.Window, Complete: true, Causes: []string{}, SweepRequestCap: SweepRequestCap, ProfileRedeliveryBasis: ProfileRedeliveryBasis, SteadyLookbackSeconds: 66 * 60, FirstLookbackSeconds: 72 * 3600}
	if !in.Window.valid() {
		return r, errors.New("sweep window must have -from before -to")
	}
	value := func(mark, source, basis string, v *float64) ReadingValue {
		return ReadingValue{Value: v, Mark: mark, Window: in.Window, Source: source + "; " + strings.Join(in.Sources, ", "), Command: in.Command, Basis: basis}
	}
	unknown := func(cause string) { r.Complete = false; r.Causes = append(r.Causes, cause) }
	r.SummaryRangeProvenance = value("MEASURED", "Cloud Logging textPayload", "Range over sweeps that logged a summary only: lower=redelivered+request_refused; upper=lower+rate_limited+expired. deliveries is not a request count.", nil)
	r.FailedRequests = value("MODEL", "Cloud Logging textPayload and the production sweep's request cap", failedSweepBasis, nil)
	r.RedeliveryRequests = value("MODEL", "Cloud Logging textPayload", "Profile upper end: measured summary upper bound plus the separately labelled failed-sweep MODEL at the sweep's request cap.", nil)
	r.FailureShare = value("MODEL", "Cloud Logging and Cloud Monitoring", "Profile redelivery requests, including the failed-sweep MODEL, divided by relay deliveries in the same window; common share for every event kind because neither source identifies a kind.", nil)
	r.RelayDeliveries = value("MEASURED", "Cloud Monitoring run.googleapis.com/request_count", "Sum disjoint relay request-count series and their interval values in the window; an empty source is unknown.", nil)
	r.Writes = value("MEASURED", "Managed Prometheus nats_stream_last_seq", "max by (pod) at both endpoints; keep each pod's end-minus-start and use the maximum replica delta, never a sum or rate() of the series. A sequence delta is writes, not retained messages.", nil)
	r.ListRequests = value("MODEL", "Cloud Logging cadence and production sweep listing code", "100 attempts per page: one first page per observed sweep plus relay deliveries times mean listing horizon / mean sweep gap / 100. The steady horizon is 66 minutes, first sweep 72 hours, wider after a gap. Timestamp-minus-since includes sweep duration and is a conservative horizon proxy. Failed sweeps use the largest observed horizon. Cadence includes summary and failed lines; 66 minutes / mean gap gives steady sweeps per delivery.", nil)
	seen := map[string]bool{}
	largestUpper := 0.0
	largestHorizon := float64(r.SteadyLookbackSeconds)
	for _, entry := range in.Logs {
		if entry.Timestamp.IsZero() {
			return r, errors.New("sweep log entry has no timestamp")
		}
		if entry.Timestamp.Before(in.Window.From) || !entry.Timestamp.Before(in.Window.To) {
			continue
		}
		fields, err := logfmtFields(entry.TextPayload)
		if err != nil {
			return r, fmt.Errorf("sweep log at %s: %w", entry.Timestamp.Format(time.RFC3339Nano), err)
		}
		message := fields["msg"]
		if message != "webhook redelivery sweep" && message != "webhook redelivery sweep failed" {
			r.IgnoredLines++
			continue
		}
		key := entry.Timestamp.Format(time.RFC3339Nano) + "\x00" + entry.Resource.Labels["pod_name"] + "\x00" + entry.TextPayload
		if seen[key] {
			r.DuplicateLines++
			continue
		}
		seen[key] = true
		o := SweepObservation{At: entry.Timestamp, Failed: message == "webhook redelivery sweep failed"}
		if o.Failed {
			r.FailedSweeps++
		} else {
			o.Since, err = time.Parse(time.RFC3339Nano, fields["since"])
			if err != nil || o.Since.After(o.At) {
				return r, errors.New("sweep summary has an invalid since horizon")
			}
			o.LookbackSeconds = max(float64(r.SteadyLookbackSeconds), o.At.Sub(o.Since).Seconds())
			largestHorizon = max(largestHorizon, o.LookbackSeconds)
			var counts [4]float64
			for i, key := range []string{"redelivered", "request_refused", "rate_limited", "expired"} {
				n, e := strconv.ParseUint(fields[key], 10, 64)
				if e != nil {
					return r, fmt.Errorf("sweep summary has an invalid %s count", key)
				}
				counts[i] = float64(n)
			}
			o.RequestLower = counts[0] + counts[1]
			o.RequestUpper = o.RequestLower + counts[2] + counts[3]
			r.SummaryRequestLower += o.RequestLower
			r.SummaryRequestUpper += o.RequestUpper
			largestUpper = max(largestUpper, o.RequestUpper)
			r.SummarySweeps++
		}
		r.Observations = append(r.Observations, o)
	}
	slices.SortFunc(r.Observations, func(a, b SweepObservation) int { return a.At.Compare(b.At) })
	if len(r.Observations) > 1 {
		gap := r.Observations[len(r.Observations)-1].At.Sub(r.Observations[0].At).Seconds() / float64(len(r.Observations)-1)
		if gap > 0 {
			r.MeanGapSeconds = new(gap)
		}
	}
	if len(r.Observations) == 0 {
		unknown("no sweep line in the window logs a summary or a failure, so its redelivery requests are unknown")
	} else {
		failed := float64(r.FailedSweeps * SweepRequestCap)
		axis := r.SummaryRequestUpper + failed
		share := 0.0
		if axis > 0 {
			share = 100 * failed / axis
		}
		r.FailedRequests.Value, r.RedeliveryRequests.Value, r.FailedModelSharePercent = new(failed), new(axis), new(share)
		r.FailedRequests.Basis += fmt.Sprintf(" Failed sweeps=%d; cap=%d requests each; model=%g requests, %.3g%% of the redelivery-request axis.", r.FailedSweeps, SweepRequestCap, failed, share)
		if r.SummarySweeps > 0 {
			r.BusiestSummaryRequestUpper = new(largestUpper)
			r.FailedRequests.Basis += fmt.Sprintf(" The busiest summary sweep's upper end was %g requests, an observation beside the cap.", largestUpper)
		} else {
			r.FailedRequests.Basis += " No sweep logged a summary in this window."
		}
		if r.FailedSweeps == 0 {
			r.RedeliveryRequests.Mark = "MEASURED"
		}
	}
	if in.RelayPoints == 0 {
		unknown("Cloud Monitoring returned no relay request-count points")
	} else if !finiteNonnegative(in.RelayDeliveries) {
		return r, errors.New("relay delivery count is not finite and nonnegative")
	} else {
		r.RelayDeliveries.Value = new(in.RelayDeliveries)
	}
	if r.RelayDeliveries.Value != nil && in.RelayDeliveries > 0 && r.RedeliveryRequests.Value != nil {
		r.FailureShare.Value = new(*r.RedeliveryRequests.Value / in.RelayDeliveries)
	} else {
		unknown("failure share is unknown without requests and a positive relay delivery denominator")
	}
	if r.SummarySweeps > 0 && r.MeanGapSeconds != nil && r.RelayDeliveries.Value != nil {
		horizons := 0.0
		for i := range r.Observations {
			o := &r.Observations[i]
			if o.Failed {
				o.LookbackSeconds = largestHorizon
			}
			horizons += o.LookbackSeconds
		}
		meanHorizon := horizons / float64(len(r.Observations))
		r.ListRequests.Value = new(float64(len(r.Observations)) + in.RelayDeliveries*meanHorizon / *r.MeanGapSeconds / 100)
		r.ListRequests.Basis += fmt.Sprintf(" Mean gap=%g seconds; steady sweeps per delivery=%g.", *r.MeanGapSeconds, float64(r.SteadyLookbackSeconds) / *r.MeanGapSeconds)
	} else {
		unknown("list-request model has no summary sweep listing horizon, cadence, or relay delivery reading")
	}
	validSequences := len(in.StartSequences) > 0 && len(in.StartSequences) == len(in.EndSequences)
	pods := make([]string, 0, len(in.StartSequences))
	for pod := range in.StartSequences {
		pods = append(pods, pod)
	}
	slices.Sort(pods)
	writes := 0.0
	for _, pod := range pods {
		start := in.StartSequences[pod]
		end, ok := in.EndSequences[pod]
		delta := end - start
		if !ok || !finiteNonnegative(start) || !finiteNonnegative(end) || delta < 0 {
			validSequences = false
			continue
		}
		r.Sequences = append(r.Sequences, SweepSequence{Pod: pod, Start: start, End: end, Delta: delta})
		writes = max(writes, delta)
	}
	if validSequences {
		r.Writes.Value = new(writes)
	} else {
		unknown("Prometheus endpoint pod sets differ, are empty, or include a sequence reset")
	}
	return r, nil
}
func finiteNonnegative(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 }

// logfmtFields follows the slog text scanner in loadtest/server_latency.go, eachField.
// That implementation is in package main and cannot be imported here.
func logfmtFields(line string) (map[string]string, error) {
	fields := map[string]string{}
	rest := strings.TrimSpace(line)
	for rest != "" {
		eq := strings.IndexByte(rest, '=')
		space := strings.IndexByte(rest, ' ')
		if eq <= 0 || (space >= 0 && space < eq) {
			return nil, errors.New("expected a key=value logfmt field")
		}
		key, value := rest[:eq], rest[eq+1:]
		var raw string
		if strings.HasPrefix(value, `"`) {
			q, err := strconv.QuotedPrefix(value)
			if err != nil {
				return nil, fmt.Errorf("field %s has an invalid quoted value", key)
			}
			raw = q
		} else {
			raw, _, _ = strings.Cut(value, " ")
		}
		rest = value[len(raw):]
		if rest != "" && rest[0] != ' ' {
			return nil, fmt.Errorf("field %s runs into the next field", key)
		}
		decoded := raw
		if strings.HasPrefix(raw, `"`) {
			decoded, _ = strconv.Unquote(raw)
		}
		if _, ok := fields[key]; ok {
			return nil, fmt.Errorf("duplicate logfmt field %s", key)
		}
		fields[key] = decoded
		rest = strings.TrimLeft(rest, " ")
	}
	return fields, nil
}

func prometheusSequences(raw []byte) (map[string]float64, error) {
	var answer struct {
		Status string `json:"status"`
		Data   struct {
			Type   string `json:"resultType"`
			Result []struct {
				Metric map[string]string   `json:"metric"`
				Value  []json.RawMessage   `json:"value"`
				Values [][]json.RawMessage `json:"values"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil {
		return nil, err
	}
	if answer.Status != "success" || answer.Data.Type != "vector" && answer.Data.Type != "matrix" {
		return nil, errors.New("Prometheus query did not return a successful vector or matrix")
	}
	out := map[string]float64{}
	for _, series := range answer.Data.Result {
		pod := series.Metric["pod"]
		if pod == "" {
			return nil, errors.New("Prometheus sequence has no pod label")
		}
		samples := series.Values
		if answer.Data.Type == "vector" {
			samples = [][]json.RawMessage{series.Value}
		}
		for _, sample := range samples {
			if len(sample) != 2 {
				return nil, errors.New("Prometheus sample must have a timestamp and value")
			}
			var text string
			if err := json.Unmarshal(sample[1], &text); err != nil {
				return nil, err
			}
			n, err := strconv.ParseFloat(text, 64)
			if err != nil || !finiteNonnegative(n) {
				return nil, errors.New("Prometheus sequence is not finite and nonnegative")
			}
			if previous, ok := out[pod]; !ok || n > previous {
				out[pod] = n
			}
		}
	}
	return out, nil
}
