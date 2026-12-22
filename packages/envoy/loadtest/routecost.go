package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

// routeCostRoutes are the rows `loadgen route-cost` reports, each "<method> <route>": the access
// line's method and route field (the path template the server matched), with two refinements
// the line's own fields cannot make. Dispatch logs no query string, so the references-to row
// holds only the references reads whose user_agent is routeCostReferencesTo. And a GET-IF row
// holds the reads of a GET-IF route that sent a retained ETag (user_agent conditionalAgent);
// the plain GET row of the same route holds neither those nor the GET-IF route's unvalidated
// reads (conditionalUnvalidatedAgent).
var routeCostRoutes = []string{
	"GET /api/v1/issues/{key}/events",
	"GET /api/v1/inbox",
	"GET /api/v1/references?to=",
	"GET /api/v1/search",
	"GET /api/v1/issues/{key}/comments",
	conditionalMethod + " /api/v1/issues/{key}/events",
	conditionalMethod + " /api/v1/issues/{key}/comments",
}

// routeCostLog is the step directory's Dispatch log, which run-step.sh has stack.sh reset write.
const routeCostLog = "dispatch.log"

const (
	routeCostReferencesTo   = "Go-http-client/1.1 loadgen-route-cost/references-to"
	routeCostReferencesFrom = "Go-http-client/1.1 loadgen-route-cost/references-from"
)

// routeCostTagReferences makes the two directions distinguishable in the server's existing
// user_agent field. It changes neither the request path nor the route mix.
func routeCostTagReferences(req *http.Request) {
	if req.Method != http.MethodGet || req.URL.Path != "/api/v1/references" {
		return
	}
	for field := range strings.SplitSeq(req.URL.RawQuery, "&") {
		key, _, _ := strings.Cut(field, "=")
		switch key {
		case "to":
			req.Header.Set("User-Agent", routeCostReferencesTo)
			return
		case "from":
			req.Header.Set("User-Agent", routeCostReferencesFrom)
			return
		}
	}
}

// routeCostReport is route-cost.json: the server's own time of each row of routeCostRoutes over
// the step's measured window, from Dispatch's access lines.
type routeCostReport struct {
	Step           string           `json:"step"`
	DispatchCommit string           `json:"dispatch_commit"`
	BuildCommit    string           `json:"build_commit"`
	BuildDirty     bool             `json:"build_dirty"`
	WindowStart    time.Time        `json:"window_start"`
	WindowEnd      time.Time        `json:"window_end"`
	Routes         []routeCostRoute `json:"routes"`
}

// routeCostRoute is one row's requests that started inside the window: their count, how many
// answered 304, how many answered another status outside 2xx, the p95 of their elapsed_ms (pct,
// every status included), each status's count, and how many of them ended after the window.
// OutsideWindow counts the row's lines that started outside it. Unvalidated is a GET-IF row's
// reads that carried no ETag, in and outside the window: none of them is in Count or the p95.
type routeCostRoute struct {
	Route            string                `json:"route"`
	Count            int                   `json:"count"`
	NotModified      int                   `json:"not_modified"`
	OtherNon2xx      int                   `json:"other_non_2xx"`
	P95MS            float64               `json:"p95_ms"`
	EndedAfterWindow int                   `json:"ended_after_window"`
	OutsideWindow    int                   `json:"outside_window"`
	Statuses         map[string]int        `json:"statuses"`
	Unvalidated      *routeCostUnvalidated `json:"unvalidated,omitempty"`
}

type routeCostUnvalidated struct {
	InWindow      int `json:"in_window"`
	OutsideWindow int `json:"outside_window"`
}

// routeCostTally is a row while the log is read, with the elapsed times its p95 is taken over.
type routeCostTally struct {
	routeCostRoute
	elapsed []float64
}

func runRouteCost(args []string) error {
	fs := flag.NewFlagSet("route-cost", flag.ExitOnError)
	step := fs.String("step", "", "the step directory (meta.json, dispatch.log)")
	out := fs.String("out", "", "where to write the report (default <step>/route-cost.json)")
	_ = fs.Parse(args)
	if *step == "" {
		return errors.New("-step is required: the directory run-step.sh wrote")
	}
	report, err := routeCost(*step)
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	path := *out
	if path == "" {
		path = filepath.Join(*step, "route-cost.json")
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		return err
	}
	_, err = os.Stdout.Write(b)
	return err
}

// routeCost is routeCostRows, refused when a row has no request in the window: a missing
// measurement, a warm conditional one among them, is never a pass.
func routeCost(dir string) (routeCostReport, error) {
	report, missing, err := routeCostRows(dir)
	if err != nil {
		return routeCostReport{}, err
	}
	if len(missing) > 0 {
		return routeCostReport{}, fmt.Errorf("%s has no request that started in the window %s to %s on %s: a missing measurement, not a pass",
			filepath.Join(dir, routeCostLog), report.WindowStart.UTC().Format(time.RFC3339Nano), report.WindowEnd.UTC().Format(time.RFC3339Nano),
			strings.Join(missing, ", "))
	}
	return report, nil
}

// routeCostRows reads the step directory's window from meta.json and every access line of its
// Dispatch log, and reports each row of routeCostRoutes over the requests that started inside
// the window: a line's time is when its request ended, so it started elapsed_ms before it, and a
// request that started inside the window counts even when it ended after it. missing names each
// row with no such request, which the report leaves out. It refuses, naming what, a step with no
// window, a log that ends mid-line, an access line with no route, a references line with no
// direction tag, and a line of a row that does not parse or was cut.
func routeCostRows(dir string) (routeCostReport, []string, error) {
	var meta metaFile
	if err := readJSONFile(filepath.Join(dir, "meta.json"), &meta); err != nil {
		return routeCostReport{}, nil, fmt.Errorf("the step's window: %w", err)
	}
	if meta.WindowStart.IsZero() || !meta.WindowEnd.After(meta.WindowStart) {
		return routeCostReport{}, nil, fmt.Errorf("%s/meta.json has no measured window: window_end must follow window_start", dir)
	}
	path := filepath.Join(dir, routeCostLog)
	f, err := os.Open(path)
	if err != nil {
		return routeCostReport{}, nil, err
	}
	defer func() { _ = f.Close() }() // read only: Close reports nothing the read did not

	rows := make(map[string]*routeCostTally, len(routeCostRoutes))
	for _, name := range routeCostRoutes {
		t := &routeCostTally{routeCostRoute: routeCostRoute{Route: name, Statuses: map[string]int{}}}
		if strings.HasPrefix(name, conditionalMethod+" ") {
			t.Unvalidated = &routeCostUnvalidated{}
		}
		rows[name] = t
	}
	r := bufio.NewReader(f)
	for n := 1; ; n++ {
		line, err := r.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return routeCostReport{}, nil, fmt.Errorf("read %s: %w", path, err)
		}
		if line == "" {
			break
		}
		if !strings.HasSuffix(line, "\n") {
			return routeCostReport{}, nil, fmt.Errorf("%s line %d ends with no newline: the log was cut mid-line, so a request's line may be cut or missing", path, n)
		}
		if !strings.Contains(line, accesslog.Message) {
			continue
		}
		fields := openDocsParseLogfmt(line)
		if fields["msg"] != accesslog.Message {
			continue
		}
		if fields["method"] == "" || fields["route"] == "" {
			return routeCostReport{}, nil, fmt.Errorf("%s line %d is an access line with no method or route: it was cut, and may be a line of a route this report needs", path, n)
		}
		name := fields["method"] + " " + fields["route"]
		unvalidated := false
		switch agent := fields["user_agent"]; {
		case name == "GET /api/v1/references":
			switch agent {
			case routeCostReferencesTo:
				name += "?to="
			case routeCostReferencesFrom:
				continue
			default:
				return routeCostReport{}, nil, fmt.Errorf("%s line %d (GET /api/v1/references): missing or invalid references direction user_agent tag; use the same tagged loadgen driver for both commits", path, n)
			}
		case fields["method"] == http.MethodGet && (agent == conditionalAgent || agent == conditionalUnvalidatedAgent):
			name = conditionalMethod + " " + fields["route"]
			unvalidated = agent == conditionalUnvalidatedAgent
		}
		row := rows[name]
		if row == nil {
			continue
		}
		if err := routeCostCheckLogfmt(line); err != nil {
			return routeCostReport{}, nil, fmt.Errorf("%s line %d (%s): %w", path, n, name, err)
		}
		ended, err := time.Parse(time.RFC3339Nano, fields["time"])
		if err != nil {
			return routeCostReport{}, nil, fmt.Errorf("%s line %d (%s): time %q: %w", path, n, name, fields["time"], err)
		}
		status, err := strconv.Atoi(fields["status"])
		if err != nil || status < 100 || status > 599 {
			return routeCostReport{}, nil, fmt.Errorf("%s line %d (%s): status %q is not an HTTP status", path, n, name, fields["status"])
		}
		ms, err := strconv.ParseInt(fields["elapsed_ms"], 10, 64)
		if err != nil || ms < 0 || ms > int64((1<<63-1)/time.Millisecond) {
			return routeCostReport{}, nil, fmt.Errorf("%s line %d (%s): elapsed_ms %q is not a count of milliseconds", path, n, name, fields["elapsed_ms"])
		}
		// Dispatch writes bytes right after elapsed_ms on every access line, so a line without it
		// was cut at or before its elapsed_ms, whose digits may be short.
		if _, ok := fields["bytes"]; !ok {
			return routeCostReport{}, nil, fmt.Errorf("%s line %d (%s) has no bytes field, which Dispatch writes right after elapsed_ms: the line was cut", path, n, name)
		}
		started := ended.Add(-time.Duration(ms) * time.Millisecond)
		within := inWindow(started, meta.WindowStart, meta.WindowEnd)
		switch {
		case unvalidated && within:
			row.Unvalidated.InWindow++
		case unvalidated:
			row.Unvalidated.OutsideWindow++
		case !within:
			row.OutsideWindow++
		default:
			row.Count++
			row.Statuses[strconv.Itoa(status)]++
			switch {
			case status == http.StatusNotModified:
				row.NotModified++
			case status/100 != 2:
				row.OtherNon2xx++
			}
			if ended.After(meta.WindowEnd) {
				row.EndedAfterWindow++
			}
			row.elapsed = append(row.elapsed, float64(ms))
		}
	}

	report := routeCostReport{
		Step:           meta.Step,
		DispatchCommit: meta.DispatchCommit,
		BuildCommit:    meta.BuildCommit,
		BuildDirty:     meta.BuildDirty,
		WindowStart:    meta.WindowStart,
		WindowEnd:      meta.WindowEnd,
	}
	var missing []string
	for _, name := range routeCostRoutes {
		row := rows[name]
		if row.Count == 0 {
			why := fmt.Sprintf("%d lines outside the window", row.OutsideWindow)
			if row.Unvalidated != nil {
				why += fmt.Sprintf(", %d unvalidated in it", row.Unvalidated.InWindow)
			}
			missing = append(missing, name+" ("+why+")")
			continue
		}
		sort.Float64s(row.elapsed)
		row.P95MS = pct(row.elapsed, 95)
		report.Routes = append(report.Routes, row.routeCostRoute)
	}
	return report, missing, nil
}

// routeCostCheckLogfmt refuses a line with an incomplete field or a broken quoted string.
// openDocsParseLogfmt deliberately tolerates malformed input, and a cost report cannot use that
// tolerance, so every line passes this check before its parsed values are trusted.
func routeCostCheckLogfmt(line string) error {
	seen := make(map[string]bool)
	for line = strings.TrimSpace(line); line != ""; line = strings.TrimSpace(line) {
		eq := strings.IndexByte(line, '=')
		if eq <= 0 || strings.ContainsAny(line[:eq], " \t") {
			return fmt.Errorf("unparseable logfmt field %q", line)
		}
		key := line[:eq]
		if seen[key] {
			return fmt.Errorf("duplicate logfmt field %q", key)
		}
		seen[key] = true
		line = line[eq+1:]
		if strings.HasPrefix(line, `"`) {
			quoted, err := strconv.QuotedPrefix(line)
			if err != nil {
				return fmt.Errorf("unparseable quoted %s: %w", key, err)
			}
			line = line[len(quoted):]
			if line != "" && line[0] != ' ' && line[0] != '\t' {
				return fmt.Errorf("missing space after quoted %s", key)
			}
		} else {
			end := strings.IndexAny(line, " \t")
			if end < 0 {
				end = len(line)
			}
			if end == 0 {
				return fmt.Errorf("missing value of %s: the line was cut", key)
			}
			line = line[end:]
		}
	}
	return nil
}
