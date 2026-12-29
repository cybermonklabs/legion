package main

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	"io"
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

func TestJudgeInputReadsTheCompactionSweepsPassesInTheWindow(t *testing.T) {
	t.Parallel()
	const sweep = `level=INFO msg="dispatch: document compaction sweep" candidates=%d compacted=%d rows_deleted=%d left_to_queue=%d forgotten=%d`
	withSweeps := func(t *testing.T, logs map[string][]string) string {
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
	report := func(t *testing.T, dir string) string {
		t.Helper()
		in, run, err := readJudgeInput(dir)
		if err != nil {
			t.Fatal(err)
		}
		return renderReportMarkdown(reportOf(in, run, runJudgeMeasures(in)))
	}

	dir := withSweeps(t, map[string][]string{
		"final-metrics-pod.log": {
			"time=2026-12-01T11:59:59Z " + fmt.Sprintf(sweep, 9, 9, 90, 0, 0),
			"time=2026-12-01T12:20:00.25Z " + fmt.Sprintf(sweep, 5, 3, 40, 1, 1),
			`time=2026-12-01T12:30:01Z level=ERROR msg="dispatch: document compaction sweep" error="list the documents to compact: timeout"`,
		},
		"final-metrics-pod-b.log": {
			`time=2026-12-01T12:05:00Z level=ERROR msg="dispatch: document compaction sweep" error="list the documents to compact: timeout"`,
			"time=2026-12-01T12:30:00Z " + fmt.Sprintf(sweep, 2, 2, 9, 0, 0),
			"time=2026-12-01T12:30:00.5Z " + fmt.Sprintf(sweep, 1, 1, 1, 0, 0),
		},
	})
	j := readAssembledInput(t, dir)
	want := []compactionSweepPass{
		{At: winStart.Add(5 * time.Minute), Error: "list the documents to compact: timeout"},
		{At: winStart.Add(20*time.Minute + 250*time.Millisecond), Candidates: 5, Compacted: 3, RowsDeleted: 40, LeftToQueue: 1, Forgotten: 1},
		{At: winStart.Add(30 * time.Minute), Candidates: 2, Compacted: 2, RowsDeleted: 9},
	}
	if s := j.Background.CompactionSweep; s == nil || s.Unmeasured != "" || !slices.EqualFunc(s.Passes, want, func(a, b compactionSweepPass) bool {
		return a.At.Equal(b.At) && a.Candidates == b.Candidates && a.Compacted == b.Compacted && a.RowsDeleted == b.RowsDeleted &&
			a.LeftToQueue == b.LeftToQueue && a.Forgotten == b.Forgotten && a.Error == b.Error
	}) {
		t.Errorf("the compaction sweep's reading is %+v, want the three passes in the window, in time order: %+v", s, want)
	}
	if md, want := report(t, dir), "The server's compaction sweep ran 3 passes in the window: at 2026-12-01T12:05:00Z, failed: list the documents to compact: timeout; "+
		"at 2026-12-01T12:20:00Z, 3 compacted of 5 candidates (40 rows deleted, 1 left to the queue, 1 forgotten); at 2026-12-01T12:30:00Z, 2 compacted of 2 candidates"; !strings.Contains(md, want) {
		t.Errorf("REPORT.md lacks %q:\n%s", want, md)
	}

	none := withSweeps(t, nil)
	if s := readAssembledInput(t, none).Background.CompactionSweep; s == nil || s.Unmeasured != "" || len(s.Passes) != 0 {
		t.Errorf("a step whose pods' logs hold no sweep line read the sweep as %+v, want no pass, measured", s)
	}
	if md, want := report(t, none), "The server's compaction sweep ran no pass in the window."; !strings.Contains(md, want) {
		t.Errorf("REPORT.md lacks %q:\n%s", want, md)
	}

	bare := withSweeps(t, nil)
	if err := os.Remove(filepath.Join(bare, "final-metrics-pod.log")); err != nil {
		t.Fatal(err)
	}
	if s := readAssembledInput(t, bare).Background.CompactionSweep; s == nil || !strings.Contains(s.Unmeasured, "final-metrics-<pod>.log") || len(s.Passes) != 0 {
		t.Errorf("a step with no pod log read the sweep as %+v, want it unmeasured naming final-metrics-<pod>.log", s)
	}
	if md, want := report(t, bare), "The server's compaction sweep in the window: unmeasured, since the step holds no final-metrics-<pod>.log"; !strings.Contains(md, want) {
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
		dir := withSweeps(t, map[string][]string{
			"final-metrics-pod.log":   {"time=2026-12-01T12:10:00Z " + fmt.Sprintf(sweep, 1, 1, 1, 0, 0), c.line},
			"final-metrics-pod-b.log": {"time=2026-12-01T12:15:00Z " + fmt.Sprintf(sweep, 2, 2, 2, 0, 0)},
		})
		j := readAssembledInput(t, dir)
		if s := j.Background.CompactionSweep; s == nil || !strings.Contains(s.Unmeasured, c.where) || len(s.Passes) != 0 {
			t.Errorf("%s: the compaction sweep's reading is %+v, want it unmeasured, naming %q", name, s, c.where)
		}
		if _, has := j.RequestLineP95[familyIssueRead]; !has {
			t.Errorf("%s: request_line_p95 = %+v, want the request lines read beside the unread sweep line", name, j.RequestLineP95)
		}
		if md, want := report(t, dir), "The server's compaction sweep in the window: unmeasured, since "+c.where; !strings.Contains(md, want) {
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
		requests, sweep, batches, requestsErr := readStepPodLogs(dir, window, "")
		procs, procsErr := readEnvoyProcesses(dir)
		connections, sizes, found, bootErr := readRolesBootLine(path)
		search, searchErr := readStepFamilyLines(dir, familySearch, window)
		kept, keptErr := keepLines(dir, []keptPeriod{{Name: "hour", From: window.From, To: window.To, Logs: finalLogPrefix, GapAfterS: 60}}, filepath.Join(dir, keptLinesGzFile))
		upkeep, upkeepErr := summarizeUpkeep([]string{path})
		return map[string]reading{
			"judge-input's lines":         {[]any{requests, sweep, batches}, requestsErr},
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
