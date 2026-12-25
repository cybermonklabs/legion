package main

import (
	"fmt"
	"math"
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
		out = append(out, prewindowMeasure(fmt.Sprintf(measurePrewindowPodStopFormat, pod.Pod), pod.SecondsAfterLastWrite, prewindowCompactionTail.Seconds(),
			compareAtMost, unitSeconds, "", "found gone at "+pod.GoneAt.UTC().Format(time.RFC3339)+", the phase's last write at "+p.LastWrite.UTC().Format(time.RFC3339)))
	}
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
	return append(out, prewindowMeasure(measurePrewindowLatestApart, math.Abs(latest.SecondsAfterLastWrite-baseLatest.SecondsAfterLastWrite), prewindowStopsApart.Seconds(),
		compareAtMost, unitSeconds, "", fmt.Sprintf("this run's latest stop, %s, %.0f s after its last write; the base's, %s, %.0f s after its",
			latest.Pod, latest.SecondsAfterLastWrite, baseLatest.Pod, baseLatest.SecondsAfterLastWrite)))
}

func latestStop(pods []reportPrewindowPod) *reportPrewindowPod {
	var latest *reportPrewindowPod
	for i := range pods {
		if latest == nil || pods[i].SecondsAfterLastWrite > latest.SecondsAfterLastWrite {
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
