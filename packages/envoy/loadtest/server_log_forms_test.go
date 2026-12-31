package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func serverLogPath(name string) string { return filepath.Join("testdata", "server-log", name) }

func serverLogText(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func recordAt(t *testing.T, clock string) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339Nano, "2026-12-31T"+clock)
	if err != nil {
		t.Fatal(err)
	}
	return at
}

func readPodLog(t *testing.T, text string) *requestLines {
	t.Helper()
	rl := &requestLines{byFamily: map[routeFamily][]int64{}, calls: callTallies{}, pod: "dispatch-a"}
	if err := rl.read(strings.NewReader(text)); err != nil {
		t.Fatal(err)
	}
	return rl
}

var serverLogForms = map[string]string{"JSON": "records-cloud.txt", "text": "records-text.txt"}

// TestEachReaderOfTheServersOtherLinesReadsBothForms reads the same records of the server's log as
// its handler writes them, one JSON object a line, and as slog's text handler wrote them for an older
// build. Each reader finds its lines in both, with the values that the server gave them.
func TestEachReaderOfTheServersOtherLinesReadsBothForms(t *testing.T) {
	t.Parallel()
	calls := 2
	for _, c := range []struct {
		reader string
		read   func(t *testing.T, path, text string) any
		want   any
	}{
		{"the judge's compaction sweeps", func(t *testing.T, _, text string) any { return readPodLog(t, text).sweeps }, []compactionSweepPass{
			{At: recordAt(t, "12:05:00.25Z"), Candidates: 5, Compacted: 3, RowsDeleted: 40, LeftToQueue: 1, LeftToOwner: 2, Forgotten: 1},
			{At: recordAt(t, "12:06:00.5Z"), Error: `list the documents to compact: relation "document_updates": timeout`},
		}},
		{"the judge's upkeep recounts", func(t *testing.T, _, text string) any { return readPodLog(t, text).recounts }, []upkeepRecountPass{
			{Pod: "dispatch-a", Start: new(recordAt(t, "12:07:00Z")), End: new(recordAt(t, "12:09:30Z"))},
			{Pod: "dispatch-a", End: new(recordAt(t, "12:10:00Z")), Error: "the recount's lock: timeout"},
		}},
		{"the judge's sent batches", func(t *testing.T, _, text string) any {
			batches := readPodLog(t, text).sentBatches
			for i := range batches {
				if batches[i].Started == "" || batches[i].Logged == "" {
					t.Errorf("batch %d has the start %q and the time %q, want both", i, batches[i].Started, batches[i].Logged)
				}
				batches[i].Started, batches[i].Logged = "", ""
			}
			return batches
		}, []outboxSentBatch{{FirstID: 11, LastID: 13, Sent: 3, Published: 3, SentStamped: 3, Stamped: true, MaxCommitToAckMS: 750.5, MaxCommitToAckID: 12,
			Instance: "00000000-0000-4000-8000-0000000000a1"}}},
		{"the closes' calls to GitHub", func(t *testing.T, _, text string) any {
			byKey := map[string]*mixCloseSent{"FIXT-1": {Key: "FIXT-1"}}
			closed := strings.NewReplacer(`"POST"`, `"PATCH"`, "method=POST", "method=PATCH", `"/api/v1/issues"`, `"/api/v1/issues/{key}"`, "route=/api/v1/issues ", "route=/api/v1/issues/{key} ",
				`"path":"/api/v1/issues"`, `"path":"/api/v1/issues/FIXT-1"`, "path=/api/v1/issues ", "path=/api/v1/issues/FIXT-1 ").Replace(text)
			if err := readCloseCalls(strings.NewReader(closed), byKey); err != nil {
				t.Fatal(err)
			}
			return byKey["FIXT-1"].GitHubCalls
		}, &calls},
		{"after-hour", func(_ *testing.T, _, text string) any {
			var passes []afterHourPass
			for line := range strings.Lines(text) {
				if pass, ok := termPassOf(line); ok {
					passes = append(passes, pass)
				}
			}
			return passes
		}, []afterHourPass{{Time: recordAt(t, "11:00:03Z"), Duration: "2.5s", Start: recordAt(t, "11:00:00.5Z"), Projects: "3", Failed: "1", Items: "40", Changes: "7", Swept: "12"}}},
		{"kept-lines", func(_ *testing.T, _, text string) any {
			var kept []string
			for line := range strings.Lines(text) {
				fields, ok := serverLineFields(line)
				if !ok {
					continue
				}
				if named, ok := keptFieldsOf(fields); ok {
					kept = append(kept, strings.Join([]string{named["msg"], named["index"], named["took"], named["id"], named["near_copy_ms"]}, "|"))
				}
			}
			return kept
		}, []string{
			"dispatch: the search indexes are missing; this process builds them in the background now that it is ready||||",
			"dispatch: the background build of the search indexes failed; trying again later||||",
			"dispatch: dropping a search index a swap of definitions replaced or left|search_items_search_old|||",
			"dispatch: dropped a search index a swap of definitions replaced or left|search_items_search_old|1.5s||",
			"dispatch: committed a searchable write|||ACME-1|",
			"dispatch: the keyword index took a write|||ACME-1|",
			"dispatch: search term statistics refreshed||||",
			"dispatch: request||||12",
		}},
		{"prewarm-rate", func(t *testing.T, _, text string) any {
			l, err := readPrewarmLog(strings.NewReader(text), prewarmBlockBytes)
			if err != nil {
				t.Fatal(err)
			}
			for i := range l.sessions {
				l.sessions[i].Line = 0
			}
			return l.sessions
		}, []prewarmSessionRead{
			{Start: recordAt(t, "10:20:00Z"), Time: recordAt(t, "10:20:10Z"), Pass: 1, Session: 0, Scope: "graphs", SequentialBytes: 838860800, SequentialSeconds: 10,
				ReadBytes: 734003200, ReadMs: 9000, GraphsRecorded: 1, GraphsLeft: 3},
			{Start: recordAt(t, "10:19:59.5Z"), Time: recordAt(t, "10:20:20Z"), Pass: 1, Session: 1, Scope: "rerank", SequentialBytes: 209715200, SequentialSeconds: 15.5,
				ProbeBytes: 104857600, ProbeSeconds: 5, ReadBytes: 314572800, ReadMs: 19000, GraphsLeft: 1},
		}},
		{"upkeep-lines", func(t *testing.T, path, _ string) any {
			s, err := summarizeUpkeep([]string{path})
			if err != nil {
				t.Fatal(err)
			}
			for i := range s.CoveragePasses {
				s.CoveragePasses[i].Pod = ""
			}
			return s.CoveragePasses
		}, []coveragePass{{At: recordAt(t, "12:11:00Z"), Repaired: 4}}},
		{"the final metrics", func(t *testing.T, _, text string) any {
			final, unstamped, err := readFinalMetricsLog(strings.NewReader(text))
			if err != nil {
				t.Fatal(err)
			}
			return []any{final.Series, final.Complete, unstamped}
		}, []any{map[string]float64{metricKey(httpDurationMetric+"_count", map[string]string{"code": "2xx", "method": "GET", "route": "/api/v1/issues/{key}"}): 41}, true, int64(4)}},
	} {
		for form, name := range serverLogForms {
			t.Run(c.reader+", "+form, func(t *testing.T) {
				t.Parallel()
				path := serverLogPath(name)
				if got := c.read(t, path, serverLogText(t, path)); !reflect.DeepEqual(got, c.want) {
					t.Errorf("read\n%s\nwant\n%s", shownReading(got), shownReading(c.want))
				}
			})
		}
	}
}

// TestTheRequestLineReadersReadALogOfTheServerItself reads the lines that one Dispatch process wrote
// while it served eight requests, the last of them a document's socket.
func TestTheRequestLineReadersReadALogOfTheServerItself(t *testing.T) {
	t.Parallel()
	path := serverLogPath("server.txt")
	text := serverLogText(t, path)
	from, to := recordAt(t, "19:50:18Z"), recordAt(t, "19:50:21Z")
	type served struct {
		Route                    string
		Status                   int
		ElapsedMs, DBMs, DBCalls int64
		Bytes                    int64
	}
	want := []served{
		{"POST /api/v1/projects", 201, 21, 20, 19, 249},
		{"POST /api/v1/issues", 201, 127, 125, 106, 594},
		{"GET /api/v1/whoami", 200, 0, 0, 1, 114},
		{"GET /api/v1/issues/{key}", 200, 20, 20, 20, 723},
		{"GET /api/v1/search", 200, 108, 90, 14, 216},
		{"GET /api/v1/issues/{key}", 404, 29, 29, 17, 41},
		{"GET /api/v1/issues", 200, 125, 123, 9, 786},
		{"GET /ws/doc/{room}", 101, 1267, 11, 20, 0},
	}
	same := func(t *testing.T, got, want any) {
		t.Helper()
		if !reflect.DeepEqual(got, want) {
			t.Errorf("read\n%s\nwant\n%s", shownReading(got), shownReading(want))
		}
	}

	t.Run("accesslog", func(t *testing.T) {
		t.Parallel()
		lines, err := readAccessLog(strings.NewReader(text), from, to)
		if err != nil {
			t.Fatal(err)
		}
		var got []served
		for _, l := range lines {
			got = append(got, served{l.routeKey(), l.Status, l.ElapsedMs, l.DBMs, l.DBCalls, l.Bytes})
		}
		same(t, got, want)
		shared, err := sharedPoolOf(path, to)
		if err != nil {
			t.Fatal(err)
		}
		same(t, shared, 48-dispatchIndexBuildConnections)
	})
	t.Run("server-latency", func(t *testing.T) {
		t.Parallel()
		log, err := readLatencyLog(strings.NewReader(text), from, to, nil)
		if err != nil {
			t.Fatal(err)
		}
		same(t, []int{log.inWindow, log.outside, len(log.malformed), log.other}, []int{len(want), 0, 0, strings.Count(text, "\n") - len(want)})
		got, wantMs := map[string][]int64{}, map[string][]int64{}
		for key, route := range log.routes {
			got[key.String()] = append(route.elapsed, route.dbSum)
		}
		for _, w := range want {
			wantMs[w.Route] = []int64{w.ElapsedMs, w.DBMs}
		}
		wantMs["GET /api/v1/issues/{key}"] = []int64{20, 29, 20 + 29}
		same(t, got, wantMs)
	})
	t.Run("judge-input", func(t *testing.T) {
		t.Parallel()
		step := t.TempDir()
		if err := os.WriteFile(filepath.Join(step, finalLogPrefix+"dispatch-a"+finalLogSuffix), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		logs, err := readStepPodLogs(step, reportWindow{From: from, To: to}, "Go-http-client/1.1")
		if err != nil {
			t.Fatal(err)
		}
		wantLines := map[string]int64{}
		for _, w := range want {
			wantLines[w.Route]++
		}
		same(t, logs.requests.driverLines, wantLines)
		same(t, logs.requests.byFamily[familyIssueRead], []int64{20, 29})
		same(t, logs.requests.byFamily[familySearch], []int64{108})
		same(t, logs.sweep.Passes, []compactionSweepPass{{At: recordAt(t, "19:50:18.231758045Z")}})
		var batches [][2]int64
		for _, b := range logs.batches {
			batches = append(batches, [2]int64{b.FirstID, b.LastID})
		}
		same(t, batches, [][2]int64{{1798746618164, 1798746618164}, {1798746618165, 1798746618165}})
		connections, sizes, found, err := readRolesBootLine(filepath.Join(step, finalLogPrefix+"dispatch-a"+finalLogSuffix))
		if err != nil || !found {
			t.Fatalf("the boot line is found %t, %v", found, err)
		}
		same(t, connections, 142)
		same(t, sizes, map[string]int{"shared": 48, "rooms": 4, "room_appends": 8, "compaction": 2, "event_horizon": 2, "outbox": 2, "text_trees": 2, "leases": 50})
	})
	t.Run("route-cost", func(t *testing.T) {
		t.Parallel()
		step := t.TempDir()
		writeJudgeStepJSON(t, step, "meta.json", metaFile{WindowStart: from, WindowEnd: to})
		if err := os.WriteFile(filepath.Join(step, routeCostLog), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		report, _, err := routeCostRows(step)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range report.Routes {
			if row.Route == "GET /api/v1/search" {
				same(t, []any{row.Count, row.P95MS, row.Statuses}, []any{1, 108.0, map[string]int{"200": 1}})
				return
			}
		}
		t.Errorf("no row of GET /api/v1/search in %s", shownReading(report.Routes))
	})
	t.Run("open-docs", func(t *testing.T) {
		t.Parallel()
		read, err := openDocsReadAccessLogs([]string{"dispatch-a=" + path}, false)
		if err != nil {
			t.Fatal(err)
		}
		if len(read.Sockets) != 1 {
			t.Fatalf("read %d sockets, want 1", len(read.Sockets))
		}
		socket := read.Sockets[0]
		same(t, []any{socket.Room, socket.Status, socket.ElapsedMS, socket.Caller}, []any{"fe4fa2aa-0dd8-4149-9fdd-d6f5bcfe73f6", 101, int64(1267), "alice"})
	})
}

// TestALineOfASweepOrARecountThatWasCutShortIsUnread: a cut line of either form leaves the reading
// unread by its line number, where a line passed over would leave it whole with a pass too few.
func TestALineOfASweepOrARecountThatWasCutShortIsUnread(t *testing.T) {
	t.Parallel()
	for form, name := range serverLogForms {
		for message, unread := range map[string]func(*requestLines) string{
			compactionSweepMessage: func(rl *requestLines) string { return rl.sweepUnread },
			upkeepRecountEnded:     func(rl *requestLines) string { return rl.recountUnread },
		} {
			t.Run(form+", "+message, func(t *testing.T) {
				t.Parallel()
				for line := range strings.Lines(serverLogText(t, serverLogPath(name))) {
					if !strings.Contains(line, message+`"`) {
						continue
					}
					line = strings.TrimSpace(line)
					if why := unread(readPodLog(t, line)); why != "" {
						t.Fatalf("the whole line is unread: %s", why)
					}
					if why := unread(readPodLog(t, line[:len(line)-8])); !strings.HasPrefix(why, "line 1") {
						t.Errorf("the line without its last 8 bytes is unread for %q, want line 1 named", why)
					}
					return
				}
				t.Fatalf("%s holds no line of %q", name, message)
			})
		}
	}
}
