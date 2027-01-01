package main

import (
	"bufio"
	"cmp"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
)

var routeCostRoutes = []string{
	"GET /api/v2/issues/{key}/events",
	"GET /api/v2/me/inbox",
	"GET /api/v2/references?to=",
	"GET /api/v2/search-results",
	"GET /api/v2/issues/{key}/comments",
	conditionalMethod + " /api/v2/issues/{key}/events",
	conditionalMethod + " /api/v2/issues/{key}/comments",
}

const routeCostLog = "dispatch.log"

const (
	routeCostReferencesTo   = "Go-http-client/1.1 loadgen-route-cost/references-to"
	routeCostReferencesFrom = "Go-http-client/1.1 loadgen-route-cost/references-from"
)

func routeCostTagReferences(req *http.Request) {
	if req.Method != http.MethodGet || req.URL.Path != "/api/v2/references" {
		return
	}
	for field := range strings.SplitSeq(req.URL.RawQuery, "&") {
		key, _, _ := strings.Cut(field, "=")
		switch key {
		case "to":
			routeCostSetReferenceAgent(req, routeCostReferencesTo)
			return
		case "from":
			routeCostSetReferenceAgent(req, routeCostReferencesFrom)
			return
		}
	}
}

func routeCostSetReferenceAgent(req *http.Request, agent string) {
	current := req.Header.Get("User-Agent")
	if current == "" {
		req.Header.Set("User-Agent", agent)
	} else if _, _, tag, ok := requestAgentParts(current); ok && tag == "" {
		req.Header.Set("User-Agent", current+" "+strings.TrimPrefix(agent, "Go-http-client/1.1 "))
	}
}

func routeCostAgent(agent string) string {
	if _, _, tag, ok := requestAgentParts(agent); ok {
		switch tag {
		case "loadgen-route-cost/references-to", "loadgen-route-cost/references-from":
			return "Go-http-client/1.1 " + tag
		default:
			return tag
		}
	}
	return agent
}

type routeCostReport struct {
	Step           string           `json:"step"`
	DispatchCommit string           `json:"dispatch_commit"`
	BuildCommit    string           `json:"build_commit"`
	BuildDirty     bool             `json:"build_dirty"`
	WindowStart    time.Time        `json:"window_start"`
	WindowEnd      time.Time        `json:"window_end"`
	Routes         []routeCostRoute `json:"routes"`
	NotRead        map[string]int   `json:"not_read,omitempty"`
}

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

type routeCostTally struct {
	routeCostRoute
	elapsed []float64
}

func runRouteCost(args []string) error {
	fs := newCommandFlagSet("route-cost", flag.ExitOnError)
	step := fs.String("step", "", "the step directory (meta.json, dispatch.log; required)")
	out := fs.String("out", "", "where to write the report (default <step>/route-cost.json)")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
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

func routeCost(dir string) (routeCostReport, error) {
	report, missing, err := routeCostRows(dir)
	if err != nil {
		return routeCostReport{}, err
	}
	if len(missing) > 0 {
		var notRead []string
		for _, name := range slices.Sorted(maps.Keys(report.NotRead)) {
			notRead = append(notRead, fmt.Sprintf("%s %d", name, report.NotRead[name]))
		}
		return routeCostReport{}, fmt.Errorf("%s has no request that started in the window %s to %s on %s: a missing measurement, not a pass; its request lines of routes this report does not read: %s",
			filepath.Join(dir, routeCostLog), report.WindowStart.UTC().Format(time.RFC3339Nano), report.WindowEnd.UTC().Format(time.RFC3339Nano),
			strings.Join(missing, ", "), cmp.Or(strings.Join(notRead, ", "), "none"))
	}
	return report, nil
}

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
	defer func() { _ = f.Close() }()

	rows := make(map[string]*routeCostTally, len(routeCostRoutes))
	for _, name := range routeCostRoutes {
		t := &routeCostTally{routeCostRoute: routeCostRoute{Route: name, Statuses: map[string]int{}}}
		if strings.HasPrefix(name, conditionalMethod+" ") {
			t.Unvalidated = &routeCostUnvalidated{}
		}
		rows[name] = t
	}
	notRead := make(map[string]int)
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
		fields, err := looseLineFields(line)
		if err != nil {
			return routeCostReport{}, nil, fmt.Errorf("%s line %d: %w", path, n, err)
		}
		if fields["msg"] != accesslog.Message {
			continue
		}
		if fields["method"] == "" || fields["route"] == "" {
			return routeCostReport{}, nil, fmt.Errorf("%s line %d is an access line with no method or route: it was cut, and may be a line of a route this report needs", path, n)
		}
		if fields["user_agent"] == "loadgen-preflight/1" {
			continue
		}
		name := fields["method"] + " " + fields["route"]
		unvalidated := false
		switch agent := routeCostAgent(fields["user_agent"]); {
		case name == "GET /api/v2/references":
			switch agent {
			case routeCostReferencesTo:
				name += "?to="
			case routeCostReferencesFrom:
				continue
			default:
				return routeCostReport{}, nil, fmt.Errorf("%s line %d (GET /api/v2/references): missing or invalid references direction user_agent tag; use the same tagged loadgen driver for both commits", path, n)
			}
		case fields["method"] == http.MethodGet && (agent == conditionalAgent || agent == conditionalUnvalidatedAgent):
			name = conditionalMethod + " " + fields["route"]
			unvalidated = agent == conditionalUnvalidatedAgent
		}
		row := rows[name]
		if row == nil {
			notRead[name]++
			continue
		}
		if !isJSONLine(line) {
			if err := routeCostCheckLogfmt(line); err != nil {
				return routeCostReport{}, nil, fmt.Errorf("%s line %d (%s): %w", path, n, name, err)
			}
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
		NotRead:        notRead,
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
