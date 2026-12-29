package main

import (
	"math"
	"strings"
	"time"
)

type outboxClockRead struct {
	Before       time.Time `json:"before"`
	At           time.Time `json:"at"`
	After        time.Time `json:"after"`
	BootID       string    `json:"boot_id"`
	ProcessStart string    `json:"process_start"`
}

type outboxRunnerClock struct {
	Pod          string          `json:"pod"`
	UID          string          `json:"uid"`
	Node         string          `json:"node"`
	ContainerID  string          `json:"container_id"`
	PID          int             `json:"pid"`
	ProcessStart string          `json:"process_start"`
	Clock        outboxClockRead `json:"clock"`
}

func (r *outboxClockRead) bounds() (float64, float64, bool) {
	if r == nil || r.Before.IsZero() || r.At.IsZero() || r.After.IsZero() || r.After.Before(r.Before) || r.BootID == "" || r.ProcessStart == "" {
		return 0, 0, false
	}
	rtt := r.After.Sub(r.Before)
	return r.At.Sub(r.Before.Add(rtt / 2)).Seconds(), rtt.Seconds() / 2, true
}

func pgClockUncertainty(clocks *pgClocks) (float64, bool) {
	if clocks == nil || clocks.Start == nil || clocks.End == nil {
		return 0, false
	}
	worst := 0.0
	for _, r := range []*pgClockReading{clocks.Start, clocks.End} {
		if r.Error != "" || r.Reads <= 0 || r.OffsetMs == nil || r.RTTMsMin == nil || r.RTTMsP50 == nil {
			return 0, false
		}
		for _, n := range []float64{*r.OffsetMs, *r.RTTMsMin, *r.RTTMsP50} {
			if math.IsNaN(n) || math.IsInf(n, 0) {
				return 0, false
			}
		}
		if *r.RTTMsMin < 0 || *r.RTTMsP50 < *r.RTTMsMin {
			return 0, false
		}
		worst = max(worst, (math.Abs(*r.OffsetMs)+*r.RTTMsMin/2)/1000)
	}
	return worst, true
}

func sameOutboxProcess(a, b outboxProductProcess) bool {
	return a.Pod == b.Pod && a.UID == b.UID && a.ContainerID == b.ContainerID && a.Image == b.Image && a.Commit == b.Commit &&
		a.Node != "" && a.Node == b.Node && a.BootID != "" && a.BootID == b.BootID && a.ProcessStart != "" && a.ProcessStart == b.ProcessStart &&
		!a.StartedAt.IsZero() && a.StartedAt.Equal(b.StartedAt) && a.ShaperContainerID != "" && a.ShaperContainerID == b.ShaperContainerID &&
		a.ShaperProcessStart != "" && a.ShaperProcessStart == b.ShaperProcessStart && outboxEnvironmentEqual(a.Environment, b.Environment)
}

func outboxClockUncertainty(in judgeInput) (float64, float64, float64, string) {
	pg, ok := pgClockUncertainty(in.PGClock)
	if !ok {
		return 0, 0, 0, "start/end Postgres offsets and half-RTT bounds are missing or invalid"
	}
	r := in.OutboxSampler
	if r == nil || r.RunnerStart == nil || r.RunnerEnd == nil {
		return 0, 0, 0, "sampler-to-runner clock binding is missing"
	}
	a, b := r.RunnerStart, r.RunnerEnd
	if a.Pod == "" || a.Pod != b.Pod || a.UID == "" || a.UID != b.UID || a.Node == "" || a.Node != b.Node || a.ContainerID == "" || a.ContainerID != b.ContainerID ||
		a.PID <= 0 || a.PID != b.PID || a.ProcessStart == "" || a.ProcessStart != b.ProcessStart || a.Clock.BootID != b.Clock.BootID ||
		a.Clock.ProcessStart != a.ProcessStart || b.Clock.ProcessStart != b.ProcessStart || !a.Clock.At.Before(in.Measured.From) || b.Clock.At.Before(in.Measured.To) {
		return 0, 0, 0, "sampler/runner identity or measured-clock interval changed or is incomplete"
	}
	beforeOffset, beforeBound, beforeOK := a.Clock.bounds()
	afterOffset, afterBound, afterOK := b.Clock.bounds()
	if !beforeOK || !afterOK || len(r.ProductProcesses) == 0 || len(r.ProductProcesses) != len(r.EndProcesses) {
		return 0, 0, 0, "runner or product clock brackets are incomplete"
	}
	productRunner := 0.0
	for _, p := range r.ProductProcesses {
		var end *outboxProductProcess
		for i := range r.EndProcesses {
			if r.EndProcesses[i].Pod == p.Pod {
				end = &r.EndProcesses[i]
			}
		}
		if end == nil || !sameOutboxProcess(p, *end) || p.Clock == nil || end.Clock == nil || p.Clock.BootID != p.BootID || end.Clock.BootID != end.BootID ||
			p.Clock.ProcessStart != p.ProcessStart || end.Clock.ProcessStart != end.ProcessStart || !p.Clock.At.Before(in.Measured.From) || end.Clock.At.Before(in.Measured.To) {
			return 0, 0, 0, "product/shaper identity or product clock binding changed or is incomplete"
		}
		for i, reading := range []*outboxClockRead{p.Clock, end.Clock} {
			offset, bound, valid := reading.bounds()
			if !valid {
				return 0, 0, 0, "product clock bracket is missing or invalid"
			}
			runnerOffset, runnerBound := beforeOffset, beforeBound
			if i == 1 {
				runnerOffset, runnerBound = afterOffset, afterBound
			}
			productRunner = max(productRunner, math.Abs(offset-runnerOffset)+bound+runnerBound)
		}
	}
	bus := max(pg+productRunner, 2*productRunner)
	if in.OutboxACKs != nil {
		bus = max(bus, in.OutboxACKs.BeforeCommitGapMS/1000)
	}
	if in.AttributionPasses != nil {
		bus = max(bus, in.AttributionPasses.BeforeCommitGapMS/1000)
	}
	return pg, pg + productRunner, bus, ""
}

func outboxClockMeasures(in judgeInput, measures []measure) []measure {
	if !in.SharedProof {
		return measures
	}
	_, perKind, bus, why := outboxClockUncertainty(in)
	m := measure{ID: "outbox.clocks", State: measureUnmeasured, Reason: why}
	if why == "" {
		m = diagnostic("outbox.clocks", bus, unitSeconds)
		m.Reason = "start/end Postgres offsets plus half RTT; sampler bound to the runner clock; every product clock bracketed against that runner; stable product and shaper process identities"
	}
	var ownMaximum *float64
	if in.AttributionPasses != nil {
		if pass := in.AttributionPasses.largest(); pass != nil {
			ownMaximum = pass.CommitToOwnAckMS
		}
	}
	for i := range measures {
		line := &measures[i]
		isAge := strings.HasPrefix(line.ID, "outbox.destination.") && (strings.HasSuffix(line.ID, ".oldest_age.p99") || strings.HasSuffix(line.ID, ".burst_oldest_age.p99"))
		if line.ID != "live.bus.p99" && line.ID != measureAttributionCommitToAck && !isAge {
			continue
		}
		if why != "" {
			line.Value, line.State = nil, measureUnmeasured
			line.Reason += "; " + why
		} else if line.ID == measureAttributionCommitToAck && ownMaximum != nil && *ownMaximum/1000+bus > 1 {
			proven := *ownMaximum/1000 + bus
			if line.Value == nil {
				line.Value = new(proven)
			} else {
				line.Value = new(max(proven, *line.Value+bus))
			}
			line.State = measureFail
			line.Reason += "; an event in the pass has a maximum plus measured clock uncertainty above 1 s"
		} else if line.Value != nil {
			bound, limit := bus, 1.0
			if isAge {
				bound, limit = perKind, 2
			}
			line.Value = new(*line.Value + bound)
			line.Reason += "; value includes the measured clock uncertainty"
			if *line.Value > limit {
				if line.ID == measureAttributionCommitToAck && in.AttributionPasses != nil && in.AttributionPasses.largest() != nil && in.AttributionPasses.largest().AckAtMost {
					line.Value, line.State = nil, measureUnmeasured
					line.Reason += "; another event's maximum plus clock uncertainty exceeds 1 s"
				} else {
					line.State = measureFail
				}
			}
		}
	}
	return append(measures, m)
}
