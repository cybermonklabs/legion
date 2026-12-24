package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/logtest"
)

var afterHourT0 = time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)

type afterHourRead struct {
	table string
	at    time.Time
}

type fakeAfterHour struct {
	t       *testing.T
	at      time.Time
	items   func(time.Time) int64
	terms   func(time.Time) int64
	reads   []afterHourRead
	onSleep func(time.Time)
}

func (f *fakeAfterHour) count(_ context.Context, table string) (int64, error) {
	f.reads = append(f.reads, afterHourRead{table: table, at: f.at})
	switch table {
	case queueCountTable:
		return f.items(f.at), nil
	case searchTermQueueTable:
		return f.terms(f.at), nil
	}
	return 0, fmt.Errorf("the fake holds no table %s", table)
}

func (f *fakeAfterHour) close() {}

func (f *fakeAfterHour) now() time.Time { return f.at }

func (f *fakeAfterHour) sleep(ctx context.Context, d time.Duration) error {
	f.at = f.at.Add(d)
	if f.onSleep != nil {
		f.onSleep(f.at)
	}
	return ctx.Err()
}

func (f *fakeAfterHour) readsOf(table string) []time.Time {
	var at []time.Time
	for _, r := range f.reads {
		if r.table == table {
			at = append(at, r.at)
		}
	}
	return at
}

func constantRows(n int64) func(time.Time) int64 { return func(time.Time) int64 { return n } }

func drainedAt(when time.Time, before int64) func(time.Time) int64 {
	return func(at time.Time) int64 {
		if at.Before(when) {
			return before
		}
		return 0
	}
}

type afterHourCase struct {
	dir   string
	fake  *fakeAfterHour
	ready afterHourReady
	lines map[time.Time]string
	run   *afterHour
	lg    *logtest.Buffer
}

func newAfterHourCase(t *testing.T, items, terms func(time.Time) int64) *afterHourCase {
	t.Helper()
	c := &afterHourCase{dir: t.TempDir(), lines: map[time.Time]string{}, lg: &logtest.Buffer{}}
	started, ready := afterHourT0.Add(2*time.Minute), afterHourT0.Add(3*time.Minute)
	c.ready = afterHourReady{ScaleUpAt: afterHourT0, FirstPod: "dispatch-7c4f-x1", FirstStartedAt: &started, FirstReadyAt: &ready,
		StepStoppingAt: afterHourT0.Add(-6 * time.Minute), StepStoppedAt: afterHourT0.Add(-5 * time.Minute), CollectedAt: afterHourT0.Add(-30 * time.Second)}
	c.fake = &fakeAfterHour{t: t, at: afterHourT0, items: items, terms: terms}
	c.fake.onSleep = func(at time.Time) {
		if !at.Before(ready) {
			c.writeReady(t)
		}
		for when, line := range c.lines {
			if !at.Before(when) {
				c.logLine(t, "dispatch-7c4f-x1", line)
				delete(c.lines, when)
			}
		}
	}
	c.run = &afterHour{db: c.fake, now: c.fake.now, sleep: c.fake.sleep, logs: c.dir, ready: filepath.Join(c.dir, "after-ready.json"),
		bound: 20 * time.Minute, interval: 5 * time.Second, readyMax: 30 * time.Minute, lg: log.New(c.lg, "", 0)}
	return c
}

func (c *afterHourCase) writeReady(t *testing.T) {
	t.Helper()
	if _, err := os.Stat(c.run.ready); err == nil {
		return
	}
	b, err := json.Marshal(c.ready)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(c.run.ready, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func (c *afterHourCase) logLine(t *testing.T, pod, line string) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(c.dir, afterHourLogPrefix+pod+".log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(line + "\n"); err != nil {
		t.Fatal(err)
	}
}

func termPassLine(end time.Time, took string) string {
	return fmt.Sprintf(`time=%s level=INFO msg="dispatch: search term statistics refreshed" projects=40 failed=0 items=120000 changes=35 swept=2 duration=%s`,
		end.Format(time.RFC3339Nano), took)
}

// TestAfterHourCountsOnlyAPassThatStartedAfterTheFirstRestartedPodStarted: a pass's start is its
// end line's time less its duration. The first end line comes 30 s after the first restarted pod
// started, but its pass took 41.237 s, so it started before that pod and is posted as such, not
// counted; the next pass, which starts 9m30s after the pod, is the one counted: search_term_queue
// is read once it has ended, and the record posts how long it waited after the pod's start.
func TestAfterHourCountsOnlyAPassThatStartedAfterTheFirstRestartedPodStarted(t *testing.T) {
	t.Parallel()
	c := newAfterHourCase(t, drainedAt(afterHourT0.Add(4*time.Minute), 50), constantRows(7))
	started := *c.ready.FirstStartedAt
	early := started.Add(30 * time.Second)
	counted := started.Add(9*time.Minute + 30*time.Second)
	c.lines[early] = termPassLine(early, "41.237s")
	c.lines[counted.Add(12*time.Second)] = termPassLine(counted.Add(12*time.Second), "12s")
	rec := c.run.run(context.Background())

	if rec.Lost != "" || rec.Pass == nil {
		t.Fatalf("the record is lost %q with pass %+v (%s), want the second pass counted", rec.Lost, rec.Pass, c.lg.String())
	}
	if !rec.Pass.Start.Equal(counted) || rec.Pass.WaitedS != 570 || rec.Pass.Pod != "dispatch-7c4f-x1" || rec.Pass.Swept != "2" {
		t.Errorf("the counted pass is %+v, want the one that started at %s, 570 s after the first restarted pod, from its end line", rec.Pass, counted)
	}
	if len(rec.PassesBefore) != 1 || !rec.PassesBefore[0].Start.Equal(early.Add(-41237*time.Millisecond)) {
		t.Errorf("the passes posted as started before the restart are %+v, want the first, started 11.237 s before the pod", rec.PassesBefore)
	}
	q := rec.SearchTermQueue
	if q == nil || q.Count == nil || *q.Count != 7 || q.Mark != "" || q.At == nil || q.At.Before(counted.Add(12*time.Second)) {
		t.Fatalf("search_term_queue is %+v, want 7 read once the counted pass ended, unmarked", q)
	}
	if reads := c.fake.readsOf(searchTermQueueTable); len(reads) != 3 {
		t.Errorf("search_term_queue was read at %v, want before the restart, at the first ready pod and once after the counted pass", reads)
	}
}

// TestAfterHourCountsItsBoundFromTheFirstReadyPod: the queue never drains and no pass comes, so the
// reads run to the bound, which is 20 minutes from the moment the first restarted pod was ready, not
// from the scale-up or the job's own start; the counts are read there as they stand.
func TestAfterHourCountsItsBoundFromTheFirstReadyPod(t *testing.T) {
	t.Parallel()
	c := newAfterHourCase(t, constantRows(50), constantRows(7))
	c.ready.FirstReadyAt = new(afterHourT0.Add(8 * time.Minute))
	c.fake.onSleep = func(at time.Time) {
		if !at.Before(afterHourT0.Add(8 * time.Minute)) {
			c.writeReady(t)
		}
	}
	rec := c.run.run(context.Background())
	end := afterHourT0.Add(28 * time.Minute)
	if rec.BoundEnd == nil || !rec.BoundEnd.Equal(end) {
		t.Fatalf("the bound ends at %v, want %s, 20 minutes after the first ready pod", rec.BoundEnd, end)
	}
	items := c.fake.readsOf(queueCountTable)
	if last := items[len(items)-1]; last.Before(end) || last.After(end.Add(c.run.interval)) {
		t.Errorf("search_items_queue was last read at %s, want at the bound %s", last, end)
	}
	if rec.ReadsEndedAt == nil || rec.ReadsEndedAt.Before(end) {
		t.Errorf("the reads ended at %v, before the bound %s", rec.ReadsEndedAt, end)
	}
}

// TestAfterHourMarksEachCountReadAtTheBound: at the bound each count is posted as it stands, and
// marked: search_items_queue as not drained where it never reached 0, search_term_queue as read
// before a counted pass ended where none did. A count whose condition came in time is unmarked.
func TestAfterHourMarksEachCountReadAtTheBound(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		drains     bool
		pass       bool
		items      string
		terms      string
		itemsCount int64
	}{
		{name: "neither", items: afterHourMarkNotDrained, terms: afterHourMarkPassNotEnded, itemsCount: 50},
		{name: "drained, no pass", drains: true, terms: afterHourMarkPassNotEnded},
		{name: "a pass, never drained", pass: true, items: afterHourMarkNotDrained, itemsCount: 50},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			items := constantRows(50)
			if tc.drains {
				items = drainedAt(afterHourT0.Add(10*time.Minute), 50)
			}
			c := newAfterHourCase(t, items, constantRows(9))
			if tc.pass {
				end := c.ready.FirstStartedAt.Add(15 * time.Minute)
				c.lines[end] = termPassLine(end, "1m0s")
			}
			rec := c.run.run(context.Background())
			for _, q := range []struct {
				name string
				got  *afterHourQueue
				mark string
				n    int64
			}{{queueCountTable, rec.SearchItemsQueue, tc.items, tc.itemsCount}, {searchTermQueueTable, rec.SearchTermQueue, tc.terms, 9}} {
				if q.got == nil || q.got.Count == nil || *q.got.Count != q.n || q.got.Mark != q.mark {
					t.Errorf("%s is %+v, want %d marked %q", q.name, q.got, q.n, q.mark)
				}
			}
		})
	}
}

// TestAfterHourPostsTheCountsAroundTheRestart: both queues are counted before the scale-up and
// again at the first ready pod; a rise of search_term_queue between them is posted as a write at
// boot, and the record carries the collection's, the scale-down's, the restart's, the drain's and
// the pass's times.
func TestAfterHourPostsTheCountsAroundTheRestart(t *testing.T) {
	t.Parallel()
	ready := afterHourT0.Add(3 * time.Minute)
	terms := func(at time.Time) int64 {
		if at.Before(ready) {
			return 4
		}
		return 6
	}
	c := newAfterHourCase(t, drainedAt(afterHourT0.Add(7*time.Minute), 80), terms)
	end := c.ready.FirstStartedAt.Add(2 * time.Minute)
	c.lines[end] = termPassLine(end, "30s")
	rec := c.run.run(context.Background())
	if rec.AtReady == nil || *rec.Before.SearchTermQueue != 4 || *rec.AtReady.SearchTermQueue != 6 || *rec.Before.SearchItemsQueue != 80 ||
		rec.WriteAtBoot == nil || !*rec.WriteAtBoot {
		t.Fatalf("before %+v and at the first ready pod %+v, write at boot %v; want 4 then 6 queued terms, a write at boot", rec.Before, rec.AtReady, rec.WriteAtBoot)
	}
	want := afterHourTimes{ScaleDownS: new(60.0), CollectionS: new(270.0), RestartS: new(180.0), DrainS: new(240.0), PassS: new(30.0), PassWaitS: new(90.0)}
	got := rec.Times
	for _, p := range []struct {
		name      string
		got, want *float64
	}{{"scale_down_s", got.ScaleDownS, want.ScaleDownS}, {"collection_s", got.CollectionS, want.CollectionS}, {"restart_s", got.RestartS, want.RestartS},
		{"drain_s", got.DrainS, want.DrainS}, {"pass_s", got.PassS, want.PassS}, {"pass_wait_s", got.PassWaitS, want.PassWaitS}} {
		if p.got == nil || *p.got != *p.want {
			t.Errorf("times.%s is %v, want %v", p.name, p.got, *p.want)
		}
	}
}

// TestAfterHourPostsItemTwoLostWithTheStartsCause: where no restarted pod was ready within the
// start's own bound, the ready file names that cause; the record is lost with it, keeps the counts
// read before the scale-up, and reads nothing more.
func TestAfterHourPostsItemTwoLostWithTheStartsCause(t *testing.T) {
	t.Parallel()
	c := newAfterHourCase(t, constantRows(50), constantRows(7))
	why := "no restarted Dispatch pod was ready within the start's own bound, 900 s from the scale-up at 2026-12-24T10:00:00Z"
	c.ready = afterHourReady{Lost: why, ScaleUpAt: afterHourT0}
	c.writeReady(t)
	rec := c.run.run(context.Background())
	if rec.Lost != why || rec.Before.SearchItemsQueue == nil || rec.AtReady != nil || rec.SearchItemsQueue != nil || rec.SearchTermQueue != nil {
		t.Fatalf("the record is %+v, want lost %q with the counts before the scale-up alone", rec, why)
	}
	if n := len(c.fake.reads); n != 2 {
		t.Errorf("item 2 lost read the queues %d times, want the 2 reads before the scale-up", n)
	}
	if !strings.Contains(c.lg.String(), afterHourBeforeLine) {
		t.Errorf("the job's log %q holds no %q, which cluster.sh waits for before the scale-up", c.lg.String(), afterHourBeforeLine)
	}
}
