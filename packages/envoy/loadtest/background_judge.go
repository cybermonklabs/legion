package main

import (
	"fmt"
	"math"
	"time"
)

// The pre-window phase's pass (c-copy-background), judged where its start counts have a base:
// each covered loop whose ratio is gated holds a base of at least prewindowBaseFloor units and a
// start within prewindowStartBand of M times its base, or, where its lower side alone is gated
// (backgroundLoopDef.lowerOnly), at least prewindowLowerShare of it; each pod step 4 stopped stops
// within prewindowCompactionTail of the phase's last write; and the two runs' latest stops are
// within prewindowStopsApart of each other.
const (
	prewindowBaseFloor  = 20
	prewindowStartBand  = 0.1
	prewindowLowerShare = 0.9
	// prewindowCompactionTail is the server's compactTail (internal/dispatch/docs/compaction.go):
	// a pod that stops later lets its compaction queue fold rows the phase wrote.
	prewindowCompactionTail = 2 * time.Minute
	prewindowStopsApart     = time.Minute
)

// The ids of the pre-window phase's measures, by loop or pod name.
const (
	measurePrewindowBaseFormat      = "background.%s.base"
	measurePrewindowDeviationFormat = "background.%s.start_deviation"
	measurePrewindowShareFormat     = "background.%s.start_share"
	measurePrewindowPodStopFormat   = "background.pod.%s.stop_after_last_write"
	measurePrewindowPodStops        = "background.pods.stop_after_last_write"
	measurePrewindowLatestApart     = "background.pods.latest_stop_apart"
)

// prewindowMeasures are the pre-window phase's gated measures, none where the step holds no phase
// or no base (prewindowBase). For each loop of backgroundLoops whose ratio is gated: its base, at
// least prewindowBaseFloor; and its start against M times its base, its deviation from it at most
// prewindowStartBand, or where only its lower side is gated its share of it at least
// prewindowLowerShare. For each pod step 4 stopped, its stop's seconds after the phase's last
// write, at most prewindowCompactionTail; and where the base is another run's, the difference of
// the two runs' latest stops, at most prewindowStopsApart. A count the files do not hold, a base of
// another T or of none, and a run whose files record no pod make the lines they decide unmeasured,
// each by its loop's or pod's name.
func prewindowMeasures(bg reportBackground) []measure {
	p := bg.Prewindow
	base, _ := prewindowBase(bg)
	if p == nil || base == nil {
		return nil
	}
	var out []measure
	m := float64(p.Multiple)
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
		case !baseHeld:
			baseWhy = "the base holds no count of " + def.name
			startWhy = baseWhy
		case !startHeld:
			startWhy = "the start file holds no count of " + def.name
		case b == 0:
			startWhy = "its base is 0, so no start is a multiple of it"
		}
		out = append(out, prewindowMeasure(baseID, float64(b), prewindowBaseFloor, compareAtLeast, unitCount, baseWhy,
			fmt.Sprintf("base %d %s", b, def.unit)))
		if startWhy != "" {
			out = append(out, prewindowMeasure(startID, 0, startLimit, startCompare, unitRatio, startWhy, ""))
			continue
		}
		share := float64(s) / (m * float64(b))
		value, why := math.Abs(share-1), fmt.Sprintf("start %d, base %d, M %g: start ÷ (M × base) = %.3f", s, b, m, share)
		if def.lowerOnly != "" {
			value, why = share, why+"; only its lower side is gated: "+def.lowerOnly
		}
		out = append(out, prewindowMeasure(startID, value, startLimit, startCompare, unitRatio, "", why))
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

// latestStop is the pod of pods that stopped longest after the phase's last write, nil for none.
func latestStop(pods []reportPrewindowPod) *reportPrewindowPod {
	var latest *reportPrewindowPod
	for i := range pods {
		if latest == nil || pods[i].SecondsAfterLastWrite > latest.SecondsAfterLastWrite {
			latest = &pods[i]
		}
	}
	return latest
}

// prewindowMeasure is a gated measure of value against limit by compare, unmeasured where
// unmeasured says why, its reason otherwise what the value was made of.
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
