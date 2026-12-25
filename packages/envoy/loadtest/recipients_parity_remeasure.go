package main

import (
	"fmt"
	"io"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	parityFigureWrites  = "writes"
	parityFigureAnswers = "answers"
)

var parityAnswersRoutes = []routeKey{{"GET", "/api/v1/agents/{session_id}/answers"}, {"GET", "/api/v2/agents/{session_id}/answers"}}

type parityRemeasureRow struct {
	Family           string
	BaseP95, BaseP99 []int64
	HeadP95, HeadP99 []int64
	Pass             bool
}

func parityRemeasure(figure string, base, head []latencyLog) []parityRemeasureRow {
	in := func(k routeKey) bool {
		if figure == parityFigureAnswers {
			return slices.Contains(parityAnswersRoutes, k)
		}
		return slices.Contains(parityWriteMethods, k.method)
	}
	families := map[routeKey]bool{}
	for _, l := range append(slices.Clone(base), head...) {
		for k := range l.routes {
			if in(k) {
				families[k] = true
			}
		}
	}
	var out []parityRemeasureRow
	for _, k := range slices.SortedFunc(maps.Keys(families), func(a, b routeKey) int { return strings.Compare(a.String(), b.String()) }) {
		row := parityRemeasureRow{Family: k.String()}
		held := true
		read := func(logs []latencyLog, p95, p99 *[]int64) {
			for _, l := range logs {
				rl := l.routes[k]
				if rl == nil || len(rl.elapsed) == 0 {
					held = false
					continue
				}
				*p95 = append(*p95, nearestRank(rl.elapsed, 95))
				*p99 = append(*p99, nearestRank(rl.elapsed, 99))
			}
		}
		read(base, &row.BaseP95, &row.BaseP99)
		read(head, &row.HeadP95, &row.HeadP99)
		row.Pass = held && slices.Min(row.HeadP95) <= slices.Max(row.BaseP95) && slices.Min(row.HeadP99) <= slices.Max(row.BaseP99)
		out = append(out, row)
	}
	return out
}

func writeRemeasure(w io.Writer, figure string, rows []parityRemeasureRow) error {
	fmt.Fprintf(w, "figure %s measured again: the head passes a family where its lowest p95 and p99 are no higher than the base's highest\n", figure)
	var failed []string
	for _, r := range rows {
		verdict := "pass"
		if !r.Pass {
			verdict = "FAIL"
			failed = append(failed, r.Family)
		}
		fmt.Fprintf(w, "  %s: base p95 %v p99 %v; head p95 %v p99 %v; %s\n", r.Family, r.BaseP95, r.BaseP99, r.HeadP95, r.HeadP99, verdict)
	}
	switch {
	case len(rows) == 0:
		fmt.Fprintln(w, "FAIL: the runs hold no request of the figure")
		return fmt.Errorf("figure %s: the runs hold no request of it", figure)
	case len(failed) > 0:
		fmt.Fprintf(w, "FAIL: %s\n", strings.Join(failed, ", "))
		return fmt.Errorf("figure %s fails: %s", figure, strings.Join(failed, ", "))
	}
	fmt.Fprintln(w, "PASS")
	return nil
}

func readStepLatencies(dirs []string) ([]latencyLog, error) {
	var out []latencyLog
	for _, dir := range dirs {
		var meta struct {
			WindowStart time.Time `json:"window_start"`
		}
		if err := readJSONFile(filepath.Join(dir, "meta.json"), &meta); err != nil {
			return nil, fmt.Errorf("step %s: %w", dir, err)
		}
		l, err := readParityLatency(parityStep{Dir: dir, WindowStart: meta.WindowStart})
		if err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, nil
}
