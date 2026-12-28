package envoyload

import (
	"context"
	"encoding/json"
	"fmt"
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
