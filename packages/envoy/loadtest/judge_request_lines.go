package main

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	accessLinesMetric    = "envoy_dispatch_access_lines_total"
	searchDegradedMetric = "envoy_dispatch_search_degraded_total"
)

var accessLinesLost = []string{"dropped", "failed", "abandoned"}

func noRequestLine(logs []string, window reportWindow) string {
	names := make([]string, len(logs))
	for i, log := range logs {
		names[i] = filepath.Base(log)
	}
	return fmt.Sprintf("no request line from %s to %s in %s", window.From.UTC().Format(time.RFC3339), window.To.UTC().Format(time.RFC3339), strings.Join(names, ", "))
}

type requestLineCount struct {
	Method   string `json:"method"`
	Route    string `json:"route"`
	Requests int64  `json:"requests"`
	Lines    int64  `json:"lines"`
}

func (c requestLineCount) missing() int64 { return max(0, c.Requests-c.Lines) }

func (c requestLineCount) String() string {
	text := fmt.Sprintf("%s %s: the driver made %d requests in the window and the Dispatch pods' logs hold the lines of %d", c.Method, c.Route, c.Requests, c.Lines)
	if n := c.missing(); n > 0 {
		text += fmt.Sprintf(", %d missing (%.3g%%)", n, 100*float64(n)/float64(c.Requests))
	}
	return text
}

func (rl *requestLines) counts(rec *mixRecord) []requestLineCount {
	out := []requestLineCount{}
	if rec == nil {
		return out
	}
	for _, e := range rec.Entries {
		if e.Family != familySearch {
			continue
		}
		i := slices.IndexFunc(out, func(c requestLineCount) bool { return c.Method == e.Method && c.Route == e.Route })
		if i < 0 {
			i = len(out)
			out = append(out, requestLineCount{Method: e.Method, Route: e.Route, Lines: rl.driverLines[e.Method+" "+e.Route]})
		}
		out[i].Requests += max(e.Sent, e.Answered)
	}
	return out
}

type missingLines struct {
	n    int64
	text string
}

func (in judgeInput) missingLines(keep func(map[string]string) bool) (missingLines, string) {
	var out missingLines
	if in.RequestLines == nil {
		return out, judgeInputFile + " does not hold the driver's requests beside their request lines (request_lines), so how many lines are missing is not known"
	}
	var named []string
	for _, c := range in.RequestLines {
		if n := c.missing(); n > 0 && keep(map[string]string{"method": c.Method, "route": c.Route}) {
			out.n += n
			named = append(named, c.String())
		}
	}
	out.text = strings.Join(named, "; ")
	return out, ""
}

func (m missingLines) slowerThanTheLimit(line measure, quantile, outside float64) measure {
	if m.n == 0 || line.State == measureUnmeasured {
		return line
	}
	outside = min(outside, float64(line.Basis.AtOrBelow))
	if line.State == measurePass && (float64(line.Basis.AtOrBelow-m.n)-outside)/(float64(line.Basis.Total)-outside) < quantile {
		return measure{ID: line.ID, Unit: line.Unit, Limit: line.Limit, Comparison: line.Comparison, Gated: line.Gated, State: measureUnmeasured,
			Reason: m.text + "; each counted as slower than the limit, they turn a pass into a miss"}
	}
	line.Reason += "; " + m.text + "; each counted as slower than the limit, the verdict is the same"
	return line
}

func missingLineMeasures(in judgeInput) []measure {
	var out []measure
	for _, c := range in.RequestLines {
		m := diagnostic(fmt.Sprintf(measureRouteIDFormat, c.Method, c.Route, "lines_missing"), float64(c.missing()), unitCount)
		m.Reason = c.String()
		out = append(out, m)
	}
	for _, outcome := range accessLinesLost {
		id := "request_lines." + outcome
		n, counted := in.Window.Delta[metricKey(accessLinesMetric, map[string]string{"outcome": outcome})]
		switch {
		case in.Window.Unmeasured:
			out = append(out, unmeasuredDiagnostic(id, unitCount, in.Window.Reason))
		case !counted:
			out = append(out, unmeasuredDiagnostic(id, unitCount, "the build's metrics hold no "+accessLinesMetric+", so it counts no request line it loses"))
		default:
			m := diagnostic(id, n, unitCount)
			m.Reason = "request lines of every route, as the servers' " + accessLinesMetric + " counts them"
			out = append(out, m)
		}
	}
	return out
}

func (in judgeInput) coldGraphMeasure() measure {
	m := searchColdGraphMeasure(in.Void)
	if m.State != measurePass {
		return m
	}
	missing, why := in.missingLines(keepFamily(familySearch))
	if why == "" && missing.n == 0 {
		return m
	}
	unmeasured := measure{ID: m.ID, Unit: m.Unit, Limit: m.Limit, Comparison: m.Comparison, State: measureUnmeasured, Reason: why}
	if why != "" {
		return unmeasured
	}
	var served float64
	for _, cause := range searchColdGraphCauses {
		n, counted := in.Window.Delta[metricKey(searchDegradedMetric, map[string]string{"reason": searchDegradedMeaningPartial, "cause": cause})]
		if in.Window.Unmeasured || !counted {
			unmeasured.Reason = missing.text + "; any of them may be such an answer, and the servers' metrics do not count them (" + searchDegradedMetric + ")"
			return unmeasured
		}
		served += n
	}
	if served > *m.Value {
		reason := m.Reason
		m = atMostMeasure(m.ID, served, *m.Limit, m.Unit)
		m.Gated, m.Reason = false, reason
	}
	m.Reason += fmt.Sprintf("; %s; the servers' %s counts %g such answers", missing.text, searchDegradedMetric, served)
	return m
}
