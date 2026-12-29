package main

import (
	"fmt"
	"testing"
	"time"
)

func proofWatchFixture() []outboxProofSample {
	var out []outboxProofSample
	for second := range 120 {
		read := winStart.Add(time.Duration(second/5*5) * time.Second)
		series := map[string]float64{outboxReadTimestampMetric: float64(read.Unix()), outboxReadFailuresMetric: 0}
		for _, kind := range outboxDestinationKinds {
			series[metricKey(outboxUnsentMetric, map[string]string{"destination": kind})] = 1
			age := 1.0
			if second < 60 {
				age = 9
			}
			series[metricKey(outboxUnsentAgeMetric, map[string]string{"destination": kind})] = age
		}
		out = append(out, outboxProofSample{At: winStart.Add(time.Duration(second) * time.Second), Pod: "dispatch-1", Series: series})
	}
	return out
}

func TestSharedRunUsesIndependentReadsOfTheBusiestMinute(t *testing.T) {
	t.Parallel()
	in := judgeInput{Measured: reportWindow{From: winStart, To: winStart.Add(2 * time.Minute)},
		Minutes: []minuteFailures{{Minute: winStart, Requests: 10}, {Minute: winStart.Add(time.Minute), Requests: 20}},
		Outbox:  &outboxReading{Samples: proofWatchFixture()}}
	for _, kind := range outboxDestinationKinds {
		id := fmt.Sprintf("outbox.destination.%s.oldest_age.p99", kind)
		m := measureByID(t, outboxProofMeasures(in), id)
		if m.State != measurePass || m.Value == nil || *m.Value != 1 || m.Basis == nil || m.Basis.Total != 12 || m.Basis.AtOrBelow != 12 {
			t.Errorf("%s = %+v; want 12 independent reads, all within 2 s", id, m)
		}
	}
}

func TestSharedRunIncompleteReadsStayUnmeasured(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"missing kind", "missing timestamp", "missing failure counter", "failed read", "cached all minute", "no samples", "gap"} {
		t.Run(name, func(t *testing.T) {
			samples := proofWatchFixture()[60:]
			for i := range samples {
				switch name {
				case "missing kind":
					delete(samples[i].Series, metricKey(outboxUnsentMetric, map[string]string{"destination": "task_dependency"}))
				case "missing timestamp":
					delete(samples[i].Series, outboxReadTimestampMetric)
				case "missing failure counter":
					delete(samples[i].Series, outboxReadFailuresMetric)
				case "failed read":
					if i >= 30 {
						samples[i].Series[outboxReadFailuresMetric] = 1
					}
				case "cached all minute":
					samples[i].Series[outboxReadTimestampMetric] = float64(winStart.Add(time.Minute).Unix())
				}
			}
			if name == "no samples" {
				samples = nil
			}
			if name == "gap" {
				samples = append(samples[:20], samples[40:]...)
			}
			in := judgeInput{Measured: reportWindow{From: winStart, To: winStart.Add(2 * time.Minute)}, Minutes: []minuteFailures{{Minute: winStart.Add(time.Minute), Requests: 20}}, Outbox: &outboxReading{Samples: samples}}
			m := measureByID(t, outboxProofMeasures(in), "outbox.destination.owner_topic.oldest_age.p99")
			if m.State != measureUnmeasured || m.Value != nil {
				t.Errorf("%s = %+v, want unmeasured", name, m)
			}
		})
	}
}

func TestSharedRunLateAgeFailsOnlyItsDestination(t *testing.T) {
	t.Parallel()
	samples := proofWatchFixture()
	for i := 60; i < len(samples); i++ {
		samples[i].Series[metricKey(outboxUnsentAgeMetric, map[string]string{"destination": "session"})] = 3
	}
	in := judgeInput{Measured: reportWindow{From: winStart, To: winStart.Add(2 * time.Minute)}, Minutes: []minuteFailures{{Minute: winStart.Add(time.Minute), Requests: 20}}, Outbox: &outboxReading{Samples: samples}}
	ms := outboxProofMeasures(in)
	if m := measureByID(t, ms, "outbox.destination.session.oldest_age.p99"); m.State != measureFail {
		t.Errorf("late session = %+v", m)
	}
	if m := measureByID(t, ms, "outbox.destination.owner_topic.oldest_age.p99"); m.State != measurePass {
		t.Errorf("owner topic = %+v", m)
	}
}

func TestSharedRunBurstMinuteIsSeparateFromTheBusiestRequestMinute(t *testing.T) {
	t.Parallel()
	r := &attributionPassesRecord{Window: reportWindow{From: winStart, To: winStart.Add(2 * time.Minute)}, Passes: []attributionPass{{Events: 230}}}
	for id := int64(1); id <= 230; id++ {
		r.Passes[0].EventIDs = append(r.Passes[0].EventIDs, id)
		r.Commits = append(r.Commits, attributionCommit{EventID: id, At: winStart.Add(time.Second), Transaction: "701", Owner: "COPY-1"})
	}
	in := judgeInput{Measured: r.Window, AttributionPasses: r, Minutes: []minuteFailures{{Minute: winStart, Requests: 10}, {Minute: winStart.Add(time.Minute), Requests: 20}}, Outbox: &outboxReading{Samples: proofWatchFixture()}}
	ms := outboxProofMeasures(in)
	if m := measureByID(t, ms, "outbox.destination.owner_topic.oldest_age.p99"); m.State != measurePass {
		t.Errorf("busiest request minute = %+v", m)
	}
	if m := measureByID(t, ms, "outbox.destination.owner_topic.burst_oldest_age.p99"); m.State != measureFail || m.Value == nil || *m.Value != 9 {
		t.Errorf("committed-spike minute = %+v", m)
	}
}

func TestSharedRunReducerRetainsCompleteDestinationEvidence(t *testing.T) {
	t.Parallel()
	series := map[string]float64{"irrelevant_gauge": 1}
	for _, name := range []string{outboxUnsentMetric, outboxUnsentAgeMetric, outboxReadTimestampMetric, outboxReadFailuresMetric,
		outboxRoundTripMetric + "_bucket", outboxRoundTripMetric + "_count", outboxRoundTripMetric + "_sum", liveDeliveryMetric + "_bucket", liveDeliveryMetric + "_count", liveDeliveryMetric + "_sum"} {
		series[metricKey(name, map[string]string{"destination": "task_dependency", "le": "1"})] = 7
	}
	got := reducedScrapeSeries(series)
	if _, ok := got["irrelevant_gauge"]; ok {
		t.Fatal("retained unrelated gauge")
	}
	for key, value := range series {
		if key != "irrelevant_gauge" && got[key] != value {
			t.Errorf("lost %s", key)
		}
	}
}
