package cievents

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/lanerepair"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

type listedHead struct {
	t     *testing.T
	sha   string
	lists map[string][]githubObject
	alone map[string][]githubObject
}

func numberIn(of githubObject, name string) int64 {
	n, _ := of[name].(float64)
	return int64(n)
}

func capturedHead(t *testing.T) listedHead {
	t.Helper()
	h := listedHead{t: t, lists: map[string][]githubObject{}, alone: map[string][]githubObject{}}
	each := func(list any) (entries []githubObject) {
		for _, entry := range list.([]any) {
			entries = append(entries, entry.(githubObject))
		}
		return entries
	}
	for list, entries := range map[string]string{"runs": "workflow_runs", "suites": "check_suites", "checks": "check_runs", "jobs": "jobs"} {
		h.lists[list] = each(recordedObject(t, "head-lists", list)[entries])
	}
	for kind, read := range recordedObject(t, "head-lists", "alone") {
		h.alone[kind] = each(read)
	}
	h.sha = h.alone[contracts.GithubCheckRun][0]["head_sha"].(string)
	shift := mins(15).Sub(timeIn(t, h.jobStartedAgain(), "created_at"))
	for _, kinds := range []map[string][]githubObject{h.lists, h.alone} {
		for _, objects := range kinds {
			for _, of := range objects {
				for name, value := range of {
					if text, _ := value.(string); strings.HasSuffix(name, "_at") && text != "" {
						of[name] = timeIn(t, of, name).Add(shift).Format(time.RFC3339)
					}
				}
			}
		}
	}
	return h
}

func timeIn(t *testing.T, of githubObject, name string) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339, of[name].(string))
	if err != nil {
		t.Fatal(err)
	}
	return at
}

func (h listedHead) jobStartedAgain() githubObject {
	for _, job := range h.alone[contracts.GithubWorkflowJob] {
		if numberIn(job, "run_attempt") > 1 {
			return job
		}
	}
	h.t.Fatal("the captured head holds no job of a second attempt")
	return nil
}

func (h listedHead) startedAgain() int64 {
	for _, run := range h.alone[contracts.GithubWorkflowRun] {
		if numberIn(run, "run_attempt") > 1 {
			return numberIn(run, "id")
		}
	}
	h.t.Fatal("the captured head holds no run with two attempts")
	return 0
}

func (h listedHead) withJobs(jobs int) int64 {
	for _, run := range h.alone[contracts.GithubWorkflowRun] {
		if id := numberIn(run, "id"); id != h.startedAgain() && len(h.jobsOf(id)) == jobs {
			return id
		}
	}
	h.t.Fatalf("the captured head holds no run with one attempt and %d jobs", jobs)
	return 0
}

func (h listedHead) attemptOf(run, attempt int64) githubObject {
	for _, of := range h.alone[contracts.GithubWorkflowRun] {
		if numberIn(of, "id") == run && numberIn(of, "run_attempt") == attempt {
			return of
		}
	}
	h.t.Fatalf("the captured head holds no attempt %d of run %d", attempt, run)
	return nil
}

func (h listedHead) withCheck(job githubObject) []listedObject {
	return append(lostAt(contracts.GithubWorkflowJob, job), lostAt(contracts.GithubCheckRun, h.check(numberIn(job, "id")))...)
}

func (h listedHead) jobsOf(run int64) (jobs []githubObject) {
	for _, job := range h.alone[contracts.GithubWorkflowJob] {
		if numberIn(job, "run_id") == run {
			jobs = append(jobs, job)
		}
	}
	slices.SortFunc(jobs, func(a, b githubObject) int { return int(numberIn(a, "id") - numberIn(b, "id")) })
	return jobs
}

func (h listedHead) check(id int64) githubObject {
	for _, check := range h.alone[contracts.GithubCheckRun] {
		if numberIn(check, "id") == id {
			return check
		}
	}
	h.t.Fatalf("the captured head holds no check run %d", id)
	return nil
}

func listOf(entries string, objects []githubObject, total int) needAnswer {
	body, err := json.Marshal(githubObject{"total_count": total, entries: objects})
	if err != nil {
		panic(err)
	}
	return needAnswer{status: http.StatusOK, body: string(body)}
}

func checksPage(sha string, page int) string {
	return fmt.Sprintf("GET /repos/%s/commits/%s/check-runs?filter=all&page=%d&per_page=100", testRepo, sha, page)
}

func suitesPage(sha string) string {
	return fmt.Sprintf("GET /repos/%s/commits/%s/check-suites?page=1&per_page=30", testRepo, sha)
}

func jobsPage(run int64) string {
	return fmt.Sprintf("GET /repos/%s/actions/runs/%d/jobs?filter=all&page=1&per_page=30", testRepo, run)
}

func runsPage(from, to time.Time) string {
	created := from.Add(-runCreatedEarlier).UTC().Format(time.RFC3339) + ".." + to.UTC().Format(time.RFC3339)
	return fmt.Sprintf("GET /repos/%s/actions/runs?created=%s&page=1&per_page=100", testRepo, url.QueryEscape(created))
}

func readAloneKey(kind string, of githubObject) string {
	switch id := numberIn(of, "id"); kind {
	case contracts.GithubWorkflowRun:
		return fmt.Sprintf("GET /repos/%s/actions/runs/%d/attempts/%d", testRepo, id, numberIn(of, "run_attempt"))
	case contracts.GithubCheckSuite:
		return fmt.Sprintf("GET /repos/%s/check-suites/%d", testRepo, id)
	case contracts.GithubWorkflowJob:
		return fmt.Sprintf("GET /repos/%s/actions/jobs/%d", testRepo, id)
	default:
		return runRead(id)
	}
}

type listedObject struct {
	kind string
	of   githubObject
}

func (o listedObject) attempt() int {
	if o.kind == contracts.GithubWorkflowRun {
		return int(numberIn(o.of, "run_attempt"))
	}
	return 0
}

func lostAt(kind string, objects ...githubObject) (lost []listedObject) {
	for _, of := range objects {
		lost = append(lost, listedObject{kind, of})
	}
	return lost
}

func newListRig(t *testing.T, sha string, lost []listedObject) *needsRig {
	t.Helper()
	rig := newNeedsRig(t)
	rig.loseCopies(len(lost))
	for i, o := range lost {
		rig.receipt(i+1, sha, o.kind, numberIn(o.of, "id"), "", o.attempt())
		body, err := json.Marshal(o.of)
		if err != nil {
			t.Fatal(err)
		}
		rig.set(readAloneKey(o.kind, o.of), needAnswer{status: http.StatusOK, body: string(body)})
	}
	return rig
}

func newCapturedRig(t *testing.T, h listedHead, lost []listedObject) *needsRig {
	t.Helper()
	rig := newListRig(t, h.sha, lost)
	rig.set(runsPage(mins(15), mins(15)), listOf("workflow_runs", h.lists["runs"], len(h.lists["runs"])))
	rig.set(suitesPage(h.sha), listOf("check_suites", h.lists["suites"], len(h.lists["suites"])))
	rig.set(checksPage(h.sha, 1), listOf("check_runs", h.lists["checks"], len(h.lists["checks"])))
	for _, run := range h.alone[contracts.GithubWorkflowRun] {
		jobs := h.jobsOf(numberIn(run, "id"))
		if numberIn(run, "id") == h.startedAgain() {
			jobs = h.lists["jobs"]
		}
		rig.set(jobsPage(numberIn(run, "id")), listOf("jobs", jobs, len(jobs)))
	}
	return rig
}

func (rig *needsRig) receivedAt(at time.Time, id int64) {
	rig.t.Helper()
	rig.exec(`update ci_receipt_debts set received_at = $1 where object_id = $2 and kind in ('check_run', 'workflow_job')`, at, id)
}

func (rig *needsRig) wantJobsOfTheirAttempts(lost []listedObject) {
	rig.t.Helper()
	for _, o := range lost {
		if o.kind != contracts.GithubWorkflowJob {
			continue
		}
		var attempt int64
		if err := rig.pool.QueryRow(rig.t.Context(), `select run_attempt from ci_workflow_jobs where job_id = $1`, numberIn(o.of, "id")).Scan(&attempt); err != nil {
			rig.t.Fatal(err)
		}
		if want := numberIn(o.of, "run_attempt"); attempt != want {
			rig.t.Errorf("job %d is stored with attempt %d, want %d", numberIn(o.of, "id"), attempt, want)
		}
	}
}

func (rig *needsRig) left() int {
	rig.t.Helper()
	var n int
	if err := rig.pool.QueryRow(rig.t.Context(), `select count(*) from ci_receipt_debts where answered_through < raw_seq`).Scan(&n); err != nil {
		rig.t.Fatal(err)
	}
	return n
}

func (rig *needsRig) wantAnswersOfSingleReads(lost []listedObject) {
	rig.t.Helper()
	_, msgs := answersAfter(rig.t, rig.js, 0)
	if len(msgs) != len(lost) {
		rig.t.Errorf("%d answers are published, want %d, one for each owed object", len(msgs), len(lost))
	}
	for _, o := range lost {
		id, attempt := numberIn(o.of, "id"), o.attempt()
		i := slices.IndexFunc(msgs, func(m Message) bool {
			return m.Repair.Kind == o.kind && m.Repair.ObjectID == id && m.Repair.Attempt == attempt
		})
		if i < 0 {
			rig.t.Errorf("no answer of %s %d attempt %d is published", o.kind, id, attempt)
			continue
		}
		body, err := json.Marshal(o.of)
		if err != nil {
			rig.t.Fatal(err)
		}
		of := msgs[i].Repair
		single, err := rig.step.Publisher.Prepare(lanerepair.Read{Object: lanerepair.Object{Kind: o.kind, Repo: testRepo, HeadSHA: of.HeadSHA, ID: id, Attempt: attempt},
			Answers: []lanerepair.Answer{{Kind: o.kind, ID: id, Status: http.StatusOK, Body: body}}}, lanerepair.Fields{})
		if err != nil {
			rig.t.Fatal(err)
		}
		var got, want any
		if json.Unmarshal(of.Body, &got) != nil || json.Unmarshal(single[0].Body, &want) != nil || !reflect.DeepEqual(got, want) {
			rig.t.Errorf("the answer of %s %d is %s, want that of its single read, %s", o.kind, id, of.Body, single[0].Body)
		}
	}
}

// When the recovery comes to a lost object of a head, one list answers it with all others of that head
// that are owed and stand on the same page, and each owed object gets the answer of its own single read.
// The lists are GitHub's own, captured with the single reads of the same objects: three workflow runs,
// one of them with two attempts, their suites, their jobs, and a check run that a workflow made itself.
//
//   - All of them are owed: one list of runs, one of suites, one of check runs, and one of the jobs of the
//     run with two attempts. The two attempts of that run are read alone.
//   - One object is owed that a list could answer, so no list goes out. A job and its check run are two.
//   - Two are owed and the list holds one: the other is read alone.
//   - Dispatch does not know how many attempts a run has: its jobs come from the run's own list.
//   - The times of the run prove that a job is of its first attempt: a stored or answered attempt 1 changed
//     last when a receipt of the job was already there. The list of check runs answers that job, with no
//     request more. An answered receipt proves it too. Where the end of that attempt is owed, it is read
//     before the jobs.
//   - A run was started again, and Dispatch knows its first attempt alone. The job of the second attempt has
//     its first receipt after the last change of attempt 1, so it is read alone, and stored with attempt 2.
//     So is one whose run GitHub's list of runs still shows at attempt 1, where its first receipt is less
//     than Waits.G older than that list.
//   - 130 owed check runs take two pages, the one with the oldest first. An object on the page that is not
//     owed is not applied. Where the pass ends after one page, that page's answers count.
//   - Every list fails: the objects go out alone, the pass sends its hundred, and the next pass reads the
//     rest.
//   - A deploy cuts the pass while a list is on its way, or the process stops there and gives no claim
//     back: the next pass applies all, also with 10,000 other answers of the repository in the stream.
//
// The controls: a list goes out for one lost object; the newest attempt alone is listed; what is not owed
// is applied; an object that the list left out counts as answered; a job of a run with two attempts comes
// from the head's list; that list answers a job where attempt 1 is the newest known one, or where its run's
// list went out after its first receipt by any time; the claims are those of a single read.
func TestOneListAnswersTheOwedObjectsOfAHead(t *testing.T) {
	t.Parallel()
	h := capturedHead(t)
	runs, suites, checks, jobs := h.alone[contracts.GithubWorkflowRun], h.alone[contracts.GithubCheckSuite],
		h.alone[contracts.GithubCheckRun], h.alone[contracts.GithubWorkflowJob]
	again, once := h.startedAgain(), h.withJobs(2)
	whole := slices.Concat(lostAt(contracts.GithubWorkflowRun, runs...), lostAt(contracts.GithubCheckSuite, suites...),
		lostAt(contracts.GithubCheckRun, checks...), lostAt(contracts.GithubWorkflowJob, jobs...))
	var attempts []string
	for _, run := range runs {
		if numberIn(run, "id") == again {
			attempts = append(attempts, readAloneKey(contracts.GithubWorkflowRun, run))
		}
	}
	jobOnce := h.jobsOf(once)[0]
	jobAndCheck := append(lostAt(contracts.GithubCheckRun, h.check(numberIn(jobOnce, "id"))), lostAt(contracts.GithubWorkflowJob, jobOnce)...)
	jobsAndChecks := lostAt(contracts.GithubWorkflowJob, h.jobsOf(once)...)
	for _, job := range h.jobsOf(once) {
		jobsAndChecks = append(jobsAndChecks, lostAt(contracts.GithubCheckRun, h.check(numberIn(job, "id")))...)
	}
	secondJob := h.jobStartedAgain()
	secondJobAndCheck := h.withCheck(secondJob)
	firstOf := func(id int64) string { return readAloneKey(contracts.GithubWorkflowRun, h.attemptOf(id, 1)) }
	firstEnded := timeIn(t, h.attemptOf(again, 1), "updated_at")
	began := mins(10)
	for _, row := range []struct {
		name string
		lost []listedObject
		seed func(*needsRig)
		want []string
	}{
		{name: "all objects of the head", lost: whole,
			want: append(attempts, runsPage(mins(15), mins(15)), suitesPage(h.sha), checksPage(h.sha, 1), jobsPage(again))},
		{name: "one check run", lost: lostAt(contracts.GithubCheckRun, checks[0]), want: []string{readAloneKey(contracts.GithubCheckRun, checks[0])}},
		{name: "one suite and one run", lost: append(lostAt(contracts.GithubCheckSuite, suites[0]), whole[slices.IndexFunc(whole, func(o listedObject) bool { return numberIn(o.of, "id") == once })]),
			want: []string{readAloneKey(contracts.GithubCheckSuite, suites[0]), fmt.Sprintf("GET /repos/%s/actions/runs/%d/attempts/1", testRepo, once)}},
		{name: "a job and its check run", lost: jobAndCheck, want: []string{checksPage(h.sha, 1)}, seed: func(rig *needsRig) {
			rig.attempt(attemptSeed{run: once, attempt: 1, suite: 1, sha: h.sha, status: "completed", startedAt: &began, updatedAt: began, firstStored: began})
			rig.exec(`insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid, stream_epoch,
				raw_seq, received_at, receipt_seq, raw_stream, answered_through)
				select repo, repository_id, head_sha, kind, object_id, context, attempt, 'queued', stream_epoch, raw_seq, $1, receipt_seq, raw_stream, raw_seq
				from ci_receipt_debts where raw_seq = 1`, began)
		}},
		{name: "a run, and a job of it with its check run", lost: append(lostAt(contracts.GithubWorkflowRun, h.attemptOf(once, 1)), jobAndCheck...),
			seed: func(rig *needsRig) { rig.receivedAt(timeIn(t, jobOnce, "created_at"), numberIn(jobOnce, "id")) },
			want: []string{firstOf(once), checksPage(h.sha, 1)}},
		{name: "jobs that are stored as queued, and then the end of their run", lost: append(slices.Clone(jobsAndChecks), lostAt(contracts.GithubWorkflowRun, h.attemptOf(once, 1))...),
			seed: func(rig *needsRig) {
				queued := timeIn(t, jobOnce, "created_at")
				started := queued.Add(-time.Second)
				rig.attempt(attemptSeed{run: once, attempt: 1, suite: 1, sha: h.sha, status: "in_progress", startedAt: &started, updatedAt: started, firstStored: started})
				for _, job := range h.jobsOf(once) {
					rig.job(numberIn(job, "id"), once, 1, h.sha, "queued", queued)
					rig.receivedAt(queued, numberIn(job, "id"))
				}
			}, want: []string{firstOf(once), checksPage(h.sha, 1)}},
		{name: "a job of a second attempt that nobody knows", lost: secondJobAndCheck, seed: func(rig *needsRig) {
			rig.attempt(attemptSeed{run: again, attempt: 1, suite: 1, sha: h.sha, status: "completed", startedAt: &firstEnded, updatedAt: firstEnded, firstStored: firstEnded})
		}, want: []string{checksPage(h.sha, 1), readAloneKey(contracts.GithubWorkflowJob, secondJob)}},
		{name: "a job of a second attempt that GitHub's list of runs does not show yet",
			lost: slices.Concat(lostAt(contracts.GithubWorkflowRun, h.attemptOf(again, 1), h.attemptOf(once, 1)), secondJobAndCheck),
			seed: func(rig *needsRig) {
				rig.set(runsPage(mins(15), mins(15)), listOf("workflow_runs", []githubObject{h.attemptOf(again, 1), h.attemptOf(once, 1)}, 2))
				rig.receivedAt(mins(28), numberIn(secondJob, "id"))
			}, want: []string{runsPage(mins(15), mins(15)), checksPage(h.sha, 1), readAloneKey(contracts.GithubWorkflowJob, secondJob)}},
		{name: "two suites, one of which the list leaves out", lost: lostAt(contracts.GithubCheckSuite, suites[:2]...), seed: func(rig *needsRig) {
			left := slices.DeleteFunc(slices.Clone(h.lists["suites"]), func(s githubObject) bool { return numberIn(s, "id") == numberIn(suites[1], "id") })
			rig.set(suitesPage(h.sha), listOf("check_suites", left, len(left)))
		}, want: []string{suitesPage(h.sha), readAloneKey(contracts.GithubCheckSuite, suites[1])}},
		{name: "the jobs of a run whose attempts nobody knows", lost: jobsAndChecks, want: []string{checksPage(h.sha, 1), jobsPage(once)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCapturedRig(t, h, row.lost)
			if row.seed != nil {
				row.seed(rig)
			}
			got := rig.passAt(mins(29), time.Minute)
			slices.Sort(got)
			if want := slices.Sorted(slices.Values(row.want)); !slices.Equal(got, want) {
				t.Errorf("the pass asked for %q, want %q\n%s", got, want, rig.logs)
			}
			rig.wantAnswersOfSingleReads(row.lost)
			if rig.applyWithReceipts(); rig.left() != 0 {
				t.Errorf("%d receipts are not answered, want none", rig.left())
			}
			rig.wantJobsOfTheirAttempts(row.lost)
		})
	}

	const many, notOwed = 130, int64(5000)
	sha := headSHA(760)
	page := func(checks []githubObject) needAnswer { return listOf("check_runs", checks, many+1) }
	var lost []listedObject
	newest := []githubObject{checkAt(sha, notOwed)}
	for n := range many {
		lost = append(lost, listedObject{contracts.GithubCheckRun, checkAt(sha, int64(1000+n))})
	}
	for _, o := range slices.Backward(lost) {
		newest = append(newest, o.of)
	}
	manyRig := func(t *testing.T) *needsRig {
		rig := newListRig(t, sha, lost)
		rig.exec(`insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid, stream_epoch,
			raw_seq, received_at, receipt_seq, raw_stream, answered_through)
			select repo, repository_id, head_sha, kind, $1, context, attempt, 'answered', stream_epoch, raw_seq, received_at, receipt_seq, raw_stream, raw_seq
			from ci_receipt_debts where raw_seq = 1`, notOwed)
		rig.set(checksPage(sha, 1), page(newest[:100]))
		rig.set(checksPage(sha, 2), page(newest[100:]))
		return rig
	}
	warm := func(rig *needsRig) {
		if _, err := rig.step.Publisher.GitHub.RepositoryToken(rig.t.Context(), "octo-org", "octo-repo"); err != nil {
			rig.t.Fatal(err)
		}
	}

	t.Run("130 check runs", func(t *testing.T) {
		t.Parallel()
		rig := manyRig(t)
		if got, want := rig.passAt(mins(29), time.Minute), []string{checksPage(sha, 2), checksPage(sha, 1)}; !slices.Equal(got, want) {
			t.Errorf("the pass asked for %q, want %q\n%s", got, want, rig.logs)
		}
		rig.wantAnswersOfSingleReads(lost)
	})
	t.Run("the pass ends after one page", func(t *testing.T) {
		t.Parallel()
		rig := manyRig(t)
		warm(rig)
		rig.used = usedCeiling(needsRigLimit) - 1
		if got, want := rig.passAt(mins(29), time.Minute), []string{checksPage(sha, 2)}; !slices.Equal(got, want) {
			t.Fatalf("with one request left the pass asked for %q, want %q\n%s", got, want, rig.logs)
		}
		if rig.applyWithReceipts(); rig.left() != 99 {
			t.Errorf("%d receipts are not answered, want the 99 of the other page", rig.left())
		}
	})
	t.Run("every list fails", func(t *testing.T) {
		t.Parallel()
		rig := manyRig(t)
		warm(rig)
		failed := needAnswer{status: http.StatusBadGateway, body: `{"message":"Server Error"}`}
		rig.set(checksPage(sha, 1), failed, page(newest[:100]))
		rig.set(checksPage(sha, 2), failed, page(newest[100:]))
		got := rig.passAt(mins(29), time.Minute)
		if len(got) != CIRepairReadsPerPass || got[0] != checksPage(sha, 2) || got[32] != checksPage(sha, 1) {
			t.Fatalf("the pass sent %d requests, %q, want %d, a list first and a list after its 31 objects\n%s", len(got), got, CIRepairReadsPerPass, rig.logs)
		}
		if rig.applyWithReceipts(); rig.left() != many-98 {
			t.Errorf("%d receipts are not answered, want %d", rig.left(), many-98)
		}
		if got := rig.passAt(mins(34), time.Minute); !slices.Equal(got, []string{checksPage(sha, 1)}) {
			t.Errorf("the next pass asked for %q, want the list with the rest\n%s", got, rig.logs)
		}
		if rig.applyWithReceipts(); rig.left() != 0 {
			t.Errorf("%d receipts are not answered after the second pass, want none", rig.left())
		}
	})
	for _, c := range []struct {
		name   string
		stops  bool
		others int
	}{{"a deploy cuts the pass", false, 0}, {"the process stops", true, 0}, {"the process stops", true, 10000}} {
		t.Run(fmt.Sprintf("%s while a list is on its way, with %d other answers in the stream", c.name, c.others), func(t *testing.T) {
			t.Parallel()
			rig := manyRig(t)
			rig.set(checksPage(sha, 1), needAnswer{cut: true}, page(newest[:100]))
			rig.cutPass(checksPage(sha, 1), c.stops)
			rig.applyWithReceipts()
			rig.applied = storeOtherAnswers(t, rig.js, testRepo, c.others)
			if got, want := rig.passAt(mins(34), time.Minute), []string{checksPage(sha, 1)}; !slices.Equal(got, want) {
				t.Errorf("the repeated pass asked for %q, want %q\n%s", got, want, rig.logs)
			}
			if rig.applyWithReceipts(); rig.left() != 0 {
				t.Errorf("%d receipts are not answered, want none", rig.left())
			}
		})
	}
}

func checkAt(sha string, id int64) (check githubObject) {
	if err := json.Unmarshal([]byte(runJSON(id, 1, testApp, sha, "completed", "success", mins(15))), &check); err != nil {
		panic(err)
	}
	return check
}

func (rig *needsRig) cutPass(key string, stops bool) {
	rig.t.Helper()
	putBack := func() {}
	ctx, cancel := context.WithCancel(rig.t.Context())
	defer cancel()
	rig.mu.Lock()
	rig.now = mins(29)
	rig.during = func(asked string) {
		if asked == key {
			if stops {
				putBack = claimsAtTheStop(rig.t, rig.pool)
			}
			cancel()
		}
	}
	rig.mu.Unlock()
	rig.step.Run(ctx, time.Now().Add(time.Minute))
	putBack()
	if ctx.Err() == nil {
		rig.t.Fatalf("the pass did not ask for %s", key)
	}
	rig.mu.Lock()
	rig.during = nil
	rig.mu.Unlock()
}

func newPageRig(t *testing.T, objects int) (*needsRig, string, []githubObject) {
	t.Helper()
	sha := headSHA(770)
	var lost []listedObject
	var newest []githubObject
	for n := range objects {
		lost = append(lost, listedObject{contracts.GithubCheckRun, checkAt(sha, int64(1000+n))})
	}
	for _, o := range slices.Backward(lost) {
		newest = append(newest, o.of)
	}
	rig := newListRig(t, sha, lost)
	rig.set(checksPage(sha, 1), listOf("check_runs", newest, objects))
	return rig, checksPage(sha, 1), newest
}

func (rig *needsRig) count(query string) (n int) {
	rig.t.Helper()
	if err := rig.pool.QueryRow(rig.t.Context(), query).Scan(&n); err != nil {
		rig.t.Fatal(err)
	}
	return n
}

const (
	storedAnswers  = `select count(*) from ci_repair_outbox`
	owedUnclaimed  = `select count(*) from ci_receipt_debts where raw_seq > claimed_through and raw_seq > answered_through`
	claimedForever = `select count(*) from ci_receipt_debts where claimed_at = 'infinity'`
)

// The claims of a page are one transaction and its answers another, whatever the page holds, because a
// pass can bring up to 10,000 answers. A list of 100 owed objects takes as many connections of the pool
// as one of 10.
//
//   - A process that stops between the claims and the answers leaves all 100 owed: the next pass frees the
//     claims at once and asks for the list again.
//   - One that stops between the store and the publish leaves 100 stored answers, and the next pass
//     publishes them with no request.
//   - The next pass publishes 2,500 stored answers, in portions.
//   - The intake holds the locks of 50 objects of the page and then takes those of the other 50, the newest
//     first. The page claims those 50 and leaves the rest, both end, and the pass asks for the rest when it
//     comes to it. Where the intake holds the 50 for the whole pass, the stored place stays before the first
//     of them, and the next pass reads them.
//   - One answer cannot be prepared: the other 99 are stored, and the next pass does not ask for it.
//
// The control stores each answer in a transaction of its own.
func TestAPageOfAnswersTakesAFixedNumberOfTransactions(t *testing.T) {
	const lookupAndToken = 2
	t.Parallel()
	t.Run("100 objects as 10", func(t *testing.T) {
		t.Parallel()
		took := map[int]int64{}
		for _, objects := range []int{10, 100} {
			rig, _, _ := newPageRig(t, objects)
			before := rig.pool.Stat().AcquireCount()
			rig.passAt(mins(29), time.Minute)
			took[objects] = rig.pool.Stat().AcquireCount() - before
			if rig.applyWithReceipts(); rig.left() != 0 {
				t.Errorf("%d of %d receipts are not answered", rig.left(), objects)
			}
		}
		if took[10] != took[100] {
			t.Errorf("a list of 10 objects took %d transactions and one of 100 took %d, want the same", took[10], took[100])
		}
	})
	t.Run("a stop between the claims and the answers", func(t *testing.T) {
		t.Parallel()
		rig, list, newest := newPageRig(t, 100)
		rig.set(list, listOf("check_runs", newest, 100), listOf("check_runs", newest, 100))
		var putBack func()
		rig.during = func(string) { putBack = claimsAtTheStop(t, rig.pool) }
		rig.passAt(mins(29), time.Minute)
		rig.during = nil
		putBack()
		if err := rig.js.PurgeStream(testnatsstream.NotificationsStream); err != nil {
			t.Fatal(err)
		}
		purged, err := rig.js.StreamInfo(testnatsstream.NotificationsStream)
		if err != nil {
			t.Fatal(err)
		}
		rig.applied = purged.State.LastSeq
		if claimed := rig.count(`select count(*) from ci_receipt_debts where claimed_through > 0`); claimed != 100 {
			t.Fatalf("%d receipts were claimed while the list was on its way, want 100", claimed)
		}
		if got := rig.passAt(mins(34), time.Minute); !slices.Equal(got, []string{list}) {
			t.Errorf("the next pass asked for %q, want the list again\n%s", got, rig.logs)
		}
		if rig.applyWithReceipts(); rig.left() != 0 {
			t.Errorf("%d receipts are not answered, want none", rig.left())
		}
	})
	t.Run("a stop between the store and the publish", func(t *testing.T) {
		t.Parallel()
		rig, _, _ := newPageRig(t, 100)
		rig.step.stopBeforePublish = func() bool { return true }
		rig.passAt(mins(29), time.Minute)
		if stored, forever := rig.count(storedAnswers), rig.count(claimedForever); stored != 100 || forever != 100 {
			t.Fatalf("%d answers are stored and %d claims have ended, want 100 of each", stored, forever)
		}
		rig.step.stopBeforePublish = nil
		if got := rig.passAt(mins(34), time.Minute); len(got) != 0 || rig.count(storedAnswers) != 0 {
			t.Errorf("the next pass asked for %q and left %d stored answers, want no request and none", got, rig.count(storedAnswers))
		}
		if rig.applyWithReceipts(); rig.left() != 0 {
			t.Errorf("%d receipts are not answered, want none", rig.left())
		}
	})
	t.Run("2,500 stored answers", func(t *testing.T) {
		t.Parallel()
		rig, _, _ := newPageRig(t, 10)
		rig.step.stopBeforePublish = func() bool { return true }
		rig.passAt(mins(29), time.Minute)
		rig.step.stopBeforePublish = nil
		rig.exec(`insert into ci_repair_outbox (message_id, subject, answer, repo, head_sha, kind, object_id, context, attempt, stream_epoch,
				raw_stream, claimed_through)
			select message_id || '-' || n, subject, answer, repo, head_sha, kind, object_id, context, attempt, stream_epoch, raw_stream, claimed_through
			from (select * from ci_repair_outbox order by message_id limit 1) o, generate_series(1, 2490) n`)
		rig.exec(`update ci_repair_outbox set answer = 'no answer' where message_id = (select min(message_id) from ci_repair_outbox)`)
		rig.passAt(mins(34), time.Minute)
		if left := rig.count(storedAnswers); left != 1 {
			t.Errorf("%d of 2,500 stored answers are left, want the one that does not decode", left)
		}
	})
	lockedBy := func(t *testing.T, rig *needsRig, checks []githubObject) (tx pgx.Tx, lock func([]githubObject) error) {
		tx, err := rig.pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) })
		lock = func(checks []githubObject) error {
			for _, check := range checks {
				o := lanerepair.Object{Kind: contracts.GithubCheckRun, Repo: testRepo, HeadSHA: headSHA(770), ID: numberIn(check, "id")}
				if err := lockReceiptObject(t.Context(), tx, receiptLockKey(rig.step.Publisher.CopyStream(), rig.epoch, o)); err != nil {
					return err
				}
			}
			return nil
		}
		if err := lock(checks); err != nil {
			t.Fatal(err)
		}
		return tx, lock
	}
	for _, c := range []struct {
		name                string
		places, lists, owed int
	}{
		{"the intake takes the locks of 50 objects and then of the others", CIRepairReadsPerPass, 2, 0},
		{"the second list takes the last place of the pass", lookupAndToken + 2, 2, 0},
		{"the first list took the last place of the pass", lookupAndToken + 1, 1, 50},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			rig, list, newest := newPageRig(t, 100)
			rig.step.ReadsPerPass = c.places
			rig.set(list, listOf("check_runs", newest, 100), listOf("check_runs", newest, 100))
			tx, lock := lockedBy(t, rig, newest[:50])
			intake, once := make(chan error, 1), sync.Once{}
			rig.during = func(string) {
				once.Do(func() {
					if err := lock(newest[50:]); err != nil {
						intake <- err
						return
					}
					go func() {
						lockWaitIn(t.Context(), rig.pool, 30*time.Second)
						intake <- tx.Commit(t.Context())
					}()
				})
			}
			got := rig.passAt(mins(29), time.Minute)
			if err := <-intake; err != nil {
				t.Fatalf("the intake's transaction: %v", err)
			}
			if want := slices.Repeat([]string{list}, c.lists); !slices.Equal(got, want) {
				t.Errorf("a pass of %d requests asked for %q, want %q: the list for the 50 free objects, and again for the others where a place is left",
					c.places, got, want)
			}
			if rig.applyWithReceipts(); rig.left() != c.owed {
				t.Errorf("%d receipts are not answered, want %d", rig.left(), c.owed)
			}
		})
	}
	t.Run("the intake holds the locks of 50 objects for the whole pass", func(t *testing.T) {
		t.Parallel()
		rig, list, newest := newPageRig(t, 100)
		rig.set(list, listOf("check_runs", newest, 100), listOf("check_runs", newest, 100))
		tx, _ := lockedBy(t, rig, newest[:50])
		if got := rig.passAt(mins(29), time.Minute); !slices.Equal(got, []string{list}) {
			t.Errorf("the pass asked for %q, want the list once", got)
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		if rig.applyWithReceipts(); rig.left() != 50 || rig.count(owedUnclaimed) != 50 {
			t.Errorf("%d receipts are not answered and %d have no claim, want the 50 that the intake held", rig.left(), rig.count(owedUnclaimed))
		}
		if place := rig.count(`select after_raw from ci_loss_recovery where after_guid = ''`); place != 51 {
			t.Errorf("the stored place is before receipt %d, want 51, the first that is left", place)
		}
		if rig.passAt(mins(34), time.Minute); rig.count(owedUnclaimed) != 0 {
			t.Errorf("after the next pass %d receipts are owed, want none\n%s", rig.count(owedUnclaimed), rig.logs)
		}
	})
	t.Run("one answer cannot be prepared", func(t *testing.T) {
		t.Parallel()
		rig, list, newest := newPageRig(t, 100)
		broken := slices.Clone(newest)
		broken[40] = maps.Clone(broken[40])
		broken[40]["output"] = 5
		rig.set(list, listOf("check_runs", broken, 100))
		rig.passAt(mins(29), time.Minute)
		if rig.applyWithReceipts(); rig.left() != 1 || rig.count(owedUnclaimed) != 0 {
			t.Errorf("%d receipts are not answered and %d have no claim, want one, with a claim", rig.left(), rig.count(owedUnclaimed))
		}
		if got := rig.passAt(mins(34), time.Minute); len(got) != 0 {
			t.Errorf("the next pass asked for %q, want nothing", got)
		}
	})
}

// A list or a query that always fails must not take the only request of every pass. The object that
// it went out for goes alone in the next pass, so each object is answered in the end, once.
func TestAFailedGroupDoesNotTakeTheOnlyRequestOfEveryPass(t *testing.T) {
	t.Parallel()
	const objects, passes = 3, 6
	eachAloneOnce := func(t *testing.T, alone map[string]int) {
		t.Helper()
		for asked, times := range alone {
			if times != 1 {
				t.Errorf("%s was asked for alone %d times, want once", asked, times)
			}
		}
		if len(alone) != objects {
			t.Errorf("%d objects were asked for alone, want each of the %d: %v", len(alone), objects, alone)
		}
	}
	t.Run("a list", func(t *testing.T) {
		t.Parallel()
		rig, list, _ := newPageRig(t, objects)
		rig.set(list, slices.Repeat([]needAnswer{{status: http.StatusBadGateway, body: `{"message":"Server Error"}`}}, passes)...)
		if _, err := rig.step.Publisher.GitHub.RepositoryToken(t.Context(), "octo-org", "octo-repo"); err != nil {
			t.Fatal(err)
		}
		rig.step.ReadsPerPass = 1
		alone := map[string]int{}
		for n := range passes {
			got := rig.passAt(mins(29+n), time.Minute)
			if len(got) > 1 {
				t.Errorf("pass %d asked for %q, want at most one request", n, got)
			}
			for _, asked := range got {
				if asked != list {
					alone[asked]++
				}
			}
			rig.applyWithReceipts()
		}
		if rig.left() != 0 {
			t.Errorf("%d receipts are not answered after %d passes, which asked for %q", rig.left(), passes, rig.reads())
		}
		eachAloneOnce(t, alone)
	})
	t.Run("a query", func(t *testing.T) {
		t.Parallel()
		rig, acme := newBatchRig(t, objects, everyStatus, nil, nil)
		rig.setGitHub(func(g *budgetGitHub) { g.failQuery = func(asked []string) bool { return len(asked) > 1 } })
		rig.step.ReadsPerPass = 1
		for n := range passes {
			before := len(rig.queries())
			rig.pass(t.Context())
			if sent := len(rig.queries()) - before; sent > 1 {
				t.Errorf("pass %d sent %d queries, want at most one", n, sent)
			}
		}
		alone := map[string]int{}
		for _, asked := range rig.queries() {
			if len(asked) == 1 {
				alone[asked[0]]++
			}
		}
		if owed := rig.owed(acme.name, 0); owed != 0 {
			t.Errorf("%d statuses are owed after %d passes, which asked for %q", owed, passes, rig.queries())
		}
		eachAloneOnce(t, alone)
	})
}

// A list of runs that names a run at attempt 1 proves the attempt of each job whose first receipt is at
// least Waits.G older than the moment before that list went out. It proves it in later passes too, as a
// job never changes its attempt. A list goes out at minute 24 and is all that its pass reads. Each job
// here has its first receipt after the last change of its run's attempt 1, so nothing else proves it.
//
//   - Two passes later the job comes from the head's list. The first receipt can be that of its check run.
//   - The run was started again after the list: the job of the second attempt is read alone, and stored
//     with attempt 2.
//   - A job whose first receipt is one minute older than the list is read alone. So is one whose first
//     receipt is one minute older than a list that takes two minutes to come.
//   - A later list names attempt 2: the job of the first attempt still comes from the head's list, and that
//     of the second is read alone.
//   - Another process does the last pass. It knows no list, and reads the job alone.
//
// Once a head owes no job, the next pass that reads anything forgets its runs.
//
// The controls: the process keeps that attempt 1 was named, but not when; it leaves out the two minutes, or
// counts them from the list's answer; it forgets the run when a list names attempt 2; it takes the first
// receipt of the job's own kind; it keeps nothing; it forgets nothing.
func TestAListOfRunsProvesTheJobsKnownBeforeItInLaterPasses(t *testing.T) {
	t.Parallel()
	h := capturedHead(t)
	again, once := h.startedAgain(), h.withJobs(2)
	job, second := h.jobsOf(once)[0], h.jobStartedAgain()
	first := h.jobsOf(again)[slices.IndexFunc(h.jobsOf(again), func(job githubObject) bool { return numberIn(job, "run_attempt") == 1 })]
	other := h.attemptOf(h.withJobs(1), 1)
	another := maps.Clone(other)
	another["id"], another["check_suite_id"] = float64(1000099), float64(1000098)
	listed := lostAt(contracts.GithubWorkflowRun, h.attemptOf(again, 1), h.attemptOf(once, 1))
	suite := lostAt(contracts.GithubCheckSuite, h.alone[contracts.GithubCheckSuite][0])
	alone := func(job githubObject) string { return readAloneKey(contracts.GithubWorkflowJob, job) }
	for _, row := range []struct {
		name  string
		lost  []listedObject
		first map[int64]time.Time
		seed  func(*needsRig)
		moves bool
		want  []string
	}{
		{name: "two passes later", lost: slices.Concat(suite, h.withCheck(job)), first: map[int64]time.Time{numberIn(job, "id"): mins(21)},
			want: []string{checksPage(h.sha, 1)}},
		{name: "the check run's receipt came first", lost: slices.Concat(suite, h.withCheck(job)), first: map[int64]time.Time{numberIn(job, "id"): mins(21)},
			seed: func(rig *needsRig) {
				rig.exec(`update ci_receipt_debts set received_at = $1 where object_id = $2 and kind = 'workflow_job'`, mins(26), numberIn(job, "id"))
			}, want: []string{checksPage(h.sha, 1)}},
		{name: "the run was started again after the list", lost: slices.Concat(suite, h.withCheck(second)),
			first: map[int64]time.Time{numberIn(second, "id"): mins(26)}, want: []string{checksPage(h.sha, 1), alone(second)}},
		{name: "one minute before the list", lost: slices.Concat(suite, h.withCheck(job)), first: map[int64]time.Time{numberIn(job, "id"): mins(23)},
			want: []string{checksPage(h.sha, 1), alone(job)}},
		{name: "one minute before a list that takes two minutes", lost: slices.Concat(suite, h.withCheck(job)),
			first: map[int64]time.Time{numberIn(job, "id"): mins(23)}, seed: func(rig *needsRig) {
				rig.during = func(key string) {
					if key == runsPage(mins(15), mins(15)) {
						rig.mu.Lock()
						defer rig.mu.Unlock()
						rig.now = mins(26)
					}
				}
			}, want: []string{checksPage(h.sha, 1), alone(job)}},
		{name: "a later list names attempt 2", lost: slices.Concat(lostAt(contracts.GithubWorkflowRun, other, another), h.withCheck(first), h.withCheck(second)),
			first: map[int64]time.Time{numberIn(first, "id"): mins(21), numberIn(second, "id"): mins(26)},
			want:  []string{runsPage(mins(15), mins(15)), checksPage(h.sha, 1), alone(second)}},
		{name: "another process", lost: slices.Concat(suite, h.withCheck(job)), first: map[int64]time.Time{numberIn(job, "id"): mins(21)}, moves: true,
			want: []string{checksPage(h.sha, 1), alone(job)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			lost := slices.Concat(listed, row.lost)
			rig := newCapturedRig(t, h, lost)
			runs := func(of ...githubObject) needAnswer { return listOf("workflow_runs", of, len(of)) }
			rig.set(runsPage(mins(15), mins(15)), runs(h.attemptOf(again, 1), h.attemptOf(once, 1)), runs(h.attemptOf(again, 2), other, another))
			for id, at := range row.first {
				rig.receivedAt(at, id)
			}
			if row.seed != nil {
				row.seed(rig)
			}
			if _, err := rig.step.Publisher.GitHub.RepositoryToken(t.Context(), "octo-org", "octo-repo"); err != nil {
				t.Fatal(err)
			}
			rig.step.ReadsPerPass = 1
			if got, want := rig.passAt(mins(24), time.Minute), []string{runsPage(mins(15), mins(15))}; !slices.Equal(got, want) {
				t.Fatalf("the first pass asked for %q, want %q\n%s", got, want, rig.logs)
			}
			rig.applyWithReceipts()
			if row.lost[0].kind == contracts.GithubCheckSuite {
				if got, want := rig.passAt(mins(29), time.Minute), []string{readAloneKey(contracts.GithubCheckSuite, suite[0].of)}; !slices.Equal(got, want) {
					t.Fatalf("the second pass asked for %q, want %q\n%s", got, want, rig.logs)
				}
				rig.applyWithReceipts()
			}
			if rig.step.ReadsPerPass = 0; row.moves {
				rig.step.runsListed.at = nil
			}
			got := rig.passAt(mins(34), time.Minute)
			slices.Sort(got)
			if want := slices.Sorted(slices.Values(row.want)); !slices.Equal(got, want) {
				t.Errorf("the last pass asked for %q, want %q\n%s", got, want, rig.logs)
			}
			rig.wantAnswersOfSingleReads(lost)
			if rig.applyWithReceipts(); rig.left() != 0 {
				t.Errorf("%d receipts are not answered, want none", rig.left())
			}
			rig.wantJobsOfTheirAttempts(lost)
			rig.step.knownRuns(t.Context())
			if repos, _ := rig.step.runsListed.heads(); len(repos) != 0 {
				t.Errorf("the process keeps the listed runs of %d heads that owe no job, want none", len(repos))
			}
		})
	}
}
