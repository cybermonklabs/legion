package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/logtest"
)

func TestRouteCostReportsRequiredRoutes(t *testing.T) {
	meta := []byte(`{"step":"measured","window_start":"2026-12-05T20:40:15.949214842Z","window_end":"2026-12-05T20:43:15.949214842Z","dispatch_commit":"d679cfeb6efb6d31582c7a8b5ec4502cc63be8fd"}`)
	var m metaFile
	if err := json.Unmarshal(meta, &m); err != nil {
		t.Fatal(err)
	}
	primed := metaFile{Step: m.Step, WindowStart: m.WindowStart.Add(-time.Minute), WindowEnd: m.WindowStart.Add(-30 * time.Second)}
	primingMeta, err := json.Marshal(primed)
	if err != nil {
		t.Fatal(err)
	}
	step := func(t *testing.T, metaJSON []byte, log string) string {
		t.Helper()
		dir := t.TempDir()
		for name, data := range map[string][]byte{"meta.json": metaJSON, "dispatch.log": []byte(log)} {
			if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	line := func(form, route, agent string, ended time.Time, ms, status int) string {
		at := ended.UTC().Format(time.RFC3339Nano)
		if form == "JSON" {
			return fmt.Sprintf(`{"time":%q,"severity":"INFO","message":%q,"method":"GET","route":%q,"path":"/synthetic","user_agent":%q,"status":%d,"elapsed_ms":%d,"bytes":0}`+"\n",
				at, accesslog.Message, route, agent, status, ms)
		}
		if strings.ContainsAny(agent, " =") {
			agent = strconv.Quote(agent)
		}
		return fmt.Sprintf("time=%s level=INFO msg=%q method=GET route=%s path=/synthetic user_agent=%s status=%d elapsed_ms=%d bytes=0\n",
			at, accesslog.Message, route, agent, status, ms)
	}
	stepLog := func(form string) string {
		var log strings.Builder
		for _, name := range routeCostRoutes {
			method, route, _ := strings.Cut(name, " ")
			agent := `Mozilla/5.0 (X11; Linux x86_64) elapsed_ms=1 status=200`
			switch {
			case method == conditionalMethod:
				agent = conditionalAgent
				log.WriteString(line(form, route, conditionalUnvalidatedAgent, primed.WindowStart.Add(time.Millisecond), 1, 200))
				log.WriteString(line(form, route, agent, primed.WindowStart.Add(3*time.Millisecond), 2, 304))
				log.WriteString(line(form, route, conditionalUnvalidatedAgent, m.WindowStart.Add(time.Millisecond), 1, 200))
				log.WriteString(line(form, route, conditionalUnvalidatedAgent, m.WindowStart, 1, 200))
			case strings.HasSuffix(route, "?to="):
				route, agent = strings.TrimSuffix(route, "?to="), routeCostReferencesTo
				log.WriteString(line(form, route, routeCostReferencesFrom, m.WindowStart.Add(time.Second), 900, 200))
			}
			for ms := 1; ms <= 21; ms++ {
				status := map[int]int{20: 304, 21: 499}[ms]
				if status == 0 {
					status = 200
				}
				log.WriteString(line(form, route, agent, m.WindowStart.Add(time.Duration(ms)*time.Millisecond), ms, status))
			}
			log.WriteString(line(form, route, agent, m.WindowEnd.Add(time.Second), 1001, 499))
			log.WriteString(line(form, route, agent, m.WindowStart.Add(time.Millisecond), 2, 200))
			log.WriteString(line(form, route, agent, m.WindowEnd.Add(time.Millisecond), 1, 200))
		}
		return log.String()
	}
	raw := stepLog("text")
	before, err := routeCost(step(t, meta, raw))
	if err != nil {
		t.Fatal(err)
	}

	t.Run("a step of the conditional mix, logged by Dispatch's own handler, makes each row", func(t *testing.T) {
		mix, err := loadRouteMix("routes-conditional.txt")
		if err != nil {
			t.Fatal(err)
		}
		serve := func(logged *logtest.Buffer) *httptest.Server {
			logger := slog.New(slog.NewTextHandler(logged, nil))
			mux := http.NewServeMux()
			served := map[string]bool{}
			for _, rt := range mix.Routes {
				pattern := routeTemplatePath(rt.Template)
				if served[pattern] {
					continue
				}
				served[pattern] = true
				mux.Handle("GET "+pattern, accesslog.HandlerOn(pattern, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("ETag", `"same"`)
					if r.Header.Get("If-None-Match") == `"same"` {
						w.WriteHeader(http.StatusNotModified)
						return
					}
					_, _ = io.WriteString(w, `{"items":[],"total":201}`)
				}), nil, logger, nil))
			}
			srv := httptest.NewServer(mux)
			t.Cleanup(srv.Close)
			return srv
		}
		issue := seedIssue{Key: "LGA-1", Project: "LGA", ArtifactID: "artifact-1"}
		if err := mix.readLaterPages(t.Context(), newAPI(serve(new(logtest.Buffer)).URL, "fixture-token", 1), []seedIssue{issue}); err != nil {
			t.Fatal(err)
		}
		want := map[string]routeCostRoute{}
		const reads = 2
		for _, rt := range mix.Routes {
			_, name, _ := strings.Cut(rt.Name, " ")
			name, query, _ := strings.Cut(name, "?")
			if strings.HasPrefix(query, "to=") {
				name += "?to="
			}
			if rt.Conditional {
				want[name] = routeCostRoute{Route: name, Count: 1, NotModified: 1, Statuses: map[string]int{"304": 1}, Unvalidated: &routeCostUnvalidated{InWindow: 1}}
				continue
			}
			row := want[name]
			want[name] = routeCostRoute{Route: name, Count: row.Count + reads, Statuses: map[string]int{"200": row.Count + reads}}
		}
		var logged logtest.Buffer
		srv := serve(&logged)
		a := newAPI(srv.URL, "fixture-token", 1)
		defer a.client.CloseIdleConnections()
		window := metaFile{Step: "measured", WindowStart: time.Now().Add(-time.Second)}
		for _, rt := range mix.Routes {
			for range reads {
				if res := rt.call(t.Context(), a, rt.render(issue, issue.Project, nil, ""), who{}, ""); res.err != nil {
					t.Fatal(res.err)
				}
			}
		}
		srv.Close()
		window.WindowEnd = time.Now()
		metaJSON, err := json.Marshal(window)
		if err != nil {
			t.Fatal(err)
		}
		got, err := routeCost(step(t, metaJSON, logged.String()))
		if err != nil {
			t.Fatalf("%v in\n%s", err, logged.String())
		}
		if len(got.Routes) != len(routeCostRoutes) {
			t.Errorf("the report has %d rows, want %d", len(got.Routes), len(routeCostRoutes))
		}
		for _, row := range got.Routes {
			row.P95MS = 0
			if !reflect.DeepEqual(row, want[row.Route]) {
				t.Errorf("%s = %+v, want %+v", row.Route, row, want[row.Route])
			}
		}
	})

	for _, form := range []string{"text", "JSON"} {
		t.Run("window boundaries quoted user agents and every status, "+form, func(t *testing.T) {
			got, err := routeCost(step(t, meta, stepLog(form)))
			if err != nil {
				t.Fatal(err)
			}
			if len(got.Routes) != len(routeCostRoutes) || len(got.NotRead) != 0 {
				t.Fatalf("the report has %d rows and names %v as not read, want %d rows alone", len(got.Routes), got.NotRead, len(routeCostRoutes))
			}
			for _, row := range got.Routes {
				want := routeCostRoute{Route: row.Route, Count: 22, NotModified: 1, OtherNon2xx: 2, P95MS: 20, EndedAfterWindow: 1,
					OutsideWindow: 2, Statuses: map[string]int{"200": 19, "304": 1, "499": 2}}
				if strings.HasPrefix(row.Route, conditionalMethod) {
					want.OutsideWindow = 3
					want.Unvalidated = &routeCostUnvalidated{InWindow: 1, OutsideWindow: 2}
				}
				if !reflect.DeepEqual(row, want) {
					t.Errorf("%s = %+v, want %+v", row.Route, row, want)
				}
			}
		})
	}

	t.Run("sequenced tags preserve the measurements", func(t *testing.T) {
		tagged := strings.NewReplacer(
			`user_agent="`+routeCostReferencesTo+`"`, `user_agent="loadgen/1 measured 1 loadgen-route-cost/references-to"`,
			`user_agent="`+routeCostReferencesFrom+`"`, `user_agent="loadgen/1 measured 2 loadgen-route-cost/references-from"`,
			"user_agent="+conditionalAgent+" ", `user_agent="loadgen/1 measured 3 dispatch-loadgen-conditional" `,
			"user_agent="+conditionalUnvalidatedAgent+" ", `user_agent="loadgen/1 measured 4 dispatch-loadgen-conditional-unvalidated" `,
		).Replace(raw)
		if strings.Count(tagged, "loadgen/1 measured ") != strings.Count(raw, "loadgen-") {
			t.Fatal("a user-agent tag of the log was not sequenced")
		}
		got, err := routeCost(step(t, meta, tagged))
		if err != nil || !reflect.DeepEqual(got, before) {
			t.Fatalf("sequenced report %+v, error %v, want %+v", got, err, before)
		}
	})

	t.Run("the priming window counts its 304s", func(t *testing.T) {
		got, missing, err := routeCostRows(step(t, primingMeta, raw))
		if err != nil {
			t.Fatal(err)
		}
		var want []routeCostRoute
		for _, name := range routeCostRoutes {
			if strings.HasPrefix(name, conditionalMethod+" ") {
				want = append(want, routeCostRoute{Route: name, Count: 1, NotModified: 1, P95MS: 2, OutsideWindow: 24,
					Statuses: map[string]int{"304": 1}, Unvalidated: &routeCostUnvalidated{InWindow: 1, OutsideWindow: 2}})
			}
		}
		if len(want) == 0 || !reflect.DeepEqual(got.Routes, want) {
			t.Fatalf("priming-window rows = %+v\nwant %+v", got.Routes, want)
		}
		for _, name := range missing {
			if !strings.HasPrefix(name, "GET ") {
				t.Errorf("the priming window misses %s, which priming reads", name)
			}
		}
	})

	t.Run("references-from excluded", func(t *testing.T) {
		from := line("text", "/api/v2/references", routeCostReferencesFrom, m.WindowStart.Add(time.Hour), 3600000, 503)
		got, err := routeCost(step(t, meta, raw+strings.Repeat(from, 32)))
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, before) {
			t.Fatalf("references-from lines changed the report: %+v versus %+v", got, before)
		}
	})

	t.Run("a route the report does not read is counted by its name", func(t *testing.T) {
		at := m.WindowStart.Add(time.Second)
		old := line("text", "/api/v1/inbox", "curl/8", at, 1, 200) + line("text", "unmatched", "curl/8", at, 1, 404) + line("JSON", "unmatched", "curl/8", at, 1, 404)
		want := map[string]int{"GET /api/v1/inbox": 1, "GET unmatched": 2}
		got, err := routeCost(step(t, meta, raw+old))
		if err != nil {
			t.Fatal(err)
		}
		if !maps.Equal(got.NotRead, want) || !reflect.DeepEqual(got.Routes, before.Routes) {
			t.Errorf("the report names %v as not read, want %v beside the rows as they were: %+v", got.NotRead, want, got.Routes)
		}
		if _, err := routeCost(step(t, meta, old)); err == nil || !strings.Contains(err.Error(), "GET /api/v1/inbox 1, GET unmatched 2") {
			t.Errorf("a log of other routes alone gave %v, want a refusal that names them with their counts", err)
		}
	})

	t.Run("the preflight's reads leave the report as it was", func(t *testing.T) {
		mix, err := parseRouteMix("test", `1 cli agent GET /api/v2/references?to={key_ref}
1 browser person GET /api/v2/issues/{key}/events
1 browser person GET-IF /api/v2/issues/{key}/events
1 browser person GET-IF /api/v2/issues/{key}/comments`)
		if err != nil {
			t.Fatal(err)
		}
		var logged logtest.Buffer
		logger := slog.New(slog.NewTextHandler(&logged, nil))
		mux := http.NewServeMux()
		for _, pattern := range []string{"/api/v2/references", "/api/v2/issues/{key}/events", "/api/v2/issues/{key}/comments"} {
			mux.Handle("GET "+pattern, accesslog.HandlerOn(pattern, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, `{}`)
			}), nil, logger, nil))
		}
		srv := httptest.NewServer(mux)
		defer srv.Close()
		a := newAPI(srv.URL, "fixture-token", 1)
		defer a.client.CloseIdleConnections()
		sf := seedFile{Projects: []string{"LGA"}, Issues: []seedIssue{{Key: "LGA-1", Project: "LGA"}}}
		if err := preflightRoutes(t.Context(), a, mix, sf, []string{"seed-reader"}, "reported", 1, io.Discard); err != nil {
			t.Fatal(err)
		}
		srv.Close()
		if lines := strings.Count(logged.String(), accesslog.Message); lines != len(mix.Routes) {
			t.Fatalf("the preflight logged %d requests, want %d:\n%s", lines, len(mix.Routes), logged.String())
		}
		got, err := routeCost(step(t, meta, raw+logged.String()))
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, before) {
			t.Fatalf("preflight lines changed the report: %+v, want %+v", got, before)
		}
	})

	t.Run("command writes the report", func(t *testing.T) {
		out := filepath.Join(t.TempDir(), "report.json")
		var stdout, stderr bytes.Buffer
		if code, _ := runLoadgen([]string{"route-cost", "--step", step(t, meta, raw), "--out", out}, &stdout, &stderr); code != 0 || stderr.Len() != 0 {
			t.Fatalf("route-cost exit %d, stderr %q", code, &stderr)
		}
		var report routeCostReport
		if err := readJSONFile(out, &report); err != nil || len(report.Routes) != len(routeCostRoutes) {
			t.Fatalf("report has %d rows, error %v", len(report.Routes), err)
		}
	})

	without := func(cut string) string {
		var kept strings.Builder
		for l := range strings.Lines(raw) {
			if !strings.Contains(l, cut) {
				kept.WriteString(l)
			}
		}
		return kept.String()
	}
	t.Run("missing required route", func(t *testing.T) {
		_, err := routeCost(step(t, meta, without(" route=/api/v2/search-results ")))
		if err == nil || !strings.Contains(err.Error(), "GET /api/v2/search-results (") || !strings.Contains(err.Error(), "not a pass") {
			t.Fatalf("a log with no search line: %v", err)
		}
	})

	t.Run("missing warm conditional reads", func(t *testing.T) {
		_, err := routeCost(step(t, meta, without(" user_agent="+conditionalAgent+" ")))
		for _, name := range routeCostRoutes {
			if !strings.HasPrefix(name, conditionalMethod+" ") {
				continue
			}
			if err == nil || !strings.Contains(err.Error(), name+" (") {
				t.Errorf("a log with no validated GET-IF line: %v, want it to name %s", err, name)
			}
		}
	})

	cloudInbox := line("JSON", "/api/v2/me/inbox", "curl/8.14.1", m.WindowStart.Add(time.Second), 1, 200)
	frontLost := func(line string) string { return line[strings.Index(line, "INFO")+2:] }
	t.Run("lines that only mention the request line are passed over", func(t *testing.T) {
		longer := strings.Replace(cloudInbox, `dispatch: request"`, `dispatch: request authenticated with a previous shared agent token"`, 1)
		mention := strings.Replace(cloudInbox, `"message":"dispatch: request"`, `"message":"dispatch: note","detail":"\"message\":\"dispatch: request\""`, 1)
		got, err := routeCost(step(t, meta, raw+longer+frontLost(longer)+mention))
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, before) {
			t.Fatalf("lines that are no request line changed the report: %+v, want %+v", got, before)
		}
	})

	inbox := line("text", "/api/v2/me/inbox", "Go-http-client/1.1", m.WindowStart.Add(time.Second), 1, 200)
	references := line("text", "/api/v2/references", routeCostReferencesTo, m.WindowStart.Add(time.Second), 1, 200)
	cut, _, _ := strings.Cut(inbox, "elapsed_ms=")
	cut += "elapsed_ms="
	for _, tc := range []struct {
		name, line, want string
	}{
		{"cut mid-line", cut, "cut mid-line"},
		{"cut with newline", cut + "\n", "elapsed_ms"},
		{"cut Cloud line", cloudInbox[:len(cloudInbox)-20] + "\n", "JSON object"},
		{"Cloud line that lost its front", frontLost(cloudInbox), "lost its front"},
		{"Cloud line behind a partial Cloud line", `{"time":"2026-12-03T08:00:01Z","severity":"ERROR","message":"dispatch: stream wri` + cloudInbox, "JSON object"},
		{"Cloud line behind another writer's partial line", "gc 52 @0.554s 28%: 0.18" + cloudInbox, "lost its front"},
		{"unparseable elapsed", strings.Replace(inbox, "elapsed_ms=", "elapsed_ms=bad", 1), "elapsed_ms"},
		{"unparseable time", "time=not-a-time " + inbox[strings.IndexByte(inbox, ' ')+1:], "time"},
		{"unparseable status", strings.Replace(inbox, "status=", "status=bad", 1), "status"},
		{"broken quoted user agent", strings.Replace(inbox, "user_agent=Go-http-client/1.1 ", `user_agent="unfinished `, 1), "user_agent"},
		{"untagged references", strings.Replace(references, `"`+routeCostReferencesTo+`"`, "Go-http-client/1.1", 1), "direction"},
		{"sequenced references without direction", strings.Replace(references, `"`+routeCostReferencesTo+`"`, `"loadgen/1 measured 7"`, 1), "direction"},
		{"sequenced references unknown tag", strings.Replace(references, `"`+routeCostReferencesTo+`"`, `"loadgen/1 measured 7 unknown-tag"`, 1), "direction"},
		{"untagged scheduled references outside the window", fmt.Sprintf("time=%s%s", m.WindowStart.Add(-time.Second).Format(time.RFC3339Nano), strings.Replace(references[strings.IndexByte(references, ' '):], `"`+routeCostReferencesTo+`"`, `"loadgen/1 measured 7"`, 1)), "direction"},
		{"different preflight version", strings.Replace(references, `"`+routeCostReferencesTo+`"`, `"loadgen-preflight/10"`, 1), "direction"},
		{"preflight with an extra tag", strings.Replace(references, `"`+routeCostReferencesTo+`"`, `"loadgen-preflight/1 extra"`, 1), "direction"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := routeCost(step(t, meta, raw+tc.line))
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
				if err := os.WriteFile(filepath.Join(dir, "dispatch.log"), []byte(raw), 0o600); err != nil {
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
			if req.URL.Path == "/api/v2/references" {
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
		for _, path := range []string{"/api/v2/references?to=dispatch%3A%2F%2FLGA-1", "/api/v2/references?from=dispatch%3A%2F%2FLGA-1", "/api/v2/search-results?q=outbox", "/api/v2/asks?to=x"} {
			if result := client.call(context.Background(), http.MethodGet, path, who{}, nil); !result.ok() {
				t.Fatalf("%s: %+v", path, result)
			}
		}
	})
}

func TestRouteCostCommandFlags(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		args []string
		want string
		code int
	}{
		{"unknown flag", []string{"-not-a-route-cost-flag"}, "flag provided but not defined", 2},
		{"missing flag value", []string{"-step"}, "flag needs an argument: -step", 2},
		{"missing step", nil, "-step is required", 1},
		{"positional argument", []string{"-step", filepath.Join("testdata", "route-cost"), "unexpected"}, "unexpected argument", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "report.json")
			args := append([]string{"route-cost", "-out", out}, tc.args...)
			var stdout, stderr bytes.Buffer
			code, fs := runLoadgen(args, &stdout, &stderr)
			if code != tc.code || fs != nil || stdout.Len() != 0 || !strings.Contains(stderr.String(), tc.want) {
				t.Fatalf("exit %d, flag set present: %t, stdout %q, stderr %q; want exit %d naming %s", code, fs != nil, &stdout, &stderr, tc.code, tc.want)
			}
			if _, err := os.Stat(out); !os.IsNotExist(err) {
				t.Fatalf("invalid route-cost flags wrote a report: %v", err)
			}
		})
	}
}

func TestStepNameBoundaryKeepsTagsAndWindowJoins(t *testing.T) {
	t.Parallel()
	const sequence = "18446744073709551615"
	const maxSequence = ^uint64(0)
	name := strings.Repeat("s", 184)
	for _, tc := range []struct {
		name, mix, pattern, tag, classified string
		prime                               bool
	}{
		{"plain", "1 browser person GET /api/v2/me/inbox", "/api/v2/me/inbox", "", "", false},
		{"references to", "1 cli agent GET /api/v2/references?to={key_ref}", "/api/v2/references", "loadgen-route-cost/references-to", "Go-http-client/1.1 loadgen-route-cost/references-to", false},
		{"references from", "1 cli agent GET /api/v2/references?from={key_ref}", "/api/v2/references", "loadgen-route-cost/references-from", "Go-http-client/1.1 loadgen-route-cost/references-from", false},
		{"unvalidated conditional", "1 browser person GET-IF /api/v2/issues/{key}/events", "/api/v2/issues/{key}/events", "dispatch-loadgen-conditional-unvalidated", "dispatch-loadgen-conditional-unvalidated", false},
		{"validated conditional", "1 browser person GET-IF /api/v2/issues/{key}/events", "/api/v2/issues/{key}/events", "dispatch-loadgen-conditional", "dispatch-loadgen-conditional", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mix, err := parseRouteMix("test", tc.mix)
			if err != nil {
				t.Fatal(err)
			}
			rt := &mix.Routes[0]
			var logged logtest.Buffer
			logger := slog.New(slog.NewTextHandler(&logged, nil))
			srv := httptest.NewServer(accesslog.HandlerOn(tc.pattern, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("ETag", `"boundary"`)
				if r.Header.Get("If-None-Match") == `"boundary"` {
					w.WriteHeader(http.StatusNotModified)
					return
				}
				_, _ = io.WriteString(w, `{}`)
			}), nil, logger, nil))
			defer srv.Close()
			a := newAPI(srv.URL, "fixture-token", 1)
			defer a.client.CloseIdleConnections()
			path := strings.NewReplacer("{key}", "LGA-1", "{key_ref}", "dispatch%3A%2F%2FLGA-1").Replace(rt.Template)
			if tc.prime {
				if res := rt.call(t.Context(), a, path, who{}, ""); !res.ok() {
					t.Fatalf("priming: %+v", res)
				}
			}
			if res := rt.call(t.Context(), a, path, who{}, "loadgen/1 "+name+" "+sequence); res.err != nil ||
				(tc.prime && res.status != http.StatusNotModified) || (!tc.prime && res.status != http.StatusOK) {
				t.Fatalf("scheduled read: %+v", res)
			}
			srv.Close()
			lines := strings.Split(strings.TrimSpace(logged.String()), "\n")
			agent := openDocsParseLogfmt(lines[len(lines)-1])["user_agent"]
			step, seq, tag, ok := requestAgentParts(agent)
			if !ok || step != name || seq != maxSequence || tag != tc.tag || accesslog.ClipShown(agent) != agent {
				t.Fatalf("logged user agent = %q; parsed step %q sequence %d tag %q valid %t", agent, step, seq, tag, ok)
			}
			if tc.tag != "" && routeCostAgent(agent) != tc.classified {
				t.Errorf("route-cost classification = %q, want %q", routeCostAgent(agent), tc.classified)
			}
			dir := t.TempDir()
			logPath, windowPath, reportPath := filepath.Join(dir, "dispatch.log"), filepath.Join(dir, "window-requests.txt"), filepath.Join(dir, "latency.md")
			for path, data := range map[string]string{logPath: logged.String(), windowPath: sequence + " " + rt.Name + "\n"} {
				if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := serverLatency([]string{"--log", logPath, "--window", windowPath, "--out", reportPath}, io.Discard); err != nil {
				t.Fatal(err)
			}
			report, err := readLatencyReport(reportPath)
			if err != nil {
				t.Fatal(err)
			}
			window := report.Window[rt.Name]
			if report.Step != name || report.Routes["GET "+tc.pattern].Count != 1 || window.Sent != 1 || window.Missing != 0 || window.Matched["GET "+tc.pattern] != 1 {
				t.Fatalf("server-latency lost the request's window join: %+v", report)
			}
		})
	}
}
