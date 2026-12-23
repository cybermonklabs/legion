package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestTheServerLatencyReducerReadsCapturedRequestLines(t *testing.T) {
	question := routeKey{"GET", "/api/v1/references/questions"}
	answers := routeKey{"GET", "/api/v1/agents/{session_id}/answers"}
	from := time.Unix(1000, 0).UTC()
	to := from.Add(time.Minute)
	line := func(at time.Time, key routeKey, status, elapsed, db int) string {
		return fmt.Sprintf(`time=%s level=INFO msg="dispatch: request" method=%s route=%s status=%d elapsed_ms=%d db_ms=%d`,
			at.Format(time.RFC3339Nano), key.method, key.route, status, elapsed, db)
	}

	t.Run("log", func(t *testing.T) {
		valid := line(from, question, 200, 12, 3)
		log := strings.Join([]string{
			line(from.Add(-time.Second), question, 200, 900, 800),
			valid,
			line(from.Add(time.Second), question, 304, 5, 0),
			line(from.Add(2*time.Second), question, 401, 20, 2),
			line(from.Add(3*time.Second), question, 499, 30, 7),
			line(to, question, 503, 1000, 8),
			strings.Replace(line(to, answers, 200, 9, 1), "route="+answers.route, `route="`+answers.route+`"`, 1),
			line(to.Add(time.Second), answers, 200, 800, 700),
			strings.Replace(valid, `msg="dispatch: request"`, `msg="dispatch: request closed by its client"`, 1),
			strings.Replace(valid, " elapsed_ms=12", "", 1),
			valid + ` caller="unterminated`,
		}, "\n")
		got, err := readLatencyLog(strings.NewReader(log), from, to)
		if err != nil {
			t.Fatal(err)
		}
		if got.inWindow != 6 || got.outside != 2 || got.other != 1 {
			t.Errorf("read %d in-window, %d outside, %d unrelated; want 6, 2, 1", got.inWindow, got.outside, got.other)
		}
		if len(got.malformed) != 2 || got.malformed[0].line != 10 || got.malformed[1].line != 11 {
			t.Errorf("malformed lines = %+v, want 10 and 11", got.malformed)
		}
		q := got.routes[question]
		if q == nil {
			t.Fatal("no question-map latency was read")
		}
		if !slices.Equal(q.elapsed, []int64{5, 12, 20, 30, 1000}) || q.dbSum != 20 || q.fiveXX != 1 || q.five03 != 1 || q.slow != 1 ||
			!maps.Equal(q.status, map[int]int{200: 1, 304: 1, 401: 1, 499: 1, 503: 1}) {
			t.Errorf("question-map metrics = %+v, want sorted durations, 20 ms in the database, and one 503 slow response", q)
		}
		if a := got.routes[answers]; a == nil || !slices.Equal(a.elapsed, []int64{9}) || a.dbSum != 1 || a.status[200] != 1 {
			t.Errorf("answers metrics = %+v, want the single quoted route on the window boundary", a)
		}
	})

	t.Run("latency limits", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			p95, p99 int64
			failures int
		}{
			{"both bounds inclusive", 300, 1000, 0},
			{"p95 exceeds its bound", 301, 1000, 1},
			{"p99 exceeds its bound", 300, 1001, 1},
		} {
			t.Run(tc.name, func(t *testing.T) {
				elapsed := append(slices.Repeat([]int64{10}, 94), slices.Repeat([]int64{tc.p95}, 4)...)
				elapsed = append(elapsed, tc.p99, tc.p99)
				row := latencyRow{key: question, judged: true, rl: &routeLatency{elapsed: elapsed}}
				row.judge()
				if len(row.reasons) != tc.failures {
					t.Errorf("p95 %d, p99 %d: reasons %v, want %d", tc.p95, tc.p99, row.reasons, tc.failures)
				}
			})
		}
		for _, n := range []int{1, 2} {
			row := latencyRow{key: question, judged: true, rl: &routeLatency{elapsed: slices.Repeat([]int64{10}, 1000), fiveXX: n}}
			row.judge()
			if len(row.reasons) != n-1 {
				t.Errorf("%d server errors out of 1000: reasons %v, want %d", n, row.reasons, n-1)
			}
		}
	})

	t.Run("schedule limits", func(t *testing.T) {
		for _, tc := range []struct {
			name                                       string
			scheduled, sent, ok, notModified, rejected int
			failures                                   int
		}{
			{"all refused", 100, 100, 0, 0, 100, 1},
			{"all not modified", 100, 100, 0, 100, 0, 2},
			{"one unexpected 304", 100, 100, 99, 1, 0, 1},
			{"exactly 95 percent", 100, 100, 95, 0, 5, 0},
			{"below 95 percent", 100, 100, 94, 0, 6, 1},
			{"one missing request line", 100, 100, 99, 0, 0, 1},
			{"multiple missing request lines", 100, 100, 98, 0, 0, 1},
			{"listed route never scheduled", 0, 0, 10, 0, 0, 1},
			{"listed route has no lines", 100, 100, 0, 0, 0, 1},
		} {
			t.Run(tc.name, func(t *testing.T) {
				row := latencyRow{key: answers, judged: true, sched: &scheduledCounts{lines: 1, scheduled: tc.scheduled, sent: tc.sent},
					rl: &routeLatency{elapsed: slices.Repeat([]int64{9}, tc.ok+tc.notModified+tc.rejected),
						status: map[int]int{200: tc.ok, 304: tc.notModified, 401: tc.rejected}}}
				row.judge()
				if len(row.reasons) != tc.failures {
					t.Errorf("verdict has %d reasons (%v), want %d", len(row.reasons), row.reasons, tc.failures)
				}
			})
		}
	})

	const empty = "browser GET /api/v1/agents/{empty}/answers?max_chars=8000"
	const full = "browser GET /api/v1/agents/{full}/answers?max_chars=8000"
	t.Run("credit", func(t *testing.T) {
		var sum latencySummary
		sum.Requests.Routes = map[string]routeSummary{
			empty: {Scheduled: 20, DroppedInflightCap: 3, Count: 17, Status: map[string]int{"0": 1}},
			full:  {Scheduled: 36, DroppedInflightCap: 3, Count: 33},
		}
		counts, credited, refused := creditMixLines(sum, []routeKey{question, answers})
		want := scheduledCounts{lines: 2, scheduled: 56, dropped: 6, sent: 50, answered: 49}
		if counts[answers] == nil || *counts[answers] != want || *counts[question] != (scheduledCounts{}) || len(credited) != 2 || len(refused) != 0 {
			t.Errorf("answers route = %+v, want %+v; credits %v refusals %v", counts[answers], want, credited, refused)
		}
		const stray = "browser GET /api/v1/references?kind=artifact"
		sum.Requests.Routes[stray] = routeSummary{Scheduled: 10, Count: 10}
		counts, credited, refused = creditMixLines(sum, []routeKey{question, answers})
		if *counts[answers] != want || *counts[question] != (scheduledCounts{}) || len(credited) != 2 || len(refused) != 1 || !strings.Contains(refused[0], stray) {
			t.Errorf("an unmatched mix line must be refused without a credit: %v / %v", credited, refused)
		}
		twin := routeKey{"GET", "/api/v1/agents/{id}/answers"}
		counts, credited, refused = creditMixLines(sum, []routeKey{question, answers, twin})
		if *counts[answers] != (scheduledCounts{}) || *counts[twin] != (scheduledCounts{}) || len(credited) != 0 || len(refused) != 3 {
			t.Errorf("ambiguous mix lines must be refused without a credit: %v / %v", credited, refused)
		}
	})

	t.Run("command", func(t *testing.T) {
		dir := t.TempDir()
		fixture := func(name, contents string) string {
			t.Helper()
			path := filepath.Join(dir, name)
			if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
				t.Fatal(err)
			}
			return path
		}
		good := line(from, question, 200, 12, 3)
		log := fixture("dispatch.log", good+"\n"+line(from, answers, 503, 2500, 10)+"\n")
		listed := fixture("routes.txt", question.String()+"\n")
		args := []string{"--log", log, "--from", from.Format(time.RFC3339Nano), "--routes", listed}
		if err := serverLatency(args, io.Discard, io.Discard); err != nil {
			t.Errorf("an unlisted failing route must not fail the step: %v", err)
		}
		args[1] = fixture("malformed.log", good+"\n"+strings.Replace(good, " elapsed_ms=12", "", 1)+"\n")
		if err := serverLatency(args, io.Discard, io.Discard); err == nil {
			t.Error("the command accepted a malformed request line")
		}
		args[1] = fixture("missing.log", line(from, answers, 200, 9, 1)+"\n")
		if err := serverLatency(args, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), question.String()) {
			t.Errorf("the command must refuse the missing question-map route, got %v", err)
		}
		var sum latencySummary
		const reason = "the fixture generator fell behind"
		sum.SetAside = &setAsideSummary{Why: reason}
		sum.Requests.Routes = map[string]routeSummary{"browser GET /api/v1/references/questions?kind=artifact": {Scheduled: 1, Count: 1}}
		js, err := json.Marshal(sum)
		if err != nil {
			t.Fatal(err)
		}
		args[1] = log
		if err := serverLatency(append(args, "--scheduled", fixture("summary.json", string(js))), io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), reason) {
			t.Errorf("the set-aside step took a verdict: %v", err)
		}
	})
}

func TestServerLatencyJudgesTheRecordedSchedule(t *testing.T) {
	const route = "GET /api/v1/agents/{session_id}/answers"
	for _, tc := range []struct {
		name                        string
		scheduled, sent, served, ok int
		failure                     string
	}{
		{"95 percent passes", 100, 100, 100, 95, ""},
		{"94 percent fails", 100, 100, 100, 94, "94 answered 200 of 100 scheduled"},
		{"missing request line fails", 100, 100, 99, 99, "1 sent request has no request line"},
		{"nothing scheduled fails", 0, 0, 10, 10, "nothing was scheduled for it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			write := func(name, body string) string {
				t.Helper()
				path := filepath.Join(dir, name)
				if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
				return path
			}
			var log strings.Builder
			for i := range tc.served {
				status := 401
				if i < tc.ok {
					status = 200
				}
				fmt.Fprintf(&log, "time=2026-01-01T00:00:00Z level=INFO msg=\"dispatch: request\" method=GET route=/api/v1/agents/{session_id}/answers status=%d elapsed_ms=9 db_ms=1\n", status)
			}
			summary := fmt.Sprintf(`{"requests":{"routes":{"host GET /api/v1/agents/{full}/answers?max_chars=8000":{"scheduled":%d,"count":%d}}}}`, tc.scheduled, tc.sent)
			var output bytes.Buffer
			err := serverLatency([]string{"--routes", write("routes.txt", route+"\n"), "--from", "2026-01-01T00:00:00Z",
				"--log", write("dispatch.log", log.String()), "--scheduled", write("summary.json", summary)}, &output, io.Discard)
			if tc.failure == "" {
				if err != nil {
					t.Errorf("command refused measured schedule: %v", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.failure) {
				t.Errorf("command verdict = %v, want a failure for %q", err, tc.failure)
			}
			cells := latencyCommandCells(t, output.String(), route)
			for col, want := range map[string]int{"count": tc.served, "scheduled": tc.scheduled, "dropped": 0,
				"sent": tc.sent, "answered": tc.sent, "200s": tc.ok, "304s": 0} {
				if got := cells[col]; got != fmt.Sprint(want) {
					t.Errorf("reported %s = %q, want %d", col, got, want)
				}
			}
			if got := cells["verdict"]; tc.failure == "" && got != "pass" ||
				tc.failure != "" && (!strings.HasPrefix(got, "FAIL:") || !strings.Contains(got, tc.failure)) {
				t.Errorf("reported verdict = %q, failure reason = %q", got, tc.failure)
			}
		})
	}
}

func latencyCommandCells(t *testing.T, text, route string) map[string]string {
	t.Helper()
	var header []string
	for line := range strings.SplitSeq(text, "\n") {
		if !strings.HasPrefix(line, "|") {
			continue
		}
		cells := runEvidenceCells(line)
		if header == nil {
			header = cells
			continue
		}
		if cells[0] != route {
			continue
		}
		if len(cells) != len(header) {
			t.Fatalf("route %q has %d cells for %d columns", route, len(cells), len(header))
		}
		row := make(map[string]string, len(header))
		for i, name := range header {
			row[name] = cells[i]
		}
		return row
	}
	t.Fatalf("report omits route %q", route)
	return nil
}
