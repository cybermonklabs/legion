package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	testCacheStep    = 15 << 30
	testWarmUpBefore = 20 * time.Minute
	testWarmUpMin    = 30 * time.Minute
	testWarmUpMax    = 2 * time.Hour
	testWarmUpLook   = time.Minute
	testMetricLate   = 3

	testWarmUpRun      = "c1a2c-d1-w1-r1"
	testPlainRun       = "c1a2c-d1-w1-r2"
	testWarmUpInstance = "example-scratch-" + testWarmUpRun + "-a1b2c3"
)

func testCachePoints(from time.Time, minutes int, size func(minute int) float64) []cloudsqlPoint {
	points := make([]cloudsqlPoint, 0, minutes)
	for m := 1; m <= minutes; m++ {
		points = append(points, cloudsqlPoint{At: from.Add(time.Duration(m) * time.Minute), Value: size(m)})
	}
	return points
}

func testCacheStands(bytes float64) func(int) float64 {
	return func(int) float64 { return bytes }
}

func testCacheGrows(to float64, steps int) func(int) float64 {
	return func(minute int) float64 { return to - float64(max(0, steps-minute))*testCacheStep }
}

func testCacheStepsEach20(minute int) float64 { return float64(1+minute/20) * testCacheStep }

func TestADataCacheSettlesByItsLastStepAndNotByAFlatMinute(t *testing.T) {
	t.Parallel()
	first := time.Date(2026, 12, 29, 4, 42, 0, 0, time.UTC)
	fourSteps := func(minute int) float64 {
		size := 0.0
		for _, m := range []int{1, 19, 31, 43} {
			if minute >= m {
				size += testCacheStep
			}
		}
		return size
	}
	for minute := 11; minute <= 44; minute++ {
		at := first.Add(time.Duration(minute) * time.Minute)
		r, err := readDataCachePoints(testCachePoints(first, minute, fourSteps), at)
		if err != nil || r.settled() {
			t.Errorf("at %s the cache of four steps reads %+v with %v, want it read and not settled", stampUTC(at), r, err)
		}
	}
	r, err := readDataCachePoints(testCachePoints(first, 44, fourSteps), first.Add(44*time.Minute))
	if err != nil || r.SizeBytes != 60<<30 || r.StepBytes != testCacheStep || r.SinceStepS != 60 {
		t.Errorf("at 05:26Z the four steps read %+v with %v, want 60 GiB, a step of 15 GiB and 60 s since the last", r, err)
	}

	for _, c := range []struct {
		name          string
		size          func(int) float64
		newest, clock int
		settled       bool
		fails         string
	}{
		{name: "600 GB, 26 minutes after its last step", size: testCacheGrows(600e9, 35), newest: 61, clock: 61},
		{name: "600 GB, 27 minutes after its last step", size: testCacheGrows(600e9, 35), newest: 62, clock: 62, settled: true},
		{name: "600 GB, its newest point 26 minutes after its last step and the clock 29", size: testCacheGrows(600e9, 35), newest: 61, clock: 64},
		{name: "600 GB, its newest point 11 minutes old", size: testCacheGrows(600e9, 35), newest: 80, clock: 91, fails: "older than 10m0s"},
		{name: "no point", size: testCacheStands(600e9), clock: 60, fails: "no point"},
		{name: "a fall from 2000 GB to 60 GiB", size: func(minute int) float64 {
			if minute < 40 {
				return 2000e9
			}
			return 60 << 30
		}, newest: 80, clock: 80},
		{name: "600 GB in steps of 1 GiB, a minute after the last", size: func(minute int) float64 { return 600e9 - float64(max(0, 35-minute))*(1<<30) }, newest: 36, clock: 36},
		{name: "600 GB in steps of 1 GiB, 2 minutes after the last", size: func(minute int) float64 { return 600e9 - float64(max(0, 35-minute))*(1<<30) }, newest: 37, clock: 37, settled: true},
		{name: "an empty cache", size: testCacheStands(0), newest: 119, clock: 119},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, err := readDataCachePoints(testCachePoints(first, c.newest, c.size), first.Add(time.Duration(c.clock)*time.Minute))
			if c.fails != "" {
				if err == nil || !strings.Contains(err.Error(), c.fails) {
					t.Errorf("the series reads %+v with %v, want an error holding %q", r, err, c.fails)
				}
				return
			}
			if err != nil || r.settled() != c.settled {
				t.Errorf("the series reads %+v, settled %t, with %v, want settled %t", r, r.settled(), err, c.settled)
			}
		})
	}
}

type warmUpCluster struct {
	*fakeCampaignCluster
	files       map[string]time.Time
	touches     map[string]int
	byHand      time.Duration
	died        time.Duration
	crashBefore bool
	crashAfter  bool
}

func (w *warmUpCluster) start(name string) time.Time {
	return w.jobs[name].createdAt.Add(testWarmUpBefore)
}

func (w *warmUpCluster) end(name string) (time.Time, string) {
	start := w.start(name)
	if file, touched := w.files[name]; touched && file.Before(start.Add(testWarmUpMax)) {
		return maxTime(file, start.Add(testWarmUpMin)).Add(testWarmUpLook), endedByFile
	}
	return start.Add(testWarmUpMax), warmupEndedByBound
}

func (w *warmUpCluster) Status(ctx context.Context, name string) (campaignJobStatus, error) {
	if name != testWarmUpRun {
		return w.fakeCampaignCluster.Status(ctx, name)
	}
	if at := w.start(name).Add(w.byHand); w.byHand > 0 && !w.clock.now().Before(at) && w.files[name].IsZero() {
		w.files[name] = at
	}
	end, _ := w.end(name)
	if w.died > 0 {
		end = w.start(name).Add(w.died)
	}
	if w.clock.now().Before(end) {
		return campaignJobStatus{State: jobRunning}, nil
	}
	return w.fakeCampaignCluster.Status(ctx, name)
}

func (w *warmUpCluster) Warmup(_ context.Context, name string) (campaignWarmupLook, error) {
	if name != testWarmUpRun {
		w.t.Errorf("the campaign looked for a warm-up of the Job %s, whose shape has no data cache", name)
		return campaignWarmupLook{}, nil
	}
	now, start := w.clock.now(), w.start(name)
	if now.Before(start) {
		return campaignWarmupLook{Step: "shape"}, nil
	}
	look := campaignWarmupLook{Step: "shape", Instance: testWarmUpInstance, StartedAt: start, EndFile: !w.files[name].IsZero()}
	if end, by := w.end(name); w.died == 0 && !now.Before(end) {
		look.EndedAt, look.EndedBy = end, by
	}
	return look, nil
}

func (w *warmUpCluster) EndWarmup(_ context.Context, name string) error {
	st, err := readCampaignState(w.state)
	if err != nil {
		w.t.Error(err)
		return err
	}
	if kept := jobOfName(st, name).Warmup; kept == nil || kept.SettledAt == nil {
		w.t.Errorf("the campaign ended the warm-up of %s before its state kept why: %+v", name, kept)
	}
	if w.crashBefore {
		w.crashBefore = false
		return errFakeCampaignCrash
	}
	if now, start := w.clock.now(), w.start(name); now.Before(start.Add(testWarmUpMin)) {
		w.t.Errorf("the campaign ended the warm-up of %s %s after its start, before its minimum of %s", name, now.Sub(start), testWarmUpMin)
	}
	w.touches[name]++
	w.files[name] = w.clock.now()
	if w.crashAfter {
		w.crashAfter = false
		return errFakeCampaignCrash
	}
	return nil
}

type warmUpMonitoring struct {
	t     *testing.T
	kube  *warmUpCluster
	size  func(minute int) float64
	fault func(minute int) string
	reads []int
}

const (
	testFaultRefused = "refused"
	testFaultEmpty   = "empty"
	testFaultStopped = "stopped"
	testFaultFrom    = 40
)

func (m *warmUpMonitoring) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	q, start := r.URL.Query(), m.kube.start(testWarmUpRun)
	to, err := time.Parse(time.RFC3339, q.Get("interval.endTime"))
	if err != nil || q.Get("filter") != cloudsqlFilter("cloudsql.googleapis.com/database/data_cache/bytes_used", "example-project:"+testWarmUpInstance) ||
		q.Get("interval.startTime") != stampUTC(start) || q.Get("aggregation.perSeriesAligner") != "ALIGN_MAX" || q.Get("aggregation.alignmentPeriod") != "60s" {
		m.t.Errorf("the campaign read %s, want the size of the run's own data cache by minute from its replay's start %s, each minute's highest", r.URL, stampUTC(start))
		http.Error(w, "no such series", http.StatusNotFound)
		return
	}
	minute := int(to.Sub(start) / time.Minute)
	m.reads = append(m.reads, minute)
	newest, fault := minute-testMetricLate, ""
	if m.fault != nil {
		fault = m.fault(minute)
	}
	switch fault {
	case testFaultRefused:
		http.Error(w, "Permission monitoring.timeSeries.list denied", http.StatusForbidden)
		return
	case testFaultEmpty:
		_, _ = io.WriteString(w, "{}")
		return
	case testFaultStopped:
		newest = min(newest, testFaultFrom)
	}
	_, _ = io.WriteString(w, cloudsqlSeriesAnswer(cloudsqlDataCacheUsedMetric, true, "", testCachePoints(start, newest, m.size)...))
}

type warmUpCampaign struct {
	t          *testing.T
	dir        string
	table      shapeTable
	kube       *warmUpCluster
	monitoring *warmUpMonitoring
	url        string
	out        bytes.Buffer
}

func newWarmUpCampaign(t *testing.T, size func(minute int) float64) *warmUpCampaign {
	t.Helper()
	dir, clock := t.TempDir(), &fakeCampaignClock{at: testCampaignSnapshot.Add(10 * time.Hour)}
	table, err := readShapeTable(writeShapeTable(t, t.TempDir(), testShapeTable()))
	if err != nil {
		t.Fatal(err)
	}
	st := &campaignState{Schema: campaignSchema, Config: campaignConfig{DryRun: true, Project: "example-project", Warmup: campaignDuration(testWarmUpMin)},
		Dumps: []*campaignDump{{Index: 1, Snapshot: testCampaignSnapshot, Copies: []*campaignCopy{{Key: tableCopyPrepared, Role: campaignRolePrepare, Instance: "example-scratch-prep"}}}}}
	cluster := &fakeCampaignCluster{t: t, state: dir, clock: clock, polls: 10, jobs: map[string]*fakeCampaignJob{}, resumes: map[string]time.Time{}}
	for name, shape := range map[string]string{testWarmUpRun: "ep-32-cache", testPlainRun: "alone-32"} {
		args := []string{campaignRoleShape, "--prepared", "example-scratch-prep", "--instance-part", name, "--wave", "1", "--run-kind", "first", "--pause-after-measured", "--pause-max", "10h"}
		st.Jobs = append(st.Jobs, &campaignJob{Name: name, Role: campaignRoleShape, Dump: 1, Wave: 1, Shape: shape, Kind: shapeKindFirst, State: jobRunning,
			Args: args, Dir: filepath.Join(dir, "runs", name), CreatedAt: clock.now()})
		cluster.jobs[name] = &fakeCampaignJob{args: args, role: campaignRoleShape, shape: shape, kind: shapeKindFirst, outcome: "long-later-steps", createdAt: clock.now(), snapshot: testCampaignSnapshot}
	}
	if err := writeIndentedJSON(filepath.Join(dir, campaignStateFile), st); err != nil {
		t.Fatal(err)
	}
	kube := &warmUpCluster{fakeCampaignCluster: cluster, files: map[string]time.Time{}, touches: map[string]int{}}
	m := &warmUpMonitoring{t: t, kube: kube, size: size}
	srv := httptest.NewServer(m)
	t.Cleanup(srv.Close)
	return &warmUpCampaign{t: t, dir: dir, table: table, kube: kube, monitoring: m, url: srv.URL}
}

func (w *warmUpCampaign) drive() error {
	w.t.Helper()
	st, err := readCampaignState(w.dir)
	if err != nil {
		w.t.Fatal(err)
	}
	c := &campaign{dir: w.dir, st: st, table: w.table, kube: w.kube, records: testRecordsOf(w.t, w.dir, "c1a2c"), now: w.kube.clock.now, sleep: w.kube.clock.sleep,
		poll: time.Minute, out: &w.out, monitoring: w.url, tokens: cloudsqlTestTokens}
	j := jobOfName(st, testWarmUpRun)
	if err := c.drive(w.t.Context(), st.Jobs, 6, func() bool { return j.Resumed }); err != nil {
		return err
	}
	return c.recordRun(j)
}

func (w *warmUpCampaign) warmup() *campaignWarmup {
	w.t.Helper()
	st, err := readCampaignState(w.dir)
	if err != nil {
		w.t.Fatal(err)
	}
	if plain := jobOfName(st, testPlainRun).Warmup; plain != nil {
		w.t.Errorf("the state keeps the warm-up %+v of a run whose shape has no data cache", plain)
	}
	return jobOfName(st, testWarmUpRun).Warmup
}

type testWarmUpEnd struct {
	by              string
	after           time.Duration
	touches         int
	size, sinceStep float64
}

var testSettledAt600GB = testWarmUpEnd{by: "settled", after: 65*time.Minute + testWarmUpLook, touches: 1, size: 600e9, sinceStep: 27 * 60}

func (w *warmUpCampaign) check(want testWarmUpEnd) {
	w.t.Helper()
	got, touches := w.warmup(), w.kube.touches[testWarmUpRun]
	if got == nil || got.EndedAt == nil || got.Reading == nil {
		w.t.Fatalf("the state keeps the warm-up %+v, want its end and its reading; the campaign printed:\n%s", got, &w.out)
	}
	if after := got.EndedAt.Sub(w.kube.start(testWarmUpRun)); got.EndedBy != want.by || after != want.after || got.Reading.SizeBytes != want.size || got.Reading.SinceStepS != want.sinceStep || touches != want.touches {
		w.t.Errorf("the warm-up ended by %q %s after its start at %.0f bytes, %.0f s after the last step, with %d touches, want %+v",
			got.EndedBy, after, got.Reading.SizeBytes, got.Reading.SinceStepS, touches, want)
	}
	rec, _, err := readStepFile[shapeRunRecord](filepath.Join(w.dir, "runs", testWarmUpRun, shapeRunRecordFile), "run record", "a run record", false)
	if err != nil || !reflect.DeepEqual(rec.DataCacheWarmup, got) {
		w.t.Errorf("%s keeps the warm-up %+v with %v, want the state's %+v", shapeRunRecordFile, rec.DataCacheWarmup, err, got)
	}
}

func testFaultsFrom(fault string, spans ...[2]int) func(int) string {
	return func(minute int) string {
		if slices.ContainsFunc(spans, func(s [2]int) bool { return minute >= s[0] && minute < s[1] }) {
			return fault
		}
		return ""
	}
}

func TestCampaignEndsAWarmUpOnceItsDataCacheSettled(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		size func(int) float64
		want testWarmUpEnd
	}{
		{"it grows to 600 GB in 35 minutes", testCacheGrows(600e9, 35), testSettledAt600GB},
		{"it settled before the minimum", testCacheStands(2000e9),
			testWarmUpEnd{by: "settled", after: testWarmUpMin + testWarmUpLook, touches: 1, size: 2000e9, sinceStep: 26 * 60}},
		{"it takes a step every 20 minutes", testCacheStepsEach20,
			testWarmUpEnd{by: "limit", after: testWarmUpMax, size: 90 << 30, sinceStep: 17 * 60}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			w := newWarmUpCampaign(t, c.size)
			if err := w.drive(); err != nil {
				t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &w.out)
			}
			w.check(c.want)
			if least := slices.Min(w.monitoring.reads); least < int(testWarmUpMin/time.Minute) {
				t.Errorf("the campaign read the cache's size %d minutes after the replay's start, before the minimum passed", least)
			}
			if said := fmt.Sprintf("%.1f GiB, no step for %.0f min", c.want.size/(1<<30), c.want.sinceStep/60); !strings.Contains(w.out.String(), said) {
				t.Errorf("the campaign did not log its reading of %s; it printed:\n%s", said, &w.out)
			}
		})
	}
}

func TestCampaignWaitsForAPersonWhereADataCachesSizeIsUnreadForTenMinutes(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		fault  string
		stops  int
		answer string
	}{
		{testFaultRefused, testFaultFrom + 10, "Permission monitoring.timeSeries.list denied"},
		{testFaultEmpty, testFaultFrom + 10, "no point"},
		{testFaultStopped, testFaultFrom + 11, "older than 10m0s"},
	} {
		t.Run(c.fault, func(t *testing.T) {
			t.Parallel()
			w := newWarmUpCampaign(t, testCacheGrows(600e9, 35))
			w.monitoring.fault = testFaultsFrom(c.fault, [2]int{testFaultFrom, 1000})
			err := w.drive()
			if !errors.Is(err, errCampaignWaits) {
				t.Fatalf("the campaign ended with %v, want it to wait for a person; it printed:\n%s", err, &w.out)
			}
			for _, want := range []string{testWarmUpInstance, "data_cache/bytes_used", c.answer, "-resume"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the campaign stopped with %q, which does not name %q", err, want)
				}
			}
			if last := w.monitoring.reads[len(w.monitoring.reads)-1]; last != c.stops || w.warmup() != nil || len(w.kube.touches) != 0 {
				t.Errorf("the campaign stopped at minute %d with the warm-up %+v and the touches %v, want minute %d and neither", last, w.warmup(), w.kube.touches, c.stops)
			}
			w.monitoring.fault = nil
			if err := w.drive(); err != nil {
				t.Fatalf("the campaign, resumed with the size readable again, ended with %v; it printed:\n%s", err, &w.out)
			}
			w.check(testSettledAt600GB)
		})
	}
}

func TestCampaignReadsADataCachesSizeAgainAfterAFailedRead(t *testing.T) {
	t.Parallel()
	w := newWarmUpCampaign(t, testCacheGrows(600e9, 35))
	w.monitoring.fault = testFaultsFrom(testFaultRefused, [2]int{32, 41}, [2]int{42, 51})
	if err := w.drive(); err != nil {
		t.Fatalf("the campaign ended with %v after 9 minutes of refused reads, one read and 9 more; it printed:\n%s", err, &w.out)
	}
	w.check(testSettledAt600GB)
}

func TestCampaignRecordsAWarmUpThatEndedUnread(t *testing.T) {
	t.Parallel()
	w := newWarmUpCampaign(t, testCacheStepsEach20)
	w.monitoring.fault = testFaultsFrom(testFaultRefused, [2]int{115, 1000})
	if err := w.drive(); err != nil {
		t.Fatalf("the campaign ended with %v, want it to go on past a warm-up that ended at its limit; it printed:\n%s", err, &w.out)
	}
	if got := w.warmup(); got == nil || got.EndedBy != "limit" || got.Reading != nil || !strings.Contains(got.Unread, "Permission monitoring.timeSeries.list denied") {
		t.Errorf("the state keeps the warm-up %+v, want its end at the limit and why its size is unread", got)
	}
}

func TestAResumedCampaignKeepsTheWarmUpItEnded(t *testing.T) {
	t.Parallel()
	for name, crash := range map[string]func(*warmUpCluster){
		"lost before the touch": func(w *warmUpCluster) { w.crashBefore = true },
		"lost after the touch":  func(w *warmUpCluster) { w.crashAfter = true },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWarmUpCampaign(t, testCacheGrows(600e9, 35))
			crash(w.kube)
			if err := w.drive(); !errors.Is(err, errFakeCampaignCrash) {
				t.Fatalf("the campaign ended with %v, want it lost at the touch; it printed:\n%s", err, &w.out)
			}
			before := w.warmup()
			if err := w.drive(); err != nil {
				t.Fatalf("the resumed campaign ended with %v; it printed:\n%s", err, &w.out)
			}
			if after := w.warmup(); before == nil || after == nil || before.SettledAt == nil || !reflect.DeepEqual(after.SettledAt, before.SettledAt) {
				t.Errorf("the campaign lost at the touch kept the warm-up %+v and the resumed one %+v, want one time it settled", before, after)
			}
			w.check(testSettledAt600GB)
		})
	}
}

func TestCampaignTouchesNoFileThatAPersonTouched(t *testing.T) {
	t.Parallel()
	w := newWarmUpCampaign(t, testCacheStepsEach20)
	w.kube.byHand = 50 * time.Minute
	if err := w.drive(); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &w.out)
	}
	w.check(testWarmUpEnd{by: "by_hand", after: 50*time.Minute + testWarmUpLook, size: 45 << 30, sinceStep: 8 * 60})
}

func TestCampaignGoesOnPastAReplayThatDiedInItsWarmUp(t *testing.T) {
	t.Parallel()
	w := newWarmUpCampaign(t, testCacheStepsEach20)
	w.kube.died = 10 * time.Minute
	if err := w.drive(); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &w.out)
	}
	if paused := w.kube.clock.now().Sub(w.kube.start(testWarmUpRun)); paused > w.kube.died+time.Minute {
		t.Errorf("the campaign resumed a run whose replay died in its warm-up %s after that replay's start, want it at its first pause, a look after the replay died", paused)
	}
}

func TestCampaignReadsAndEndsAWarmUpInTheRunnersFiles(t *testing.T) {
	root := t.TempDir()
	step := filepath.Join(root, "work", "steps", "shape")
	if err := os.MkdirAll(step, 0o755); err != nil {
		t.Fatal(err)
	}
	put := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	put(filepath.Join(root, "kubectl"), `#!/usr/bin/env bash
shift 2
case "$1 $3 $4" in
  "get -l job-name=c1-d1-w1-r1-runner") echo runner-x7k2p; exit ;;
  "get "*) exit ;;
esac
[ "$2 $3 $4 $5 $6 $7" = "runner-x7k2p -c runner -- sh -c" ] || { echo "error: unexpected call $*" >&2; exit 1; }
exec sh -c "${8//\/work\//`+root+`/work/}"
`)
	if err := os.Chmod(filepath.Join(root, "kubectl"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", root+string(os.PathListSeparator)+os.Getenv("PATH"))
	k := kubeCampaignCluster{cfg: campaignConfig{Namespace: "example"}}
	const run = "c1-d1-w1-r1"
	look := func() campaignWarmupLook {
		t.Helper()
		l, err := k.Warmup(t.Context(), run)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	if l, err := k.Warmup(t.Context(), "c1-d1-w1-r2"); err != nil || l != (campaignWarmupLook{}) {
		t.Errorf("a run with no runner answers the warm-up %+v with %v, want none", l, err)
	}
	if l := look(); l != (campaignWarmupLook{}) {
		t.Errorf("a runner with no step answers the warm-up %+v, want none", l)
	}
	put(filepath.Join(root, "work", "steps", "current"), "shape\n")
	put(filepath.Join(step, "instance.json"), "{\n  \"name\": \"example-scratch-1\",\n  \"dataCacheEnabled\": true\n}\n")
	if l := look(); l.Step != "shape" || l.Instance != "example-scratch-1" || !l.StartedAt.IsZero() {
		t.Errorf("a step whose replay has not started answers %+v, want its step and instance and no start", l)
	}

	source, err := os.ReadFile("run.go")
	if err != nil {
		t.Fatal(err)
	}
	const startLine = "warm-up: %s to %s, ending at the first look for %s, every %s from its minimum on, that finds it"
	const endLine = "window %s to %s: the warm-up ended after %s, by its %s"
	for _, line := range []string{startLine, endLine} {
		if !strings.Contains(string(source), "lg.Printf("+fmt.Sprintf("%q", line)) {
			t.Fatalf("loadgen run no longer logs %q, which the campaign reads", line)
		}
	}
	now := time.Date(2026, 12, 29, 4, 42, 17, 250e6, time.UTC)
	started := now
	logf, err := os.Create(filepath.Join(step, "run.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = logf.Close() }()
	lg := newLoggerAt(func() time.Time { return now }, "run", logf)
	lg.Printf("config: step=shape warmup=2h0m0s")
	lg.Printf(startLine, testWarmUpMin, testWarmUpMax, "/work/steps/shape/warmup-done", endFilePoll)
	if l := look(); !l.StartedAt.Equal(started) || l.EndFile || !l.EndedAt.IsZero() {
		t.Errorf("a warm-up under way answers %+v, want its start %s and no end", l, started)
	}

	file := filepath.Join(step, "warmup-done")
	if err := k.EndWarmup(t.Context(), run); err != nil {
		t.Fatal(err)
	}
	touched := started.Add(-time.Hour)
	if err := os.Chtimes(file, touched, touched); err != nil {
		t.Fatalf("the campaign ended the warm-up and left no file: %v", err)
	}
	if err := k.EndWarmup(t.Context(), run); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	if !info.ModTime().Equal(touched) {
		t.Errorf("a second call moved the file's time from %s to %s, which both drivers count the window from", touched, info.ModTime())
	}
	if l := look(); !l.EndFile {
		t.Errorf("a warm-up whose file is there answers %+v, want the file", l)
	}
	now = now.Add(time.Hour)
	end := time.Date(2026, 12, 29, 5, 43, 0, 0, time.UTC)
	lg.Printf(endLine, stampUTC(end), stampUTC(end.Add(time.Hour)), end.Sub(started).Round(time.Second), endedByFile)
	lg.Printf("window ended at %s, by its %s", stampUTC(end.Add(time.Hour)), windowEndedByDuration)
	put(filepath.Join(root, "work", "steps", "current"), "prewarm-restart\n")
	want := campaignWarmupLook{Step: "prewarm-restart", Instance: "example-scratch-1", StartedAt: started, EndFile: true, EndedAt: end, EndedBy: endedByFile}
	if l := look(); l != want {
		t.Errorf("a warm-up that ended answers %+v, want %+v", l, want)
	}
}

func TestShapesReportPostsHowEachDataCachesWarmUpEnded(t *testing.T) {
	t.Parallel()
	ended := "2026-12-01T17:05:00Z"
	replay := func(by string) map[string]any {
		return map[string]any{summaryFileName: map[string]any{"warmup": map[string]any{"start": "2026-12-01T16:00:00Z", "end": ended, "ended_by": by, "min_s": 1800, "max_s": 7200}}}
	}
	reading := func(size, since float64) map[string]any {
		return map[string]any{"at": "2026-12-01T17:02:00Z", "size_bytes": size, "step_bytes": testCacheStep, "since_step_s": since}
	}
	for _, c := range []struct {
		name   string
		warmup map[string]any
		files  map[string]any
		want   string
	}{
		{"settled", map[string]any{"settled_at": "2026-12-01T17:04:30Z", "ended_at": ended, "ended_by": "settled", "reading": reading(600e9, 1620)}, replay(endedByFile),
			"yes; its warm-up ended " + ended + ", settled: 558.8 GiB, no step for 27 min (a cache of that size settles after 26.8 min) |"},
		{"limit", map[string]any{"ended_at": ended, "ended_by": "limit", "reading": reading(90<<30, 1020)}, replay(warmupEndedByBound),
			"yes; **its warm-up ended " + ended + " at its limit, not settled: 90.0 GiB, no step for 17 min (a cache of that size settles after 166.7 min)** |"},
		{"settled as the campaign was lost", map[string]any{"settled_at": "2026-12-01T17:04:30Z", "reading": reading(600e9, 1620)}, replay(endedByFile),
			"yes; its warm-up ended " + ended + ", settled: 558.8 GiB, no step for 27 min"},
		{"the limit with no campaign", nil, replay(warmupEndedByBound),
			"yes; **its warm-up ended " + ended + " at its limit, not settled: no campaign read its size** |"},
		{"by hand with no campaign", nil, replay(endedByFile),
			"yes; its warm-up ended " + ended + ", by a file that no campaign touched: no campaign read its size |"},
		{"unread", map[string]any{"ended_at": ended, "ended_by": "limit", "unread": "answered 403"}, replay(warmupEndedByBound),
			"yes; **its warm-up ended " + ended + " at its limit, not settled: its size is unread: answered 403** |"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := specRun(t, "ep-32-cache", 9000, passingLines())
			r.files = c.files
			r.record = map[string]any{"dump_snapshot": testDump1, "copy": testCopy, "wave": 1, "kind": "first", "layout": layoutA,
				"replay_start": "2026-12-01T16:00:00Z", "server_commit": testCommit}
			if c.warmup != nil {
				r.record["data_cache_warmup"] = c.warmup
			}
			plain := specRun(t, "alone-32", 4000, passingLines())
			plain.files = replay(warmupEndedByBound)
			root := t.TempDir()
			sum, _ := runShapesReportIn(t, root, nil, r, plain)
			md, err := os.ReadFile(filepath.Join(root, "out", shapesReportMarkdownFile))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(md), "| "+c.want) {
				t.Errorf("%s posts no run whose data cache reads %q:\n%s", shapesReportMarkdownFile, c.want, md)
			}
			if n := strings.Count(string(md), "its warm-up ended"); n != 1 {
				t.Errorf("%s posts %d warm-ups, want the data cache's alone", shapesReportMarkdownFile, n)
			}
			w := shapeNamed(t, sum, "ep-32-cache").Runs[0].Record.DataCacheWarmup
			if by, _ := c.warmup["ended_by"].(string); w == nil || w.EndedAt == nil || stampUTC(*w.EndedAt) != ended || (by != "" && w.EndedBy != by) {
				b, _ := json.Marshal(w)
				t.Errorf("%s keeps the warm-up %s, want its end at %s", shapesReportFile, b, ended)
			}
			if w := shapeNamed(t, sum, "alone-32").Runs[0].Record.DataCacheWarmup; w != nil {
				t.Errorf("%s keeps the warm-up %+v of a run with no data cache", shapesReportFile, w)
			}
		})
	}
}
