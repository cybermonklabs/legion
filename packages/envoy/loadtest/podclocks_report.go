package main

import (
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/events"
)

func sharedBurstForInput(in judgeInput) *sharedBurstResult {
	if in.PodClocks == nil {
		return nil
	}
	var bus, last *float64
	var busReason, lastReason string
	for _, m := range liveDeliveryMeasures(in.Window, events.DeliveredBus) {
		if m.ID != fmt.Sprintf(measureLiveP99Format, events.DeliveredBus) {
			continue
		}
		if m.State != measureUnmeasured {
			bus = m.Value
		}
		busReason = m.Reason
	}
	if in.AttributionPasses == nil {
		lastReason = "no attribution pass record"
	} else {
		m := attributionAckLine(*in.AttributionPasses, in.AttributionPasses.largest())
		if m.State != measureUnmeasured {
			last = m.Value
		}
		lastReason = m.Reason
	}
	r := sharedBurstOf(in.PodClocks.reduce(in.Measured), bus, last, busReason, lastReason)
	r.RawClocks = in.PodClocks
	return &r
}

func renderSharedBurstMarkdown(b *strings.Builder, r *sharedBurstResult) {
	if r == nil {
		return
	}
	fmt.Fprint(b, "\n## Shared burst clock evidence\n\n")
	fmt.Fprintf(b, "State: **%s**. %s\n\n", r.State, r.Reason)
	fmt.Fprint(b, "| Duration | Raw seconds | Adjusted seconds | Limit |\n| --- | ---: | ---: | ---: |\n")
	for _, row := range []struct {
		name          string
		raw, adjusted *float64
	}{
		{"live.bus p99", r.RawBusP99S, r.AdjustedBusP99S},
		{"pass last event", r.RawLastEventS, r.AdjustedLastEventS},
	} {
		show := func(v *float64) string {
			if v == nil {
				return "Unmeasured"
			}
			return fmt.Sprintf("%.6f", *v)
		}
		fmt.Fprintf(b, "| %s | %s | %s | 1 s |\n", row.name, show(row.raw), show(row.adjusted))
	}
	if r.Clocks.WorstUnderstatementMS != nil {
		fmt.Fprintf(b, "\nLargest measured understatement including bracket errors: %.6f ms.\n", *r.Clocks.WorstUnderstatementMS)
	}
	if r.Clocks.Unmeasured != "" {
		fmt.Fprintf(b, "\nUnmeasured clock coverage: %s\n", r.Clocks.Unmeasured)
	}
	fmt.Fprint(b, "\n| Namespace/pod | UID | Container ID | Restarts | Started | PG minus pod (ms) | Error (ms) |\n| --- | --- | --- | ---: | --- | ---: | ---: |\n")
	for _, pod := range r.Clocks.Pods {
		for _, bound := range pod.Bounds {
			id := pod.Identity
			fmt.Fprintf(b, "| %s/%s | %s | %s | %d | %s | %+.6f | %.6f |\n", id.Namespace, id.Pod, id.UID, id.ContainerID,
				id.RestartCount, id.StartedAt.UTC().Format("2006-01-02T15:04:05.999999999Z"), bound.OffsetMS, bound.ErrorMS)
		}
	}
	fmt.Fprint(b, "\nRaw clocks, including failed attempts and identity checks, remain in pod-clocks.json and report.json. The shared burst result leaves the run's R3 judgments unchanged.\n")
}
