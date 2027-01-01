package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// noGoogleCluster is the cluster of a process with no Google identity: Cloud Logging is closed to it.
type noGoogleCluster struct{ *fakeCampaignCluster }

func (k noGoogleCluster) Fetch(_ context.Context, name string, _, _ time.Time, _ string) error {
	k.t.Errorf("a process with -google-later read the files of the Job %s from Cloud Logging", name)
	return errors.New("no Google identity")
}

func (k noGoogleCluster) Warmup(_ context.Context, name string) (campaignWarmupLook, error) {
	start := k.jobs[name].createdAt
	return campaignWarmupLook{Step: campaignMeasuredStep, Instance: "example-scratch-" + name + "-a1b2c3", StartedAt: start,
		EndedAt: start.Add(2 * time.Minute), EndedBy: warmupEndedByBound}, nil
}

type noGoogleTools struct{ *fakeCampaignTools }

func (f noGoogleTools) Loadgen(ctx context.Context, args []string) (int, error) {
	if slices.Contains([]string{"judge", "search-times", "neighbour-cpu"}, args[0]) {
		f.cluster.t.Errorf("a process with -google-later ran loadgen %s, which reads at Google", args[0])
	}
	return f.fakeCampaignTools.Loadgen(ctx, args)
}

func (f noGoogleTools) MemoryMax(_ context.Context, _, instance string, _, _ time.Time) (float64, bool, error) {
	f.cluster.t.Errorf("a process with -google-later read the memory of %s", instance)
	return 0, false, errors.New("no Google identity")
}

func (f noGoogleTools) ProductionFlags(_ context.Context, _, instance string, _ time.Time) (productionFlags, error) {
	f.cluster.t.Errorf("a process with -google-later read the flags of %s", instance)
	return productionFlags{}, errors.New("no Google identity")
}

func (tc *testCampaign) lead(args ...string) int {
	tc.t.Helper()
	return testExit(tc.t, tc.runOn(noGoogleCluster{tc.cluster}, noGoogleTools{tc.tools}, append([]string{"-state", tc.state, "-resume", "-google-later"}, args...)...))
}

func testExit(t *testing.T, err error) int {
	t.Helper()
	var exit exitStatusError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &exit):
		return exit.status
	}
	t.Logf("the process ended with %v", err)
	return 1
}

func (tc *testCampaign) startsHandedOver(start []string) {
	tc.t.Helper()
	if status := testExit(tc.t, tc.run(append(start, "-hand-over")...)); status != campaignExitHandOver {
		tc.t.Fatalf("the start with -hand-over ended with exit %d, want %d; it printed:\n%s", status, campaignExitHandOver, &tc.out)
	}
}

func (tc *testCampaign) madeOnlyCopies() bool {
	made := slices.Clone(tc.cluster.creates)
	slices.Sort(made)
	return len(made) > 0 && slices.Equal(made, testSeedCopyJobs(tc.stateNow()))
}

func (tc *testCampaign) result() string {
	tc.t.Helper()
	b, err := os.ReadFile(filepath.Join(tc.state, campaignResultFile))
	if err != nil {
		tc.t.Fatal(err)
	}
	return string(b)
}

func TestCampaignIsCarriedByAProcessWithNoGoogleIdentityAndJudgedByAnother(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	tc.cluster.polls = 4
	tc.startsHandedOver(testNoCheckRehearsal(tc, "a first try"))
	st := tc.stateNow()
	if !tc.madeOnlyCopies() {
		t.Fatalf("the process that hands over made the Jobs %v, want the copies' alone", tc.cluster.creates)
	}
	if st.HandOver == nil || !st.HandOver.ProductionFlags.ReadAt.Equal(st.HandOver.At) || len(st.HandOver.ProductionFlags.Flags) == 0 {
		t.Fatalf("the state holds the hand-over %+v, want production's flags read at its time", st.HandOver)
	}
	inputs := []string{argAfter(tc.start, "-repo"), argAfter(tc.start, "-rules-seed-dsn-file")}
	for _, path := range inputs {
		if err := os.Rename(path, path+".elsewhere"); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.RemoveAll(tc.state); err != nil {
		t.Fatal(err)
	}
	reports, rounds := 0, 0
	for status := campaignExitHandOver; status == campaignExitHandOver; {
		if rounds++; rounds > 12 {
			t.Fatalf("the campaign was handed over %d times; it printed:\n%s", rounds, &tc.out)
		}
		judged := len(tc.tools.judged)
		if status = tc.lead("-namespace", "example-namespace", "-campaign", st.ID); status != campaignExitGoogle {
			t.Fatalf("round %d with no Google identity ended with exit %d, want %d; it printed:\n%s", rounds, status, campaignExitGoogle, &tc.out)
		}
		if len(tc.tools.judged) != judged || len(tc.tools.reports) != reports {
			t.Errorf("round %d with no Google identity judged %d runs and made %d reports", rounds, len(tc.tools.judged)-judged, len(tc.tools.reports)-reports)
		}
		testLeftReadings(t, tc, rounds)
		for _, path := range inputs {
			if _, err := os.Stat(path); err != nil {
				if err := os.Rename(path+".elsewhere", path); err != nil {
					t.Fatal(err)
				}
			}
		}
		status = testExit(t, tc.run("-state", tc.state, "-resume", "-hand-over"))
		reports = len(tc.tools.reports)
	}
	st = tc.stateNow()
	if st.Outcome == nil || reports == 0 {
		t.Fatalf("after %d rounds the campaign has the outcome %+v and %d reports; it printed:\n%s", rounds, st.Outcome, reports, &tc.out)
	}
	made := slices.Clone(tc.cluster.creates)
	slices.Sort(made)
	if len(slices.Compact(made)) != len(tc.cluster.creates) {
		t.Errorf("a Job was made twice: %v", tc.cluster.creates)
	}
	for _, r := range st.LeftReadings {
		if r.ReadAt == nil {
			t.Errorf("at the campaign's end nobody made the reading %s", r.text())
		}
	}
	for _, j := range st.Jobs {
		if j.Role == campaignRoleShape && j.State == jobSucceeded && !j.Judged {
			t.Errorf("the run %s was never judged", j.Name)
		}
	}
	for _, cp := range st.Dumps[0].Copies {
		if len(cp.StepMemory) == 0 || cp.StepMemory[0].MaxBytes == nil {
			t.Errorf("the copy %s has no memory of its steps: %+v", cp.Key, cp.StepMemory)
		}
	}
	if md := tc.result(); !strings.Contains(md, "does not show that a Job in the cluster can make its own readings there") || strings.Contains(md, "not read yet") {
		t.Errorf("%s names no reading that this campaign did not show, or one still unread:\n%s", campaignResultFile, md)
	}
}

func testLeftReadings(t *testing.T, tc *testCampaign, round int) {
	t.Helper()
	st, md := tc.stateNow(), tc.result()
	unread := map[string]campaignLeftReading{}
	for _, r := range st.LeftReadings {
		if r.ReadAt == nil {
			unread[r.Job+" "+r.Reading+" "+r.Step] = r
		}
	}
	runs := 0
	for _, j := range st.Jobs {
		if j.Role != campaignRoleShape || j.Fetched || j.EndedAt == nil {
			continue
		}
		runs++
		r, warm := unread[j.Name+" "+leftVerdict+" "], unread[j.Name+" "+leftWarmup+" "]
		if j.Judged {
			warm = campaignLeftReading{Instance: r.Instance, From: j.CreatedAt, To: j.CreatedAt.Add(2 * time.Minute)}
		}
		if !r.From.Equal(j.CreatedAt) || !r.To.Equal(*j.EndedAt) || !warm.From.Equal(j.CreatedAt) || !warm.To.Equal(j.CreatedAt.Add(2*time.Minute)) || warm.Instance == "" || r.Instance != warm.Instance {
			t.Errorf("round %d: of the run %s, made %s and ended %s, are left %+v and %+v", round, j.Name, stampUTC(j.CreatedAt), stampUTC(*j.EndedAt), r, warm)
		}
		if !strings.Contains(md, r.text()+": **not read yet, so nothing of it counts**") {
			t.Errorf("round %d: %s does not name the verdict that %s lacks:\n%s", round, campaignResultFile, j.Name, md)
		}
	}
	if runs == 0 {
		for _, cp := range st.Dumps[0].Copies {
			if len(testCopyDeletes(tc, cp)) == 0 {
				t.Errorf("round %d waits for a reading at Google with no run that ended, before the copy %s is deleted", round, cp.Key)
			}
		}
	}
	if round > 1 {
		return
	}
	for _, cp := range st.Dumps[0].Copies {
		j := jobOfName(st, cp.Job)
		rec, _, err := readStepFile[struct {
			Steps []campaignTimedStep `json:"steps"`
		}](filepath.Join(j.Dir, campaignLastFile[j.Role]), "copy record", "a copy's record", false)
		if err != nil || len(rec.Steps) == 0 {
			t.Fatalf("the copy %s's record: %v, %+v", cp.Key, err, rec)
		}
		for _, s := range rec.Steps {
			if r := unread[j.Name+" "+leftCopyMemory+" "+s.Step]; !r.From.Equal(s.StartedAt) || !r.To.Equal(s.EndedAt) || r.Instance != cp.Instance {
				t.Errorf("of the copy %s's step %+v on %s is left %+v", cp.Key, s, cp.Instance, r)
			}
		}
	}
}

func TestCampaignWithNoGoogleIdentityStopsBeforeItMakesAJob(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, want string
		status     int
		change     func(t *testing.T, tc *testCampaign)
		args       func(tc *testCampaign) []string
	}{
		{"no hand-over", "no process with a Google identity handed it over", campaignExitGoogle, func(t *testing.T, tc *testCampaign) {
			st := tc.stateNow()
			st.HandOver = nil
			b, err := json.Marshal(st)
			if err == nil {
				err = os.WriteFile(filepath.Join(tc.state, campaignStateFile), b, 0o644)
			}
			if err != nil {
				t.Fatal(err)
			}
		}, func(tc *testCampaign) []string {
			return []string{"-state", tc.state, "-resume", "-google-later"}
		}},
		{"flags read a day ago", "24h0m0s ago", campaignExitGoogle, func(_ *testing.T, tc *testCampaign) { tc.clock.at = tc.clock.at.Add(24*time.Hour + time.Minute) },
			func(tc *testCampaign) []string { return []string{"-state", tc.state, "-resume", "-google-later"} }},
		{"a start", "-google-later comes with -resume", 1, nil, func(tc *testCampaign) []string {
			return append(testNoCheckRehearsal(tc, "a first try"), "-google-later")
		}},
		{"both ends of a hand-over", "-google-later and -hand-over", 1, nil, func(tc *testCampaign) []string {
			return []string{"-state", tc.state, "-resume", "-google-later", "-hand-over"}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			tc := newTestCampaign(t, nil)
			tc.startsHandedOver(testNoCheckRehearsal(tc, "a first try"))
			made := len(tc.cluster.creates)
			if test.change != nil {
				test.change(t, tc)
			}
			err := tc.runOn(noGoogleCluster{tc.cluster}, noGoogleTools{tc.tools}, test.args(tc)...)
			if status := testExit(t, err); status != test.status || !strings.Contains(err.Error(), test.want) {
				t.Errorf("it ended with exit %d and %v, want exit %d and %q", status, err, test.status, test.want)
			}
			if len(tc.cluster.creates) != made {
				t.Errorf("it made the Jobs %v", tc.cluster.creates[made:])
			}
		})
	}
}

func TestCampaignWithACutLogLeavesTheCopysFilesToCloudLogging(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	tc.startsHandedOver(testNoCheckRehearsal(tc, "a first try"))
	tc.cluster.cutLogs = true
	if status := tc.lead(); status != campaignExitGoogle {
		t.Fatalf("the process whose copy's log is cut ended with exit %d, want %d; it printed:\n%s", status, campaignExitGoogle, &tc.out)
	}
	j := jobOfName(tc.stateNow(), tc.cluster.creates[0])
	if _, err := os.Stat(filepath.Join(j.Dir, copyRecordFile)); !tc.madeOnlyCopies() || j.Fetched || !errors.Is(err, os.ErrNotExist) {
		t.Errorf("with a cut log it made %v, holds the copy as read: %t, and its %s: %v", tc.cluster.creates, j.Fetched, copyRecordFile, err)
	}
	if !strings.Contains(tc.out.String(), "are not whole in its pod's log") {
		t.Errorf("it does not say that the log is cut; it printed:\n%s", &tc.out)
	}
	if err := tc.run("-state", tc.state, "-resume"); err != nil {
		t.Errorf("the process that reads Cloud Logging ended with %v; it printed:\n%s", err, &tc.out)
	}
}

func TestCampaignWithNoGoogleIdentityStopsAtAPausedRun(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	tc.startsHandedOver(testDryRunStart(tc.start))
	if status := tc.lead(); status != campaignExitGoogle || !strings.Contains(tc.out.String(), "is paused after its measured step for its copy's recall check") {
		t.Fatalf("beside a paused run it ended with exit %d, want %d and the run's name; it printed:\n%s", status, campaignExitGoogle, &tc.out)
	}
	for _, name := range tc.cluster.creates {
		if tc.cluster.jobs[name].role == campaignRoleRecall {
			t.Errorf("it made the recall check %s, whose host no judge has read", name)
		}
	}
	if err := tc.run("-state", tc.state, "-resume"); err != nil {
		t.Errorf("the process that reads at Google ended with %v; it printed:\n%s", err, &tc.out)
	}
}

func TestCampaignHandsOverOnceItsSeedIsCarried(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	_, start := testSeedStart(t, tc)
	ends := tc.cluster.polls
	tc.cluster.polls = 10000
	tc.startsHandedOver(start)
	tc.cluster.polls = ends
	carriedOnce := map[string]int{}
	for _, name := range testSeedCopyJobs(tc.stateNow()) {
		carriedOnce[name] = 1
	}
	if carried := tc.tools.carried(); !tc.madeOnlyCopies() || !maps.Equal(carried, carriedOnce) {
		t.Fatalf("it handed over with the Jobs %v and the seed carried to %v, want the copies' alone and once to each", tc.cluster.creates, carried)
	}
	if status := tc.lead(); status != campaignExitGoogle {
		t.Fatalf("the process with no Google identity ended with exit %d, want %d; it printed:\n%s", status, campaignExitGoogle, &tc.out)
	}
	if carried := tc.tools.carried(); !maps.Equal(carried, carriedOnce) || len(tc.tools.seedFetches) != 1 {
		t.Errorf("the seed was carried to %v and fetched %d times, want once to each copy and fetched once", carried, len(tc.tools.seedFetches))
	}
}

func TestCampaignOfCountedRunsHandsOverWithProductionsLoadRead(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	hour, err := time.Parse(time.RFC3339, argAfter(tc.start, "-dump-snapshot"))
	if err != nil {
		t.Fatal(err)
	}
	tc.clock.at = hour.Add(campaignMonitoringSettle - time.Second)
	tc.startsHandedOver(tc.start)
	if l := tc.stateNow().InstanceLoad; l == nil || l.ReadAt == nil {
		t.Errorf("it handed a counted campaign over with production's load %+v, want it read", l)
	}
}

func TestLeftWarmupIsReadOverItsOwnTimes(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 29, 9, 38, 0, 0, time.UTC)
	end := start.Add(45 * time.Minute)
	points := map[string][]cloudsqlPoint{}
	for m := 1; m <= 45; m++ {
		at := start.Add(time.Duration(m) * time.Minute)
		points[cloudsqlDiskReadOpsMetric] = append(points[cloudsqlDiskReadOpsMetric], cloudsqlPoint{At: at, Value: 600})
		points[cloudsqlCPUMetric] = append(points[cloudsqlCPUMetric], cloudsqlPoint{At: at, Value: 0.5})
	}
	asked := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked++
		q, metric := r.URL.Query(), cloudsqlMetricOf(r)
		if q.Get("interval.startTime") != stampUTC(start) || q.Get("interval.endTime") != stampUTC(end) || !strings.Contains(q.Get("filter"), "example-project:example-instance") {
			t.Errorf("the left warm-up was read with %s", r.URL)
		}
		_, _ = io.WriteString(w, cloudsqlSeriesAnswer(metric, metric != cloudsqlCPUMetric, "", points[metric]...))
	}))
	defer srv.Close()
	dir := t.TempDir()
	j := &campaignJob{Name: "example-run", Shape: "ep-32-cache"}
	c := &campaign{dir: dir, st: &campaignState{Config: campaignConfig{Project: "example-project", Warmup: campaignDuration(30 * time.Minute)}, Jobs: []*campaignJob{j}},
		records: testRecordsOf(t, dir, "example"), monitoring: srv.URL, tokens: cloudsqlTestTokens, now: func() time.Time { return end.Add(time.Hour) }, out: io.Discard}
	c.leaveGoogle()
	if _, err := c.recordWarmup(t.Context(), j, campaignWarmupLook{Instance: "example-instance", StartedAt: start, EndedAt: end, EndedBy: warmupEndedByBound}); err != nil {
		t.Fatal(err)
	}
	if asked != 0 || len(c.unread()) != 1 || j.Warmup.Reading != nil || j.Warmup.Unread == "" {
		t.Fatalf("with -google-later the warm-up was asked for %d times and is %+v, left: %v", asked, j.Warmup, c.unread())
	}
	c.googleLater, c.tokens = false, cloudsqlTestTokens
	c.readLeftWarmup(t.Context(), j)
	if asked != 2 || j.Warmup.Reading == nil || j.Warmup.Unread != "" {
		t.Errorf("the process that reads at Google asked %d times and holds %+v", asked, j.Warmup)
	}
}

func (tc *testCampaign) changeState(change func(*campaignState)) {
	tc.t.Helper()
	st := tc.stateNow()
	change(st)
	b, err := json.Marshal(st)
	if err == nil {
		err = os.WriteFile(filepath.Join(tc.state, campaignStateFile), b, 0o644)
	}
	if err != nil {
		tc.t.Fatal(err)
	}
}

func TestCampaignWithNoGoogleIdentityDeletesItsCopyAtItsEnd(t *testing.T) {
	t.Parallel()
	for name, swept := range map[string]bool{"once no run is cloned from it": false, "but leaves one past its delete time to the sweeper": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tc := newTestCampaign(t, nil)
			tc.cluster.polls = 4
			tc.startsHandedOver(testNoCheckRehearsal(tc, "a first try"))
			tc.cluster.crashWhen = func(st *campaignState) bool {
				return slices.ContainsFunc(st.Jobs, func(j *campaignJob) bool { return j.Role == campaignRoleShape && j.State == jobCreating })
			}
			tc.lead()
			cp := copyOfState(tc.stateNow(), 1, tableCopyPrepared)
			var run *fakeCampaignJob
			for _, j := range tc.cluster.jobs {
				if j.role == campaignRoleShape && argAfter(j.args, "--prepared") == cp.Instance {
					run = j
				}
			}
			if run == nil || cp.Ready == nil {
				t.Fatalf("no run was made from the copy %+v before the crash; the campaign printed:\n%s", cp, &tc.out)
			}
			deleteAfter := testDeleteTime(t, tc.cluster.jobs[cp.Job])
			at := cp.Ready.Add(26 * time.Hour)
			tc.cluster.cloneTakes = at.Add(time.Hour).Sub(run.createdAt)
			if swept {
				at = deleteAfter
			}
			if err := tc.clock.sleep(t.Context(), at.Sub(tc.clock.now())); err != nil {
				t.Fatal(err)
			}
			tc.changeState(func(st *campaignState) { st.HandOver.ProductionFlags.ReadAt = tc.clock.now() })
			tc.cluster.deleteFails = 1
			status := tc.lead()
			deletes, out := testCopyDeletes(tc, cp), tc.out.String()
			if swept {
				if want := "reached its delete time " + stampUTC(deleteAfter); len(deletes) != 0 || strings.Count(out, cp.Instance+" "+want) != 1 {
					t.Errorf("past its delete time the copy %s has %d deletes, want none and one line with %q; the process ended with exit %d and printed:\n%s", cp.Key, len(deletes), want, status, out)
				}
				return
			}
			if stands := run.createdAt.Add(tc.cluster.cloneTakes); len(deletes) == 0 || deletes[0].createdAt.Before(stands) {
				t.Errorf("the copy %s has the deletes %+v, want none before %s, until when a run was cloned from it; the process ended with exit %d and printed:\n%s", cp.Key, deletes, stands, status, out)
			}
			failed := 0
			for _, other := range tc.stateNow().Dumps[0].Copies {
				tries := testCopyDeletes(tc, other)
				for i, try := range tries {
					if try.outcome != "job-fails" {
						continue
					}
					if failed++; i+1 != len(tries)-1 || tries[i+1].outcome == "job-fails" || !slices.Contains(tries[i+1].args, other.Instance) {
						t.Errorf("the copy %s has the deletes %+v, want one that failed and one that followed it", other.Key, tries)
					}
				}
			}
			if failed != 1 {
				t.Errorf("%d deletes of a copy failed, want the one that the test fails; the process ended with exit %d and printed:\n%s", failed, status, out)
			}
			if !strings.Contains(out, "failed: BackoffLimitExceeded") || !strings.Contains(out, "whose delete ") {
				t.Errorf("the campaign did not say that the first delete failed and that it tries again; it printed:\n%s", out)
			}
		})
	}
}
