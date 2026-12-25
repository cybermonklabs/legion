package main

import (
	"fmt"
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
	measurePrewindowBaseFormat      = "background.%s.base"
	measurePrewindowDeviationFormat = "background.%s.start_deviation"
	measurePrewindowShareFormat     = "background.%s.start_share"
	measurePrewindowPodStopFormat   = "background.pod.%s.stop_after_last_write"
	measurePrewindowPodStops        = "background.pods.stop_after_last_write"
	measurePrewindowLatestApart     = "background.pods.latest_stop_apart"
	measurePrewindowRoomsAtStop     = "background.rooms.held_at_stop"
)

func prewindowMeasures(bg reportBackground) []measure {
	p := bg.Prewindow
	base, _ := prewindowBase(bg)
	if p == nil || base == nil {
		return nil
	}
	var out []measure
	sameT := ""
	switch {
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
		out = append(out, prewindowMeasure(baseID, float64(b), prewindowBaseFloor, compareAtLeast, unitCount, baseWhy,
			fmt.Sprintf("base %d %s", b, def.unit)))
		if startWhy != "" {
			out = append(out, prewindowMeasure(startID, 0, startLimit, startCompare, unitRatio, startWhy, ""))
			continue
		}
		times := int64(p.Multiple) * b
		if def.lowerOnly != "" {
			share := float64(s) / float64(times)
			out = append(out, prewindowMeasure(startID, share, startLimit, startCompare, unitRatio, "",
				fmt.Sprintf("start %d, base %d, M %d: start ÷ (M × base) = %.3f; only its lower side is gated: %s", s, b, p.Multiple, share, def.lowerOnly)))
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
	if len(p.Pods) == 0 {
		out = append(out, prewindowMeasure(measurePrewindowPodStops, 0, prewindowCompactionTail.Seconds(), compareAtMost, unitSeconds,
			prewindowFile+" records no pod step 4 stopped", ""))
	}
	for _, pod := range p.Pods {
		out = append(out, prewindowStopMeasure(fmt.Sprintf(measurePrewindowPodStopFormat, pod.Pod), pod.GoneAt.Sub(p.LastWrite), prewindowCompactionTail,
			"found gone at "+pod.GoneAt.UTC().Format(time.RFC3339Nano)+", the phase's last write at "+p.LastWrite.UTC().Format(time.RFC3339Nano)))
	}
	out = append(out, prewindowRoomsMeasure(p.Rooms))
	if base == bg.Start {
		return out
	}
	latest, why := latestStop(p.Pods), ""
	var baseLatest *reportPrewindowPod
	if base.Prewindow != nil {
		baseLatest = latestStop(base.Prewindow.Pods)
	}
	switch {
	case baseLatest == nil:
		why = "the base records no pod step 4 stopped"
	case latest == nil:
		why = prewindowFile + " records no pod step 4 stopped"
	}
	if why != "" {
		return append(out, prewindowMeasure(measurePrewindowLatestApart, 0, prewindowStopsApart.Seconds(), compareAtMost, unitSeconds, why, ""))
	}
	stop, baseStop := latest.GoneAt.Sub(p.LastWrite), baseLatest.GoneAt.Sub(base.Prewindow.LastWrite)
	return append(out, prewindowStopMeasure(measurePrewindowLatestApart, (stop-baseStop).Abs(), prewindowStopsApart,
		fmt.Sprintf("this run's latest stop, %s, %s after its last write; the base's, %s, %s after its", latest.Pod, stop, baseLatest.Pod, baseStop)))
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
	return prewindowMeasure(measurePrewindowRoomsAtStop, float64(r.RoomsAtStop), float64(held), compareAtLeast, unitCount, "",
		fmt.Sprintf("%d of the %d rooms the drive held, %d of its %d sockets, were connected as step 4 stopped the api and rooms pods, at %s",
			r.RoomsAtStop, held, r.SocketsAtStop, r.Sockets, r.StoppedAt.UTC().Format(time.RFC3339Nano)))
}

func latestStop(pods []reportPrewindowPod) *reportPrewindowPod {
	var latest *reportPrewindowPod
	for i := range pods {
		if latest == nil || pods[i].GoneAt.After(latest.GoneAt) {
			latest = &pods[i]
		}
	}
	return latest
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
