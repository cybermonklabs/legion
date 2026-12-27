package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

func TestRouteCostReportsRequiredRoutes(t *testing.T) {
	fixture := filepath.Join("testdata", "route-cost")
	read := func(t *testing.T, name string) []byte {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(fixture, name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	meta, raw := read(t, "meta.json"), read(t, "dispatch.log")
	var m metaFile
	if err := readJSONFile(filepath.Join(fixture, "meta.json"), &m); err != nil {
		t.Fatal(err)
	}
	step := func(t *testing.T, metaJSON, log []byte) string {
		t.Helper()
		dir := t.TempDir()
		for name, data := range map[string][]byte{"meta.json": metaJSON, "dispatch.log": log} {
			if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	appended := func(lines ...string) []byte {
		return []byte(string(raw) + strings.Join(lines, ""))
	}

	t.Run("captured rows", func(t *testing.T) {
		got, err := routeCost(fixture)
		if err != nil {
			t.Fatal(err)
		}
		var want []routeCostRoute
		if err := readJSONFile(filepath.Join(fixture, "expected.json"), &want); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got.Routes, want) {
			t.Fatalf("captured rows = %+v\nwant %+v", got.Routes, want)
		}
	})

	t.Run("captured priming window counts real 304s", func(t *testing.T) {
		got, missing, err := routeCostRows(step(t, read(t, "priming-meta.json"), raw))
		if err != nil {
			t.Fatal(err)
		}
		var want []routeCostRoute
		if err := readJSONFile(filepath.Join(fixture, "expected-priming.json"), &want); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got.Routes, want) {
			t.Fatalf("priming-window rows = %+v\nwant %+v", got.Routes, want)
		}
		notModified := 0
		for _, row := range want {
			notModified += row.NotModified
		}
		if notModified == 0 {
			t.Fatal("the fixture's priming window holds no captured 304")
		}
		for _, name := range missing {
			if !strings.HasPrefix(name, "GET ") {
				t.Errorf("the priming window misses %s, which priming reads", name)
			}
		}
	})

	t.Run("window boundaries quoted user agents and every status", func(t *testing.T) {
		var log strings.Builder
		line := func(route, agent string, ended time.Time, ms, status int) {
			fmt.Fprintf(&log, "time=%s level=INFO msg=%q method=GET route=%s path=/synthetic user_agent=%q status=%d elapsed_ms=%d bytes=0\n",
				ended.Format(time.RFC3339Nano), accesslog.Message, route, agent, status, ms)
		}
		for _, name := range routeCostRoutes {
			method, route, _ := strings.Cut(name, " ")
			agent := `Mozilla/5.0 (X11; Linux x86_64) elapsed_ms=1 status=200`
			switch {
			case method == conditionalMethod:
				agent = conditionalAgent
				line(route, conditionalUnvalidatedAgent, m.WindowStart.Add(time.Millisecond), 1, 200)
				line(route, conditionalUnvalidatedAgent, m.WindowStart, 1, 200)
			case strings.HasSuffix(route, "?to="):
				route, agent = strings.TrimSuffix(route, "?to="), routeCostReferencesTo
			}
			for ms := 1; ms <= 21; ms++ {
				status := map[int]int{20: 304, 21: 499}[ms]
				if status == 0 {
					status = 200
				}
				line(route, agent, m.WindowStart.Add(time.Duration(ms)*time.Millisecond), ms, status)
			}
			line(route, agent, m.WindowEnd.Add(time.Second), 1001, 499)
			line(route, agent, m.WindowStart.Add(time.Millisecond), 2, 200)
			line(route, agent, m.WindowEnd.Add(time.Millisecond), 1, 200)
		}
		got, err := routeCost(step(t, meta, []byte(log.String())))
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range got.Routes {
			want := routeCostRoute{Route: row.Route, Count: 22, NotModified: 1, OtherNon2xx: 2, P95MS: 20, EndedAfterWindow: 1,
				OutsideWindow: 2, Statuses: map[string]int{"200": 19, "304": 1, "499": 2}}
			if strings.HasPrefix(row.Route, conditionalMethod) {
				want.Unvalidated = &routeCostUnvalidated{InWindow: 1, OutsideWindow: 1}
			}
			if !reflect.DeepEqual(row, want) {
				t.Errorf("%s = %+v, want %+v", row.Route, row, want)
			}
		}
	})

	t.Run("references-from excluded", func(t *testing.T) {
		before, err := routeCost(fixture)
		if err != nil {
			t.Fatal(err)
		}
		from := fmt.Sprintf("time=%s level=INFO msg=%q method=GET route=/api/v1/references path=/api/v1/references user_agent=%q status=503 elapsed_ms=3600000 bytes=0\n",
			m.WindowStart.Add(time.Hour).Format(time.RFC3339Nano), accesslog.Message, routeCostReferencesFrom)
		got, err := routeCost(step(t, meta, appended(strings.Repeat(from, 32))))
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, before) {
			t.Fatalf("references-from lines changed the report: %+v versus %+v", got, before)
		}
	})

	t.Run("command writes the report", func(t *testing.T) {
		out := filepath.Join(t.TempDir(), "report.json")
		if err := runRouteCost([]string{"--step", fixture, "--out", out}); err != nil {
			t.Fatal(err)
		}
		var report routeCostReport
		if err := readJSONFile(out, &report); err != nil || len(report.Routes) != len(routeCostRoutes) {
			t.Fatalf("report has %d rows, error %v", len(report.Routes), err)
		}
	})

	t.Run("missing required route", func(t *testing.T) {
		_, err := routeCost(step(t, meta, read(t, "missing-route.log")))
		if err == nil || !strings.Contains(err.Error(), "GET /api/v1/search (") || !strings.Contains(err.Error(), "not a pass") {
			t.Fatalf("a log with no search line: %v", err)
		}
	})

	t.Run("missing warm conditional reads", func(t *testing.T) {
		var kept strings.Builder
		for _, l := range strings.SplitAfter(string(raw), "\n") {
			if !strings.Contains(l, " user_agent="+conditionalAgent+" ") {
				kept.WriteString(l)
			}
		}
		_, err := routeCost(step(t, meta, []byte(kept.String())))
		for _, name := range routeCostRoutes {
			if !strings.HasPrefix(name, conditionalMethod+" ") {
				continue
			}
			if err == nil || !strings.Contains(err.Error(), name+" (") {
				t.Errorf("a log with no validated GET-IF line: %v, want it to name %s", err, name)
			}
		}
	})

	inbox := ""
	references := ""
	for _, l := range strings.SplitAfter(string(raw), "\n") {
		if inbox == "" && strings.Contains(l, " route=/api/v1/inbox ") {
			inbox = l
		}
		if references == "" && strings.Contains(l, routeCostReferencesTo) {
			references = l
		}
	}
	if inbox == "" || references == "" {
		t.Fatal("the capture has no Inbox or references-to line")
	}
	for _, tc := range []struct {
		name string
		edit func(string) string
	}{
		{"repeated spaces", func(line string) string {
			return strings.Replace(line, " level=", "  level=", 1)
		}},
		{"tab after quoted message", func(line string) string {
			return strings.Replace(line, `msg="dispatch: request" `, "msg=\"dispatch: request\"\t", 1)
		}},
		{"tab after bare method", func(line string) string {
			return strings.Replace(line, "method=GET ", "method=GET\t", 1)
		}},
		{"level before time", func(line string) string {
			return "level=INFO " + strings.Replace(line, " level=INFO", "", 1)
		}},
		{"message after attributes", func(line string) string {
			return strings.TrimSuffix(strings.Replace(line, ` msg="dispatch: request"`, "", 1), "\n") + " msg=\"dispatch: request\"\n"
		}},
		{"Unicode whitespace tail", func(line string) string {
			return strings.TrimSuffix(line, "\n") + " \u00a0\n"
		}},
		{"carriage return inside validator bare value", func(line string) string {
			return strings.TrimSuffix(line, "\n") + " extra=1\rextra=2\n"
		}},
		{"CRLF line endings", func(line string) string {
			return strings.TrimSuffix(line, "\n") + "\r\n"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var changed strings.Builder
			for line := range strings.SplitAfterSeq(string(raw), "\n") {
				if line == "" {
					continue
				}
				edited := tc.edit(line)
				if edited == line {
					t.Fatalf("the compatibility edit left a captured line unchanged: %s", line)
				}
				changed.WriteString(edited)
			}
			got, err := routeCost(step(t, meta, []byte(changed.String())))
			if err != nil {
				t.Fatal(err)
			}
			var want []routeCostRoute
			if err := readJSONFile(filepath.Join(fixture, "expected.json"), &want); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got.Routes, want) {
				t.Fatalf("compatible text changed the measured rows: %+v\nwant %+v", got.Routes, want)
			}
		})
	}
	unmeasured := strings.Replace(inbox, "/api/v1/inbox", "/api/v1/whoami", 1)
	from := strings.Replace(references, routeCostReferencesTo, routeCostReferencesFrom, 1)
	for _, tc := range []struct {
		name, line string
	}{
		{"unmeasured duplicate", strings.TrimSuffix(unmeasured, "\n") + " status=503\n"},
		{"unmeasured malformed quoted value", strings.TrimSuffix(unmeasured, "\n") + " extra=\"unfinished\n"},
		{"unmeasured malformed value before attributes", strings.Replace(unmeasured, " method=", ` extra="bad\q" method=`, 1)},
		{"unmeasured missing value", strings.TrimSuffix(unmeasured, "\n") + " extra=\n"},
		{"unmeasured stray word", strings.TrimSuffix(unmeasured, "\n") + " stray\n"},
		{"last duplicate route is unmeasured", strings.TrimSuffix(inbox, "\n") + " route=/api/v1/whoami\n"},
		{"last duplicate method is unmeasured", strings.TrimSuffix(inbox, "\n") + " method=POST\n"},
		{"last duplicate message is not an access line", strings.TrimSuffix(inbox, "\n") + " msg=other\n"},
		{"references-from duplicate", strings.TrimSuffix(from, "\n") + " status=503\n"},
		{"references-from malformed value before direction", strings.Replace(from, " user_agent=", ` extra="bad\q" user_agent=`, 1)},
		{"last duplicate direction is references-from", strings.TrimSuffix(references, "\n") + fmt.Sprintf(" user_agent=%q\n", routeCostReferencesFrom)},
		{"unterminated message retains newline", strings.Replace(inbox[:strings.Index(inbox, " method=")], `msg="dispatch: request"`, `msg="dispatch: request`, 1) + "\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := routeCost(step(t, meta, appended(tc.line)))
			if err != nil {
				t.Fatal(err)
			}
			var want []routeCostRoute
			if err := readJSONFile(filepath.Join(fixture, "expected.json"), &want); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got.Routes, want) {
				t.Fatalf("an excluded line changed the measured rows: %+v\nwant %+v", got.Routes, want)
			}
		})
	}
	for _, tc := range []struct {
		name, line, want string
	}{
		{"cut mid-line", string(read(t, "cut-mid-line.log")), "cut mid-line"},
		{"cut with newline", string(read(t, "cut-mid-line.log")) + "\n", "elapsed_ms"},
		{"unparseable elapsed", strings.Replace(inbox, "elapsed_ms=", "elapsed_ms=bad", 1), "elapsed_ms"},
		{"unparseable time", "time=not-a-time " + inbox[strings.IndexByte(inbox, ' ')+1:], "time"},
		{"unparseable status", strings.Replace(inbox, "status=", "status=bad", 1), "status"},
		{"broken quoted user agent", strings.Replace(inbox, "user_agent=Go-http-client/1.1 ", `user_agent="unfinished `, 1), "user_agent"},
		{"untagged references", strings.Replace(references, `"`+routeCostReferencesTo+`"`, "Go-http-client/1.1", 1), "direction"},
		{"duplicate measured status", strings.TrimSuffix(inbox, "\n") + " status=503\n", "duplicate"},
		{"last duplicate route is measured", strings.TrimSuffix(unmeasured, "\n") + " route=/api/v1/inbox\n", "duplicate"},
		{"last duplicate method is measured", strings.TrimSuffix(strings.Replace(inbox, "method=GET", "method=POST", 1), "\n") + " method=GET\n", "duplicate"},
		{"last duplicate message is an access line", strings.TrimSuffix(strings.Replace(inbox, accesslog.Message, "other", 1), "\n") + fmt.Sprintf(" msg=%q\n", accesslog.Message), "duplicate"},
		{"last duplicate direction is references-to", strings.TrimSuffix(from, "\n") + fmt.Sprintf(" user_agent=%q\n", routeCostReferencesTo), "duplicate"},
		{"missing measured value", strings.TrimSuffix(inbox, "\n") + " extra=\n", "extra"},
		{"missing measured value before attributes", strings.Replace(inbox, " method=", " extra= method=", 1), "extra"},
		{"measured malformed value before attributes", strings.Replace(inbox, " method=", ` extra="bad\q" method=`, 1), "extra"},
		{"quoted message runs into next field", strings.Replace(inbox, `msg="dispatch: request" `, `msg="dispatch: request"`, 1), "msg"},
		{"measured stray word", strings.TrimSuffix(inbox, "\n") + " stray\n", "logfmt"},
		{"missing measured bytes", inbox[:strings.Index(inbox, " bytes=")] + "\n", "bytes"},
		{"Unicode whitespace before duplicate field", strings.TrimSuffix(inbox, "\n") + " extra=1 \u00a0extra=2\n", "duplicate"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := routeCost(step(t, meta, appended(tc.line)))
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "line") {
				t.Fatalf("want a refusal naming %s and the line, got %v", tc.want, err)
			}
		})
	}
	for _, tc := range []struct {
		name string
		meta []byte
		log  bool
		want string
	}{
		{"missing meta.json", nil, true, "meta.json"},
		{"invalid window", []byte(`{}`), true, "window"},
		{"missing dispatch.log", meta, false, "dispatch.log"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.meta != nil {
				if err := os.WriteFile(filepath.Join(dir, "meta.json"), tc.meta, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.log {
				if err := os.WriteFile(filepath.Join(dir, "dispatch.log"), raw, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := routeCost(dir); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want a refusal naming %s, got %v", tc.want, err)
			}
		})
	}

	t.Run("driver tags references in existing user agent", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			want := "Go-http-client/1.1"
			if req.URL.Path == "/api/v1/references" {
				if req.URL.Query().Has("to") {
					want = routeCostReferencesTo
				} else if req.URL.Query().Has("from") {
					want = routeCostReferencesFrom
				}
			}
			if req.UserAgent() != want {
				t.Errorf("%s user agent = %q, want %q", req.URL, req.UserAgent(), want)
			}
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()
		client := newAPI(srv.URL, "synthetic-token", 1)
		defer client.client.CloseIdleConnections()
		for _, path := range []string{"/api/v1/references?to=dispatch%3A%2F%2FLGA-1", "/api/v1/references?from=dispatch%3A%2F%2FLGA-1", "/api/v1/search?q=outbox", "/api/v1/references/questions?to=x"} {
			if result := client.call(context.Background(), http.MethodGet, path, who{}, nil); !result.ok() {
				t.Fatalf("%s: %+v", path, result)
			}
		}
	})
}
