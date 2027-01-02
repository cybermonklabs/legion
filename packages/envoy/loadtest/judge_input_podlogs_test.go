package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/gosource"
)

func TestJudgeInputReadsRequestLinesFromPodLogs(t *testing.T) {
	t.Parallel()
	j := readAssembledInput(t, judgeInputFixture(t))
	if _, has := j.RequestLineP95[familyIssueRead]; !has {
		t.Errorf("request_line_p95 = %+v, want an issue-read p95 read from the pod logs", j.RequestLineP95)
	}
}

// stepWithPodLines is the judge's fixture step with the lines added to the named pods' logs.
func stepWithPodLines(t *testing.T, logs map[string][]string) string {
	t.Helper()
	dir := judgeInputFixture(t)
	for name, lines := range logs {
		f, err := os.OpenFile(filepath.Join(dir, name), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range lines {
			if _, err := fmt.Fprintln(f, line); err != nil {
				t.Fatal(err)
			}
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	writeJudgeStepJSON(t, dir, backgroundStartFile, backgroundFile{Phase: backgroundPhaseStart, Multiple: 1, At: winStart})
	return dir
}

func reportOfStep(t *testing.T, dir string) string {
	t.Helper()
	in, run, err := readJudgeInput(dir)
	if err != nil {
		t.Fatal(err)
	}
	return renderReportMarkdown(judgeReport(in, run, runJudgeMeasures(in)))
}

// TestJudgeInputReadsTheUpkeepsRecountsThatRanInTheWindow: each daily recount that ran in part of the
// window stands in judge-input.json and the report with its pod, its start and its end, whatever of the
// two its log lacks; one that ended before the window does not, and a line that does not read leaves the
// recounts unmeasured and the request lines as they are.
func TestJudgeInputReadsTheUpkeepsRecountsThatRanInTheWindow(t *testing.T) {
	t.Parallel()
	const started, ended = ` level=INFO msg="dispatch embedqueue: upkeep recount started" timeout=30m0s`, ` level=INFO msg="dispatch embedqueue: upkeep recounted" elapsed_ms=`
	const failed = ` level=ERROR msg="dispatch embedqueue: upkeep recount failed; it runs again later" error="lock timeout" retryIn=1m0s`
	dir := stepWithPodLines(t, map[string][]string{
		"final-metrics-pod.log": {
			"time=2026-12-01T11:40:00Z" + started, "time=2026-12-01T11:59:59Z" + ended + "1199000",
			"time=2026-12-01T12:10:00Z" + failed,
			"time=2026-12-01T12:20:00Z" + started, "time=2026-12-01T12:20:30Z" + failed,
			"time=2026-12-01T12:25:00Z" + started,
		},
		"final-metrics-pod-b.log": {
			"time=2026-12-01T12:04:00Z" + ended + "300000",
			"time=2026-12-01T12:15:00Z" + started, "time=2026-12-01T12:19:00Z" + ended + "240000",
		},
	})
	at := func(minute, second int) *time.Time {
		return new(winStart.Add(time.Duration(minute)*time.Minute + time.Duration(second)*time.Second))
	}
	want := []upkeepRecountPass{
		{Pod: "pod-b", Start: at(-1, 0), End: at(4, 0)},
		{Pod: "pod", End: at(10, 0), Error: "lock timeout"},
		{Pod: "pod-b", Start: at(15, 0), End: at(19, 0)},
		{Pod: "pod", Start: at(20, 0), End: at(20, 30), Error: "lock timeout"},
		{Pod: "pod", Start: at(25, 0)},
	}
	if r := readAssembledInput(t, dir).Background.UpkeepRecount; r == nil || r.Unmeasured != "" || !reflect.DeepEqual(r.Passes, want) {
		got, _ := json.Marshal(r)
		t.Errorf("the recounts' reading is %s, want the five that ran in the window, by their first time", got)
	}
	if md, want := reportOfStep(t, dir), "The search upkeep's daily recount ran in the window 5 times: pod-b from 2026-12-01T11:59:00Z to 2026-12-01T12:04:00Z; "+
		"pod failed at 2026-12-01T12:10:00Z before its start: lock timeout; pod-b from 2026-12-01T12:15:00Z to 2026-12-01T12:19:00Z; "+
		"pod from 2026-12-01T12:20:00Z, failed at 2026-12-01T12:20:30Z: lock timeout; pod from 2026-12-01T12:25:00Z, with no end in its log."; !strings.Contains(md, want) {
		t.Errorf("REPORT.md lacks %q:\n%s", want, md)
	}

	none := stepWithPodLines(t, nil)
	readAssembledInput(t, none)
	if md, want := reportOfStep(t, none), "The search upkeep's daily recount did not run in the window."; !strings.Contains(md, want) {
		t.Errorf("REPORT.md lacks %q:\n%s", want, md)
	}
	for name, c := range map[string]struct{ line, where string }{
		"an end with no start and no duration": {"time=2026-12-01T12:20:00Z" + ended + "long", "line 6 (at 2026-12-01T12:20:00Z), a line of the search upkeep's recount, does not read"},
		"a line of the recount it does not know": {`time=2026-12-01T12:20:00Z level=INFO msg="dispatch embedqueue: upkeep recount paused"`,
			"line 6 (at 2026-12-01T12:20:00Z), a line of the search upkeep's recount, does not read"},
		"a line cut short": {`time=2026-12-01T12:20:00Z level=INFO msg="dispatch embedqueue: upkeep recount star`, "line 6, a line of the search upkeep's recount, does not read"},
	} {
		dir := stepWithPodLines(t, map[string][]string{"final-metrics-pod.log": {c.line}})
		j := readAssembledInput(t, dir)
		if r := j.Background.UpkeepRecount; r == nil || !strings.Contains(r.Unmeasured, "final-metrics-pod.log's "+c.where) || len(r.Passes) != 0 {
			t.Errorf("%s: the recounts' reading is %+v, want it unmeasured, naming %q", name, r, c.where)
		}
		if _, has := j.RequestLineP95[familyIssueRead]; !has {
			t.Errorf("%s: request_line_p95 = %+v, want the request lines read beside the unread line", name, j.RequestLineP95)
		}
		if md, want := reportOfStep(t, dir), "The search upkeep's daily recount in the window: unmeasured, since final-metrics-pod.log's "+c.where; !strings.Contains(md, want) {
			t.Errorf("%s: REPORT.md lacks %q:\n%s", name, want, md)
		}
	}
}

func TestJudgeInputRequestDiagnosticsUseTheHalfOpenWindow(t *testing.T) {
	t.Parallel()
	for form, lineOf := range map[string]func(at, route string, elapsed, bytes int) string{
		"text": func(at, route string, elapsed, bytes int) string {
			return fmt.Sprintf("time=%s level=INFO msg=\"dispatch: request\" method=GET route=%q status=200 elapsed_ms=%d bytes=%d\n",
				at, route, elapsed, bytes)
		},
		"JSON": func(at, route string, elapsed, bytes int) string {
			return fmt.Sprintf(`{"time":%q,"severity":"INFO","message":"dispatch: request","method":"GET","route":%q,"status":200,"elapsed_ms":%d,"bytes":%d}`+"\n",
				at, route, elapsed, bytes)
		},
	} {
		t.Run(form, func(t *testing.T) {
			t.Parallel()
			dir := judgeInputFixture(t)
			end := winStart.Add(30 * time.Minute)
			var log strings.Builder
			for _, row := range []struct {
				at      time.Time
				elapsed int
				bytes   int
			}{
				{at: winStart.Add(-time.Nanosecond), elapsed: 90000, bytes: 9000000},
				{at: winStart, elapsed: 100, bytes: 100},
				{at: end.Add(-time.Nanosecond), elapsed: 200, bytes: 200},
				{at: end, elapsed: 80000, bytes: 8000000},
				{at: end.Add(time.Second), elapsed: 70000, bytes: 7000000},
			} {
				for _, route := range []string{"/api/v1/issues/{key}", artifactsRoutePattern} {
					log.WriteString(lineOf(row.at.Format(time.RFC3339Nano), route, row.elapsed, row.bytes))
				}
			}
			log.WriteString(lineOf("not-a-time", "/api/v1/issues/{key}", 60000, 6000000))
			if err := os.WriteFile(filepath.Join(dir, "final-metrics-pod.log"), []byte(log.String()), 0o600); err != nil {
				t.Fatal(err)
			}
			j := readAssembledInput(t, dir)
			if got := j.RequestLineP95[familyIssueRead]; got != 0.2 {
				t.Errorf("issue-read p95 = %g, want 0.2 from only the two exact-window requests", got)
			}
			if j.ArtifactsLargestBytes == nil || *j.ArtifactsLargestBytes != 200 {
				t.Errorf("largest artifacts answer = %v, want 200 bytes before the exclusive end", j.ArtifactsLargestBytes)
			}
			if err := os.WriteFile(filepath.Join(dir, "final-metrics-pod.log"),
				[]byte(lineOf(end.Format(time.RFC3339Nano), artifactsRoutePattern, 80000, 8000000)), 0o600); err != nil {
				t.Fatal(err)
			}
			outside := readAssembledInput(t, dir)
			if len(outside.RequestLineP95) != 0 || outside.ArtifactsLargestBytes != nil {
				t.Errorf("outside-only log gave p95 %+v and largest %v, want no window observation", outside.RequestLineP95, outside.ArtifactsLargestBytes)
			}
		})
	}
}

// TestTheJudgeReadsBothFormsOfTheRequestLineAlike reads what Dispatch printed of the same requests in
// each form, as a step's pod log: both give the judge the same families and database time.
func TestTheJudgeReadsBothFormsOfTheRequestLineAlike(t *testing.T) {
	t.Parallel()
	read := func(name ...string) requestLines {
		t.Helper()
		body, err := os.ReadFile(filepath.Join(append([]string{"testdata"}, name...)...))
		if err != nil {
			t.Fatal(err)
		}
		rl := requestLines{byFamily: map[routeFamily][]int64{}, calls: callTallies{},
			window: reportWindow{From: time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC), To: time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)}}
		if err := rl.read(strings.NewReader(string(body))); err != nil {
			t.Fatal(err)
		}
		return rl
	}
	text, object := read("accesslog", "issue-list-new-shapes.txt"), read("accesslog", "issue-list-new-shapes-json.txt")
	if text.dbMs.Lines != 6 || object.dbMs != text.dbMs || !maps.EqualFunc(object.byFamily, text.byFamily, slices.Equal[[]int64]) {
		t.Errorf("the JSON lines read as %+v, %+v; want the text lines' %+v, %+v, with none of the 6 requests lost",
			object.byFamily, object.dbMs, text.byFamily, text.dbMs)
	}
	socket := read("requestlines", "json", "ws-doc.line.json")
	if want := (dbMsReading{All: 11, Lines: 1}); socket.dbMs != want || !slices.Equal(socket.byFamily[familyWebsockets], []int64{2078}) {
		t.Errorf("the socket's JSON line read as %+v, %+v; want 2078 ms in family %s and %+v", socket.byFamily, socket.dbMs, familyWebsockets, want)
	}
}

func TestJudgeInputReadsTheCompactionSweepsPassesInTheWindow(t *testing.T) {
	t.Parallel()
	const sweep = `level=INFO msg="dispatch: document compaction sweep" candidates=%d compacted=%d rows_deleted=%d left_to_queue=%d left_to_owner=%d forgotten=%d`
	const sweepBeforeOwners = `level=INFO msg="dispatch: document compaction sweep" candidates=%d compacted=%d rows_deleted=%d left_to_queue=%d forgotten=%d`
	dir := stepWithPodLines(t, map[string][]string{
		"final-metrics-pod.log": {
			"time=2026-12-01T11:59:59Z " + fmt.Sprintf(sweep, 9, 9, 90, 0, 0, 0),
			"time=2026-12-01T12:20:00.25Z " + fmt.Sprintf(sweep, 5, 3, 40, 1, 2, 1),
			`time=2026-12-01T12:30:01Z level=ERROR msg="dispatch: document compaction sweep" error="list the documents to compact: timeout"`,
		},
		"final-metrics-pod-b.log": {
			`time=2026-12-01T12:05:00Z level=ERROR msg="dispatch: document compaction sweep" error="list the documents to compact: timeout"`,
			"time=2026-12-01T12:30:00Z " + fmt.Sprintf(sweepBeforeOwners, 2, 2, 9, 0, 0),
			"time=2026-12-01T12:30:00.5Z " + fmt.Sprintf(sweep, 1, 1, 1, 0, 0, 0),
		},
	})
	j := readAssembledInput(t, dir)
	want := []compactionSweepPass{
		{At: winStart.Add(5 * time.Minute), Error: "list the documents to compact: timeout"},
		{At: winStart.Add(20*time.Minute + 250*time.Millisecond), Candidates: 5, Compacted: 3, RowsDeleted: 40, LeftToQueue: 1, LeftToOwner: 2, Forgotten: 1},
		{At: winStart.Add(30 * time.Minute), Candidates: 2, Compacted: 2, RowsDeleted: 9},
	}
	if s := j.Background.CompactionSweep; s == nil || s.Unmeasured != "" || !slices.EqualFunc(s.Passes, want, func(a, b compactionSweepPass) bool {
		return a.At.Equal(b.At) && a.Candidates == b.Candidates && a.Compacted == b.Compacted && a.RowsDeleted == b.RowsDeleted &&
			a.LeftToQueue == b.LeftToQueue && a.LeftToOwner == b.LeftToOwner && a.Forgotten == b.Forgotten && a.Error == b.Error
	}) {
		t.Errorf("the compaction sweep's reading is %+v, want the three passes in the window, in time order: %+v", s, want)
	}
	if md, want := reportOfStep(t, dir), "The server's compaction sweep ran 3 passes in the window: at 2026-12-01T12:05:00Z, failed: list the documents to compact: timeout; "+
		"at 2026-12-01T12:20:00Z, 3 compacted of 5 candidates (40 rows deleted, 1 left to the queue, 2 left to their owner, 1 forgotten); at 2026-12-01T12:30:00Z, 2 compacted of 2 candidates"; !strings.Contains(md, want) {
		t.Errorf("REPORT.md lacks %q:\n%s", want, md)
	}

	none := stepWithPodLines(t, nil)
	if s := readAssembledInput(t, none).Background.CompactionSweep; s == nil || s.Unmeasured != "" || len(s.Passes) != 0 {
		t.Errorf("a step whose pods' logs hold no sweep line read the sweep as %+v, want no pass, measured", s)
	}
	if md, want := reportOfStep(t, none), "The server's compaction sweep ran no pass in the window."; !strings.Contains(md, want) {
		t.Errorf("REPORT.md lacks %q:\n%s", want, md)
	}

	bare := stepWithPodLines(t, nil)
	if err := os.Remove(filepath.Join(bare, "final-metrics-pod.log")); err != nil {
		t.Fatal(err)
	}
	if s := readAssembledInput(t, bare).Background.CompactionSweep; s == nil || !strings.Contains(s.Unmeasured, "final-metrics-<pod>.log") || len(s.Passes) != 0 {
		t.Errorf("a step with no pod log read the sweep as %+v, want it unmeasured naming final-metrics-<pod>.log", s)
	}
	if md, want := reportOfStep(t, bare), "The server's compaction sweep in the window: unmeasured, since the step holds no final-metrics-<pod>.log"; !strings.Contains(md, want) {
		t.Errorf("REPORT.md lacks %q:\n%s", want, md)
	}

	for name, c := range map[string]struct{ line, where string }{
		"a count that is no number": {`time=2026-12-01T12:20:00Z level=INFO msg="dispatch: document compaction sweep" candidates=many compacted=0 rows_deleted=0 left_to_queue=0 forgotten=0`,
			"final-metrics-pod.log's line 7 (at 2026-12-01T12:20:00Z), a compaction sweep line, does not read"},
		"a count missing": {`time=2026-12-01T12:20:00Z level=INFO msg="dispatch: document compaction sweep" candidates=1 compacted=0 rows_deleted=0 left_to_queue=0`,
			"final-metrics-pod.log's line 7 (at 2026-12-01T12:20:00Z), a compaction sweep line, does not read"},
		"no time": {`level=INFO msg="dispatch: document compaction sweep" candidates=1 compacted=0 rows_deleted=0 left_to_queue=0 forgotten=0`,
			"final-metrics-pod.log's line 7, a compaction sweep line, does not read"},
		"a line cut short": {`time=2026-12-01T12:20:00Z level=INFO msg="dispatch: document compaction sweep" candidates=1 compac`,
			"final-metrics-pod.log's line 7, a compaction sweep line, does not read"},
	} {
		dir := stepWithPodLines(t, map[string][]string{
			"final-metrics-pod.log":   {"time=2026-12-01T12:10:00Z " + fmt.Sprintf(sweep, 1, 1, 1, 0, 0, 0), c.line},
			"final-metrics-pod-b.log": {"time=2026-12-01T12:15:00Z " + fmt.Sprintf(sweep, 2, 2, 2, 0, 0, 0)},
		})
		j := readAssembledInput(t, dir)
		if s := j.Background.CompactionSweep; s == nil || !strings.Contains(s.Unmeasured, c.where) || len(s.Passes) != 0 {
			t.Errorf("%s: the compaction sweep's reading is %+v, want it unmeasured, naming %q", name, s, c.where)
		}
		if _, has := j.RequestLineP95[familyIssueRead]; !has {
			t.Errorf("%s: request_line_p95 = %+v, want the request lines read beside the unread sweep line", name, j.RequestLineP95)
		}
		if md, want := reportOfStep(t, dir), "The server's compaction sweep in the window: unmeasured, since "+c.where; !strings.Contains(md, want) {
			t.Errorf("%s: REPORT.md lacks %q:\n%s", name, want, md)
		}
	}
}

func TestTheSweepReadingReadsTheLineTheServersSweepLogs(t *testing.T) {
	t.Parallel()
	path := filepath.Join("..", "internal", "dispatch", "docs", "compaction_sweep.go")
	file, err := gosource.ParseFile(token.NewFileSet(), path, nil)
	if err != nil {
		t.Fatal(err)
	}
	logged := map[string][][]string{}
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) == 0 {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		msg, ok := call.Args[0].(*ast.BasicLit)
		if !ok || msg.Kind != token.STRING {
			return true
		}
		if text, _ := strconv.Unquote(msg.Value); text != compactionSweepMessage {
			return true
		}
		var keys []string
		for i := 1; i < len(call.Args); i += 2 {
			if key, ok := call.Args[i].(*ast.BasicLit); ok {
				k, _ := strconv.Unquote(key.Value)
				keys = append(keys, k)
			}
		}
		logged[sel.Sel.Name] = append(logged[sel.Sel.Name], keys)
		return true
	})
	if len(logged["Info"]) != 1 || !slices.Equal(logged["Info"][0], compactionSweepCounts) {
		t.Errorf("%s logs each pass %q with %v, want one line with the counts judge-input reads, %v", path, compactionSweepMessage, logged["Info"], compactionSweepCounts)
	}
	for _, keys := range logged["Error"] {
		if !slices.Equal(keys, []string{"error"}) {
			t.Errorf("%s logs a failed pass %q with %v, want its error alone", path, compactionSweepMessage, keys)
		}
	}
}

func gzipMembers(t *testing.T, texts ...string) []byte {
	t.Helper()
	var b bytes.Buffer
	for _, text := range texts {
		w := gzip.NewWriter(&b)
		if _, err := w.Write([]byte(text)); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return b.Bytes()
}

func TestEachReaderOfAPodLogReadsItsMembersWholeAndRefusesACutOne(t *testing.T) {
	t.Parallel()
	const log = finalLogPrefix + "dispatch-a" + finalLogSuffix
	requests := strings.Join(searchAnswers(winStart.Add(time.Minute), 4, markMeaningTimeout), "\n") + "\n"
	others := strings.Join([]string{
		strings.TrimSpace(sentBatchLine(4990, 5100, 850, 5100)),
		`time=2026-12-01T12:02:00Z level=INFO msg="dispatch: document compaction sweep" candidates=5 compacted=3 rows_deleted=40 left_to_queue=1 forgotten=1`,
		`time=2026-12-01T12:02:05Z level=INFO msg="dispatch embedqueue: upkeep recount started" timeout=30m0s`,
		`time=2026-12-01T12:02:06Z level=INFO msg="dispatch embedqueue: upkeep recounted" elapsed_ms=1000`,
		`time=2026-12-01T12:02:10Z level=INFO msg="dispatch: index upkeep started" table=public.meaning_vectors_p_acme statement=rebuild index=i busy_cores=2`,
		`time=2026-12-01T12:02:30Z level=INFO msg="dispatch: committed a searchable write" kind=issue id=LGA-1 committed_at=2026-12-01T12:02:30Z`,
		`time=2026-12-01T12:02:31Z level=INFO msg="dispatch: live delivery unstamped" total=7`,
		`time=2026-12-01T12:02:40Z level=INFO msg="dispatch: final metrics envoy_dispatch_outbox_oldest_unsent_seconds 3"`,
		`time=2026-12-01T12:02:41Z level=INFO msg="dispatch: final metrics end" lines=1 complete=true`,
		`time=2026-12-01T12:02:42Z level=INFO msg="dispatch: roles" roles=all shared=32 rooms=4 connections=87`,
	}, "\n") + "\n"
	window := reportWindow{From: winStart, To: winStart.Add(time.Hour)}
	type reading struct {
		values []any
		err    error
	}
	readings := func(t *testing.T, content []byte) map[string]reading {
		t.Helper()
		dir := t.TempDir()
		path := filepath.Join(dir, log)
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
		writeJudgeStepJSON(t, dir, judgeProcessesFile, judgeProcessRecord{Address: "10.0.0.1:8080", Pod: "dispatch-a", FinalLog: log})
		logs, logsErr := readStepPodLogs(dir, window, "")
		procs, procsErr := readEnvoyProcesses(dir)
		connections, sizes, found, bootErr := readRolesBootLine(path)
		search, searchErr := readStepFamilyLines(dir, familySearch, window)
		kept, keptErr := keepLines(dir, []keptPeriod{{Name: "hour", From: window.From, To: window.To, Logs: finalLogPrefix, GapAfterS: 60}}, filepath.Join(dir, keptLinesGzFile))
		upkeep, upkeepErr := summarizeUpkeep([]string{path})
		return map[string]reading{
			"judge-input's lines":         {[]any{logs}, logsErr},
			"judge-input's final metrics": {[]any{procs}, procsErr},
			"the sizing's boot line":      {[]any{connections, sizes, found}, bootErr},
			"prewarm-report":              {[]any{search}, searchErr},
			"kept-lines":                  {[]any{kept}, keptErr},
			"upkeep-lines":                {[]any{upkeep}, upkeepErr},
		}
	}

	plain := readings(t, []byte(requests+others))
	if procs := plain["judge-input's final metrics"].values[0].([]dispatchProcess); len(procs) != 1 || procs[0].Final == nil || !procs[0].Final.Complete || procs[0].Unstamped != 7 {
		t.Fatalf("the plain log's final metrics are %+v, want them complete with 7 unstamped", procs)
	}
	if search := plain["prewarm-report"].values[0].([]requestLine); len(search) != 4 {
		t.Fatalf("the plain log gives %d search lines, want 4", len(search))
	}
	for name, content := range map[string][]byte{"one member": gzipMembers(t, requests+others), "two members": gzipMembers(t, requests, others)} {
		got := readings(t, content)
		for reader, want := range plain {
			if want.err != nil || !reflect.DeepEqual(got[reader], want) {
				t.Errorf("of a log in %s, %s reads %+v, want the plain log's %+v", name, reader, got[reader], want)
			}
		}
	}

	whole := gzipMembers(t, requests, others)
	first := len(gzipMembers(t, requests))
	for name, content := range map[string][]byte{
		"its last member's middle": whole[:(first+len(whole))/2],
		"its last member's end":    whole[:len(whole)-1],
		"its last member's head":   whole[:first+5],
		"its first member's head":  whole[:5],
	} {
		for reader, got := range readings(t, content) {
			// It reads no further than its line.
			if found := got.values[len(got.values)-1]; reader == "the sizing's boot line" && found == true {
				continue
			}
			if !errors.Is(got.err, io.ErrUnexpectedEOF) || !strings.Contains(got.err.Error(), log) {
				t.Errorf("of a log cut at %s, %s gave the error %v, want one that names the log and its unexpected end", name, reader, got.err)
			}
		}
	}
}
