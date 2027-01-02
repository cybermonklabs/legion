//go:build testhooks

package cievents

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/logtest"
)

type gitHubCheck struct {
	id      int64
	status  string
	attempt int
}

type gitHubRun struct {
	id, suite, app int64
	attempt        int
	status         string
	checks         []gitHubCheck
	conclusion     string
	checkName      string
	event          string
}

func (r gitHubRun) workflowRun(sha string, attempt int, status string) string {
	return gitHubJSON(map[string]any{"id": r.id, "run_attempt": attempt, "check_suite_id": r.suite, "head_sha": sha, "status": status, "conclusion": r.conclusionOf(status),
		"name": "ci", "path": ".github/workflows/ci.yaml", "event": cmp.Or(r.event, "pull_request"), "head_branch": "feature", "created_at": githubTime(mins(0)),
		"run_started_at": githubTime(mins(10 * attempt)), "updated_at": githubTime(mins(10*attempt + 5)), "repository": gitHubRepository()})
}

func (r gitHubRun) checkSuite(sha string) string {
	return gitHubJSON(map[string]any{"id": r.suite, "head_sha": sha, "status": r.status, "conclusion": r.conclusionOf(r.status), "app": map[string]any{"id": r.app, "slug": "app"},
		"latest_check_runs_count": len(r.newest()), "created_at": githubTime(mins(0)), "updated_at": githubTime(mins(10*max(r.attempt, 1) + 5)),
		"pull_requests": []any{map[string]any{"number": 1}}})
}

func (r gitHubRun) newest() []gitHubCheck {
	return slices.DeleteFunc(slices.Clone(r.checks), func(c gitHubCheck) bool { return c.attempt != max(r.attempt, 1) })
}

func (r gitHubRun) conclusionOf(status string) any {
	if status == "completed" {
		return cmp.Or(r.conclusion, "success")
	}
	return nil
}

func gitHubRepository() map[string]any {
	owner, name, _ := strings.Cut(testRepo, "/")
	return map[string]any{"id": testRepoID, "full_name": testRepo, "name": name, "owner": map[string]any{"login": owner}, "default_branch": "main"}
}

func gitHubJSON(of any) string {
	body, err := json.Marshal(of)
	if err != nil {
		panic(err)
	}
	return string(body)
}

func attemptRead(run int64, attempt int) string {
	return fmt.Sprintf("GET /repos/%s/actions/runs/%d/attempts/%d", testRepo, run, attempt)
}

func listRead(list lanerepair.List, sha string, page int) string {
	path := list.Path(strings.Split(testRepo, "/")[0], strings.Split(testRepo, "/")[1], sha)
	path, query, _ := strings.Cut(path, "?")
	if query != "" {
		query += "&"
	}
	return fmt.Sprintf("GET %s?%spage=%d&per_page=100", path, query, page)
}

var threeLists = []lanerepair.List{lanerepair.WorkflowRuns(), lanerepair.CheckSuites(), lanerepair.CheckRuns("latest")}

func (rig *needsRig) showsCommit(sha string, runs ...gitHubRun) {
	const often = 30
	objects := map[string][]string{}
	for _, r := range runs {
		if r.attempt > 0 {
			objects["workflow_runs"] = append(objects["workflow_runs"], r.workflowRun(sha, r.attempt, r.status))
		}
		for attempt := 1; attempt < r.attempt; attempt++ {
			rig.set(attemptRead(r.id, attempt), slices.Repeat([]needAnswer{{status: 200, body: r.workflowRun(sha, attempt, "completed")}}, often)...)
		}
		objects["check_suites"] = append(objects["check_suites"], r.checkSuite(sha))
		for _, c := range r.newest() {
			run := runJSON(c.id, r.suite, r.app, sha, c.status, cmp.Or(r.conclusion, "success"), mins(10*max(r.attempt, 1)+4))
			if r.checkName != "" {
				run = strings.Replace(run, fmt.Sprintf(`"name":"job %d"`, c.id), fmt.Sprintf(`"name":%q`, r.checkName), 1)
			}
			objects["check_runs"] = append(objects["check_runs"], run)
		}
	}
	for _, list := range threeLists {
		all := objects[list.String()]
		pages := slices.Collect(slices.Chunk(all, 100))
		if len(pages) == 0 {
			pages = [][]string{nil}
		}
		for i, page := range pages {
			answer := needAnswer{status: 200, body: fmt.Sprintf(`{"total_count":%d,%q:[%s]}`, len(all), list.String(), strings.Join(page, ","))}
			if i+1 < len(pages) {
				answer.next = i + 2
			}
			rig.set(listRead(list, sha, i+1), slices.Repeat([]needAnswer{answer}, often)...)
		}
	}
}

func (rig *needsRig) showsStatuses(sha string, newer map[string]string) {
	rig.t.Helper()
	statuses := []any{}
	for _, held := range readHead(rig.t, rig.pool, testRepo, sha).Statuses {
		id, state, created := held.ID, string(held.State), held.CreatedAt
		if changed, ok := newer[held.Context]; ok {
			id, state, created = id+1, changed, created.Add(time.Minute)
		}
		statuses = append(statuses, map[string]any{"id": id, "context": held.Context, "state": state, "created_at": githubTime(created), "target_url": nil, "description": nil})
	}
	rig.set(listRead(lanerepair.Statuses(), sha, 1), slices.Repeat([]needAnswer{{status: 200,
		body: gitHubJSON(map[string]any{"state": "pending", "total_count": len(statuses), "statuses": statuses})}}, 30)...)
}

func (w *world) holdsCommit(sha string, runs ...gitHubRun) {
	w.t.Helper()
	for _, r := range runs {
		for attempt := 1; attempt <= r.attempt; attempt++ {
			began, ended, status := mins(10*attempt), mins(10*attempt+5), "completed"
			if attempt == r.attempt {
				status = r.status
			}
			w.attempt(attemptSeed{run: r.id, attempt: attempt, suite: r.suite, sha: sha, status: status, startedAt: &began, updatedAt: ended, firstStored: began,
				firstDelivery: &began, lastDeliv: &ended})
		}
		ended := mins(10*max(r.attempt, 1) + 5)
		w.suite(suiteSeed{id: r.suite, app: r.app, sha: sha, status: r.status, conclusion: "success", latest: len(r.newest()), updatedAt: ended, completedAttempt: new(int16(max(r.attempt, 1))),
			firstStored: ended, firstDelivery: &ended, lastDeliv: &ended})
		for _, c := range r.checks {
			at := mins(10*c.attempt + 4)
			w.doneRun(c.id, r.suite, sha, r.app, at)
			if r.attempt > 0 {
				w.job(c.id, r.id, c.attempt, sha, "completed", at)
			}
		}
	}
	w.exec(`update ci_check_suites set created_at = $1 where head_sha = $2`, mins(0), sha)
	w.exec(`update ci_check_runs set check_suite_created_at = $1 where head_sha = $2`, mins(0), sha)
	w.exec(`insert into ci_head_evidence (repo, head_sha, generation) values ($1, $2, 1) on conflict do nothing`, testRepo, sha)
}

func threeSuites(sha int64) []gitHubRun {
	base := sha * 100
	return []gitHubRun{
		{id: base + 11, suite: base + 1, app: testApp, attempt: 1, status: "completed", checks: []gitHubCheck{{base + 21, "completed", 1}, {base + 22, "completed", 1}}},
		{id: base + 12, suite: base + 2, app: testApp, attempt: 2, status: "completed", checks: []gitHubCheck{{base + 23, "completed", 1}, {base + 24, "completed", 2}, {base + 25, "completed", 2}}},
		{suite: base + 3, app: otherApp, status: "completed", checks: []gitHubCheck{{base + 26, "completed", 1}}},
	}
}

type wholeRig struct {
	*silentRig
	pass *repairPass
	scan *accountScan
}

func newWholeRig(t *testing.T) *wholeRig {
	rig := &wholeRig{silentRig: newSilentRig(t)}
	rig.at(60)
	return rig
}

func (rig *wholeRig) takes(needs int) {
	rig.pass.mu.Lock()
	defer rig.pass.mu.Unlock()
	rig.scan.reads.counts.places.needs = needs
}

func (rig *wholeRig) at(minute int) {
	rig.mu.Lock()
	rig.now = mins(minute)
	rig.mu.Unlock()
	rig.pass = newRepairPass(time.Now(), time.Minute)
	account, _, _ := strings.Cut(testRepo, "/")
	rig.scan = &accountScan{reads: rig.step.installationOf(rig.t.Context(), rig.pass, account)}
	rig.scan.reads.needs = true
}

func (rig *wholeRig) due(sha string) silentRow {
	rig.t.Helper()
	rig.exec(`insert into ci_silent_commits (repo, head_sha, message_at, counts_from, held, generation, judged_through, first_asked_at, asked_at, ended_at)
		values ($1, $2, $3, $3, true, 1, $4, $4, $4, $4) on conflict (repo, head_sha) do update set ended_at = excluded.ended_at`, testRepo, sha, mins(30), mins(60))
	return rig.row(sha).silentRow
}

func (rig *wholeRig) reads(sha string) []string {
	t := rig.t
	t.Helper()
	owed, err := rig.step.oweWhole(t.Context(), []silentRow{rig.due(sha)})
	if err != nil {
		t.Fatal(err)
	}
	before := len(rig.needsRig.reads())
	for _, n := range owed {
		if state, _ := rig.step.readable(t.Context(), rig.pass, rig.scan.reads, n.object); state != repoReadable {
			t.Fatalf("the repository is %v\n%s", state, rig.logs)
		}
		rig.step.readWhole(rig.scan, n)
	}
	if rig.scan.err != nil {
		t.Fatal(rig.scan.err)
	}
	return rig.needsRig.reads()[before:]
}

func (rig *wholeRig) missing(sha string) []Gap {
	rig.t.Helper()
	head, err := Read(rig.t.Context(), rig.pool, testRepo, sha)
	if err != nil {
		rig.t.Fatal(err)
	}
	return head.Missing
}

func (rig *wholeRig) openRuns(sha string) (open int) {
	rig.t.Helper()
	if err := rig.pool.QueryRow(rig.t.Context(), `select (select count(*) from ci_check_runs where head_sha = $1 and status <> 'completed' and check_run_id <> 200123)
		+ (select count(*) from ci_workflow_runs where head_sha = $1 and status <> 'completed')`, sha).Scan(&open); err != nil {
		rig.t.Fatal(err)
	}
	return open
}

func threeListReads(sha string) (reads []string) {
	for _, list := range threeLists {
		reads = append(reads, listRead(list, sha, 1))
	}
	return reads
}

func TestAWholeReadEndsEveryGap(t *testing.T) {
	t.Parallel()
	lost := map[string]string{
		"the end of a workflow run":                         `update ci_workflow_runs set status = 'in_progress', conclusion = '' where run_id = 200111`,
		"the end of the re-run's workflow run":              `update ci_workflow_runs set status = 'in_progress', conclusion = '' where run_id = 200112 and run_attempt = 2`,
		"the end of the first attempt's workflow run":       `update ci_workflow_runs set status = 'in_progress', conclusion = '' where run_id = 200112 and run_attempt = 1`,
		"every message of the first attempt's workflow run": `delete from ci_workflow_runs where run_id = 200112 and run_attempt = 1`,
		"every message of a workflow run":                   `delete from ci_workflow_runs where run_id = 200111`,
		"the end of the suites":                             `delete from ci_check_suites where head_sha = $1`,
		"the end of the check runs":                         `update ci_check_runs set status = 'in_progress', conclusion = '', completed_at = null where head_sha = $1`,
		"every message of a check run": `with gone as (delete from ci_check_runs where check_run_id in (200122, 200125) returning check_run_id)
			delete from ci_workflow_jobs where job_id in (select check_run_id from gone)`,
	}
	var all []string
	for _, statement := range lost {
		if !strings.HasPrefix(statement, "delete from ci_workflow_runs") {
			all = append(all, statement)
		}
	}
	slices.Sort(all)
	lose := func(rig *wholeRig, sha, statement string) {
		if strings.Contains(statement, "$1") {
			rig.exec(statement, sha)
			return
		}
		rig.exec(statement)
	}
	check := func(name string, statements ...string) {
		t.Run("lost: "+name, func(t *testing.T) {
			t.Parallel()
			rig := newWholeRig(t)
			sha := rig.head(2001)
			rig.holdsCommit(sha, threeSuites(2001)...)
			rig.showsCommit(sha, threeSuites(2001)...)
			if gaps := rig.missing(sha); len(gaps) != 0 {
				t.Fatalf("with every message stored the commit misses %+v", gaps)
			}
			for _, statement := range statements {
				lose(rig, sha, statement)
			}
			if gaps := rig.missing(sha); len(gaps) == 0 && rig.openRuns(sha) == 0 {
				t.Fatal("with these messages lost the commit reads whole")
			}
			want := threeListReads(sha)
			if slices.ContainsFunc(statements, func(of string) bool { return strings.Contains(of, "200112 and run_attempt = 1") }) {
				want = append(want, attemptRead(200112, 1))
			}
			if got := rig.reads(sha); !slices.Equal(got, want) {
				t.Errorf("the whole read sends\n%s\nwant\n%s\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"), rig.logs)
			}
			rig.apply()
			if gaps := rig.missing(sha); len(gaps) != 0 {
				t.Errorf("after the whole read the commit misses %+v", gaps)
			}
			open := rig.openRuns(sha)
			if stored := rig.row(sha); open != 0 || stored.wholeReads != 1 || stored.readAt == nil {
				t.Errorf("after the whole read %d runs are open and the row counts %d reads, want none open and one read", open, stored.wholeReads)
			}
			for _, r := range rig.github.Requests() {
				if strings.Contains(r.Path, sha) && r.Caller != WholeCaller {
					t.Errorf("%s counts under %q, want %s", r.Path, r.Caller, WholeCaller)
				}
			}
		})
	}
	for name, statement := range lost {
		check(name, statement)
	}
	check("the last messages of every kind", all...)

	row := func(name string, run func(t *testing.T, rig *wholeRig)) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run(t, newWholeRig(t))
		})
	}
	row("a run goes on by the first list", func(t *testing.T, rig *wholeRig) {
		sha, runs := rig.head(2001), threeSuites(2001)
		rig.holdsCommit(sha, runs...)
		runs[1].status = "in_progress"
		rig.showsCommit(sha, runs...)
		if got := rig.reads(sha); !slices.Equal(got, threeListReads(sha)[:1]) {
			t.Errorf("the read sends %v, want the first list alone", got)
		}
		if stored := rig.row(sha); stored.wholeReads != 0 || stored.ended != nil || stored.asked == nil || !stored.asked.Equal(mins(60)) {
			t.Errorf("the row is %+v, want no read counted and the next question from now", stored)
		}
	})
	row("a run of another App goes on by the third list", func(t *testing.T, rig *wholeRig) {
		sha, runs := rig.head(2001), threeSuites(2001)
		rig.holdsCommit(sha, runs...)
		runs[2].checks[0].status = "in_progress"
		rig.showsCommit(sha, runs...)
		rig.exec(`delete from ci_check_runs where check_run_id = 200126`)
		if got := rig.reads(sha); !slices.Equal(got, threeListReads(sha)) {
			t.Errorf("the read sends %v, want the three lists", got)
		}
		rig.apply()
		var status string
		if err := rig.pool.QueryRow(t.Context(), `select status from ci_check_runs where check_run_id = 200126`).Scan(&status); err != nil {
			t.Fatal(err)
		}
		if stored := rig.row(sha); status != "in_progress" || stored.wholeReads != 0 || stored.ended != nil {
			t.Errorf("the run is stored as %q and the row is %+v, want in_progress and no read counted", status, stored)
		}
	})
	for _, status := range []int{http.StatusForbidden, http.StatusInternalServerError} {
		row(fmt.Sprintf("GitHub refuses the first list with %d", status), func(t *testing.T, rig *wholeRig) {
			sha := rig.head(2001)
			rig.holdsCommit(sha, threeSuites(2001)...)
			rig.set(listRead(threeLists[0], sha, 1), slices.Repeat([]needAnswer{{status: status, body: `{"message":"no"}`}}, 10)...)
			for range 2 {
				if got := rig.reads(sha); len(got) == 0 || got[0] != listRead(threeLists[0], sha, 1) || slices.Contains(got, listRead(threeLists[1], sha, 1)) {
					t.Errorf("the read sends %v, want the first list alone", got)
				}
				if stored := rig.row(sha); stored.wholeReads != 0 || stored.ended != nil || !stored.asked.Equal(mins(60)) || stored.refused != status {
					t.Errorf("the row is %+v, want no read counted, the status %d and the next question from now", stored, status)
				}
			}
			if warned := warnings(rig.logs, "GitHub gave no whole answer for a commit"); warned != 1 {
				t.Errorf("%d lines name the refusal, want one for both reads\n%s", warned, rig.logs)
			}
		})
	}
	many := func() []gitHubRun {
		runs := threeSuites(2001)
		for i := range int64(2) {
			of := gitHubRun{id: 300011 + i, suite: 300001 + i, app: testApp, attempt: 1, status: "completed"}
			for c := range int64(75) {
				of.checks = append(of.checks, gitHubCheck{310000 + i*1000 + c, "completed", 1})
			}
			runs = append(runs, of)
		}
		return runs
	}
	row("the record lacks two suites with 150 runs", func(t *testing.T, rig *wholeRig) {
		sha := rig.head(2001)
		rig.holdsCommit(sha, threeSuites(2001)...)
		rig.showsCommit(sha, many()...)
		if got := rig.reads(sha); !slices.Equal(got, append(threeListReads(sha), listRead(threeLists[2], sha, 2))) {
			t.Errorf("the read sends %v, want both pages of the third list", got)
		}
		rig.apply()
		if gaps, stored := rig.missing(sha), rig.row(sha); len(gaps) != 0 || stored.wholeReads != 1 {
			t.Errorf("after the read the commit misses %+v and %d reads count, want nothing and one", gaps, stored.wholeReads)
		}
	})
	row("the pass has room for a part of what the read needs", func(t *testing.T, rig *wholeRig) {
		sha := rig.head(2001)
		rig.holdsCommit(sha, threeSuites(2001)...)
		rig.showsCommit(sha, many()...)
		rig.scan.reads.lostOwed = true
		rig.during = func(string) { rig.takes(NeedReadsPerPass) }
		cut := rig.reads(sha)
		rig.during = nil
		if len(cut) == 0 || len(cut) >= 4 {
			t.Fatalf("the read sends %v, want it cut", cut)
		}
		if stored := rig.row(sha); stored.wholeReads != 0 || stored.ended == nil {
			t.Errorf("the row is %+v, want no read counted and the commit still due", stored)
		}
		if len(rig.apply()) == 0 {
			t.Error("nothing of the pages that came is stored")
		}
		rig.at(65)
		rig.reads(sha)
		rig.apply()
		if gaps, stored := rig.missing(sha), rig.row(sha); len(gaps) != 0 || stored.wholeReads != 1 {
			t.Errorf("after the next read the commit misses %+v and %d reads count, want nothing and one", gaps, stored.wholeReads)
		}
	})
	row("no read makes the commit whole", func(t *testing.T, rig *wholeRig) {
		sha := rig.head(2001)
		run := gitHubRun{id: 200112, suite: 200102, app: testApp, attempt: 2, status: "completed", checks: []gitHubCheck{{200124, "completed", 2}}}
		rig.holdsCommit(sha, run)
		rig.showsCommit(sha, run)
		rig.exec(`delete from ci_workflow_runs where run_attempt = 1`)
		rig.set(attemptRead(run.id, 1))
		rig.suites[sha] = []gitHubSuite{{id: run.suite, app: testApp, status: suiteCompleted, at: mins(25)}}
		rig.requests = []contracts.CIReadRequest{rig.requested(2001, sha, 1, mins(26))}
		rig.serves(true)
		reads := map[int]bool{35: false, 40: true, 59: false, 60: true, 99: false, 100: true, 140: false, 600: false}
		for _, minute := range slices.Sorted(maps.Keys(reads)) {
			got := rig.passAt(mins(minute), time.Minute)
			if whole := slices.Contains(got, listRead(threeLists[0], sha, 1)); whole != reads[minute] {
				t.Errorf("the pass at %d minutes sends %v, want a whole read %t\n%s", minute, got, reads[minute], rig.logs)
			}
			rig.apply()
			if minute == 60 {
				rig.restart()
			}
		}
		if named := warnings(rig.logs, "a silent commit is still held"); named != 1 {
			t.Errorf("%d lines name the commit, want one\n%s", named, rig.logs)
		}
	})
	row("a request that stays for more than a day", func(t *testing.T, rig *wholeRig) {
		sha := rig.head(2001)
		rig.ended(2001, sha, "", mins(-2880))
		rig.showsCommit(sha, gitHubRun{id: 20012, suite: 20010, app: testApp, attempt: 1, status: "completed", checks: []gitHubCheck{{20011, "completed", 1}}})
		rig.suites[sha] = []gitHubSuite{{id: 20010, app: testApp, status: suiteCompleted, at: mins(-2880)}}
		rig.requests = []contracts.CIReadRequest{rig.requested(2001, sha, 1, mins(-5))}
		rig.serves(true)
		var read []int
		for _, minute := range []int{0, 20, 60, 100, 800, 1500, 1505, 1600} {
			rig.listFails = minute == 1500
			if slices.Contains(rig.passAt(mins(minute), time.Minute), listRead(threeLists[0], sha, 1)) {
				read = append(read, minute)
			}
			rig.apply()
		}
		if !slices.Equal(read, []int{0, 20, 60}) {
			t.Errorf("the passes at %v minutes read the whole commit, want those at 0, 20 and 60\n%s", read, rig.logs)
		}
	})
	for _, after := range []struct {
		name, status string
		whole        bool
	}{{"makes the commit whole", "completed", false}, {"leaves the commit held", "in_progress", true}} {
		row("the unread need of a run goes first and "+after.name, func(t *testing.T, rig *wholeRig) {
			sha, need := rig.head(2001), runRead(200121)
			rig.holdsCommit(sha, threeSuites(2001)...)
			rig.showsCommit(sha, threeSuites(2001)...)
			rig.exec(`update ci_check_runs set status = 'in_progress', conclusion = '', completed_at = null where check_run_id = 200121`)
			rig.set(need, slices.Repeat([]needAnswer{{status: http.StatusOK, body: runJSON(200121, 200101, testApp, sha, after.status, "success", mins(14))}}, 5)...)
			for _, of := range threeSuites(2001) {
				rig.suites[sha] = append(rig.suites[sha], gitHubSuite{id: of.suite, app: of.app, status: suiteCompleted, at: mins(25)})
			}
			first := rig.passAt(mins(36), time.Minute)
			rig.apply()
			second := rig.passAt(mins(48), time.Minute)
			list := listRead(threeLists[0], sha, 1)
			if !slices.Contains(first, need) || slices.Contains(first, list) || slices.Contains(second, list) != after.whole {
				t.Errorf("the passes read %v and %v, want the run first and then the whole commit %t\n%s", first, second, after.whole, rig.logs)
			}
		})
	}
	row("a read of 9 requests where the needs have 8 left", func(t *testing.T, rig *wholeRig) {
		r := rig.scan.reads
		if state, _ := rig.step.readable(t.Context(), rig.pass, r, lanerepair.Object{Kind: commitWhole, Repo: testRepo}); state != repoReadable {
			t.Fatalf("the repository is %v\n%s", state, rig.logs)
		}
		rig.takes(NeedReadsPerPass - 8)
		offers := readOffers{readMoment: readMoment{needs: r.taken(), room: [2]int{100, 10}, openOfSix: openTurnsOfSix}}
		offers.takes[forOldest][onREST] = 1
		rig.scan.owe([]owed{{object: lanerepair.Object{Kind: commitWhole, Repo: testRepo, HeadSHA: headSHA(1)}, due: mins(1), requests: 9, whole: &silentRow{}},
			{object: lanerepair.Object{Kind: contracts.GithubCheckRun, Repo: testRepo, HeadSHA: headSHA(2), ID: 2}, need: 1, due: mins(2), requests: 1}})
		if offers.offerNeeds(rig.scan); offers.takes[forNeed][onREST] != 1 || rig.scan.due[offers.due[onREST]].need != 1 {
			t.Errorf("the pass offers %+v, want the need behind the whole read", rig.scan.due[offers.due[onREST]])
		}
	})
	row("a commit that needs 21 requests", func(t *testing.T, rig *wholeRig) {
		sha, runs := rig.head(2001), threeSuites(2001)
		runs[1].attempt = 19
		for i := range runs[1].checks {
			runs[1].checks[i].attempt = 19
		}
		rig.holdsCommit(sha, runs...)
		rig.exec(`update ci_workflow_runs set status = 'in_progress' where run_id = 200112 and run_attempt < 19`)
		if got := rig.reads(sha); len(got) != 0 {
			t.Errorf("the read sends %v, want nothing", got)
		}
		if stored := rig.row(sha); stored.wholeReads != wholeReadsPerMessage {
			t.Errorf("the row counts %d reads, want three", stored.wholeReads)
		}
	})
}

// A refusal is GitHub's answer about the object: it is gone, or not shown to us. A rate limit is not, and the
// object is asked for again. Control: readNeed says nothing of the refusal.
func TestARefusedReadNamesItsCommitOnce(t *testing.T) {
	t.Parallel()
	sha := headSHA(2001)
	const run = 1
	list := listRead(threeLists[0], sha, 1)
	objects := []struct {
		name, read, message string
		seed                func(rig *silentRig)
	}{
		{"a need", runRead(run), "GitHub refused to show an owed object", func(rig *silentRig) {
			rig.unsettledRun(run, 101, sha, mins(0))
			rig.doneSuite(101, sha, 1, 1, mins(0))
		}},
		{"a receipt", runRead(run), "receipt remains unread", func(rig *silentRig) {
			rig.loseCopies(1)
			rig.receipt(1, sha, contracts.GithubCheckRun, run, "", 0)
		}},
		{"the first list of a whole read", list, "GitHub gave no whole answer for a commit", func(rig *silentRig) {
			rig.goesOn(2001, sha, "", mins(0))
			rig.suites[sha] = []gitHubSuite{{id: 20010, app: testApp, status: suiteCompleted, at: mins(2)}}
		}},
	}
	for _, object := range objects {
		for _, answer := range []struct {
			name   string
			with   needAnswer
			named  int
			status string
		}{
			{"404", needAnswer{status: http.StatusNotFound, body: `{"message":"Not Found"}`}, 1, "404"},
			{"403", needAnswer{status: http.StatusForbidden, body: `{"message":"Resource not accessible by integration"}`}, 1, "403"},
			{"a rate limit", needAnswer{status: http.StatusForbidden, body: `{"message":"You have exceeded a secondary rate limit."}`}, 0, ""},
		} {
			t.Run(object.name+", "+answer.name, func(t *testing.T) {
				t.Parallel()
				rig := newSilentRig(t)
				rig.head(2001)
				object.seed(rig)
				rig.set(object.read, slices.Repeat([]needAnswer{answer.with}, 20)...)
				var reads int
				for i, minute := range []int{24, 60, 140, 300} {
					for _, read := range rig.passAt(mins(minute), time.Minute) {
						if read == object.read {
							reads++
						}
					}
					rig.applyWithReceipts()
					if i == 1 {
						rig.restart()
					}
				}
				lines := rig.logs.Lines(object.message)
				if named := warnings(rig.logs, object.message); reads == 0 || named != answer.named {
					t.Errorf("after %d reads %d lines name the refusal, want %d\n%s", reads, named, answer.named, rig.logs)
				}
				if answer.named != 0 && (!strings.Contains(lines, sha) || !strings.Contains(lines, answer.status)) {
					t.Errorf("the line does not hold the commit and the status %s: %s", answer.status, lines)
				}
				t.Logf("%d reads", reads)
			})
		}
	}
}

func warnings(logs *logtest.Buffer, message string) int {
	return strings.Count(logs.String(), message)
}
