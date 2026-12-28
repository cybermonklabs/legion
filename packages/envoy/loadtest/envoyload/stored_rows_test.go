package envoyload

import (
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func TestTheStoredRowsGiveTheRecordsSectionsAgain(t *testing.T) {
	t.Parallel()
	w, store := timingTestWorkload(t)
	started := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for i, read := range []consumerCount{
		{Consumers: map[string]int{"ENVOY_NOTIFICATIONS": 3}},
		{GapS: new(10.5), Missed: true},
		{GapS: new(10.0), Consumers: map[string]int{"ENVOY_NOTIFICATIONS": 5, "KV_envoy_roles": 1}},
	} {
		read.At = started.Add(time.Duration(i) * 10 * time.Second)
		w.consumerReads.add(read)
		w.consumerCounts = append(w.consumerCounts, read)
	}
	before := map[string]kvSequence{"envoy_roles": {last: 40}}
	after := map[string]kvSequence{"envoy_roles": {last: 100}, "envoy_sessions": {last: 30, created: started.Add(time.Second)}}
	rates, err := kvWriteRates(nil, before, after, started, 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	w.keepKVSequences("one-times", 0, 30*time.Second, rates, before, after)
	w.phases = []PhaseRecord{{PhaseMeasures: PhaseMeasures{Name: "one-times", Step: new(0), StartedAt: started, EndedAt: started.Add(30 * time.Second), KVWritesPerS: rates}}}
	w.resources["harness"] = &R3Process{Name: "harness", Kind: "harness", MemorySource: "rss"}
	harness := w.resources["harness"]
	if err := harness.Observe(started, 8192, time.Second); err != nil {
		t.Fatal(err)
	}
	harness.observeMemory(started.Add(5*time.Second), 2048)
	if err := harness.Observe(started.Add(10*time.Second), 4096, 3*time.Second); err != nil {
		t.Fatal(err)
	}
	fetches := []time.Duration{time.Millisecond, 3 * time.Millisecond}
	w.keepFetchTimes("one-times", 0, fetches)
	w.steps = []StepRecord{{Phase: "one-times", Fetch: durationSummary(fetches)}}
	w.routes = []map[string]any{{"build": programListener, "path": "/metrics", "status": 200}}
	killed := EventRecord{Name: "kill_nats_server", StartedAt: started, Outcome: "made", Evidence: []EventEvidence{}, Fields: map[string]any{"server": "nats-2"}}
	w.events[killed.Name] = []EventRecord{killed}
	if err := errors.Join(w.emitCited(t.Context(), routeProbeRow, w.routes), w.writeEventRecord(t.Context(), &killed, 0), w.writeLastRows(t.Context())); err != nil {
		t.Fatal(err)
	}
	sections := w.sections(nil)
	_, end, err := w.oc.Recorder.FinalizeAndPublish(t.Context(), FinalizeConfig{LoadOffered: true, Load: &sections})
	if err != nil {
		t.Fatal(err)
	}
	issues := func(change func(v *judgeView)) []string {
		record := storedEnd(t, store, end.Object)
		in := &JudgeInput{Record: &record, Attempt: store}
		v := readJudgeView(in)
		change(v)
		return in.storedRowIssues(t.Context(), v)
	}
	if found := issues(func(*judgeView) {}); len(found) > 0 {
		t.Fatalf("the rows that the driver stored do not give its record again: %q", found)
	}
	for name, change := range map[string]func(v *judgeView){
		"one consumer more": func(v *judgeView) {
			v.consumer.Streams["KV_envoy_roles"] = R3StreamReads{Reads: 1, FirstAt: v.consumer.LastAt, MostConsumers: 2}
		},
		"no missed read":      func(v *judgeView) { v.consumer.Missed = 0 },
		"a shorter gap":       func(v *judgeView) { v.consumer.MaxGapS = new(10.0) },
		"a later first read":  func(v *judgeView) { v.consumer.FirstAt = v.consumer.LastAt },
		"another rate":        func(v *judgeView) { v.phases[0].KVWritesPerS["envoy_roles"] = 1 },
		"no rate of a bucket": func(v *judgeView) { delete(v.phases[0].KVWritesPerS, "envoy_roles") },
		"a shorter step":      func(v *judgeView) { v.phases[0].EndedAt = v.phases[0].StartedAt.Add(20 * time.Second) },
		"a step with no rows": func(v *judgeView) { v.phases = append(v.phases, v.phases[0]) },
		"another peak":        func(v *judgeView) { v.processes[0].PeakMemoryBytes = new(uint64(1)) },
		"another end":         func(v *judgeView) { v.processes[0].EndMemoryBytes = new(uint64(2048)) },
		"another CPU peak":    func(v *judgeView) { v.processes[0].PeakCPUCores = new(0.4) },
		"no CPU time":         func(v *judgeView) { v.processes[0].CPUSeconds = nil },
		"another container": func(v *judgeView) {
			v.processes[0].Container = &NATSContainer{ReadAt: new(started.Add(10 * time.Second)), MemoryCurrent: new(uint64(1))}
		},
		"a process fewer":    func(v *judgeView) { v.processes = v.processes[1:] },
		"another fetch time": func(v *judgeView) { v.steps[0].Fetch.MaxMS = new(1.0) },
		"a fetch fewer":      func(v *judgeView) { v.steps[0].Fetch.Count-- },
		"a step fewer":       func(v *judgeView) { v.steps = nil },
		"another route":      func(v *judgeView) { v.rec.Routes = json.RawMessage(`[]`) },
		"another event":      func(v *judgeView) { v.rec.Events = json.RawMessage(`{"kill_nats_server":[{"server":"nats-1"}]}`) },
		"an event fewer":     func(v *judgeView) { v.rec.Events = json.RawMessage(`{}`) },
		"an event more":      func(v *judgeView) { v.rec.Faults = v.rec.Events },
		"another row count":  func(v *judgeView) { v.stored.Count++ },
		"no rows":            func(v *judgeView) { v.stored = nil },
	} {
		if len(issues(change)) == 0 {
			t.Errorf("a record with %s reads as its stored rows show it", name)
		}
	}
}
