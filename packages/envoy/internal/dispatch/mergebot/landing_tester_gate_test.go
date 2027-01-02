package mergebot_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// The rules of newStagingRig's snapshot (botRequired, cutOverRules) take ci-ok and pr-title from
// GitHub Actions alone, legion-verdict from any App, and merge-bot from the bot's own App alone,
// which posts it on no staging commit.
func passedStagingCommit() ([]mergewindow.CheckRun, []mergewindow.CommitStatus) {
	return []mergewindow.CheckRun{
			{Name: mergebot.CIOKCheck, App: actionsApp, Conclusion: "success"},
			{Name: "pr-title", App: actionsApp, Conclusion: "success"},
		},
		[]mergewindow.CommitStatus{{Context: "legion-verdict", State: "success"}}
}

// A group that the GitHub tester passed in land mode merges when each required check of the rules
// the bot judged with passed at the staging commit, from each App the rules take it from, and at
// least one of them ended with success (spec R21): neutral and skipped pass. A required check
// missing, failed or still running there, or passed only by another App, merges nothing, and so
// does a commit where no required check ended with success.
func TestMergeBotLandsAGroupTheGitHubTesterPassed(t *testing.T) {
	const otherApp int64 = 99
	type commit struct {
		runs     []mergewindow.CheckRun
		statuses []mergewindow.CommitStatus
	}
	for _, row := range []struct {
		name   string
		plant  func(c *commit)
		failed string
	}{
		{name: "every_required_check_passed"},
		{name: "a_required_check_skipped_or_neutral", plant: func(c *commit) {
			c.runs[1].Conclusion = "skipped"
			c.runs = append(c.runs, mergewindow.CheckRun{Name: "legion-verdict", App: otherApp, Conclusion: "neutral"})
		}},
		{name: "a_required_check_missing", failed: "pr-title", plant: func(c *commit) {
			c.runs = slices.DeleteFunc(c.runs, func(run mergewindow.CheckRun) bool { return run.Name == "pr-title" })
		}},
		{name: "a_required_check_failed", failed: mergebot.CIOKCheck, plant: func(c *commit) {
			c.runs[0].Conclusion, c.runs[0].Failed = "failure", true
		}},
		{name: "a_required_check_running", failed: "pr-title", plant: func(c *commit) {
			c.runs[1].Conclusion, c.runs[1].Running = "", true
		}},
		{name: "a_pass_from_another_app", failed: mergebot.CIOKCheck, plant: func(c *commit) {
			c.runs[0].App = otherApp
		}},
		{name: "a_status_pending", failed: "legion-verdict", plant: func(c *commit) {
			c.statuses[0].State = "pending"
		}},
		{name: "no_required_check_ended_with_success", failed: "success", plant: func(c *commit) {
			c.runs[0].Conclusion, c.runs[1].Conclusion = "skipped", "neutral"
			c.runs = append(c.runs, mergewindow.CheckRun{Name: "legion-verdict", App: otherApp, Conclusion: "neutral"})
			c.statuses = nil
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newStagingRig(t)
			g := wireLandingGitHub(r)
			r.b.Modes[stagingRepo] = mergebot.ModeLand
			r.b.NewStagingTester = mergebot.TesterGitHub
			var at commit
			at.runs, at.statuses = passedStagingCommit()
			if row.plant != nil {
				row.plant(&at)
			}
			g.stagingChecks = map[string][]mergewindow.CheckRun{"sha": at.runs}
			g.stagingStatuses = map[string][]mergewindow.CommitStatus{"sha": at.statuses}
			r.landSteps(t, g, 6)
			if staging := r.first(t); staging.Tester != mergebot.TesterGitHub || staging.StartedMode != mergebot.ModeLand || staging.EndedMode != mergebot.ModeLand {
				t.Fatalf("staging = %+v; want a GitHub staging that started and ended in land mode", staging)
			}
			if reads := g.checksRead(); len(reads) == 0 || slices.ContainsFunc(reads, func(at string) bool { return at != "sha" }) {
				t.Fatalf("the landing read the required checks at %v; want them read at the staging commit sha alone", reads)
			}
			if row.failed == "" {
				want := []string{"merge #1 head-1", "merge #2 head-2", "merge #3 head-3", "merge #4 head-4"}
				if got := g.merges(); !slices.Equal(got, want) || !landed(t, r) || g.commits[g.main].Tree != "tree" {
					t.Fatalf("merges = %v, want %v on the tested tree; staging=%+v failure=%q logs=%s", got, want, r.first(t), landingFailure(t, r), r.logs.String())
				}
				return
			}
			if merges := g.merges(); len(merges) != 0 || g.main != "base" || slices.ContainsFunc(g.posts(), func(post string) bool { return strings.HasSuffix(post, " success") }) {
				t.Fatalf("merges = %v, posts = %v, main = %s; want no merge and no merge-bot success", merges, g.posts(), g.main)
			}
			if failure := landingFailure(t, r); !strings.Contains(failure, row.failed) || !strings.Contains(failure, "staging commit sha") {
				t.Fatalf("landing failure = %q; want it to name the required check %s and the staging commit", failure, row.failed)
			}
		})
	}
}

func attemptOneAfterTheVerdict(t *testing.T, r *stagingRig, jobs []mergebot.RunJob) {
	r.g.onJobs = func(run int64) {
		var judged bool
		if err := r.p.QueryRow(t.Context(), `select exists(select from merge_bot_stagings where repo=$1 and verdict is not null)`, stagingRepo).Scan(&judged); err != nil || !judged || run != 100 {
			return
		}
		r.g.mu.Lock()
		defer r.g.mu.Unlock()
		r.g.jobs[run] = jobs
	}
}

// A group whose GitHub run failed only for a test that no member can have caused merges in land
// mode (spec R5): the CI gate check at attempt 1 of the run the verdict judged carries that failure,
// so it need only have ended there with the conclusion failure, and every other required check
// still passes at the staging commit as spec R21 asks. A newer attempt of the gate check changes
// nothing. A staging commit where another required check failed, or where the gate check at
// attempt 1 still runs, is absent, or ended cancelled, timed_out, startup_failure or
// action_required, merges nothing. The attempt-1 jobs the landing reads are planted once the
// verdict is stored, as the verdict reads them too.
func TestMergeBotLandsAGroupWhoseGitHubRunFailedForNoMember(t *testing.T) {
	requireDatabaseInCI(t)
	gate := func(conclusion string) func([]mergewindow.CheckRun, []mergebot.RunJob) []mergebot.RunJob {
		return func(runs []mergewindow.CheckRun, attempt []mergebot.RunJob) []mergebot.RunJob {
			runs[0].Conclusion, attempt[0].Conclusion = conclusion, conclusion
			return attempt
		}
	}
	for _, row := range []struct {
		name   string
		plant  func(runs []mergewindow.CheckRun, attempt []mergebot.RunJob) []mergebot.RunJob
		failed string
	}{
		{name: "only_the_gate_check_failed"},
		{name: "a_newer_attempt_of_the_gate_check_passed", plant: func(runs []mergewindow.CheckRun, attempt []mergebot.RunJob) []mergebot.RunJob {
			runs[0].Conclusion, runs[0].Failed = "success", false
			return attempt
		}},
		{name: "a_newer_attempt_of_the_gate_check_still_running", plant: func(runs []mergewindow.CheckRun, attempt []mergebot.RunJob) []mergebot.RunJob {
			runs[0].Conclusion, runs[0].Failed, runs[0].Running = "", false, true
			return attempt
		}},
		{name: "another_required_check_failed", failed: "pr-title", plant: func(runs []mergewindow.CheckRun, attempt []mergebot.RunJob) []mergebot.RunJob {
			runs[1].Conclusion, runs[1].Failed = "failure", true
			return attempt
		}},
		{name: "the_gate_check_still_running_at_attempt_one", failed: mergebot.CIOKCheck, plant: func(runs []mergewindow.CheckRun, attempt []mergebot.RunJob) []mergebot.RunJob {
			runs[0].Conclusion, runs[0].Failed, runs[0].Running = "", false, true
			attempt[0].Status, attempt[0].Conclusion = "in_progress", ""
			return attempt
		}},
		{name: "the_gate_check_absent_at_attempt_one", failed: mergebot.CIOKCheck, plant: func(runs []mergewindow.CheckRun, attempt []mergebot.RunJob) []mergebot.RunJob {
			runs[0].Name = "ci-ok-of-another-workflow"
			return attempt[1:]
		}},
		{name: "the_gate_check_cancelled_at_attempt_one", failed: mergebot.CIOKCheck, plant: gate("cancelled")},
		{name: "the_gate_check_timed_out_at_attempt_one", failed: mergebot.CIOKCheck, plant: gate("timed_out")},
		{name: "the_gate_check_startup_failure_at_attempt_one", failed: mergebot.CIOKCheck, plant: gate("startup_failure")},
		{name: "the_gate_check_action_required_at_attempt_one", failed: mergebot.CIOKCheck, plant: gate("action_required")},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, g := testerGitHubStaging(t, "failure")
			r.g.jobs[100] = redStagingJobs()
			records := &testerMainFailureStore{Store: r.s, targetReports: map[string]json.RawMessage{}}
			r.b.Stagings = records
			r.b.Modes[stagingRepo] = mergebot.ModeLand
			file := testerBuildFailure(testerUnrelatedTarget, "z/z.go")
			file.OOMKills = &mergebot.OOMKills{Machine: new(0)}
			r.g.failures[100] = wholeTreeFailures(stagingTestLeg, file)
			runs, statuses := passedStagingCommit()
			runs[0].Conclusion, runs[0].Failed = "failure", true
			attempt := redStagingJobs()
			if row.plant != nil {
				attempt = row.plant(runs, attempt)
			}
			g.stagingChecks = map[string][]mergewindow.CheckRun{"sha": runs}
			g.stagingStatuses = map[string][]mergewindow.CommitStatus{"sha": statuses}
			attemptOneAfterTheVerdict(t, r, attempt)
			r.landSteps(t, g, 6)
			verdict := mergebot.StagingLands
			if row.failed != "" {
				verdict = mergebot.StagingStalled
			}
			requireDepartures(t, r, verdict)
			s := r.first(t)
			if s.Tester != mergebot.TesterGitHub || s.StartedMode != mergebot.ModeLand || s.EndedMode != mergebot.ModeLand {
				t.Fatalf("staging = %+v; want a GitHub staging that started and ended in land mode", s)
			}
			for range 2 {
				if err := finishFailureRecords(t, r); err != nil {
					t.Fatal(err)
				}
			}
			if row.failed == "" {
				want := []string{"merge #1 head-1", "merge #2 head-2", "merge #3 head-3", "merge #4 head-4"}
				if got := g.merges(); !slices.Equal(got, want) || landingFailure(t, r) != "" || g.commits[g.main].Tree != s.Tree {
					t.Fatalf("merges = %v, want %v on the tested tree; staging=%+v failure=%q logs=%s", got, want, s, landingFailure(t, r), r.logs.String())
				}
				for _, head := range []string{"head-1", "head-2", "head-3", "head-4"} {
					if got := g.check(head); got != "success" {
						t.Fatalf("merge-bot check on %s = %q; want success", head, got)
					}
				}
				failures := map[string]string{testerUnrelatedTarget: "https://github.com/" + stagingRepo + "/actions/runs/100"}
				if len(records.writes) != 1 || records.writes[0].staging != s.ID || records.writes[0].push != 1 ||
					records.writes[0].commit != g.main || !maps.Equal(records.writes[0].failures, failures) {
					t.Fatalf("main failure writes = %+v; want one for staging %s push 1 at merged commit %s with %v", records.writes, s.ID, g.main, failures)
				}
				return
			}
			if merges := g.merges(); len(merges) != 0 || g.main != "base" {
				t.Fatalf("merges = %v, main = %s; want no merge", merges, g.main)
			}
			if failure := landingFailure(t, r); !strings.Contains(failure, row.failed) || !strings.Contains(failure, "staging commit sha") {
				t.Fatalf("landing failure = %q; want it to name the required check %s and the staging commit", failure, row.failed)
			}
			if len(records.writes) != 0 {
				t.Fatalf("main failure writes = %+v; want none for a group that merged nothing", records.writes)
			}
		})
	}
}

// A GitHub group whose run failed only for a test that no member can have caused, and whose one
// member GitHub auto-merged outside the landing at the tested tree, still puts that failure on
// main's record (spec R5), with the run as its evidence, at the commit of the auto-merge. The
// landing fails, as the merge carries another run's trailer, and the staging is discarded.
func TestMergeBotRecordsAGitHubRunsFailureWhenItsGroupMergedOutsideTheLanding(t *testing.T) {
	requireDatabaseInCI(t)
	r, g := testerGitHubStaging(t, "failure")
	r.g.jobs[100] = redStagingJobs()
	records := &testerMainFailureStore{Store: r.s, targetReports: map[string]json.RawMessage{}}
	r.b.Stagings = records
	r.b.Modes[stagingRepo] = mergebot.ModeLand
	r.group.Members = r.group.Members[:1]
	g.members = 1
	r.recordGroup(t)
	file := testerBuildFailure(testerUnrelatedTarget, "z/z.go")
	file.OOMKills = &mergebot.OOMKills{Machine: new(0)}
	r.g.failures[100] = wholeTreeFailures(stagingTestLeg, file)
	runs, statuses := passedStagingCommit()
	runs[0].Conclusion, runs[0].Failed = "failure", true
	g.stagingChecks = map[string][]mergewindow.CheckRun{"sha": runs}
	g.stagingStatuses = map[string][]mergewindow.CommitStatus{"sha": statuses}
	g.autoMerge[1] = true
	g.onMerge = func() {
		commit := g.commits[g.main]
		commit.Message += "\n\nTrain-Run: wrong-run"
		g.commits[g.main] = commit
	}
	r.landSteps(t, g, 6)
	commit := g.pulls[1].mergeCommit
	s := r.first(t)
	if !slices.Contains(g.calls, "auto-merge #1") || commit == "" || g.main != commit || g.commits[commit].Tree != s.Tree ||
		landed(t, r) || !strings.Contains(landingFailure(t, r), noTrailers) {
		t.Fatalf("fixture did not reach an unconfirmed auto-merge at the tested tree: commit=%q main=%q failure=%q calls=%v logs=%s",
			commit, g.main, landingFailure(t, r), g.calls, r.logs.String())
	}
	for range 2 {
		if err := finishFailureRecords(t, r); err != nil {
			t.Fatal(err)
		}
	}
	failures := map[string]string{testerUnrelatedTarget: "https://github.com/" + stagingRepo + "/actions/runs/100"}
	if len(records.writes) != 1 || records.writes[0].staging != s.ID || records.writes[0].push != 1 ||
		records.writes[0].commit != commit || !maps.Equal(records.writes[0].failures, failures) {
		t.Fatalf("main failure writes = %+v; want one for staging %s push 1 at the auto-merge %s with %v", records.writes, s.ID, commit, failures)
	}
}

// A GitHub group whose run failed only for a test that no member can have caused puts that
// failure on main's record at its last squash (spec R5) also where main moved under the landing,
// so that the landed tree is not the tested tree: a GitHub staging has no run on main that could
// find the failure later.
func TestMergeBotRecordsAGitHubRunsFailureWhereMainMovedUnderTheLanding(t *testing.T) {
	requireDatabaseInCI(t)
	for _, moved := range []bool{false, true} {
		name := map[bool]string{false: "same_tree", true: "moved_main"}[moved]
		t.Run(name, func(t *testing.T) {
			r, g := testerGitHubStaging(t, "failure")
			records := &testerMainFailureStore{Store: r.s, targetReports: map[string]json.RawMessage{}}
			r.b.Stagings = records
			r.b.Modes[stagingRepo] = mergebot.ModeLand
			withLandingGit(r, g, nil)
			file := testerBuildFailure(testerUnrelatedTarget, "z/z.go")
			file.OOMKills = &mergebot.OOMKills{Machine: new(0)}
			r.g.failures[100] = wholeTreeFailures(mergebot.CICheck, file)
			runs, statuses := passedStagingCommit()
			runs[0].Conclusion, runs[0].Failed = "failure", true
			g.stagingChecks = map[string][]mergewindow.CheckRun{"sha": runs}
			g.stagingStatuses = map[string][]mergewindow.CommitStatus{"sha": statuses}
			if moved {
				g.onMerge = func() { g.onMerge = nil; outsidePush(g); g.wrongTree = true }
			}
			r.landSteps(t, g, 6)
			for range 2 {
				if err := finishFailureRecords(t, r); err != nil {
					t.Fatal(err)
				}
			}
			s := r.first(t)
			last := g.pulls[s.Members[len(s.Members)-1].Number].mergeCommit
			failures := map[string]string{testerUnrelatedTarget: "https://github.com/" + stagingRepo + "/actions/runs/100"}
			if len(records.writes) != 1 || records.writes[0].staging != s.ID || records.writes[0].push != 1 ||
				records.writes[0].commit != last || !maps.Equal(records.writes[0].failures, failures) {
				t.Fatalf("verdict=%s ended=%t merges=%v failure=%q landed tree=%s tested tree=%s; main failure writes = %+v, want one for staging %s push 1 at the last squash %s with %v",
					s.Verdict, !s.EndedAt.IsZero(), g.merges(), landingFailure(t, r), g.commits[last].Tree, s.Tree, records.writes, s.ID, last, failures)
			}
		})
	}
}

type stuckMainFailureStore struct {
	*testerMainFailureStore
	stuck int
}

func (s *stuckMainFailureStore) RecordMainFailures(ctx context.Context, staging mergebot.Staging, push int, commit string, failures map[string]string) error {
	if strings.HasPrefix(commit, "stuck-") {
		s.stuck++
		return errors.New("the failure record has no named fix owner")
	}
	return s.testerMainFailureStore.RecordMainFailures(ctx, staging, push, commit, failures)
}

// A whole page of GitHub stagings whose failures main's record cannot take, such as failures with
// no named fix owner, hides no later staging's failure: the record worker pages past them and
// writes the failure of the staging that landed after them.
func TestMergeBotRecordsAGitHubRunsFailureBehindAPageItCannotWrite(t *testing.T) {
	requireDatabaseInCI(t)
	const stuck = 100
	r := newStagingRig(t)
	records := &stuckMainFailureStore{testerMainFailureStore: &testerMainFailureStore{Store: r.s, targetReports: map[string]json.RawMessage{}}}
	r.b.Stagings = records
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{`insert into merge_bot_stagings (repo,id,group_id,base_sha,members,sha,tree,commits,started_at,ended_at,started_mode,ended_mode,verdict,tester)
			select $1,gen_random_uuid(),gen_random_uuid(),'base',jsonb_build_array(jsonb_build_object('number',n,'head','head-'||n)),'staging-'||n,'tree-'||n,
				jsonb_build_array('staging-'||n),now()-interval '2 hours',now()-interval '1 hour'+n*interval '1 second','land','land','lands','github'
			from generate_series(1,$2::int+1) n`, []any{stagingRepo, stuck}},
		{`insert into merge_bot_staging_pushes (repo,staging,n,ref,reason,sent_at,run)
			select repo,id,1,'automation/merge-bot/'||id||'/1','first',now()-interval '2 hours',1000+(members->0->>'number')::int
			from merge_bot_stagings where repo=$1`, []any{stagingRepo}},
		{`insert into merge_bot_run_causes (repo,run,attempt,group_sha,at,verdict,named,tests,cancelled)
			select s.repo,p.run,1,s.sha,now()-interval '1 hour','lands','{}',array[$2::text],false
			from merge_bot_stagings s join merge_bot_staging_pushes p on (p.repo,p.staging)=(s.repo,s.id) where s.repo=$1`, []any{stagingRepo, testerUnrelatedTarget}},
		{`insert into merge_bot_merges (repo,staging,action,main_before,posted_at,confirmed_at,layers)
			select repo,id,'success_posted','base',now()-interval '1 hour',now()-interval '1 hour',jsonb_build_array(jsonb_build_object(
				'number',n,'head','head-'||n,'commit',case when n<=$2::int then 'stuck-'||n else 'writable' end,'parent','base','tree','tree-'||n))
			from (select repo,id,(members->0->>'number')::int as n from merge_bot_stagings where repo=$1) m order by n`, []any{stagingRepo, stuck}},
	} {
		if _, err := r.p.Exec(t.Context(), statement.sql, statement.args...); err != nil {
			t.Fatal(err)
		}
	}
	var writable uuid.UUID
	if err := r.p.QueryRow(t.Context(), `select id from merge_bot_stagings where repo=$1 and sha=$2`, stagingRepo, fmt.Sprintf("staging-%d", stuck+1)).Scan(&writable); err != nil {
		t.Fatal(err)
	}
	err := finishFailureRecords(t, r)
	failures := map[string]string{testerUnrelatedTarget: fmt.Sprintf("https://github.com/%s/actions/runs/%d", stagingRepo, 1000+stuck+1)}
	if err == nil || records.stuck != stuck || len(records.writes) != 1 || records.writes[0].staging != writable || records.writes[0].push != 1 ||
		records.writes[0].commit != "writable" || !maps.Equal(records.writes[0].failures, failures) {
		t.Fatalf("after one pass: %d writes refused, main failure writes = %+v, err = %v; want %d refused and one write for staging %s push 1 at writable with %v",
			records.stuck, records.writes, err, stuck, writable, failures)
	}
}
