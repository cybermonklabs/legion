package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
)

const prewarmLogText = `dispatch-5d9c: time=2026-12-22T10:00:01.000Z level=INFO msg="dispatch: prewarming meaning vector partitions" partitions=3 cold=3 bytes=1073741824 bound=10m0s
dispatch-5d9c: time=2026-12-22T10:02:04.500Z level=INFO msg="dispatch: prewarmed meaning vector partitions; a search walks their graphs" warmed="[INFRA LEGION]" cold=[DOCS] blocks=98304 windows=1200 took=2m3.5s bound_passed=false
dispatch-7f2a: time=2026-12-22T09:59:52.000Z level=INFO msg="dispatch: prewarming meaning vector partitions" partitions=1 cold=1 bytes=268435456 bound=10m0s
dispatch-7f2a: time=2026-12-22T10:10:02.012Z level=INFO msg="dispatch: prewarmed meaning vector partitions; a search walks their graphs" warmed=[] cold=[DOCS] blocks=0 windows=0 took=10m0.012s bound_passed=true
dispatch-5d9c: time=2026-12-22T10:03:05.000Z level=INFO msg="dispatch: prewarming meaning vector partitions" partitions=1 cold=1 bytes=268435456 bound=10m0s
dispatch-5d9c: time=2026-12-22T10:03:35.000Z level=INFO msg="dispatch: prewarmed meaning vector partitions; a search walks their graphs" warmed=[DOCS] cold=[] blocks=32768 windows=400 took=30s bound_passed=false
`

func runPrewarmRateOn(t *testing.T, log string, extra ...string) (prewarmRateOut, []byte, error) {
	t.Helper()
	dir := t.TempDir()
	in, out := filepath.Join(dir, "prewarm-log.txt"), filepath.Join(dir, "prewarm-rate.json")
	if err := os.WriteFile(in, []byte(log), 0o600); err != nil {
		t.Fatal(err)
	}
	err := runPrewarmRate(append([]string{"-log", in, "-out", out}, extra...))
	raw, readErr := os.ReadFile(out)
	if readErr != nil {
		return prewarmRateOut{}, nil, err
	}
	var f prewarmRateOut
	if jsonErr := json.Unmarshal(raw, &f); jsonErr != nil {
		t.Fatalf("%s is not JSON: %v: %s", out, jsonErr, raw)
	}
	return f, raw, err
}

// TestPrewarmRateReadsEachPassEndLine: each pass-end line is one pass, read from the pod's prefix
// and slog's text form, a start line none, its start the time of its pod's start line before it;
// the totals sum them, read_bytes is blocks times the block size, and the rate is the read bytes
// over the time from the earliest start to the latest end.
func TestPrewarmRateReadsEachPassEndLine(t *testing.T) {
	f, _, err := runPrewarmRateOn(t, prewarmLogText)
	if err != nil {
		t.Fatalf("prewarm-rate: %v", err)
	}
	at := func(s string) time.Time {
		v, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	want := []prewarmPass{
		{Line: 2, Pod: "dispatch-5d9c", Start: at("2026-12-22T10:00:01Z"), Time: at("2026-12-22T10:02:04.5Z"), Warmed: []string{"INFRA", "LEGION"}, Cold: []string{"DOCS"},
			Blocks: 98304, Windows: 1200, Took: "2m3.5s", TookS: 123.5, ReadBytes: 98304 * 8192},
		{Line: 4, Pod: "dispatch-7f2a", Start: at("2026-12-22T09:59:52Z"), Time: at("2026-12-22T10:10:02.012Z"), Warmed: []string{}, Cold: []string{"DOCS"},
			Took: "10m0.012s", TookS: 600.012, BoundPassed: true},
		{Line: 6, Pod: "dispatch-5d9c", Start: at("2026-12-22T10:03:05Z"), Time: at("2026-12-22T10:03:35Z"), Warmed: []string{"DOCS"}, Cold: []string{},
			Blocks: 32768, Windows: 400, Took: "30s", TookS: 30, ReadBytes: 32768 * 8192},
	}
	if len(f.Passes) != len(want) {
		t.Fatalf("the file holds %d passes, want the 3 pass-end lines: %+v", len(f.Passes), f.Passes)
	}
	for i, p := range f.Passes {
		w := want[i]
		if p.Line != w.Line || p.Pod != w.Pod || !p.Start.Equal(w.Start) || !p.Time.Equal(w.Time) || !slices.Equal(p.Warmed, w.Warmed) || !slices.Equal(p.Cold, w.Cold) ||
			p.Blocks != w.Blocks || p.Windows != w.Windows || p.Took != w.Took || math.Abs(p.TookS-w.TookS) > 1e-9 ||
			p.BoundPassed != w.BoundPassed || p.ReadBytes != w.ReadBytes || p.Warmed == nil || p.Cold == nil {
			t.Errorf("pass %d is %+v, want %+v", i+1, p, w)
		}
	}
	wantTotals := prewarmTotals{Passes: 3, Warmed: 3, Cold: 2, Blocks: 131072, Windows: 1600, TookS: 753.512, BoundPassed: 1, ReadBytes: 1 << 30}
	if got := f.Totals; got.Passes != wantTotals.Passes || got.Warmed != wantTotals.Warmed || got.Cold != wantTotals.Cold ||
		got.Blocks != wantTotals.Blocks || got.Windows != wantTotals.Windows || math.Abs(got.TookS-wantTotals.TookS) > 1e-9 ||
		got.BoundPassed != wantTotals.BoundPassed || got.ReadBytes != wantTotals.ReadBytes {
		t.Errorf("the totals are %+v, want %+v", got, wantTotals)
	}
	if !f.FirstPassStart.Equal(at("2026-12-22T09:59:52Z")) || !f.LastPassEnd.Equal(at("2026-12-22T10:10:02.012Z")) || math.Abs(f.ElapsedS-610.012) > 1e-9 {
		t.Errorf("the passes ran from %s to %s, %v s, want 09:59:52 to 10:10:02.012, 610.012 s", f.FirstPassStart, f.LastPassEnd, f.ElapsedS)
	}
	if want := float64(1<<30) / 610.012; f.RateBytesPerS == nil || math.Abs(*f.RateBytesPerS-want) > want*1e-12 {
		t.Errorf("rate_bytes_per_s is %v, want 1 GiB over the 610.012 s elapsed, %f", shown(f.RateBytesPerS), want)
	}
	if f.Form != "pass-end" || f.BlockBytes != 8192 || f.Message != "dispatch: prewarmed meaning vector partitions; a search walks their graphs" || f.SessionReads != nil || f.Scopes != nil {
		t.Errorf("the file is of form %q, block_bytes %d and message %q, with session reads %v and scopes %v; want pass-end, 8192 and the pass-end line's, with no session lines", f.Form, f.BlockBytes, f.Message, f.SessionReads, f.Scopes)
	}

	f, _, err = runPrewarmRateOn(t, prewarmLogText, "-block-bytes", "16384")
	if err != nil {
		t.Fatalf("prewarm-rate -block-bytes 16384: %v", err)
	}
	if f.Totals.ReadBytes != 2<<30 || f.Passes[0].ReadBytes != 98304*16384 {
		t.Errorf("at 16384 bytes a block the read bytes are %d in all and %d in the first pass, want %d and %d", f.Totals.ReadBytes, f.Passes[0].ReadBytes, 2<<30, 98304*16384)
	}
}

// TestPrewarmRateReadsSlogsJSONForm: a line in slog's JSON form, a pod's prefix or none, is read
// as its text form is: a null list is an empty one, and took is a Go duration or, as a number or a
// bare number, seconds. A pass with no start line of its pod before it starts at its end less took.
func TestPrewarmRateReadsSlogsJSONForm(t *testing.T) {
	log := `{"time":"2026-12-22T10:00:01.5Z","level":"INFO","msg":"dispatch: prewarming meaning vector partitions","partitions":1,"cold":1,"bytes":8388608,"bound":"10m0s"}
{"time":"2026-12-22T10:00:31.5Z","level":"INFO","msg":"dispatch: prewarmed meaning vector partitions; a search walks their graphs","warmed":["INFRA"],"cold":null,"blocks":1024,"windows":10,"took":"30s","bound_passed":false}
dispatch-7f2a: {"time":"2026-12-22T10:01:00Z","level":"INFO","msg":"dispatch: prewarmed meaning vector partitions; a search walks their graphs","warmed":null,"cold":["DOCS"],"blocks":512,"windows":4,"took":12.5,"bound_passed":true}
dispatch-7f2a: time=2026-12-22T10:02:00.000Z level=INFO msg="dispatch: prewarmed meaning vector partitions; a search walks their graphs" warmed=[DOCS] cold=[] blocks=512 windows=4 took=7.5 bound_passed=false
`
	f, _, err := runPrewarmRateOn(t, log)
	if err != nil {
		t.Fatalf("prewarm-rate: %v", err)
	}
	if len(f.Passes) != 3 {
		t.Fatalf("the file holds %+v, want the 3 pass-end lines", f.Passes)
	}
	first, second, third := f.Passes[0], f.Passes[1], f.Passes[2]
	if first.Pod != "" || first.Line != 2 || !slices.Equal(first.Warmed, []string{"INFRA"}) || first.Cold == nil || len(first.Cold) != 0 || first.TookS != 30 || first.ReadBytes != 1024*8192 {
		t.Errorf("the unprefixed JSON pass is %+v, want line 2, INFRA warmed, nothing cold, 30 s and 1024 blocks' bytes", first)
	}
	if second.Pod != "dispatch-7f2a" || second.Warmed == nil || len(second.Warmed) != 0 || !slices.Equal(second.Cold, []string{"DOCS"}) || second.TookS != 12.5 || !second.BoundPassed {
		t.Errorf("the prefixed JSON pass is %+v, want dispatch-7f2a's, DOCS cold past the bound after 12.5 s", second)
	}
	if third.TookS != 7.5 || third.Took != "7.5" {
		t.Errorf("a text pass whose took is a bare number is %+v, want 7.5 s as written", third)
	}
	at := func(s string) time.Time {
		v, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for i, want := range []time.Time{at("2026-12-22T10:00:01.5Z"), at("2026-12-22T10:00:47.5Z"), at("2026-12-22T10:01:52.5Z")} {
		if !f.Passes[i].Start.Equal(want) {
			t.Errorf("pass %d starts at %s, want %s", i+1, f.Passes[i].Start, want)
		}
	}
	if want := float64(2048*8192) / 118.5; f.ElapsedS != 118.5 || f.RateBytesPerS == nil || math.Abs(*f.RateBytesPerS-want) > want*1e-12 {
		t.Errorf("elapsed_s is %v and rate_bytes_per_s %v, want 2048 blocks' bytes over 10:00:01.5 to 10:02:00, 118.5 s, %f", f.ElapsedS, shown(f.RateBytesPerS), want)
	}
}

// TestPrewarmRateIsTheBytesOfAllPodsOverTheElapsedTime: two pods' passes over the same 100 s read
// 100 MiB each, 2 MiB/s together, not the 1 MiB/s of their bytes over their took summed.
func TestPrewarmRateIsTheBytesOfAllPodsOverTheElapsedTime(t *testing.T) {
	const start = `time=2026-12-22T10:00:00.000Z level=INFO msg="dispatch: prewarming meaning vector partitions" partitions=1 cold=1 bytes=104857600 bound=10m0s`
	const end = `time=2026-12-22T10:01:40.000Z level=INFO msg="dispatch: prewarmed meaning vector partitions; a search walks their graphs" warmed=[P] cold=[] blocks=12800 windows=100 took=1m40s bound_passed=false`
	f, _, err := runPrewarmRateOn(t, "dispatch-a: "+start+"\ndispatch-b: "+start+"\ndispatch-a: "+end+"\ndispatch-b: "+end+"\n")
	if err != nil {
		t.Fatalf("prewarm-rate: %v", err)
	}
	if f.Totals.ReadBytes != 200<<20 || f.Totals.TookS != 200 || f.ElapsedS != 100 || f.RateBytesPerS == nil || *f.RateBytesPerS != 2<<20 {
		t.Errorf("two pods' passes read %d bytes over %v s elapsed (%v s of passes) at %v bytes/s, want 200 MiB over 100 s (200 s of passes) at 2 MiB/s",
			f.Totals.ReadBytes, f.ElapsedS, f.Totals.TookS, shown(f.RateBytesPerS))
	}
}

// TestPrewarmRateHasNoRateWithoutTime: a pass that took no time, with no start line, has no elapsed
// time and gives no rate.
func TestPrewarmRateHasNoRateWithoutTime(t *testing.T) {
	f, raw, err := runPrewarmRateOn(t, `dispatch-5d9c: time=2026-12-22T10:00:00.000Z level=INFO msg="dispatch: prewarmed meaning vector partitions; a search walks their graphs" warmed=[] cold=[] blocks=0 windows=0 took=0s bound_passed=false`+"\n")
	if err != nil {
		t.Fatalf("prewarm-rate: %v", err)
	}
	if f.Totals.Passes != 1 || f.ElapsedS != 0 || f.RateBytesPerS != nil || !strings.Contains(string(raw), `"rate_bytes_per_s": null`) {
		t.Errorf("a pass of 0 s gave %d passes and rate %v, want one pass and a null rate", f.Totals.Passes, shown(f.RateBytesPerS))
	}
}

// TestPrewarmRateRefusesALogWithNoPassEnd: a log of start lines alone, or of nothing, is refused,
// naming both lines it looked for, and no file is written.
func TestPrewarmRateRefusesALogWithNoPassEnd(t *testing.T) {
	var starts strings.Builder
	for _, line := range strings.Split(prewarmLogText, "\n") {
		if strings.Contains(line, "prewarming meaning vector partitions") {
			starts.WriteString(line + "\n")
		}
	}
	for name, log := range map[string]string{"start lines": starts.String(), "empty": ""} {
		_, raw, err := runPrewarmRateOn(t, log)
		if err == nil || !strings.Contains(err.Error(), "dispatch: prewarmed meaning vector partitions; a search walks their graphs") ||
			!strings.Contains(err.Error(), "dispatch: meaning vector prewarm session read") || raw != nil {
			t.Errorf("%s: prewarm-rate ended with %v and wrote %q, want a refusal naming the pass-end and session lines and no file", name, err, raw)
		}
	}
}

const prewarmSessionLog = `dispatch-a: time=2026-12-22T10:00:00.000Z level=INFO msg="dispatch: prewarming meaning vector partitions" partitions=3 cold=3 bytes=1073741824 bound=10m0s
dispatch-a: time=2026-12-22T10:00:10.000Z level=INFO msg="dispatch: meaning vector prewarm session read" pass=1 session=0 scope=graphs sequential_bytes=838860800 sequential_seconds=10 probe_bytes=0 probe_seconds=0 read_bytes=734003200 read_ms=9000 graphs_recorded=1 graphs_left=3
dispatch-a: time=2026-12-22T10:00:12.000Z level=INFO msg="dispatch: meaning vector prewarm session read" pass=1 session=1 scope=graphs sequential_bytes=419430400 sequential_seconds=12 probe_bytes=0 probe_seconds=0 read_bytes=419430400 read_ms=11500 graphs_recorded=1 graphs_left=2
dispatch-b: {"time":"2026-12-22T10:00:20Z","level":"INFO","msg":"dispatch: meaning vector prewarm session read","pass":1,"session":0,"scope":"rerank","sequential_bytes":209715200,"sequential_seconds":15,"probe_bytes":104857600,"probe_seconds":5,"read_bytes":314572800,"read_ms":19000,"graphs_recorded":0,"graphs_left":1}
dispatch-a: time=2026-12-22T10:11:00.000Z level=INFO msg="dispatch: meaning vector prewarm session read" pass=2 session=0 scope=graphs sequential_bytes=0 sequential_seconds=0 probe_bytes=0 probe_seconds=0 read_bytes=0 read_ms=0 graphs_recorded=0 graphs_left=2
`

// TestPrewarmRateReadsEachSessionLine: each session line is one reading, its start its time less
// its sequential and probe seconds; the rate is every line's read_bytes from the earliest start to
// the end of the latest line that read or recorded something, and each scope has its own, with the
// sessions seen.
func TestPrewarmRateReadsEachSessionLine(t *testing.T) {
	f, _, err := runPrewarmRateOn(t, prewarmSessionLog)
	if err != nil {
		t.Fatalf("prewarm-rate: %v", err)
	}
	at := func(s string) time.Time {
		v, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	if f.Form != "session" || f.Message != "dispatch: meaning vector prewarm session read" || f.Passes != nil || f.Totals != nil || len(f.SessionReads) != 4 {
		t.Fatalf("the file is of form %q, message %q, with passes %v, totals %v and %d session reads; want the session form's 4 lines alone", f.Form, f.Message, f.Passes, f.Totals, len(f.SessionReads))
	}
	b := f.SessionReads[2]
	if b.Line != 4 || b.Pod != "dispatch-b" || b.Pass != 1 || b.Session != 0 || b.Scope != "rerank" || b.SequentialBytes != 200<<20 || b.SequentialSeconds != 15 ||
		b.ProbeBytes != 100<<20 || b.ProbeSeconds != 5 || b.ReadBytes != 300<<20 || b.ReadMs != 19000 || b.GraphsRecorded != 0 || b.GraphsLeft != 1 ||
		!b.Start.Equal(at("2026-12-22T10:00:00Z")) || !b.Time.Equal(at("2026-12-22T10:00:20Z")) {
		t.Errorf("dispatch-b's line is %+v, want line 4, pass 1 session 0 rerank, 200 MiB in 15 s and 100 MiB of probes in 5 s from 10:00:00, 300 MiB read in 19000 ms", b)
	}
	if !f.SessionReads[3].Start.Equal(at("2026-12-22T10:11:00Z")) || f.SessionReads[3].ReadBytes != 0 {
		t.Errorf("the line of nothing read is %+v, want it to start and end at 10:11:00", f.SessionReads[3])
	}
	if !f.FirstPassStart.Equal(at("2026-12-22T10:00:00Z")) || !f.LastPassEnd.Equal(at("2026-12-22T10:00:20Z")) || f.ElapsedS != 20 || f.SessionsSeen != 3 {
		t.Errorf("the reads ran from %s to %s, %v s, from %d sessions; want 10:00:00 to 10:00:20, as the line at 10:11:00 read nothing, 20 s, 3 sessions", f.FirstPassStart, f.LastPassEnd, f.ElapsedS, f.SessionsSeen)
	}
	if want := float64(1400<<20) / 20; f.RateBytesPerS == nil || math.Abs(*f.RateBytesPerS-want) > want*1e-12 {
		t.Errorf("rate_bytes_per_s is %v, want 1400 MiB over 20 s, %f", shown(f.RateBytesPerS), want)
	}
	if all := f.SessionTotals; all == nil || all.Lines != 4 || all.Sessions != 3 || all.ReadBytes != 1400<<20 || all.SequentialBytes != 1400<<20 || all.ProbeBytes != 100<<20 || all.GraphsRecorded != 2 {
		t.Errorf("session_totals is %+v, want 4 lines of 3 sessions, 1400 MiB read, 1400 MiB sequential, 100 MiB of probes, 2 graphs recorded", all)
	}
	graphs, rerank := f.Scopes["graphs"], f.Scopes["rerank"]
	if len(f.Scopes) != 2 || graphs.Lines != 3 || graphs.Sessions != 2 || graphs.ReadBytes != 1100<<20 || graphs.ElapsedS != 12 ||
		graphs.RateBytesPerS == nil || math.Abs(*graphs.RateBytesPerS-float64(1100<<20)/12) > 1e-3 {
		t.Errorf("the graphs scope is %+v, want 3 lines of 2 sessions, 1100 MiB over 12 s", graphs)
	}
	if rerank.Lines != 1 || rerank.Sessions != 1 || rerank.ReadBytes != 300<<20 || rerank.ElapsedS != 20 || rerank.RateBytesPerS == nil || *rerank.RateBytesPerS != 15<<20 {
		t.Errorf("the rerank scope is %+v, want 1 line of 1 session, 300 MiB over 20 s, 15 MiB/s", rerank)
	}
}

// TestPrewarmRateReadsAPassThatARestartCut: a pass that fell into a restart of the database writes
// -1 for the graphs left, or its read_error in place of its reads. Both are read in both forms of a
// line, with no bytes, and the log's reads stay those of its other lines.
func TestPrewarmRateReadsAPassThatARestartCut(t *testing.T) {
	const cut = `dispatch-a: time=2026-12-22T10:12:00.000Z level=INFO msg="dispatch: meaning vector prewarm session read" pass=3 session=0 scope=rerank sequential_bytes=0 sequential_seconds=0 probe_bytes=0 probe_seconds=0 graphs_recorded=0 graphs_left=-1 read_bytes=0 read_ms=0
dispatch-b: {"time":"2026-12-22T10:12:00Z","level":"INFO","msg":"dispatch: meaning vector prewarm session read","pass":2,"session":0,"scope":"rerank","sequential_bytes":0,"sequential_seconds":0,"probe_bytes":0,"probe_seconds":0,"graphs_recorded":0,"graphs_left":-1,"read_bytes":0,"read_ms":0}
dispatch-a: time=2026-12-22T10:13:00.000Z level=INFO msg="dispatch: meaning vector prewarm session read" pass=4 session=0 scope=rerank sequential_bytes=8192 sequential_seconds=1 probe_bytes=0 probe_seconds=0 graphs_recorded=0 graphs_left=2 read_error="read the prewarm's reads: unexpected EOF"
dispatch-b: {"time":"2026-12-22T10:13:00Z","level":"INFO","msg":"dispatch: meaning vector prewarm session read","pass":3,"session":0,"scope":"rerank","sequential_bytes":8192,"sequential_seconds":1,"probe_bytes":0,"probe_seconds":0,"graphs_recorded":0,"graphs_left":2,"read_error":"unexpected EOF"}
`
	f, _, err := runPrewarmRateOn(t, prewarmSessionLog+cut)
	if err != nil {
		t.Fatalf("prewarm-rate: %v", err)
	}
	if len(f.SessionReads) != 8 || f.SessionTotals.ReadBytes != 1400<<20 {
		t.Fatalf("the file has %d session reads with %d bytes read, want 8 and the 1400 MiB of the other lines", len(f.SessionReads), f.SessionTotals.ReadBytes)
	}
	for _, s := range f.SessionReads[4:6] {
		if s.GraphsLeft != -1 || s.ReadError != "" {
			t.Errorf("the line with no count of the graphs left is %+v, want graphs_left -1", s)
		}
	}
	for _, s := range f.SessionReads[6:] {
		if s.GraphsLeft != 2 || !strings.Contains(s.ReadError, "unexpected EOF") || s.ReadBytes != 0 || s.ReadMs != 0 {
			t.Errorf("the line with no count of its reads is %+v, want its read_error and no bytes", s)
		}
	}
}

func TestPrewarmRateLeavesOutTheReadsBeforeTheDatabasesLastStart(t *testing.T) {
	f, _, err := runPrewarmRateOn(t, prewarmSessionLog+`dispatch-a: time=2026-12-22T10:20:09.000Z level=INFO msg="dispatch: meaning vector prewarm session read" pass=3 session=0 scope=graphs sequential_bytes=8192 sequential_seconds=8 probe_bytes=0 probe_seconds=0 read_bytes=8192 read_ms=10 graphs_recorded=2 graphs_left=0
dispatch-b: time=2026-12-22T10:20:02.000Z level=INFO msg="dispatch: meaning vector prewarm session read" pass=3 session=0 scope=graphs sequential_bytes=8192 sequential_seconds=5 probe_bytes=0 probe_seconds=0 read_bytes=8192 read_ms=10 graphs_recorded=0 graphs_left=2
`, "-since", "2026-12-22T10:20:00.5Z")
	if err != nil {
		t.Fatal(err)
	}
	if len(f.SessionReads) != 1 || f.SessionTotals.ReadBytes != 8192 || f.ElapsedS != 8 || f.RateBytesPerS == nil || *f.RateBytesPerS != 1024 {
		t.Errorf("after a start at 10:20:00.5 the reads are %+v at %v bytes/s, want the one that began after it, 8192 bytes in 8 s", f.SessionReads, shown(f.RateBytesPerS))
	}
	if _, raw, err := runPrewarmRateOn(t, prewarmSessionLog, "-since", "2026-12-22T10:20:00Z"); err == nil || !strings.Contains(err.Error(), "10:20:00Z") || raw != nil {
		t.Errorf("a log with no read since the start gives %v and %q, want a refusal naming that start and no file", err, raw)
	}
}

func prewarmSessionLine(pod, at string, readBytes int) string {
	return fmt.Sprintf(`%s: time=%s level=INFO msg="dispatch: meaning vector prewarm session read" pass=3 session=0 scope=graphs sequential_bytes=%d sequential_seconds=4 probe_bytes=0 probe_seconds=0 read_bytes=%d read_ms=10 graphs_recorded=1 graphs_left=0`+"\n",
		pod, at, readBytes, readBytes)
}

func TestPrewarmRateWaitsForEachPodsFirstLineSinceTheStart(t *testing.T) {
	dir := t.TempDir()
	in, out := filepath.Join(dir, "prewarm-log.txt"), filepath.Join(dir, "prewarm-rate.json")
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(in, []byte(prewarmSessionLog+text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	first, second := prewarmSessionLine("dispatch-a", "2026-12-22T10:20:09Z", 8192), prewarmSessionLine("dispatch-b", "2026-12-22T10:20:12Z", 4096)
	clk := clocktest.New(time.Date(2026, 12, 22, 10, 20, 10, 0, time.UTC))
	write(first)
	ended := make(chan error, 1)
	go func() {
		ended <- prewarmRateCommand([]string{"-log", in, "-out", out, "-since", "2026-12-22T10:20:00Z", "-pods", "dispatch-a,dispatch-b", "-wait", "2m"}, clk)
	}()
	for _, text := range []string{first + second[:len(second)/2], first + second} {
		clk.AwaitArmed(t, "the wait for dispatch-b's line", 1)
		write(text)
		clk.Advance(time.Second)
	}
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
	var f prewarmRateOut
	if err := readJSONFile(out, &f); err != nil {
		t.Fatal(err)
	}
	if len(f.SessionReads) != 2 || f.SessionTotals.ReadBytes != 12288 || len(f.NoLineFrom) != 0 || f.WaitedS != 2 || f.WaitLimitS != 120 {
		t.Errorf("the record is %+v, want the two pods' reads since the start, 12288 bytes, after 2 s of at most 120", f)
	}
}

func TestPrewarmRateNamesEachPodWithoutALineSinceTheStart(t *testing.T) {
	for _, c := range []struct {
		name, log string
		reads     int
		silent    []string
	}{
		{"one of two", prewarmSessionLine("dispatch-a", "2026-12-22T10:20:09Z", 8192), 1, []string{"dispatch-b"}},
		{"none", "", 0, []string{"dispatch-a", "dispatch-b"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			in, out := filepath.Join(dir, "prewarm-log.txt"), filepath.Join(dir, "prewarm-rate.json")
			if err := os.WriteFile(in, []byte(prewarmSessionLog+c.log), 0o600); err != nil {
				t.Fatal(err)
			}
			start := time.Date(2026, 12, 22, 10, 20, 10, 0, time.UTC)
			clk := clocktest.New(start)
			clk.MoveAtEachArm(t)
			if err := prewarmRateCommand([]string{"-log", in, "-out", out, "-since", "2026-12-22T10:20:00Z", "-pods", "dispatch-a,dispatch-b", "-wait", "2500ms"}, clk); err != nil {
				t.Fatal(err)
			}
			var f prewarmRateOut
			if err := readJSONFile(out, &f); err != nil {
				t.Fatal(err)
			}
			if len(f.SessionReads) != c.reads || !slices.Equal(f.NoLineFrom, c.silent) || (f.RateBytesPerS == nil) != (c.reads == 0) || !clk.Now().Equal(start.Add(2500*time.Millisecond)) {
				t.Errorf("after %s the record is %+v, want %d reads and no line from %v after 2.5 s", clk.Now().Sub(start), f, c.reads, c.silent)
			}
		})
	}
	for _, args := range [][]string{{"-pods", "dispatch-a", "-wait", "1s"}, {"-since", "2026-12-22T10:20:00Z", "-wait", "1s"}} {
		if _, raw, err := runPrewarmRateOn(t, prewarmSessionLog, args...); err == nil || raw != nil {
			t.Errorf("prewarm-rate %v gives %v and %q, want a refusal and no file", args, err, raw)
		}
	}
}

// TestPrewarmRateRefusesALogOfBothForms: a log holding both d1c6e72b's pass-end lines and session
// lines is refused, naming both, with no file written and exit 4, where a log of no read exits 1.
func TestPrewarmRateRefusesALogOfBothForms(t *testing.T) {
	_, raw, err := runPrewarmRateOn(t, prewarmLogText+prewarmSessionLog)
	if err == nil || !strings.Contains(err.Error(), "dispatch: prewarmed meaning vector partitions; a search walks their graphs") ||
		!strings.Contains(err.Error(), "dispatch: meaning vector prewarm session read") || raw != nil {
		t.Errorf("a log of both forms gave %v and wrote %q, want a refusal naming both lines and no file", err, raw)
	}
	dir := t.TempDir()
	for log, want := range map[string]int{prewarmLogText + prewarmSessionLog: 4, "": 1} {
		in := filepath.Join(dir, "prewarm-log.txt")
		if err := os.WriteFile(in, []byte(log), 0o600); err != nil {
			t.Fatal(err)
		}
		var stdout, stderr bytes.Buffer
		if code, _ := runLoadgen([]string{"prewarm-rate", "-log", in, "-out", filepath.Join(dir, "prewarm-rate.json")}, &stdout, &stderr); code != want {
			t.Errorf("loadgen prewarm-rate of a log of %d bytes exited %d (%q), want %d", len(log), code, &stderr, want)
		}
	}
}

// TestPrewarmRateRefusesASessionLineItCannotRead: a session line missing a field, or with one that
// is not its kind of value, is refused by its line and field.
func TestPrewarmRateRefusesASessionLineItCannotRead(t *testing.T) {
	const line = `time=2026-12-22T10:00:00.000Z level=INFO msg="dispatch: meaning vector prewarm session read" pass=1 session=0 scope=graphs sequential_bytes=1 sequential_seconds=1 probe_bytes=0 probe_seconds=0 read_bytes=1 read_ms=1 graphs_recorded=0 graphs_left=0`
	for _, tc := range []struct{ line, want string }{
		{strings.Replace(line, " read_bytes=1", "", 1), "read_bytes"},
		{strings.Replace(line, "sequential_seconds=1", "sequential_seconds=soon", 1), "sequential_seconds"},
		{strings.Replace(line, "probe_bytes=0", "probe_bytes=-1", 1), "probe_bytes"},
		{strings.Replace(line, "scope=graphs", "scope=", 1), "scope"},
	} {
		_, raw, err := runPrewarmRateOn(t, "dispatch-a: some other line\n"+tc.line+"\n")
		if err == nil || !strings.Contains(err.Error(), "line 2") || !strings.Contains(err.Error(), tc.want) || raw != nil {
			t.Errorf("%s: prewarm-rate ended with %v and wrote %q, want a refusal naming line 2 and %s", tc.line, err, raw, tc.want)
		}
	}
}

// TestPrewarmRateRefusesAPassEndLineItCannotRead: a pass-end line missing a field, or with one that
// is not its kind of value, is refused by its line and field, never read as 0.
func TestPrewarmRateRefusesAPassEndLineItCannotRead(t *testing.T) {
	const end = `time=2026-12-22T10:00:00.000Z level=INFO msg="dispatch: prewarmed meaning vector partitions; a search walks their graphs" `
	for _, tc := range []struct{ line, want string }{
		{end + `warmed=[A] cold=[] windows=1 took=1s bound_passed=false`, "blocks"},
		{end + `warmed=[A] cold=[] blocks=many windows=1 took=1s bound_passed=false`, "blocks"},
		{end + `warmed=[A] cold=[] blocks=1 windows=1 took=soon bound_passed=false`, "took"},
		{end + `warmed=[A] cold=[] blocks=1 windows=1 took=-1s bound_passed=false`, "took"},
		{end + `warmed=A cold=[] blocks=1 windows=1 took=1s bound_passed=false`, "warmed"},
		{end + `warmed=[A] cold=[] blocks=1 windows=1 took=1s bound_passed=maybe`, "bound_passed"},
		{`{"time":"2026-12-22T10:00:00Z","msg":"dispatch: prewarmed meaning vector partitions; a search walks their graphs","warmed":[],"cold":[],"blocks":"1","windows":1,"took":"1s","bound_passed":false}`, "blocks"},
	} {
		_, raw, err := runPrewarmRateOn(t, "dispatch-5d9c: some other line\n"+tc.line+"\n")
		if err == nil || !strings.Contains(err.Error(), "line 2") || !strings.Contains(err.Error(), tc.want) || raw != nil {
			t.Errorf("%s: prewarm-rate ended with %v and wrote %q, want a refusal naming line 2 and %s", tc.line, err, raw, tc.want)
		}
	}
}

// TestPrewarmRateRefusesBadFlags: the flags are judged before the log is read.
func TestPrewarmRateRefusesBadFlags(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "prewarm-log.txt")
	if err := os.WriteFile(log, []byte(prewarmLogText), 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "prewarm-rate.json")
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"-out", out}, "-log"},
		{[]string{"-log", log}, "-out"},
		{[]string{"-log", log, "-out", out, "-block-bytes", "0"}, "-block-bytes"},
		{[]string{"-log", log, "-out", out, "extra"}, "extra"},
		{[]string{"-log", filepath.Join(dir, "absent.txt"), "-out", out}, "absent.txt"},
	} {
		if err := runPrewarmRate(tc.args); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("runPrewarmRate(%v): want an error naming %q, got %v", tc.args, tc.want, err)
		}
	}
	if _, err := os.Stat(out); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a refused command wrote %s", out)
	}
}
