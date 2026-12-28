package envoyload

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"time"
)

const (
	routeProbeRow     = "route_probe"
	eventRow          = "event"
	consumerCountRow  = "consumer_count"
	kvSequencesRow    = "kv_sequences"
	fetchTimesRow     = "fetch_times"
	processSamplesRow = "process_samples"
)

const coresTolerance = 0.01

type consumerCount struct {
	At        time.Time      `json:"at"`
	GapS      *float64       `json:"gap_s"`
	Missed    bool           `json:"missed"`
	Consumers map[string]int `json:"consumers"`
}

func (r *R3ConsumerReads) add(c consumerCount) {
	if c.GapS != nil && (r.MaxGapS == nil || *c.GapS > *r.MaxGapS) {
		r.MaxGapS = c.GapS
	}
	r.Reads++
	if c.Missed {
		r.Missed++
	} else {
		r.count(c.At, c.Consumers)
	}
	if r.FirstAt == nil {
		r.FirstAt = &c.At
	}
	r.LastAt = &c.At
}

type kvSequences struct {
	Phase   string            `json:"phase"`
	Step    int               `json:"step"`
	Elapsed time.Duration     `json:"elapsed_ns"`
	Buckets map[string]kvSpan `json:"buckets"`
}

type kvSpan struct {
	First uint64 `json:"first"`
	Last  uint64 `json:"last"`
}

func (s kvSequences) rates() (map[string]float64, error) {
	rates := map[string]float64{}
	for bucket, span := range s.Buckets {
		rate, err := KVWriteRate(span.First, span.Last, s.Elapsed)
		if err != nil {
			return nil, fmt.Errorf("key-value bucket %s: %w", bucket, err)
		}
		rates[bucket] = rate
	}
	return rates, nil
}

func (w *loadWorkload) keepKVSequences(phase string, step int, elapsed time.Duration, rated map[string]float64, before, after map[string]kvSequence) {
	row := kvSequences{Phase: phase, Step: step, Elapsed: elapsed, Buckets: map[string]kvSpan{}}
	for bucket := range rated {
		row.Buckets[bucket] = kvSpan{First: before[bucket].last, Last: after[bucket].last}
	}
	w.recordMu.Lock()
	defer w.recordMu.Unlock()
	w.kvRows = append(w.kvRows, row)
}

type stepFetches struct {
	Phase string          `json:"phase"`
	Step  int             `json:"step"`
	Took  []time.Duration `json:"took_ns"`
}

type processSamples struct {
	Name    string           `json:"name"`
	Samples []resourceSample `json:"samples"`
}

func (w *loadWorkload) keepFetchTimes(phase string, step int, took []time.Duration) {
	w.recordMu.Lock()
	defer w.recordMu.Unlock()
	w.fetchRows = append(w.fetchRows, stepFetches{Phase: phase, Step: step, Took: nonNilSlice(took)})
}

func (w *loadWorkload) writeLastRows(ctx context.Context) error {
	w.sampleMu.Lock()
	processes := w.processSnapshot()
	w.sampleMu.Unlock()
	w.recordMu.Lock()
	lines := lastRows(time.Now().UTC(), w.consumerCounts, w.kvRows, w.fetchRows, samplesOf(processes))
	w.recordMu.Unlock()
	rows := make([]json.RawMessage, len(lines))
	for i, line := range lines {
		rows[i] = workloadRaw(line)
	}
	w.partMu.Lock()
	ref, err := w.writePart(context.WithoutCancel(ctx), rows)
	w.partMu.Unlock()
	if err != nil {
		return fmt.Errorf("load workload: store the run's last rows: %w", err)
	}
	w.recordMu.Lock()
	defer w.recordMu.Unlock()
	w.storedRows = &ObservationParts{Parts: append(slices.Clone(w.citedParts), ref.Object), Count: len(w.citedParts) + len(rows)}
	return nil
}

func samplesOf(processes []R3Process) []processSamples {
	rows := make([]processSamples, len(processes))
	for i, p := range processes {
		rows[i] = processSamples{Name: p.Name, Samples: nonNilSlice(p.samples)}
	}
	return rows
}

func lastRows(at time.Time, counts []consumerCount, sequences []kvSequences, fetches []stepFetches, processes []processSamples) []workloadEventLine {
	rows := make([]workloadEventLine, 0, len(counts)+len(sequences)+len(fetches)+len(processes))
	for _, count := range counts {
		rows = append(rows, workloadEventLine{count.At, consumerCountRow, count})
	}
	for _, row := range sequences {
		rows = append(rows, workloadEventLine{at, kvSequencesRow, row})
	}
	for _, row := range fetches {
		rows = append(rows, workloadEventLine{at, fetchTimesRow, row})
	}
	for _, row := range processes {
		rows = append(rows, workloadEventLine{at, processSamplesRow, row})
	}
	return rows
}

type storedRows struct {
	issues    issueList
	rows      int
	consumers R3ConsumerReads
	rates     map[string]map[string]float64
	elapsed   map[string]time.Duration
	fetches   map[string]LatencySummary
	processes map[string][]resourceSample
	routes    any
	events    map[string]int
}

func (in *JudgeInput) readStoredRows(ctx context.Context, refs *ObservationParts) storedRows {
	s := storedRows{consumers: R3ConsumerReads{MaxGapS: new(0.0), Streams: map[string]R3StreamReads{}},
		rates: map[string]map[string]float64{}, elapsed: map[string]time.Duration{}, events: map[string]int{},
		fetches: map[string]LatencySummary{}, processes: map[string][]resourceSample{}}
	unread := visitTimingParts(ctx, in, refs, func(kind string, _ time.Time, value json.RawMessage) {
		s.rows++
		var err error
		switch kind {
		case consumerCountRow:
			var row consumerCount
			if err = json.Unmarshal(value, &row); err == nil {
				s.consumers.add(row)
			}
		case kvSequencesRow:
			var row kvSequences
			if err = json.Unmarshal(value, &row); err == nil {
				key := stepKey(row.Phase, row.Step)
				s.elapsed[key] = row.Elapsed
				s.rates[key], err = row.rates()
			}
		case fetchTimesRow:
			var row stepFetches
			if err = json.Unmarshal(value, &row); err == nil {
				s.fetches[stepKey(row.Phase, row.Step)] = durationSummary(row.Took)
			}
		case processSamplesRow:
			var row processSamples
			if err = json.Unmarshal(value, &row); err == nil {
				s.processes[row.Name] = row.Samples
			}
		case routeProbeRow:
			err = json.Unmarshal(value, &s.routes)
		case eventRow:
			var row any
			if err = json.Unmarshal(value, &row); err == nil {
				s.events[string(workloadRaw(row))]++
			}
		default:
			s.issues.addf("the stored rows hold a row %s", kind)
		}
		if err != nil {
			s.issues.addf("a stored row %s: %v", kind, err)
		}
	})
	s.issues = append(s.issues, unread...)
	return s
}

func (in *JudgeInput) storedRowIssues(ctx context.Context, v *judgeView) []string {
	stored := cached(in.cache, "stored rows", in.partInput(v.stored), func() storedRows { return in.readStoredRows(ctx, v.stored) })
	if len(stored.issues) > 0 {
		return stored.issues
	}
	var issues issueList
	if stored.rows != v.stored.Count {
		issues.addf("the record cites %d stored rows, and their parts hold %d", v.stored.Count, stored.rows)
	}
	counted := stored.consumers
	if v.consumer != nil {
		counted.IntervalS = v.consumer.IntervalS
	}
	if !sameJSON(counted, v.consumer) {
		issues.addf("the stored rows count the consumer reads %s, and the record %s", clipMessage(workloadRaw(counted)), clipMessage(workloadRaw(v.consumer)))
	}
	for _, p := range v.processes {
		issues = append(issues, p.sampleIssues(stored.processes[p.Name])...)
	}
	if len(stored.processes) != len(v.processes) {
		issues.addf("the run sampled the processes %v, and the record holds %d", slices.Sorted(maps.Keys(stored.processes)), len(v.processes))
	}
	for _, s := range v.steps {
		if took, held := stored.fetches[stepKey(s.Phase, s.Index)]; !held || !sameLatency(took, s.Fetch) {
			issues.addf("%s records other fetch times than its stored ones show", stepName(s))
		}
	}
	if len(stored.fetches) != len(v.steps) {
		issues.addf("the stored rows hold the fetch times of %d steps, and the record %d steps", len(stored.fetches), len(v.steps))
	}
	for _, p := range v.phases {
		if p.Step == nil {
			continue
		}
		key := stepKey(p.Name, *p.Step)
		if span := p.EndedAt.Sub(p.StartedAt); (stored.elapsed[key]-span).Abs() > recordedAfterSlack || !maps.Equal(stored.rates[key], p.KVWritesPerS) {
			issues.addf("phase %s records other key-value rates than the sequences read before and after it show over its %s", p.Name, span)
		}
	}
	if len(stored.rates) != len(v.phases) {
		issues.addf("the stored rows hold the key-value sequences of %d steps, and the record %d phases: %v", len(stored.rates), len(v.phases), slices.Sorted(maps.Keys(stored.rates)))
	}
	var recorded any
	if err := json.Unmarshal(v.rec.Routes, &recorded); err != nil || !reflect.DeepEqual(recorded, stored.routes) {
		issues.addf("the record's routes are not those of the run's route probe")
	}
	return slices.Concat(issues, storedEventIssues(v.rec.LoadSections, maps.Clone(stored.events)))
}

func (p R3Process) sampleIssues(samples []resourceSample) []string {
	var issues issueList
	var again ProcessResourceSummary
	if err := again.observeAgain(samples); err != nil {
		issues.addf("the samples of process %s: %v", p.Name, err)
		return issues
	}
	near := func(a, b *float64) bool {
		return (a == nil) == (b == nil) && (a == nil || relDiff(*a, *b) <= coresTolerance)
	}
	if !reflect.DeepEqual(again.PeakMemoryBytes, p.PeakMemoryBytes) || !reflect.DeepEqual(again.EndMemoryBytes, p.EndMemoryBytes) || !reflect.DeepEqual(again.CPUSeconds, p.CPUSeconds) ||
		!near(p.PeakCPUCores, again.PeakCPUCores) || !near(p.EndCPUCores, again.EndCPUCores) {
		issues.addf("process %s records %s, and its %d samples show %s", p.Name, workloadRaw(p.ProcessResourceSummary), len(samples), workloadRaw(again))
	}
	if c := p.Container; c != nil && c.ReadAt != nil && len(samples) > 0 && c.ReadAt.Equal(samples[len(samples)-1].At) && !reflect.DeepEqual(c.MemoryCurrent, p.EndMemoryBytes) {
		issues.addf("the last read of server %s's container shows another memory.current than its last sample", p.Name)
	}
	return issues
}

func storedEventIssues(s *LoadSections, stored map[string]int) []string {
	var issues issueList
	for _, section := range []struct {
		name string
		raw  json.RawMessage
	}{{"event", s.Events}, {"fault", s.Faults}, {"drive", s.Drives}} {
		var records map[string][]any
		if err := json.Unmarshal(section.raw, &records); err != nil {
			issues.addf("the record's %ss do not read: %v", section.name, err)
			continue
		}
		for _, name := range slices.Sorted(maps.Keys(records)) {
			for i, record := range records[name] {
				key := string(workloadRaw(record))
				if stored[key] == 0 {
					issues.addf("the %s %s[%d] is not the record that the run stored when it ended", section.name, name, i)
					continue
				}
				stored[key]--
			}
		}
	}
	left := 0
	for _, n := range stored {
		left += n
	}
	if left > 0 {
		issues.addf("the run stored %d event records that its end record lacks", left)
	}
	return issues
}
