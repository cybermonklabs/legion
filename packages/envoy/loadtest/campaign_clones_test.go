package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestCampaignDeletesItsPreparedCopyOnceEachRunHasItsVerdict(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	if err := tc.run(testDryRunStart(tc.start)...); err != nil {
		t.Fatalf("the dry run ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	lastRun := func(shapes ...string) (last time.Time) {
		for _, j := range st.Jobs {
			if j.Role == campaignRoleShape && j.EndedAt != nil && j.EndedAt.After(last) && (len(shapes) == 0 || slices.Contains(shapes, j.Shape)) {
				last = *j.EndedAt
			}
		}
		return last
	}
	last := lastRun()
	roles := map[string]int{}
	for _, cp := range st.Dumps[0].Copies {
		roles[cp.Role]++
		made, deletes := tc.cluster.jobs[cp.Job], testCopyDeletes(tc, cp)
		part, life := argAfter(made.args, "--instance-part"), testDeleteTime(t, made).Sub(made.createdAt).Round(time.Minute)
		if cp.Role != campaignRolePrepare {
			if part != cp.Job || life != 35*time.Hour {
				t.Errorf("the copy %s, made from the prepared one, has the part %s and the life %s, want %s and a clone's 35h", cp.Key, part, life, cp.Job)
			}
			if own := lastRun(cp.Shapes...); len(deletes) != 1 || deletes[0].createdAt.Before(own) || !slices.Contains(deletes[0].args, cp.Instance) {
				t.Errorf("the copy %s on %s has the deletes %+v, want one, after the end %s of its own last run", cp.Key, cp.Instance, deletes, own)
			}
			continue
		}
		if part != "prepared-"+cp.Job || life != 72*time.Hour {
			t.Errorf("the prepared copy %s has the part %s and the life %s, want prepared-%s, by which the tool allows it 191 hours, and 72h", cp.Key, part, life, cp.Job)
		}
		if len(deletes) != 1 || deletes[0].createdAt.Before(last) || !slices.Contains(deletes[0].args, cp.Instance) {
			t.Errorf("the prepared copy %s on %s has the deletes %+v, want one, after the last run's end %s", cp.Key, cp.Instance, deletes, last)
		}
	}
	if roles[campaignRolePrepare] == 0 || roles[campaignRoleDerive] == 0 {
		t.Fatalf("the dry run made copies of the roles %v, want a prepared one and one made from it", roles)
	}
}

func TestCampaignDeletesACopyMadeFromThePreparedOneOnceItsOwnRunCounts(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		outcomes map[string][]string
		void     bool
	}{
		"while another copy's run goes on":       {map[string][]string{"prod-32/first": {"slow"}}, false},
		"and not after a void one, but the next": {map[string][]string{"n4-48/first": {"void-cpu"}}, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tc := newTestCampaign(t, c.outcomes)
			if err := tc.run(testDryRunStart(tc.start)...); err != nil {
				t.Fatalf("the dry run ended with %v; it printed:\n%s", err, &tc.out)
			}
			st := tc.stateNow()
			cp := copyOfState(st, 1, "derive-1")
			deletes := testCopyDeletes(tc, cp)
			if len(deletes) != 1 {
				t.Fatalf("the copy %s has %d deletes, want one; the campaign printed:\n%s", cp.Key, len(deletes), &tc.out)
			}
			counts := jobOfState(st, "n4-48", shapeKindFirst)
			if c.void {
				first := counts
				counts = jobOfState(st, "n4-48", shapeKindRerun)
				if said := cp.Key + " stays on its instance " + cp.Instance + ", since its run " + first.Name + " is void"; strings.Count(tc.out.String(), said) != 1 {
					t.Errorf("the campaign did not say once %q; it printed:\n%s", said, &tc.out)
				}
			} else if other := jobOfState(st, "prod-32", shapeKindFirst); !deletes[0].createdAt.Before(*other.EndedAt) {
				t.Errorf("the copy %s was deleted at %s, once prod-32's run had ended at %s, want it deleted while that run goes on", cp.Key, deletes[0].createdAt, other.EndedAt)
			}
			if counts == nil || deletes[0].createdAt.Before(*counts.EndedAt) {
				t.Errorf("the copy %s was deleted at %s, want it deleted after its run that counts, %+v", cp.Key, deletes[0].createdAt, counts)
			}
		})
	}
}

func TestCampaignDeletesACopyThatHasStood26HoursWhileARunGoesOn(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, map[string][]string{"prod-32/first": {"slow"}, "large-48/first": {"slow"}, "alone-32/first": {"slow"}})
	tc.cluster.crashWhen = func(st *campaignState) bool {
		made := 0
		for _, j := range st.Jobs {
			if j.Role == campaignRoleShape && j.State != jobQueued {
				made++
			}
		}
		return made == 2
	}
	if err := tc.run(tc.start...); !errors.Is(err, errFakeCampaignCrash) {
		t.Fatalf("the campaign ended with %v, want the crash at its second run's create; it printed:\n%s", err, &tc.out)
	}
	cp := tc.stateNow().Dumps[0].Copies[0]
	stood := cp.Ready.Add(26 * time.Hour)
	if err := tc.clock.sleep(t.Context(), stood.Sub(tc.clock.now())); err != nil {
		t.Fatal(err)
	}
	err := tc.run("-state", tc.state, "-resume")
	deletes := testCopyDeletes(tc, cp)
	if len(deletes) != 1 {
		t.Fatalf("the copy %s, ready at %s, has %d deletes, want one; the campaign ended with %v and printed:\n%s", cp.Key, cp.Ready, len(deletes), err, &tc.out)
	}
	if !slices.ContainsFunc(tc.stateNow().Jobs, func(j *campaignJob) bool {
		return j.Role == campaignRoleShape && j.EndedAt != nil && j.EndedAt.After(deletes[0].createdAt)
	}) {
		t.Errorf("the copy %s was deleted at %s, once no run went on, want it deleted at its 26th hour %s", cp.Key, deletes[0].createdAt, stood)
	}
}

func TestCampaignThatWaitsKeepsItsCopyUntilItHasStood26Hours(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	waits := func(args ...string) *campaignCopy {
		t.Helper()
		var exit exitStatusError
		if err := tc.run(args...); !errors.As(err, &exit) || exit.status != campaignExitWaits {
			t.Fatalf("the campaign ended with %v, want a wait for -first-passed; it printed:\n%s", err, &tc.out)
		}
		return tc.stateNow().Dumps[0].Copies[0]
	}
	cp := waits(append(slices.Clone(tc.start), "-first-alone", "prod-32")...)
	if n := len(testCopyDeletes(tc, cp)); n != 0 {
		t.Fatalf("the campaign that waits deleted the copy %s %d times, want it kept for the runs that follow", cp.Key, n)
	}
	if err := tc.clock.sleep(t.Context(), cp.Ready.Add(26*time.Hour).Sub(tc.clock.now())); err != nil {
		t.Fatal(err)
	}
	if err := tc.run("-state", tc.state, "-resume"); len(testCopyDeletes(tc, cp)) != 1 {
		t.Errorf("taken up once the copy %s had stood 26 hours, the campaign ended with %v and deleted it %d times, want once", cp.Key, err, len(testCopyDeletes(tc, cp)))
	}
}

// The first paid copy is made on 8 January 13:00Z. Another issue clones it on 14 January 07:00Z and
// again by 15 January 00:00Z, 155 hours after its create.
func TestCampaignLeavesTheCopyThatKeepCopyNamesToItsDeleteTime(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name         string
		start        []string
		late         bool
		life, stands time.Duration
	}{
		{"named at the start", []string{"-keep-copy", "d1-c1", "-copy-life", "191h"}, false, 191 * time.Hour, 155 * time.Hour},
		{"named after its create", []string{"-copy-life", "35h"}, true, 35 * time.Hour, 34 * time.Hour},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			tc := newTestCampaign(t, nil)
			args := slices.Concat(tc.start, c.start)
			if c.late {
				tc.cluster.crashWhen = func(st *campaignState) bool {
					return slices.ContainsFunc(st.Jobs, func(j *campaignJob) bool { return j.Role == campaignRoleShape && j.State == jobCreating })
				}
				if err := tc.run(args...); !errors.Is(err, errFakeCampaignCrash) {
					t.Fatalf("the campaign ended with %v, want the crash at its first run's create; it printed:\n%s", err, &tc.out)
				}
				tc.cluster.crashWhen = nil
				args = []string{"-state", tc.state, "-resume", "-keep-copy", "d1-c1"}
			}
			if err := tc.run(args...); err != nil {
				t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
			}
			cp := tc.stateNow().Dumps[0].Copies[0]
			job := tc.cluster.jobs[cp.Job]
			swept, second := testDeleteTime(t, job), job.createdAt.Add(c.stands)
			if life := swept.Sub(job.createdAt).Round(time.Hour); life != c.life || !swept.After(second) {
				t.Errorf("the sweep deletes the kept copy's instance at %s, %s after its create, want %s and after its last clone at %s", swept, life, c.life, second)
			}
			if !tc.clock.now().Before(second) {
				t.Errorf("the campaign ended at %s, want it not to wait for the copy, whose last clone comes at %s", tc.clock.now(), second)
			}
			if says := "stays until " + stampUTC(swept); !strings.Contains(tc.out.String(), says) {
				t.Errorf("the campaign did not say %q of the kept copy; it printed:\n%s", says, &tc.out)
			}
			if err := tc.clock.sleep(t.Context(), second.Sub(tc.clock.now())); err != nil {
				t.Fatal(err)
			}
			if err := tc.run("-state", tc.state, "-resume"); err != nil {
				t.Fatalf("taken up at the copy's last clone, the campaign ended with %v; it printed:\n%s", err, &tc.out)
			}
			if deletes := testCopyDeletes(tc, cp); len(deletes) != 0 {
				t.Errorf("the campaign deleted the kept copy %s: %+v", cp.Key, deletes)
			}
		})
	}
}

func TestCampaignRefusesAKeepCopyThatNamesNoPreparedCopy(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]string{"c1": "is not d<dump>-c<copy>", "d0-c1": "is not d<dump>-c<copy>", "c1a2c-d1-c1": "is not d<dump>-c<copy>", "d1-c2": "made from the prepared one"} {
		tc := newTestCampaign(t, nil)
		if err := tc.run(append(testDryRunStart(tc.start), "-keep-copy", name)...); err == nil || !strings.Contains(err.Error(), want) || len(tc.cluster.creates) != 0 {
			t.Errorf("-keep-copy %s ended with %v and made %v, want it refused with %q before any create", name, err, tc.cluster.creates, want)
		}
	}
}

// Production builds its graphs with no worker, so the settings that hurry a preparation's graphs may reach no
// measured run. -up-args, which every Job takes, refuses them. That a run's own setting is seen is the control.
func TestTheGraphBuildSettingsOfAPreparationReachNoMeasuredRun(t *testing.T) {
	t.Parallel()
	settings := []string{"DISPATCH_MEANING_GRAPH_BUILD_MEMORY=44GB", "DISPATCH_MEANING_GRAPH_BUILD_CPUS=10", "DISPATCH_MEANING_GRAPH_BUILD_WORKERS=4"}
	for _, in := range []struct {
		flag, refusal string
	}{{"-prepare-args", ""}, {"-up-args", "gives --dispatch-env, which each run takes from its shape's dispatch_env"}} {
		t.Run(in.flag, func(t *testing.T) {
			t.Parallel()
			tc := newTestCampaign(t, nil)
			file := tc.start[slices.Index(tc.start, in.flag)+1]
			var args []string
			if b, err := os.ReadFile(file); err != nil {
				t.Fatal(err)
			} else if err := json.Unmarshal(b, &args); err != nil {
				t.Fatal(err)
			}
			for _, s := range settings {
				args = append(args, "--dispatch-env", s)
			}
			b, err := json.Marshal(args)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, b, 0o600); err != nil {
				t.Fatal(err)
			}
			err = tc.run(testDryRunStart(tc.start)...)
			if in.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), in.refusal) {
					t.Errorf("the dry run ended with %v, want a refusal that %s", err, in.refusal)
				}
				return
			}
			if err != nil {
				t.Fatalf("the dry run ended with %v; it printed:\n%s", err, &tc.out)
			}
			prepared, measured := 0, 0
			for _, j := range tc.stateNow().Jobs {
				var got []string
				for i, a := range j.Args {
					if a != "--dispatch-env" {
						continue
					}
					if strings.HasPrefix(j.Args[i+1], "DISPATCH_MEANING_GRAPH_BUILD_") {
						got = append(got, j.Args[i+1])
					} else if j.Role != campaignRolePrepare && j.Args[i+1] == tableVectorArmsEnv+"=on" {
						measured++
					}
				}
				switch {
				case j.Role == campaignRolePrepare:
					prepared++
					if !slices.Equal(got, settings) {
						t.Errorf("prepare's Job %s takes the graph build settings %v, want %v", j.Name, got, settings)
					}
				case len(got) != 0:
					t.Errorf("the %s Job %s takes prepare's graph build settings %v", j.Role, j.Name, got)
				}
			}
			if prepared == 0 || measured == 0 {
				t.Errorf("the campaign made %d prepare Jobs and %d runs with their shape's setting, want some of each", prepared, measured)
			}
		})
	}
}

func TestAPreparedCopysMultiplyMustEndInTimeForItsRuns(t *testing.T) {
	t.Parallel()
	for _, want := range []struct {
		name      string
		args      []string
		before    time.Duration
		allowance string
	}{
		{"the defaults", nil, 36 * time.Hour, "900m"},
		{"both given", []string{"-after-multiply", "12h", "-index-allowance", "9h"}, 38 * time.Hour, "540m"},
		{"a life past the longest preparation", []string{"-keep-copy", "d1-c1", "-copy-life", "191h"}, 143 * time.Hour, "900m"},
		{"a life that has no room for the runs", []string{"-copy-life", "30h"}, 0, ""},
	} {
		t.Run(want.name, func(t *testing.T) {
			t.Parallel()
			tc := newTestCampaign(t, nil)
			tc.cluster.crashWhen = func(st *campaignState) bool {
				return slices.ContainsFunc(st.Jobs, func(j *campaignJob) bool { return j.Role == campaignRolePrepare })
			}
			if err := tc.run(append(slices.Clone(tc.start), want.args...)...); !errors.Is(err, errFakeCampaignCrash) {
				t.Fatalf("the campaign ended with %v, want the crash at its first copy's create; it printed:\n%s", err, &tc.out)
			}
			job := tc.cluster.jobs[tc.stateNow().Dumps[0].Copies[0].Job]
			by := ""
			if want.before != 0 {
				by = stampUTC(testDeleteTime(t, job).Add(-want.before))
			}
			if got, allowance := argAfter(job.args, "--multiply-end-by"), argAfter(job.args, "--index-allowance"); got != by || allowance != want.allowance {
				t.Errorf("prepare takes --multiply-end-by %q and --index-allowance %q, want %q, %s before its delete time, and %q", got, allowance, by, want.before, want.allowance)
			}
		})
	}
}

func TestAStopForMoneyIsTheCampaignsOwnReason(t *testing.T) {
	t.Parallel()
	const stop = "STOPS FOR MONEY after the first replica: 9.0 hours and $51 so far, forecast $490 for the whole preparation, limit $483; now the copy and the run's pods go"
	for name, c := range map[string]struct {
		logs map[string]string
		want string
	}{
		"a stop for money": {map[string]string{tableCopyPrepared: "cluster.sh: prepare: " + stop + "\ncluster.sh: prepare: exiting with status 1\n"}, ") failed: " + stop},
		"a fault":          {map[string]string{tableCopyPrepared: "cluster.sh: prepare: the restore failed\n"}, ") failed: BackoffLimitExceeded: Job has reached the specified backoff limit"},
		"no log":           {map[string]string{}, "why stands in the log of the Job "},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tc := newTestCampaign(t, map[string][]string{tableCopyPrepared: {"job-fails"}})
			tc.cluster.logs = c.logs
			err := tc.run(tc.start...)
			made := len(tc.cluster.creates)
			if st := tc.stateNow(); err == nil || st.Outcome == nil || !strings.Contains(st.Outcome.Stopped, c.want) {
				t.Errorf("the campaign ended with %v and the outcome %+v, want it stopped with %q", err, st.Outcome, c.want)
			}
			if err := tc.run("-state", tc.state, "-resume"); err == nil || len(tc.cluster.creates) != made {
				t.Errorf("taken up again, the stopped campaign ended with %v and made %v, want it stopped and nothing made", err, tc.cluster.creates[made:])
			}
		})
	}
}

func TestAPreparationTakesTheBoundsOfItsCost(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	tc.cluster.crashWhen = func(st *campaignState) bool {
		return slices.ContainsFunc(st.Jobs, func(j *campaignJob) bool { return j.Role == campaignRolePrepare })
	}
	if err := tc.run(tc.start...); !errors.Is(err, errFakeCampaignCrash) {
		t.Fatalf("the campaign ended with %v, want the crash at its first copy's create; it printed:\n%s", err, &tc.out)
	}
	cp := tc.stateNow().Dumps[0].Copies[0]
	var price campaignPriceFile
	if err := readJSONFile(filepath.Join(tc.state, "prices", "estimate-copy-"+cp.Key+".json"), &price); err != nil {
		t.Fatal(err)
	}
	args := tc.cluster.jobs[cp.Job].args
	for flag, want := range map[string]string{
		"--money-stop": "483", "--money-hours": testPrepareHours, "--first-runs-by": "2027-01-14T07:00:00Z",
		"--money-rate": fmt.Sprintf("%.4f", price.MonthlyUSD.Zonal.Total/campaignMonthHours),
	} {
		if got := argAfter(args, flag); got != want {
			t.Errorf("the copy %s is prepared with %s %q, want %q", cp.Key, flag, got, want)
		}
	}
}

func TestTheCampaignMarksAReadyCopyAlone(t *testing.T) {
	t.Parallel()
	for name, outcomes := range map[string]map[string][]string{"ready": nil, "failed": {tableCopyPrepared: {"job-fails"}}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tc := newTestCampaign(t, outcomes)
			tc.cluster.crashWhen = func(st *campaignState) bool {
				return slices.ContainsFunc(st.Jobs, func(j *campaignJob) bool { return j.Role == campaignRoleShape && j.State == jobCreating })
			}
			err := tc.run(tc.start...)
			st := tc.stateNow()
			cp, want := st.Dumps[0].Copies[0], ""
			if name == "ready" {
				want = fmt.Sprintf("%s %.2f", cp.Instance, st.CopyHourUSD[cp.Key])
			}
			if got := tc.cluster.jobs[cp.Job].ready; got != want || (cp.Instance != "") != (name == "ready") {
				t.Errorf("the %s copy's Job is marked %q on the instance %q, want %q; the campaign ended with %v", name, got, cp.Instance, want, err)
			}
		})
	}
}

func TestCampaignKeepsOneCopyAlone(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	tc.cluster.crashWhen = func(st *campaignState) bool {
		return slices.ContainsFunc(st.Jobs, func(j *campaignJob) bool { return j.Role == campaignRolePrepare })
	}
	if err := tc.run(append(slices.Clone(tc.start), "-keep-copy", "d2-c1")...); !errors.Is(err, errFakeCampaignCrash) {
		t.Fatalf("the campaign ended with %v, want the crash at its first copy's create; it printed:\n%s", err, &tc.out)
	}
	job := tc.cluster.jobs[tc.stateNow().Dumps[0].Copies[0].Job]
	if life := testDeleteTime(t, job).Sub(job.createdAt).Round(time.Hour); life != 72*time.Hour {
		t.Errorf("the first dump's copy lives %s beside the kept one of the second, want 72h", life)
	}
	if err := tc.run("-state", tc.state, "-resume", "-keep-copy", "d3-c1"); err == nil || !strings.Contains(err.Error(), "the campaign keeps the copy d2-c1") {
		t.Errorf("a second kept copy ended with %v, want it refused naming the first", err)
	}
	if kept := tc.stateNow().KeepCopy; kept != "d2-c1" {
		t.Errorf("the campaign keeps %q after the refusal, want d2-c1", kept)
	}
}

func TestCampaignClonesOneRunOfACopyAtATime(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	tc.cluster.cloneTakes = 5 * time.Minute
	if err := tc.run(testDryRunStart(tc.start)...); err != nil {
		t.Fatalf("the dry run ended with %v; it printed:\n%s", err, &tc.out)
	}
	if tc.cluster.peak < 2 {
		t.Errorf("at most %d runs were under way at once; want the runs beside each other once each is cloned", tc.cluster.peak)
	}
}
