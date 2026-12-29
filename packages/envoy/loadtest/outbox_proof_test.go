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

func TestSharedRunFractionalDestinationAgeHasAnExactTwoSecondLimit(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		age  float64
		want measureState
	}{{2, measurePass}, {2.001, measureFail}, {2.999, measureFail}} {
		samples := proofWatchFixture()[60:]
		for i := range samples {
			samples[i].Series[metricKey(outboxUnsentAgeMetric, map[string]string{"destination": "session"})] = c.age
		}
		in := judgeInput{Measured: reportWindow{From: winStart, To: winStart.Add(2 * time.Minute)},
			Minutes: []minuteFailures{{Minute: winStart.Add(time.Minute), Requests: 20}}, Outbox: &outboxReading{Samples: samples}}
		m := measureByID(t, outboxProofMeasures(in), "outbox.destination.session.oldest_age.p99")
		if m.State != c.want || m.Value == nil || *m.Value != c.age {
			t.Fatalf("age %g = %+v, want %s", c.age, m, c.want)
		}
	}
}

func TestSharedRunOwnerACKNeedsAGuaranteedPositivePopulation(t *testing.T) {
	t.Parallel()
	key := metricKey(outboxRoundTripMetric+"_count", map[string]string{"destination": "owner_topic"})
	for _, c := range []struct {
		count, outside float64
		want           measureState
	}{{0, 0, measureUnmeasured}, {1, 1, measureUnmeasured}, {2, 1, measurePass}} {
		in := judgeInput{Window: windowSeries{Delta: map[string]float64{key: c.count}, Outside: map[string]float64{key: c.outside}}}
		m := measureByID(t, outboxProofMeasures(in), "outbox.destination.owner_topic.publish_round_trip.count")
		if m.State != c.want {
			t.Fatalf("count %g, outside %g = %+v", c.count, c.outside, m)
		}
	}
}

func TestSharedRunLateBurstIncludesTheFollowingMinutesBacklogAndOwner(t *testing.T) {
	t.Parallel()
	r := &attributionPassesRecord{Window: reportWindow{From: winStart, To: winStart.Add(2 * time.Minute)}, Passes: []attributionPass{{Events: 230}}}
	for id := int64(1); id <= 230; id++ {
		r.Passes[0].EventIDs = append(r.Passes[0].EventIDs, id)
		r.Commits = append(r.Commits, attributionCommit{EventID: id, At: winStart.Add(59 * time.Second), Transaction: "701", Owner: "COPY-1"})
	}
	samples := proofWatchFixture()
	var oldest []outboxOldestRead
	for i := range samples {
		at, age := samples[i].At, 1.0
		if i >= 60 {
			age = 3
		}
		for _, kind := range outboxDestinationKinds {
			samples[i].Series[metricKey(outboxUnsentAgeMetric, map[string]string{"destination": kind})] = age
		}
		if i%5 == 0 {
			oldest = append(oldest, outboxOldestRead{ObservedAt: at, State: "owed", EventID: new(int64(1)), Owner: new("COPY-1"), Since: new(at.Add(-time.Duration(age*float64(time.Second)))), Destinations: []outboxOldestDestination{{Kind: "owner_topic"}}})
		}
	}
	in := judgeInput{Measured: r.Window, AttributionPasses: r, Minutes: []minuteFailures{{Minute: winStart, Requests: 20}}, Outbox: &outboxReading{Samples: samples}}
	from, to, why := burstOutboxMinute(in)
	if why != "" || !from.Equal(winStart.Add(59*time.Second)) || !to.Equal(winStart.Add(119*time.Second)) {
		t.Fatalf("late burst window = %s..%s (%s)", from, to, why)
	}
	if m := measureByID(t, outboxProofMeasures(in), "outbox.destination.owner_topic.burst_oldest_age.p99"); m.State != measureFail {
		t.Fatalf("late burst backlog escaped the rolling window: %+v", m)
	}
	if m := outboxOldestMeasure(oldest, winStart, winStart.Add(time.Minute), ""); m.State != measurePass {
		t.Fatalf("request minute = %+v", m)
	}
	if m := outboxOldestWindowMeasure(oldest, from, to, why, "burst", "rolling burst"); m.State != measureFail {
		t.Fatalf("late oldest owner escaped burst coverage: %+v", m)
	}
}

func TestSharedRunPopulationRejectsCensoringAndLateSlowACKs(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		change func(*judgeInput)
		want   measureState
	}{
		{name: "complete fast population", want: measurePass},
		{name: "unsent before end", change: func(in *judgeInput) { in.OutboxPopulation.Unsent = 1 }, want: measureUnmeasured},
		{name: "end-straddling transaction", change: func(in *judgeInput) { in.OutboxPopulation.OpenTransactions = 1 }, want: measureUnmeasured},
		{name: "hidden transaction", change: func(in *judgeInput) { in.OutboxPopulation.HiddenTransactions = 1 }, want: measureUnmeasured},
		{name: "prepared transaction", change: func(in *judgeInput) { in.OutboxPopulation.Prepared = 1 }, want: measureUnmeasured},
		{name: "log gap", change: func(in *judgeInput) { in.OutboxACKs.Reason = "missing log" }, want: measureUnmeasured},
		{name: "slow acknowledgements after window", change: func(in *judgeInput) { in.OutboxACKs.SlowAfterStart = 2 }, want: measureFail},
		{name: "no after-read counters", change: func(in *judgeInput) { in.OutboxACKs.Through = winStart }, want: measureUnmeasured},
	} {
		t.Run(c.name, func(t *testing.T) {
			window := reportWindow{From: winStart, To: winStart.Add(time.Minute)}
			in := judgeInput{Measured: window, Window: windowSeries{Delta: map[string]float64{metricKey(liveDeliveryMetric+"_count", map[string]string{"path": "bus"}): 100}},
				OutboxPopulation: &outboxPopulationRead{Window: window, At: window.To.Add(70 * time.Second)},
				OutboxACKs:       &outboxACKReading{Sent: 100, Stamped: 100, Live: 100, Through: window.To.Add(80 * time.Second)}}
			if c.change != nil {
				c.change(&in)
			}
			m := outboxPopulationMeasure(in)
			if m.State != c.want || (c.want == measureUnmeasured && m.Value != nil) {
				t.Fatalf("%s population = %+v, want %s", c.name, m, c.want)
			}
		})
	}
}

func TestSharedRunSentBatchPopulationReconcilesWithFinalLiveCounters(t *testing.T) {
	t.Parallel()
	series := func(count float64) map[string]float64 {
		return map[string]float64{
			metricKey(liveDeliveryMetric+"_count", map[string]string{"path": "bus"}): count,
			metricKey(liveDeliveryMetric+"_bucket", map[string]string{"path": "bus", "le": "1"}): count,
		}
	}
	batch := outboxSentBatch{Sent: 10, SentStamped: 10, Instance: "instance-1", Started: winStart.Format(time.RFC3339Nano), Logged: winStart.Add(time.Second).Format(time.RFC3339Nano)}
	proc := dispatchProcess{StartTime: winStart, Ended: true, Scrapes: []processScrape{{At: winStart, Series: series(0)}, {At: winStart.Add(2 * time.Minute), Series: series(10)}}, Final: &finalMetrics{Complete: true, Series: series(10)}}
	if got := outboxACKReadingOf([]outboxSentBatch{batch, batch}, []dispatchProcess{proc}, winStart); got.Reason != "" || got.Sent != 10 || got.Live != 10 {
		t.Fatalf("complete duplicated log = %+v", got)
	}
	proc.Final = &finalMetrics{Complete: true, Series: series(11)}
	if got := outboxACKReadingOf([]outboxSentBatch{batch}, []dispatchProcess{proc}, winStart); got.Reason == "" {
		t.Fatalf("missing batch line qualified: %+v", got)
	}
	batch.SentStamped = 9
	if got := outboxACKReadingOf([]outboxSentBatch{batch}, []dispatchProcess{proc}, winStart); got.Reason == "" {
		t.Fatalf("missing stamped member qualified: %+v", got)
	}
}
