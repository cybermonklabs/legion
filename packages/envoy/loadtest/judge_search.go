package main

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	measureSearchCosts      = "search.costs"
	measureSearchCostFormat = "search.%s.cores"
	unitCores               = "cores"
)

type searchCostsReading struct {
	Kinds          []searchKindCost `json:"kinds,omitempty"`
	Error          string           `json:"error,omitempty"`
	LockIntervalS  float64          `json:"lock_interval_s"`
	WorkersCounted bool             `json:"workers_counted"`
	Partial        bool             `json:"partial,omitempty"`
}

type searchKindCost struct {
	searchCost
	RequestP95S *float64 `json:"request_p95_s,omitempty"`
}

func readStepSearchCosts(step string, searchMs map[string][]int64) (*searchCostsReading, error) {
	f, found, err := readStepFile[pgStatementsOut](filepath.Join(step, pgStatementsFileName), "statements", "a statements file", true)
	if err != nil || !found || f.StatementsStart == nil || f.StatementsEnd == nil {
		return nil, err
	}
	out := &searchCostsReading{LockIntervalS: f.LockIntervalS, WorkersCounted: f.ParallelWorkersCounted, Partial: f.StatementsPartial}
	costs, err := searchCosts(f.StatementsStart, f.StatementsEnd, f.LockMsByQueryID, time.Duration(f.WindowS*float64(time.Second)))
	switch {
	case len(costs) == 0 && err == nil:
		return nil, nil
	case !f.IOTimed:
		out.Error = "the server timed no I/O (track_io_timing is off), so no search's processor time is known"
		return out, nil
	case err != nil:
		out.Error = strings.ReplaceAll(err.Error(), "\n", "; ")
	}
	for _, c := range costs {
		out.Kinds = append(out.Kinds, searchKindCost{searchCost: c, RequestP95S: searchRequestP95(c.Kind, searchMs)})
	}
	return out, nil
}

func searchRequestP95(name string, searchMs map[string][]int64) *float64 {
	var ms []int64
	for _, kind := range searchStatementKinds {
		if kind.Name != name {
			continue
		}
		for _, key := range slices.Concat(kind.Shapes, kind.Routes) {
			ms = append(ms, searchMs[key]...)
		}
	}
	p95, ok := requestLineP95Seconds(ms, 0.95)
	if !ok {
		return nil
	}
	return &p95
}

func searchCostMeasures(r *searchCostsReading) []measure {
	if r == nil {
		return nil
	}
	how := measure{ID: measureSearchCosts, State: measurePass}
	how.Reason = fmt.Sprintf("a kind of search is a step of one: a search costs the sum of the steps that it runs. A step's processor time is its execution time "+
		"in pg_stat_statements less its I/O time and its lock waits, which are counted from samples every %g s. The p95 is that of the requests that ran the step", r.LockIntervalS)
	if !r.WorkersCounted {
		how.Reason += "; pg_stat_statements times the leading process of a parallel query alone, and this server does not count the workers, so a step that had some costs more than its line says"
	}
	if r.Partial {
		how.Reason += "; the server dropped statements in the window, so a step can miss calls"
	}
	if r.Error != "" {
		how.State, how.Reason = measureFail, joinReasons(r.Error, how.Reason)
	}
	out := []measure{how}
	for _, c := range r.Kinds {
		m := diagnostic(fmt.Sprintf(measureSearchCostFormat, c.Kind), c.Cores, unitCores)
		p95 := "no request line names this step, so it has no p95"
		if c.RequestP95S != nil {
			p95 = fmt.Sprintf("p95 %.3f s", *c.RequestP95S)
		}
		calls := float64(c.Calls)
		m.Reason = fmt.Sprintf("%.3f ms of processor time for one × %.4g a second; %s; of %d, each %.3f ms of execution, %.3f ms of I/O and %.3f ms of lock waits",
			c.ProcessorMs, c.PerSecond, p95, c.Calls, c.ExecMs/calls, c.IOMs/calls, c.LockMs/calls)
		switch {
		case c.ParallelWorkers > 0:
			m.Reason += fmt.Sprintf("; it launched %d parallel workers, whose processor time is not in this figure: take it from the database container's, over a window with searches alone", c.ParallelWorkers)
		case r.WorkersCounted:
			m.Reason += "; it launched no parallel worker"
		}
		out = append(out, m)
	}
	return out
}
