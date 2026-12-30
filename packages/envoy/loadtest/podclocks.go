package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
)

const podClocksFile = "pod-clocks.json"

type podClockIdentity struct {
	Namespace    string    `json:"namespace"`
	Pod          string    `json:"pod"`
	UID          string    `json:"uid"`
	ContainerID  string    `json:"container_id"`
	RestartCount int       `json:"restart_count"`
	StartedAt    time.Time `json:"started_at"`
}

func (id podClockIdentity) valid() bool {
	return id.Namespace != "" && id.Pod != "" && id.UID != "" && id.ContainerID != "" && id.RestartCount >= 0 && !id.StartedAt.IsZero()
}

type podClockSample struct {
	Phase     string            `json:"phase"`
	PGBefore  time.Time         `json:"pg_before"`
	PodTime   time.Time         `json:"pod_time"`
	PGAfter   time.Time         `json:"pg_after"`
	ElapsedNS int64             `json:"elapsed_ns"`
	Verified  *podClockIdentity `json:"identity_after_exec,omitempty"`
	Error     string            `json:"error,omitempty"`
}

type podClockBounds struct {
	OffsetMS    float64 `json:"pg_minus_pod_ms"`
	ErrorMS     float64 `json:"error_ms"`
	RoundTripMS float64 `json:"round_trip_ms"`
	LowerMS     float64 `json:"lower_ms"`
	UpperMS     float64 `json:"upper_ms"`
}

func (s podClockSample) bounds(id podClockIdentity) (podClockBounds, error) {
	if !id.valid() || s.Verified == nil || *s.Verified != id {
		return podClockBounds{}, errors.New("pod identity is missing or changed during exec")
	}
	if s.Error != "" {
		return podClockBounds{}, errors.New(s.Error)
	}
	if s.PGBefore.IsZero() || s.PodTime.IsZero() || s.PGAfter.IsZero() || s.PGAfter.Before(s.PGBefore) || s.ElapsedNS < 0 {
		return podClockBounds{}, errors.New("missing or reversed raw clock bracket")
	}
	width := s.PGAfter.Sub(s.PGBefore)
	midpoint := s.PGBefore.Add(width / 2)
	offset := durationMs(midpoint.Sub(s.PodTime))
	// PG's microsecond resolution and the full bracket cover either direction of network delay.
	errMS := durationMs(max(width, time.Duration(s.ElapsedNS))) + durationMs(time.Microsecond)
	return podClockBounds{OffsetMS: offset, ErrorMS: errMS, RoundTripMS: durationMs(width), LowerMS: offset - errMS, UpperMS: offset + errMS}, nil
}

func takePodClockSample(ctx context.Context, phase string, id podClockIdentity, pg func(context.Context) (time.Time, error), pod func(context.Context, podClockIdentity) (time.Time, error), verify func(context.Context, podClockIdentity) (podClockIdentity, error)) podClockSample {
	s := podClockSample{Phase: phase}
	began := time.Now()
	var err error
	if s.PGBefore, err = pg(ctx); err == nil {
		if s.PodTime, err = pod(ctx, id); err == nil {
			s.PGAfter, err = pg(ctx)
		}
	}
	s.ElapsedNS = int64(time.Since(began))
	if err != nil {
		s.Error = "clock bracket: " + err.Error()
		return s
	}
	verified, err := verify(ctx, id)
	if err != nil {
		s.Error = "verify pod identity after exec: " + err.Error()
	} else {
		s.Verified = &verified
	}
	return s
}

type podClockPod struct {
	Identity podClockIdentity `json:"identity"`
	Samples  []podClockSample `json:"samples"`
}

type podClockRecord struct {
	Schema               int                `json:"schema"`
	Namespace            string             `json:"namespace"`
	StartResourceVersion string             `json:"start_resource_version"`
	EndResourceVersion   string             `json:"end_resource_version"`
	WatchComplete        bool               `json:"watch_complete"`
	Errors               []string           `json:"errors,omitempty"`
	Start                []podClockIdentity `json:"start"`
	Observed             []podClockIdentity `json:"observed"`
	End                  []podClockIdentity `json:"end"`
	Pods                 []podClockPod      `json:"pods"`
}

type podClockPodReduction struct {
	Identity podClockIdentity `json:"identity"`
	Bounds   []podClockBounds `json:"bounds,omitempty"`
}

type podClockReduction struct {
	Pods                  []podClockPodReduction `json:"pods"`
	OffsetSpanMS          *float64               `json:"offset_span_ms,omitempty"`
	WorstUnderstatementMS *float64               `json:"worst_understatement_ms,omitempty"`
	Unmeasured            string                 `json:"unmeasured,omitempty"`
}

func (r podClockRecord) reduce(window reportWindow) podClockReduction {
	out := podClockReduction{Pods: []podClockPodReduction{}}
	unknown := slices.Clone(r.Errors)
	if r.Schema != 1 || r.Namespace == "" || r.StartResourceVersion == "" || r.EndResourceVersion == "" || len(r.Start) == 0 || len(r.End) == 0 {
		unknown = append(unknown, "start or end pod census is missing")
	}
	if !r.WatchComplete {
		unknown = append(unknown, "pod watch did not cover the observation interval")
	}
	if window.From.IsZero() || !window.To.After(window.From) {
		unknown = append(unknown, "measurement window is missing")
	}
	expected := map[podClockIdentity]bool{}
	for _, ids := range [][]podClockIdentity{r.Start, r.Observed, r.End} {
		for _, id := range ids {
			expected[id] = true
		}
	}
	seen := map[podClockIdentity]bool{}
	var low, high, minOffset, maxOffset float64
	boundsFound := false
	for _, pod := range r.Pods {
		id := pod.Identity
		seen[id] = true
		p := podClockPodReduction{Identity: id}
		if !id.valid() || id.Namespace != r.Namespace || !expected[id] {
			unknown = append(unknown, fmt.Sprintf("%s/%s has incomplete or unexpected container identity", id.Namespace, id.Pod))
		}
		phases := []string{"discovered"}
		if slices.Contains(r.Start, id) {
			phases = []string{"start"}
		}
		if slices.Contains(r.End, id) {
			phases = append(phases, "end")
		}
		for _, phase := range phases {
			var best *podClockBounds
			for _, sample := range pod.Samples {
				if sample.Phase != phase || (phase == "start" && sample.PGAfter.After(window.From)) || (phase == "end" && sample.PGBefore.Before(window.To)) {
					continue
				}
				b, err := sample.bounds(id)
				if err == nil && (best == nil || b.ErrorMS < best.ErrorMS) {
					best = &b
				}
			}
			if best == nil {
				unknown = append(unknown, fmt.Sprintf("%s/%s UID %s container %s has no verified %s clock sample", id.Namespace, id.Pod, id.UID, id.ContainerID, phase))
				continue
			}
			p.Bounds = append(p.Bounds, *best)
			if !boundsFound {
				low, high, minOffset, maxOffset = best.LowerMS, best.UpperMS, best.OffsetMS, best.OffsetMS
				boundsFound = true
			} else {
				low, high = min(low, best.LowerMS), max(high, best.UpperMS)
				minOffset, maxOffset = min(minOffset, best.OffsetMS), max(maxOffset, best.OffsetMS)
			}
		}
		out.Pods = append(out.Pods, p)
	}
	for id := range expected {
		if !seen[id] {
			unknown = append(unknown, fmt.Sprintf("%s/%s UID %s container %s has no clock samples", id.Namespace, id.Pod, id.UID, id.ContainerID))
		}
	}
	if !boundsFound {
		unknown = append(unknown, "no measured Dispatch container clock")
	}
	if len(unknown) > 0 {
		slices.Sort(unknown)
		out.Unmeasured = strings.Join(slices.Compact(unknown), "; ")
		return out
	}
	span, worst := max(0, maxOffset-minOffset), max(0, high-low)
	out.OffsetSpanMS, out.WorstUnderstatementMS = &span, &worst
	return out
}

type sharedBurstResult struct {
	Clocks                    podClockReduction `json:"clocks"`
	RawClocks                 *podClockRecord   `json:"raw_clocks,omitempty"`
	RawBusP99S                *float64          `json:"raw_bus_p99_s,omitempty"`
	RawLastEventS             *float64          `json:"raw_last_event_s,omitempty"`
	AdjustedBusP99S           *float64          `json:"adjusted_bus_p99_s,omitempty"`
	AdjustedLastEventS        *float64          `json:"adjusted_last_event_s,omitempty"`
	State                     measureState      `json:"state"`
	UncertaintyChangesVerdict bool              `json:"uncertainty_changes_verdict"`
	Reason                    string            `json:"reason,omitempty"`
}

func sharedBurstOf(clock podClockReduction, bus, last *float64, busReason, lastReason string) sharedBurstResult {
	r := sharedBurstResult{Clocks: clock, RawBusP99S: bus, RawLastEventS: last, State: measureUnmeasured}
	var missing []string
	if clock.WorstUnderstatementMS == nil || clock.OffsetSpanMS == nil || clock.Unmeasured != "" {
		missing = append(missing, "clock evidence: "+clock.Unmeasured)
	}
	if bus == nil || !finite(*bus) || *bus < 0 {
		missing = append(missing, "live.bus p99: "+busReason)
	}
	if last == nil || !finite(*last) || *last < 0 {
		missing = append(missing, "pass last event: "+lastReason)
	}
	if len(missing) > 0 {
		r.Reason = strings.Join(missing, "; ")
		return r
	}
	adjustment := *clock.WorstUnderstatementMS / 1000
	adjustedBus, adjustedLast := *bus+adjustment, *last+adjustment
	r.AdjustedBusP99S, r.AdjustedLastEventS = &adjustedBus, &adjustedLast
	r.State = measurePass
	if adjustedBus > 1 || adjustedLast > 1 {
		r.State = measureFail
	}
	nominal := *clock.OffsetSpanMS / 1000
	r.UncertaintyChangesVerdict = math.Max(*bus+nominal, *last+nominal) <= 1 && r.State == measureFail
	r.Reason = fmt.Sprintf("added %.6f s, the measured offset span including full bracket errors, to both raw durations; both adjusted values must be at most 1 s", adjustment)
	if r.UncertaintyChangesVerdict {
		r.Reason += "; clock uncertainty changes the verdict; the burst architect decides whether another run is needed"
	}
	return r
}
