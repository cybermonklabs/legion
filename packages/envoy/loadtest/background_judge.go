package main

import (
	"fmt"
	"strings"
	"time"
)

const (
	prewindowBaseFloor        = 20
	prewindowStartBandDivisor = 10
	prewindowStartBand        = 1.0 / prewindowStartBandDivisor
	prewindowLowerShare       = 0.9
	prewindowCompactionTail   = 2 * time.Minute
	prewindowStopsApart       = time.Minute
)

const (
	measurePrewindowBaseFormat          = "background.%s.base"
	measurePrewindowDeviationFormat     = "background.%s.start_deviation"
	measurePrewindowShareFormat         = "background.%s.start_share"
	measurePrewindowPodStopFormat       = "background.pod.%s.stop_after_last_write"
	measurePrewindowPodStops            = "background.pods.stop_after_last_write"
	measurePrewindowLatestApart         = "background.pods.latest_stop_apart"
	measurePrewindowRoomsAtStop         = "background.rooms.held_at_stop"
	measurePrewindowCutoffPodStopFormat = "background.pod.%s.stop_after_cutoff_write"
	measurePrewindowCutoffPodStops      = "background.pods.stop_after_cutoff_write"
	measurePrewindowLatestApartCutoff   = "background.pods.latest_stop_apart_cutoff"
)

func prewindowMeasures(bg reportBackground) []measure {
	p := bg.Prewindow
	base, _ := prewindowBase(bg)
	if p == nil {
		return nil
	}
	var out []measure
	sameT := ""
	switch {
	case base == nil:
		sameT = "the step holds no " + backgroundBaseFile + ", the start counts of the same phase at multiple 1"
	case base.Prewindow == nil:
		sameT = "the base records no T, so it cannot be shown to be the same phase"
	case base.Prewindow.Duration != p.Duration:
		sameT = fmt.Sprintf("the base was counted after a phase of T %s, and this run's T is %s", base.Prewindow.Duration, p.Duration)
	}
	for _, def := range backgroundLoops {
		if def.class != classReMark && def.class != classPhase {
			continue
		}
		baseOff, startOff := inactiveOf(base, def.name), inactiveOf(bg.Start, def.name)
		judged := func(m measure) measure {
			m.Gated = def.lowerOnly == ""
			return m
		}
		if base == nil && startOff != "" {
			continue
		}
		if baseOff != "" && startOff != "" {
			continue
		}
		baseID := fmt.Sprintf(measurePrewindowBaseFormat, def.name)
		startID, startLimit, startCompare := fmt.Sprintf(measurePrewindowDeviationFormat, def.name), prewindowStartBand, compareAtMost
		if def.lowerOnly != "" {
			startID, startLimit, startCompare = fmt.Sprintf(measurePrewindowShareFormat, def.name), prewindowLowerShare, compareAtLeast
		}
		b, baseHeld := owedOf(base, def.name)
		s, startHeld := owedOf(bg.Start, def.name)
		baseWhy, startWhy := sameT, sameT
		switch {
		case baseWhy != "":
		case baseOff != "":
			baseWhy = "the base holds " + def.name + " inactive in its CI lane mode (" + baseOff + "), and this run's start holds it active, so the base is not the same phase"
			startWhy = baseWhy
		case startOff != "":
			baseWhy = "this run's start holds " + def.name + " inactive in its CI lane mode (" + startOff + "), and the base holds it active, so the base is not the same phase"
			startWhy = baseWhy
		case !baseHeld:
			baseWhy = noCount(base, "the base file", "the base", def.name)
			startWhy = baseWhy
		case !startHeld:
			startWhy = noCount(bg.Start, "the start file", "the start file", def.name)
		case b == 0:
			startWhy = "its base is 0, so no start is a multiple of it"
		}
		out = append(out, judged(prewindowMeasure(baseID, float64(b), prewindowBaseFloor, compareAtLeast, unitCount, baseWhy,
			fmt.Sprintf("base %d %s", b, def.unit))))
		if startWhy != "" {
			out = append(out, judged(prewindowMeasure(startID, 0, startLimit, startCompare, unitRatio, startWhy, "")))
			continue
		}
		times := int64(p.Multiple) * b
		if def.lowerOnly != "" {
			share := float64(s) / float64(times)
			out = append(out, judged(prewindowMeasure(startID, share, startLimit, startCompare, unitRatio, "",
				fmt.Sprintf("start %d, base %d, M %d: start ÷ (M × base) = %.3f; only its lower side is judged: %s", s, b, p.Multiple, share, def.lowerOnly))))
			continue
		}
		off, band := s-times, times/prewindowStartBandDivisor
		if off < 0 {
			off = -off
		}
		line := prewindowMeasure(startID, float64(off)/float64(times), startLimit, startCompare, unitRatio, "",
			fmt.Sprintf("start %d, base %d, M %d: |start − M × base| = %d, M × base ÷ %d = %d", s, b, p.Multiple, off, prewindowStartBandDivisor, band))
		line.State = measurePass
		if off > band {
			line.State = measureFail
		}
		out = append(out, line)
	}
	if !prewindowStopRan(p.Cutoff, len(p.Pods)) {
		return out
	}
	stops := len(out)
	out = append(out, prewindowRoomsMeasure(p.Rooms))
	coverage := prewindowStopCoverage(p.Cutoff, p.Pods)
	for _, clock := range []struct {
		name                       string
		cutoff                     bool
		podFormat, podsID, apartID string
	}{
		{"actual", false, measurePrewindowPodStopFormat, measurePrewindowPodStops, measurePrewindowLatestApart},
		{"cutoff", true, measurePrewindowCutoffPodStopFormat, measurePrewindowCutoffPodStops, measurePrewindowLatestApartCutoff},
	} {
		if len(p.Pods) == 0 {
			out = append(out, prewindowMeasure(clock.podsID, 0, prewindowCompactionTail.Seconds(), compareAtMost, unitSeconds, coverage, ""))
		}
		for _, pod := range p.Pods {
			out = append(out, prewindowClockStopMeasure(fmt.Sprintf(clock.podFormat, pod.Pod), pod, prewindowUIDOrigin(p.StopClocks, pod.UID, clock.cutoff), p.StopClocks.QuantumNS, coverage, clock.name))
		}
		if base != nil && base == bg.Start {
			continue
		}
		why := coverage
		var basePhase *backgroundPrewindow
		switch {
		case base == nil:
			why = "the step holds no " + backgroundBaseFile + ", so its latest stop cannot be compared with the same phase at multiple 1"
		case base.Prewindow == nil:
			why = "the base records no pre-window stop evidence"
		default:
			basePhase = base.Prewindow
			if baseWhy := prewindowStopCoverage(basePhase.Cutoff, basePhase.Pods); baseWhy != "" {
				why = "the base: " + baseWhy
			}
		}
		if why != "" {
			out = append(out, prewindowMeasure(clock.apartID, 0, prewindowStopsApart.Seconds(), compareAtMost, unitSeconds, why, ""))
			continue
		}
		latest, baseLatest := prewindowLatestStopBounds(p.Pods), prewindowLatestStopBounds(basePhase.Pods)
		out = append(out, prewindowClockApartMeasure(clock.apartID, latest, baseLatest,
			prewindowRunOrigin(p.StopClocks, p.Pods, clock.cutoff), prewindowRunOrigin(basePhase.StopClocks, basePhase.Pods, clock.cutoff),
			p.StopClocks.QuantumNS, basePhase.StopClocks.QuantumNS, clock.name))
	}
	for i := stops; i < len(out); i++ {
		out[i].Gated = false
	}
	return out
}

func prewindowRoomsMeasure(r *prewindowRooms) measure {
	if r == nil {
		return prewindowMeasure(measurePrewindowRoomsAtStop, 0, 0, compareAtLeast, unitCount,
			"the step holds no "+prewindowRoomsFile+", the open-documents drive's report, so no room the phase held is known to have been open as step 4 stopped the api and rooms pods", "")
	}
	held := r.BySize.Rooms + r.Fallback.Rooms
	if held == 0 {
		return prewindowMeasure(measurePrewindowRoomsAtStop, 0, 0, compareAtLeast, unitCount, prewindowRoomsFile+" holds no room the drive held", "")
	}
	if r.Unmeasured != "" || (r.RoomsAtStop < held && r.PossibleRoomsAtStop >= held) {
		why := r.Unmeasured
		if why == "" {
			why = "the causal connection-edge bounds straddle the first scale"
		}
		return prewindowMeasure(measurePrewindowRoomsAtStop, 0, float64(held), compareAtLeast, unitCount, why, "")
	}
	return prewindowMeasure(measurePrewindowRoomsAtStop, float64(r.RoomsAtStop), float64(held), compareAtLeast, unitCount, "",
		fmt.Sprintf("%d of the %d rooms the drive held, %d of its %d sockets, were connected as step 4 stopped the api and rooms pods, at %s",
			r.RoomsAtStop, held, r.SocketsAtStop, r.Sockets, r.StoppedAt.UTC().Format(time.RFC3339Nano)))
}

func prewindowLatestStopBounds(pods []reportPrewindowPod) reportPrewindowPod {
	var latest reportPrewindowPod
	for _, pod := range pods {
		latest.LastPresentAt = latestTime(latest.LastPresentAt, pod.LastPresentAt)
		latest.GoneAt = latestTime(latest.GoneAt, pod.GoneAt)
	}
	latest.Pod = "latest of all captured UIDs"
	return latest
}

func prewindowRunOrigin(clocks phaseClockOrigins, pods []reportPrewindowPod, cutoff bool) phaseClockOrigin {
	var run phaseClockOrigin
	if len(pods) == 0 {
		run.Unknown = append(run.Unknown, "no captured old UID")
	}
	for _, pod := range pods {
		origin := prewindowUIDOrigin(clocks, pod.UID, cutoff)
		run.Earliest, run.Latest = latestTime(run.Earliest, origin.Earliest), latestTime(run.Latest, origin.Latest)
		if why := prewindowOriginUnknown(origin); why != "" {
			run.Unknown = append(run.Unknown, "old pod "+pod.UID+": "+why)
		}
	}
	return run
}

func inactiveOf(f *backgroundFile, loop string) string {
	if l := loopOf(f, loop); l != nil {
		return l.Inactive
	}
	return ""
}

func noCount(f *backgroundFile, file, side, loop string) string {
	if l := loopOf(f, loop); l != nil && l.Unmeasured != "" {
		return file + " holds " + loop + " unmeasured: " + l.Unmeasured
	}
	return side + " holds no count of " + loop
}

func prewindowMeasure(id string, value, limit float64, compare measureComparison, unit, unmeasured, reason string) measure {
	l := limit
	if unmeasured != "" {
		return measure{ID: id, Unit: unit, Limit: &l, Comparison: compare, Gated: true, State: measureUnmeasured, Reason: unmeasured}
	}
	v, state := value, measurePass
	if (compare == compareAtMost && value > limit) || (compare == compareAtLeast && value < limit) {
		state = measureFail
	}
	return measure{ID: id, Value: &v, Unit: unit, Limit: &l, Comparison: compare, Gated: true, State: state, Reason: reason}
}

func prewindowStopMeasure(id string, stop, limit time.Duration, reason string) measure {
	v, l := stop.Seconds(), limit.Seconds()
	state := measurePass
	if stop > limit {
		state = measureFail
	}
	return measure{ID: id, Value: &v, Unit: unitSeconds, Limit: &l, Comparison: compareAtMost, Gated: true, State: state, Reason: reason}
}

func prewindowStopRan(cutoff time.Time, pods int) bool {
	return !cutoff.IsZero() || pods > 0
}

func prewindowStopCoverage(cutoff time.Time, pods []reportPrewindowPod) string {
	if len(pods) == 0 {
		return prewindowFile + " records no old pod step 4 stopped"
	}
	if cutoff.IsZero() {
		return prewindowFile + " records no common cutoff before the first scale"
	}
	seen := make(map[string]bool, len(pods))
	var first time.Time
	for _, pod := range pods {
		switch {
		case pod.Pod == "" || pod.UID == "" || pod.Deployment == "":
			return prewindowFile + " records an old pod without its name, UID or deployment"
		case seen[pod.UID]:
			return prewindowFile + " repeats old pod UID " + pod.UID
		case pod.ScaledAt.IsZero() || pod.LastPresentAt.IsZero() || pod.GoneAt.IsZero():
			return prewindowFile + " records old pod " + pod.UID + " without scale, last-presence or first-absence evidence"
		case pod.LastPresentAt.After(pod.GoneAt):
			return prewindowFile + " records old pod " + pod.UID + " present after its first absence"
		case pod.GoneAt.Before(pod.ScaledAt):
			return prewindowFile + " records old pod " + pod.UID + " gone before its scale"
		}
		seen[pod.UID] = true
		if first.IsZero() || pod.ScaledAt.Before(first) {
			first = pod.ScaledAt
		}
	}
	if !first.Equal(cutoff) {
		return prewindowFile + " records a cutoff different from the first scale"
	}
	return ""
}

func prewindowOriginUnknown(origin phaseClockOrigin) string {
	if len(origin.Unknown) > 0 {
		return strings.Join(origin.Unknown, "; ")
	}
	if origin.Earliest.IsZero() || origin.Latest.IsZero() || origin.Latest.Before(origin.Earliest) {
		return "no valid receipt-confirmed old-pod send interval"
	}
	return ""
}

func prewindowClockStopMeasure(id string, pod reportPrewindowPod, origin phaseClockOrigin, quantumNS int64, coverage, clock string) measure {
	why := coverage
	if why == "" {
		why = prewindowOriginUnknown(origin)
	}
	if why != "" {
		return prewindowMeasure(id, 0, prewindowCompactionTail.Seconds(), compareAtMost, unitSeconds, clock+" clock: "+why, "")
	}
	low, high := prewindowDelayBounds(pod, origin, quantumNS)
	reason := fmt.Sprintf("%s clock: old pod %s stopped between its last presence at %s and first absence at %s; receipt-confirmed send in [%s, %s]; stop delay [%s, %s]",
		clock, pod.UID, pod.LastPresentAt.UTC().Format(time.RFC3339Nano), pod.GoneAt.UTC().Format(time.RFC3339Nano),
		origin.Earliest.UTC().Format(time.RFC3339Nano), origin.Latest.UTC().Format(time.RFC3339Nano), low, high)
	if low <= prewindowCompactionTail && high > prewindowCompactionTail {
		return prewindowMeasure(id, 0, prewindowCompactionTail.Seconds(), compareAtMost, unitSeconds, reason+" crosses the 120-second bound", "")
	}
	return prewindowStopMeasure(id, high, prewindowCompactionTail, reason)
}

func prewindowClockApartMeasure(id string, pod, basePod reportPrewindowPod, origin, baseOrigin phaseClockOrigin, quantumNS, baseQuantumNS int64, clock string) measure {
	why := prewindowOriginUnknown(origin)
	if why == "" {
		if baseWhy := prewindowOriginUnknown(baseOrigin); baseWhy != "" {
			why = "the base: " + baseWhy
		}
	}
	if why == "" && (pod.LastPresentAt.IsZero() || basePod.LastPresentAt.IsZero() || pod.GoneAt.IsZero() || basePod.GoneAt.IsZero()) {
		why = "one run records no bounded chronologically latest old-pod stop"
	}
	if why == "" && (pod.GoneAt.Add(time.Duration(quantumNS)).Before(origin.Latest) || basePod.GoneAt.Add(time.Duration(baseQuantumNS)).Before(baseOrigin.Latest)) {
		why = "a receipt-confirmed send interval may follow its run's latest old-pod stop"
	}
	if why != "" {
		return prewindowMeasure(id, 0, prewindowStopsApart.Seconds(), compareAtMost, unitSeconds, clock+" clock: "+why, "")
	}
	low, high := prewindowDelayBounds(pod, origin, quantumNS)
	baseLow, baseHigh := prewindowDelayBounds(basePod, baseOrigin, baseQuantumNS)
	worst := max((low - baseHigh).Abs(), (high - baseLow).Abs())
	best := time.Duration(0)
	if low > baseHigh {
		best = low - baseHigh
	} else if baseLow > high {
		best = baseLow - high
	}
	reason := fmt.Sprintf("%s clock: each run's latest captured-old-pod stop uses the maxima of all last-presence/first-absence bounds, including ambiguous stop ordering; run-wide qualified-origin delays [%s, %s] and base [%s, %s]",
		clock, low, high, baseLow, baseHigh)
	if best <= prewindowStopsApart && worst > prewindowStopsApart {
		return prewindowMeasure(id, 0, prewindowStopsApart.Seconds(), compareAtMost, unitSeconds, reason+" crosses the 60-second bound", "")
	}
	return prewindowStopMeasure(id, worst, prewindowStopsApart, reason)
}

func prewindowDelayBounds(pod reportPrewindowPod, origin phaseClockOrigin, quantumNS int64) (time.Duration, time.Duration) {
	return max(0, pod.LastPresentAt.Sub(origin.Latest)), pod.GoneAt.Add(time.Duration(quantumNS)).Sub(origin.Earliest)
}

func prewindowUIDOrigin(clocks phaseClockOrigins, uid string, cutoff bool) phaseClockOrigin {
	pod, ok := clocks.ByUID[uid]
	if !ok {
		return phaseClockOrigin{Unknown: []string{"no receipt-confirmed origin recorded for old pod UID " + uid}}
	}
	if cutoff {
		return pod.Cutoff
	}
	return pod.Actual
}
