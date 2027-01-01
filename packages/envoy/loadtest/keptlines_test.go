package main

import (
	"bufio"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

var keptT0 = time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)

func keptAt(d time.Duration) string { return keptT0.Add(d).Format(time.RFC3339Nano) }

func writeKeptLog(t *testing.T, dir, name string, lines ...string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func keptPeriodsOf(hourPods, afterPods []keptPod) []keptPeriod {
	return []keptPeriod{
		{Name: "hour", From: keptT0, To: keptT0.Add(time.Hour), Logs: finalLogPrefix, GapAfterS: 600, Pods: hourPods},
		{Name: "drain", From: keptT0.Add(time.Hour), To: keptT0.Add(time.Hour + 3*time.Minute), Logs: finalLogPrefix, Ends: keptPlannedStop, Pods: hourPods},
		{Name: "after_hour", From: keptT0.Add(time.Hour + 10*time.Minute), To: keptT0.Add(time.Hour + 40*time.Minute), Logs: afterHourLogPrefix,
			Starts: keptPlannedRestart, Pods: afterPods},
	}
}

func runKeptLines(t *testing.T, dir string, periods []keptPeriod) (keptLinesRecord, []map[string]string) {
	t.Helper()
	b, err := json.Marshal(periods)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, keptPeriodsFile), b, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := runKeptLinesCommand([]string{"-step", dir, "-periods", keptPeriodsFile}); err != nil {
		t.Fatalf("kept-lines: %v", err)
	}
	var rec keptLinesRecord
	raw, err := os.ReadFile(filepath.Join(dir, keptLinesFile))
	if err != nil || json.Unmarshal(raw, &rec) != nil {
		t.Fatalf("no readable %s: %v: %s", keptLinesFile, err, raw)
	}
	f, err := os.Open(filepath.Join(dir, keptLinesGzFile))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if rec.CompressedBytes != st.Size() {
		t.Errorf("compressed_bytes is %d, want the file's %d", rec.CompressedBytes, st.Size())
	}
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	var kept []map[string]string
	var bytes int64
	sc := bufio.NewScanner(zr)
	for sc.Scan() {
		bytes += int64(len(sc.Bytes())) + 1
		var m map[string]string
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatalf("a kept line is no object of strings: %v: %s", err, sc.Text())
		}
		kept = append(kept, m)
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if rec.Lines != len(kept) || rec.Bytes != bytes {
		t.Errorf("the record posts %d lines of %d bytes, want the file's %d of %d", rec.Lines, rec.Bytes, len(kept), bytes)
	}
	return rec, kept
}

// TestKeptLinesKeepsTheNamedLinesWithTheirFieldsAlone: from each period's pod logs, the kept lines
// are the issue creates' request lines that carry near_copy_step, each searchable write's commit and
// the keyword index's take of it, and the related-terms pass's end line, each with its time, its
// message and the fields named for it, and no other field; every other line, a request line with no
// near_copy_step and a line outside every period go.
func TestKeptLinesKeepsTheNamedLinesWithTheirFieldsAlone(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeKeptLog(t, dir, "final-metrics-dispatch-a1.log",
		`time=`+keptAt(-time.Minute)+` level=INFO msg="dispatch: committed a searchable write" kind=issue id=LGA-1 committed_at=2026-12-24T09:59:00Z`,
		`time=`+keptAt(time.Minute)+` level=INFO msg="dispatch: request" method=POST route=/api/v1/issues path=/api/v1/issues status=201 elapsed_ms=84 caller=private near_copy_step=checked near_copy_ms=12 related_check_step=answered related_check_ms=40 related_answer_ms=31`,
		`time=`+keptAt(2*time.Minute)+` level=INFO msg="dispatch: request" method=GET route=/api/v1/search status=200 elapsed_ms=9`,
		`time=`+keptAt(3*time.Minute)+` level=INFO msg="dispatch: committed a searchable write" kind=comment id=c-9 committed_at=2026-12-24T10:02:59.5Z tx=88`,
		`time=`+keptAt(3*time.Minute+time.Second)+` level=INFO msg="dispatch: the keyword index took a write" kind=comment id=c-9 committed_at=2026-12-24T10:02:59.5Z batch=4`,
		`time=`+keptAt(4*time.Minute)+` level=INFO msg="outbox: published 12"`,
		`time=`+keptAt(time.Hour+2*time.Minute)+` level=INFO msg="dispatch: search term statistics refreshed" projects=40 failed=0 items=120000 changes=35 swept=2 duration=41.237s`)
	rec, kept := runKeptLines(t, dir, keptPeriodsOf([]keptPod{{Pod: "dispatch-a1"}}, nil))
	want := []map[string]string{
		{"period": "hour", "pod": "dispatch-a1", "time": keptAt(time.Minute), "msg": "dispatch: request", "route": "/api/v1/issues", "status": "201", "elapsed_ms": "84",
			"near_copy_step": "checked", "near_copy_ms": "12", "related_check_step": "answered", "related_check_ms": "40", "related_answer_ms": "31"},
		{"period": "hour", "pod": "dispatch-a1", "time": keptAt(3 * time.Minute), "msg": "dispatch: committed a searchable write", "kind": "comment", "id": "c-9",
			"committed_at": "2026-12-24T10:02:59.5Z"},
		{"period": "hour", "pod": "dispatch-a1", "time": keptAt(3*time.Minute + time.Second), "msg": "dispatch: the keyword index took a write", "kind": "comment",
			"id": "c-9", "committed_at": "2026-12-24T10:02:59.5Z"},
		{"period": "drain", "pod": "dispatch-a1", "time": keptAt(time.Hour + 2*time.Minute), "msg": "dispatch: search term statistics refreshed", "projects": "40",
			"failed": "0", "items": "120000", "changes": "35", "swept": "2", "duration": "41.237s"},
	}
	if !reflect.DeepEqual(kept, want) {
		t.Fatalf("the kept lines are\n%v\nwant\n%v", kept, want)
	}
	if rec.ByMessage["dispatch: request"] != 1 || rec.ByMessage["dispatch: committed a searchable write"] != 1 || len(rec.TakenAfterRestart) != 0 {
		t.Errorf("the record posts %v by message and %v taken after a restart, want one of each line kept and none after a restart", rec.ByMessage, rec.TakenAfterRestart)
	}
}

// Where a job with old work ran in the measured hour, these lines are all that gives its minutes.
func TestKeptLinesKeepsThePassesOfTheJobsThatFindOldWorkOnACopy(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	pass := func(at time.Duration, lease string) string {
		return `time=` + keptAt(at) + ` level=INFO msg="dispatch duty: leased pass ran" lease=` + lease + ` due=` + keptAt(at-20*time.Second) + ` period=` + keptAt(at-time.Minute)
	}
	writeKeptLog(t, dir, "final-metrics-worker-a1.log", pass(time.Minute, "delivery-reconcile"), pass(2*time.Minute, "legion-facts"),
		pass(3*time.Minute, "suggestion-outcomes"), pass(4*time.Minute, "document-compaction"))
	_, kept := runKeptLines(t, dir, keptPeriodsOf([]keptPod{{Pod: "worker-a1"}}, nil))
	var want []map[string]string
	for _, p := range []struct {
		at    time.Duration
		lease string
	}{{time.Minute, "delivery-reconcile"}, {3 * time.Minute, "suggestion-outcomes"}, {4 * time.Minute, "document-compaction"}} {
		want = append(want, map[string]string{"period": "hour", "pod": "worker-a1", "time": keptAt(p.at), "msg": "dispatch duty: leased pass ran",
			"lease": p.lease, "due": keptAt(p.at - 20*time.Second)})
	}
	if !reflect.DeepEqual(kept, want) {
		t.Errorf("the kept lines are\n%v\nwant\n%v", kept, want)
	}
}

// TestKeptLinesNamesAGapAndNotThePlannedStopOrRestart: each pod's coverage of each period is posted.
// In the counted hour, whose request lines come by the thousand a second, a silence of more than its
// ten minutes in a serving pod's log is a gap: here from the hour's start to the pod's first line in
// it, and from its last to the hour's end. The drain's end at item 2's planned stop and the
// after-hour pod's start at its planned restart are named as planned, never as a gap; and a
// restarted pod whose follow ended long before the period's end, its container having restarted,
// has a gap from its last line to that end, naming the restart.
func TestKeptLinesNamesAGapAndNotThePlannedStopOrRestart(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeKeptLog(t, dir, "final-metrics-dispatch-a1.log",
		`time=`+keptAt(-10*time.Minute)+` level=INFO msg="dispatch: serving"`,
		`time=`+keptAt(20*time.Minute)+` level=INFO msg="dispatch: request" method=GET route=/api/v1/search status=200 elapsed_ms=9`,
		`time=`+keptAt(25*time.Minute)+` level=INFO msg="dispatch: request" method=GET route=/api/v1/search status=200 elapsed_ms=9`,
		`time=`+keptAt(time.Hour+2*time.Minute+30*time.Second)+` level=INFO msg="dispatch: final metrics"`)
	writeKeptLog(t, dir, "after-dispatch-b1.log",
		`time=`+keptAt(time.Hour+12*time.Minute)+` level=INFO msg="dispatch: serving"`,
		`time=`+keptAt(time.Hour+41*time.Minute)+` level=INFO msg="dispatch: final metrics"`)
	writeKeptLog(t, dir, "after-dispatch-b2.log",
		`time=`+keptAt(time.Hour+12*time.Minute)+` level=INFO msg="dispatch: serving"`,
		`time=`+keptAt(time.Hour+15*time.Minute)+` level=INFO msg="outbox: published 1"`)
	hourStart := keptT0.Add(-10 * time.Minute)
	restart := keptT0.Add(time.Hour + 12*time.Minute)
	rec, _ := runKeptLines(t, dir, keptPeriodsOf([]keptPod{{Pod: "dispatch-a1", StartedAt: &hourStart}},
		[]keptPod{{Pod: "dispatch-b1", StartedAt: &restart}, {Pod: "dispatch-b2", StartedAt: &restart, Restarts: 1}}))
	got := map[string]keptCoverage{}
	for _, c := range rec.Pods {
		got[c.Period+"/"+c.Pod] = c
	}
	hour := got["hour/dispatch-a1"]
	if hour.Covers || len(hour.Gaps) != 2 || !hour.Gaps[0].From.Equal(keptT0) || !hour.Gaps[0].To.Equal(keptT0.Add(20*time.Minute)) ||
		!hour.Gaps[1].From.Equal(keptT0.Add(25*time.Minute)) {
		t.Errorf("the counted hour's coverage of dispatch-a1 is %+v, want the silences from the hour's start to 10:20 and from 10:25 on named as gaps", hour)
	}
	drain := got["drain/dispatch-a1"]
	if !drain.Covers || len(drain.Gaps) != 0 || len(drain.Planned) != 1 || drain.Planned[0].What != keptPlannedStop {
		t.Errorf("the drain's coverage of dispatch-a1 is %+v, want it covered, its end the planned stop and no gap", drain)
	}
	b1 := got["after_hour/dispatch-b1"]
	if !b1.Covers || len(b1.Gaps) != 0 || len(b1.Planned) != 1 || b1.Planned[0].What != keptPlannedRestart || !b1.Planned[0].At.Equal(restart) {
		t.Errorf("the restart's coverage of dispatch-b1 is %+v, want it covered from its planned restart at %s, with no gap", b1, restart)
	}
	b2 := got["after_hour/dispatch-b2"]
	if b2.Covers || len(b2.Gaps) != 1 || !b2.Gaps[0].From.Equal(keptT0.Add(time.Hour+15*time.Minute)) || !b2.Gaps[0].To.Equal(keptT0.Add(time.Hour+40*time.Minute)) ||
		!strings.Contains(b2.Gaps[0].Why, "restarted") {
		t.Errorf("the restart's coverage of dispatch-b2 is %+v, want a gap from its last line to the period's end naming its container's restart", b2)
	}
}

// TestKeptLinesPostsAWriteTakenAfterTheRestartWithBothTimes: a write whose keyword index line comes
// in the period item 2's planned restart starts is posted as taken after a restart, with its commit
// time and the time it was taken; one taken in the counted hour is the hour's lag, and not posted.
func TestKeptLinesPostsAWriteTakenAfterTheRestartWithBothTimes(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeKeptLog(t, dir, "final-metrics-dispatch-a1.log",
		`time=`+keptAt(5*time.Minute)+` level=INFO msg="dispatch: the keyword index took a write" kind=issue id=LGA-1 committed_at=2026-12-24T10:04:58Z`)
	writeKeptLog(t, dir, "after-dispatch-b1.log",
		`time=`+keptAt(time.Hour+13*time.Minute)+` level=INFO msg="dispatch: the keyword index took a write" kind=comment id=c-7 committed_at=2026-12-24T10:59:59.9Z`)
	rec, _ := runKeptLines(t, dir, keptPeriodsOf([]keptPod{{Pod: "dispatch-a1"}}, []keptPod{{Pod: "dispatch-b1"}}))
	want := []keptTaken{{Pod: "dispatch-b1", Kind: "comment", ID: "c-7", CommittedAt: "2026-12-24T10:59:59.9Z", TakenAt: keptT0.Add(time.Hour + 13*time.Minute)}}
	if len(rec.TakenAfterRestart) != 1 || rec.TakenAfterRestart[0] != want[0] {
		t.Errorf("taken after a restart is %+v, want %+v alone", rec.TakenAfterRestart, want)
	}
}

// TestKeptLinesKeepsTheSwapsLinesInItsPeriod: the index swap is one more period, its pods' logs
// swap-<pod>.log. It keeps the swap's own lines with the fields named for them alone (a pod's start of
// the build, the build's two waits, the advisory lock's by the start of its message, the drop of an
// index a swap replaced with index and took, the build's failure with error and built) beside the
// lines every period keeps, and posts the number kept in each period. The pod the swap's kill deleted
// ends at that planned kill, no gap, and its replacement starts at its own start; a write the keyword
// index took in the swap is no write taken after item 2's restart.
func TestKeptLinesKeepsTheSwapsLinesInItsPeriod(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	from, kill, to := keptT0.Add(3*time.Hour), keptT0.Add(3*time.Hour+30*time.Minute), keptT0.Add(5*time.Hour)
	at := func(d time.Duration) string { return from.Add(d).Format(time.RFC3339Nano) }
	writeKeptLog(t, dir, "swap-dispatch-a1.log",
		`time=`+at(time.Minute)+` level=INFO msg="http: GET /readyz 200"`,
		`time=`+at(29*time.Minute)+` level=INFO msg="dispatch: the keyword index took a write" kind=comment id=c-9 committed_at=2026-12-24T13:28:59.5Z batch=2`)
	writeKeptLog(t, dir, "swap-dispatch-a2.log",
		`time=`+at(36*time.Minute)+` level=INFO msg="dispatch: the search indexes are missing; this process builds them in the background now that it is ready" indexes=1`,
		`time=`+at(37*time.Minute)+` level=INFO msg="dispatch: building a search index" index=search_items_search_next leftover=false`,
		`time=`+at(38*time.Minute)+` level=INFO msg="dispatch: meaning graph builds are running; the search index build waits for them" builds=2`,
		`time=`+at(39*time.Minute)+` level=INFO msg="dispatch: another session holds the search index build's advisory lock; this process waits" pid=4411`,
		`time=`+at(80*time.Minute)+` level=INFO msg="dispatch: dropping a search index a swap of definitions replaced or left" index=search_items_search_old took=0s why=old`,
		`time=`+at(81*time.Minute)+` level=INFO msg="dispatch: dropped a search index a swap of definitions replaced or left" index=search_items_search_old took=1.2s`,
		`time=`+at(90*time.Minute)+` level=ERROR msg="dispatch: the background build of the search indexes failed; trying again later" error="lock timeout" built=[] retry=1m0s`,
		`time=`+at(119*time.Minute)+` level=INFO msg="outbox: published 3"`)
	pods := []keptPod{{Pod: "dispatch-a1", StartedAt: &from, StoppedAt: &kill}, {Pod: "dispatch-a2", StartedAt: new(from.Add(35 * time.Minute))}}
	rec, kept := runKeptLines(t, dir, []keptPeriod{{Name: keptSwapPeriod, From: from, To: to, Logs: swapLogPrefix, Ends: keptPlannedStop, Pods: pods}})
	line := func(pod string, d time.Duration, msg string, fields ...string) map[string]string {
		m := map[string]string{"period": keptSwapPeriod, "pod": pod, "time": at(d), "msg": msg}
		for i := 0; i < len(fields); i += 2 {
			m[fields[i]] = fields[i+1]
		}
		return m
	}
	want := []map[string]string{
		line("dispatch-a1", 29*time.Minute, "dispatch: the keyword index took a write", "kind", "comment", "id", "c-9", "committed_at", "2026-12-24T13:28:59.5Z"),
		line("dispatch-a2", 36*time.Minute, "dispatch: the search indexes are missing; this process builds them in the background now that it is ready"),
		line("dispatch-a2", 38*time.Minute, "dispatch: meaning graph builds are running; the search index build waits for them"),
		line("dispatch-a2", 39*time.Minute, "dispatch: another session holds the search index build's advisory lock; this process waits"),
		line("dispatch-a2", 80*time.Minute, "dispatch: dropping a search index a swap of definitions replaced or left", "index", "search_items_search_old", "took", "0s"),
		line("dispatch-a2", 81*time.Minute, "dispatch: dropped a search index a swap of definitions replaced or left", "index", "search_items_search_old", "took", "1.2s"),
		line("dispatch-a2", 90*time.Minute, "dispatch: the background build of the search indexes failed; trying again later", "error", "lock timeout", "built", "[]"),
	}
	if !reflect.DeepEqual(kept, want) {
		t.Fatalf("the kept lines are\n%v\nwant\n%v", kept, want)
	}
	if rec.ByPeriod[keptSwapPeriod] != 7 || len(rec.TakenAfterRestart) != 0 {
		t.Errorf("the record posts %v kept by period and %v taken after a restart, want 7 in the swap's period and none", rec.ByPeriod, rec.TakenAfterRestart)
	}
	for _, c := range rec.Pods {
		planned := []keptPlanned{{At: to, What: keptPlannedStop}}
		if c.Pod == "dispatch-a1" {
			planned = []keptPlanned{{At: kill, What: keptPlannedKill}}
		}
		if !c.Covers || !reflect.DeepEqual(c.Planned, planned) {
			t.Errorf("%s's coverage of the swap is %+v, want it covered and planned %+v", c.Pod, c, planned)
		}
	}
}

// TestKeptLinesNamesASilenceAGapOnlyInALogThatServesRequests: in the counted hour a serving pod writes
// a request line for each request it serves, so a silence past gap_after_s between them is lines the
// follow missed, a gap. A worker pod under --layout split serves no request and can be silent for
// minutes with nothing missed: its longest silence is posted as a silence, and it covers the hour.
func TestKeptLinesNamesASilenceAGapOnlyInALogThatServesRequests(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	var serving, worker []string
	for at := -time.Minute; at <= time.Hour+time.Minute; at += 10 * time.Second {
		if at > 20*time.Minute && at < 20*time.Minute+90*time.Second {
			continue
		}
		serving = append(serving, `time=`+keptAt(at)+` level=INFO msg="dispatch: request" method=GET route=/api/v1/search status=200 elapsed_ms=9`)
		if at%(30*time.Second) == 0 && (at <= 30*time.Minute || at >= 35*time.Minute) {
			worker = append(worker, `time=`+keptAt(at)+` level=INFO msg="outbox: published 3"`)
		}
	}
	writeKeptLog(t, dir, "final-metrics-dispatch-a1.log", serving...)
	writeKeptLog(t, dir, "final-metrics-dispatch-worker-w1.log", worker...)
	rec, _ := runKeptLines(t, dir, []keptPeriod{{Name: "hour", From: keptT0, To: keptT0.Add(time.Hour), Logs: finalLogPrefix, GapAfterS: 60,
		Pods: []keptPod{{Pod: "dispatch-a1"}, {Pod: "dispatch-worker-w1"}}}})
	got := map[string]keptCoverage{}
	for _, c := range rec.Pods {
		got[c.Pod] = c
	}
	w := got["dispatch-worker-w1"]
	if !w.Covers || len(w.Gaps) != 0 || w.RequestLines != 0 || w.LongestSilence == nil || !w.LongestSilence.From.Equal(keptT0.Add(30*time.Minute)) ||
		!w.LongestSilence.To.Equal(keptT0.Add(35*time.Minute)) || w.LongestSilence.S != 300 {
		t.Errorf("the worker's coverage is %+v (longest silence %+v), want the hour covered, no request line, and its 5 minutes from 10:30 posted as its longest silence", w, w.LongestSilence)
	}
	a := got["dispatch-a1"]
	if a.Covers || len(a.Gaps) != 1 || !a.Gaps[0].From.Equal(keptT0.Add(20*time.Minute)) || !a.Gaps[0].To.Equal(keptT0.Add(20*time.Minute+90*time.Second)) ||
		a.RequestLines != 353 {
		t.Errorf("the serving pod's coverage is %+v, want 353 request lines and its 90 s between them from 10:20 named as a gap", a)
	}
}

type keptLogReads struct {
	mu       sync.Mutex
	opens    map[string]int
	heapsEnd []uint64
}

type keptLogRead struct {
	io.ReadCloser
	reads *keptLogReads
}

func (r keptLogRead) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	if errors.Is(err, io.EOF) {
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		r.reads.mu.Lock()
		r.reads.heapsEnd = append(r.reads.heapsEnd, m.HeapAlloc)
		r.reads.mu.Unlock()
	}
	return n, err
}

// TestKeptLinesReadsEachLogOnceHoldingNoneOfItsLines: the counted hour's logs hold a request line for
// each request served, millions an hour at ten times, in a Job's memory beside the run's others. So
// kept-lines reads each log once, line by line, and holds only the lines it keeps and what each
// period's coverage needs: the log the hour and the drain both read is opened once, and the live heap
// once its last line is read is far below the 40,000 lines it read.
//
//nolint:paralleltest // it replaces the package hook openKeptLog and reads the process's heap.
func TestKeptLinesReadsEachLogOnceHoldingNoneOfItsLines(t *testing.T) {
	dir := t.TempDir()
	const lines = 40000
	f, err := os.Create(filepath.Join(dir, "final-metrics-dispatch-a1.log"))
	if err != nil {
		t.Fatal(err)
	}
	w := bufio.NewWriter(f)
	for i := range lines {
		at := keptAt(time.Duration(i) * (time.Hour + 2*time.Minute) / lines)
		if i%100 == 0 {
			_, _ = fmt.Fprintf(w, "time=%s level=INFO msg=\"dispatch: committed a searchable write\" kind=comment id=c-%d committed_at=%s tx=%d\n", at, i, at, i)
			continue
		}
		_, _ = fmt.Fprintf(w, "time=%s level=INFO msg=\"dispatch: request\" method=GET route=/api/v1/issues/{key} path=/api/v1/issues/LGA-%d status=200 elapsed_ms=%d db_ms=3 caller=private user_agent=loadgen\n", at, i, i%97)
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	reads := &keptLogReads{opens: map[string]int{}}
	was := openKeptLog
	openKeptLog = func(path string) (io.ReadCloser, error) {
		reads.mu.Lock()
		reads.opens[filepath.Base(path)]++
		reads.mu.Unlock()
		f, err := was(path)
		if err != nil {
			return nil, err
		}
		return keptLogRead{ReadCloser: f, reads: reads}, nil
	}
	t.Cleanup(func() { openKeptLog = was })
	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	rec, _ := runKeptLines(t, dir, keptPeriodsOf([]keptPod{{Pod: "dispatch-a1"}}, nil))
	if want := map[string]int{"final-metrics-dispatch-a1.log": 1}; !reflect.DeepEqual(reads.opens, want) {
		t.Errorf("kept-lines opened %v, want the log the hour and the drain share once", reads.opens)
	}
	if rec.Lines != lines/100 {
		t.Errorf("kept %d lines, want the %d searchable writes", rec.Lines, lines/100)
	}
	const most = 8 << 20
	for _, heap := range reads.heapsEnd {
		if heap > before.HeapAlloc+most {
			t.Errorf("the live heap at the log's end is %d bytes, %d over the %d before kept-lines, want at most %d over: the log's lines are held",
				heap, heap-before.HeapAlloc, before.HeapAlloc, most)
		}
	}
	if len(reads.heapsEnd) != 1 {
		t.Errorf("the log was read to its end %d times, want once", len(reads.heapsEnd))
	}
}

// The log's last 15 minutes hold requests alone, so a reader without their counts would find that it ends early.
func TestTheSwapsReadersFindInItsLogWhatTheWholeLogHolds(t *testing.T) {
	t.Parallel()
	from, kill, to := keptT0.Add(3*time.Hour), keptT0.Add(3*time.Hour+20*time.Minute), keptT0.Add(5*time.Hour)
	lines := []string{"time=" + from.Add(time.Second).Format(time.RFC3339Nano) + ` level=INFO msg="dispatch: starting the index upkeep"`}
	requests, near := 0, 0
	for d := time.Minute; d < 20*time.Minute; d += 3 * time.Second {
		line := requestLineAt(from.Add(d), "POST", "/api/v1/issues", 201, 84)
		if requests%50 < 2 {
			line += " near_copy_step=checked near_copy_ms=12"
			near++
		}
		if requests%2 == 1 {
			line = jsonForm(t, line)
		}
		lines = append(lines, line)
		requests++
		if d == 5*time.Minute {
			lines = append(lines, "time="+from.Add(d).Format(time.RFC3339Nano)+` level=INFO msg="dispatch: index upkeep started" table=public.meaning_vectors_p_a statement=rebuild index=public.a_hnsw`)
		}
	}
	whole, swap := t.TempDir(), t.TempDir()
	writeKeptLog(t, whole, "swap-dispatch-a1.log", lines...)
	cmd := exec.Command("bash", "-c", `source cluster/cluster.sh && awk "$SWAP_LOG_LINES"`)
	cmd.Stdin = strings.NewReader(strings.Join(lines, "\n") + "\n")
	log, err := cmd.Output()
	if err != nil {
		t.Fatalf("cluster.sh's swap log: %v", err)
	}
	if err := os.WriteFile(filepath.Join(swap, "swap-dispatch-a1.log"), log, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(log), "/api/v1/issues"); got != near || near == 0 {
		t.Fatalf("the swap's log holds %d of the %d requests, want the %d near-copy ones alone", got, requests, near)
	}

	periods := []keptPeriod{{Name: keptSwapPeriod, From: from, To: to, Logs: swapLogPrefix, Ends: keptPlannedStop, Pods: []keptPod{{Pod: "dispatch-a1", StartedAt: &from, StoppedAt: &kill}}}}
	want, wantKept := runKeptLines(t, whole, periods)
	if len(want.Pods) != 1 || !want.Pods[0].Covers || want.Pods[0].RequestLines != requests || want.Lines != near {
		t.Fatalf("the whole log gives %+v, want the pod covered to its kill with its %d requests", want, requests)
	}
	got, gotKept := runKeptLines(t, swap, periods)
	if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(gotKept, wantKept) {
		t.Errorf("kept-lines reads from the swap's log\n%+v\nand from the whole one\n%+v", got, want)
	}
	upkeep, err := summarizeUpkeep([]string{filepath.Join(swap, "swap-dispatch-a1.log")})
	if err != nil {
		t.Fatal(err)
	}
	if len(upkeep.LoopStartedPods) != 1 || len(upkeep.Started) != 1 {
		t.Errorf("upkeep-lines reads from the swap's log %+v, want the loop's start and the statement started", upkeep)
	}
}

func TestKeptLinesReadsASwapsLogWhoseLastCountIsCutShort(t *testing.T) {
	t.Parallel()
	dir, from, to := t.TempDir(), keptT0, keptT0.Add(time.Minute)
	count := func(d time.Duration, n string) string {
		return "time=" + keptAt(d) + ` level=INFO msg="loadtest: request lines left out" count=` + n
	}
	writeKeptLog(t, dir, "swap-dispatch-a1.log", count(10*time.Second, "7"), count(20*time.Second, "5"), count(30*time.Second, ""))
	got, _ := runKeptLines(t, dir, []keptPeriod{{Name: keptSwapPeriod, From: from, To: to, Logs: swapLogPrefix, Pods: []keptPod{{Pod: "dispatch-a1", StartedAt: &from}}}})
	if len(got.Pods) != 1 || got.Pods[0].RequestLines != 12 {
		t.Errorf("the swap's log gives %+v, want the 12 requests of its whole counts", got.Pods)
	}
}
