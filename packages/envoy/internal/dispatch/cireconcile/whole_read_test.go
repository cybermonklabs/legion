package cireconcile

import (
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

// workflowRunsPath is the path GitHub lists the harness repository's workflow runs at, each head's
// by its head_sha.
const workflowRunsPath = "/repos/" + gitHubRepository + "/actions/runs"

// workflowRun is one GitHub Actions workflow run of the harness's repository as GET
// /repos/{owner}/{repo}/actions/runs lists it: its id, its check suite, the event that started it,
// its workflow file, and its attempt with that attempt's start.
func workflowRun(id, suiteID int64, event, path string, attempt int, startedAt string) object {
	return object{
		"id": id, "name": "CI", "check_suite_id": suiteID, "event": event, "path": path,
		"run_attempt": attempt, "run_started_at": startedAt, "status": "completed", "conclusion": "success",
		"html_url": "https://github.com/" + gitHubRepository + "/actions/runs/" + strconv.FormatInt(id, 10),
	}
}

// workflowRunListings is how many listings of pull's workflow runs GitHub was sent from index from
// on.
func (h *harness) workflowRunListings(from int, pull fakePull) int {
	h.t.Helper()
	listed := 0
	for _, request := range h.github.sincePath(from, workflowRunsPath) {
		_, query, _ := strings.Cut(request.url, "?")
		values, err := url.ParseQuery(query)
		if err != nil {
			h.t.Fatalf("the listing %s has no query GitHub reads: %v", request.url, err)
		}
		if values.Get("head_sha") == pull.sha {
			listed++
		}
	}
	return listed
}

// askWholeRead asks for a whole read of pull, as a settle or a writer's results read asks
// (delivery.RequestCIWholeReads).
func (h *harness) askWholeRead(pull fakePull) {
	h.t.Helper()
	if err := delivery.RequestCIWholeReads(h.ctx, h.pool, []delivery.CIWholeRead{{Repo: gitHubRepository, Number: int(pull.number), SHA: pull.sha}}); err != nil {
		h.t.Fatalf("ask a whole read of #%d: %v", pull.number, err)
	}
	if asked := h.wholeReadAsked(pull); asked != pull.sha {
		h.t.Fatalf("the request of #%d names %q, want %.7s", pull.number, asked, pull.sha)
	}
}

// wholeReadAsked is the commit pull's row asks a whole read of (pull_request_heads.ci_read_whole_sha),
// "" for none.
func (h *harness) wholeReadAsked(pull fakePull) string {
	h.t.Helper()
	var asked *string
	if err := h.pool.QueryRow(h.ctx, `select ci_read_whole_sha from pull_request_heads where repo = $1 and number = $2`,
		gitHubRepository, pull.number).Scan(&asked); err != nil {
		h.t.Fatalf("read the whole-read request of #%d: %v", pull.number, err)
	}
	if asked == nil {
		return ""
	}
	return *asked
}

// ciReadVersion is the head version the row of repository's pull request number is stamped read
// at (pull_request_heads.ci_read_version), not valid for none.
func (h *harness) ciReadVersion(repository string, number int64) pgtype.Int8 {
	h.t.Helper()
	var version pgtype.Int8
	if err := h.pool.QueryRow(h.ctx, `select ci_read_version from pull_request_heads where repo = $1 and number = $2`,
		repository, number).Scan(&version); err != nil {
		h.t.Fatalf("read the stamp version of %s#%d: %v", repository, number, err)
	}
	return version
}

// actionsRun is check run id of name, completed with success, of GitHub Actions' suite 900 at pull's
// head, as GitHub's listing and its webhook carry it.
func actionsRun(pull fakePull, id int64, name string) object {
	return atHead(gitHubRepository, pull.sha, checkRun(id, name, "completed", "success", githubActionsApp, "2026-11-05T03:01:00Z"))
}

// ciFacts are suite 900's facts as the listing of ciRun gives them.
var ciFacts = cistore.SuiteFacts{
	Path: ".github/workflows/ci.yaml", Event: "pull_request", RunID: "5001",
	Attempts: []cistore.Attempt{{Number: 1, StartedAt: "2026-11-05T03:00:00Z"}},
}

// ciRun is the workflow run of GitHub Actions' suite 900 at a head, whose facts are ciFacts.
func ciRun() object {
	return workflowRun(5001, 900, "pull_request", ".github/workflows/ci.yaml", 1, "2026-11-05T03:00:00Z")
}

// A read of a head whose record lacks the facts of a GitHub Actions suite of its runs, as one with
// no record lacks them, lists the head's workflow runs once and writes the suite's workflow file,
// event, run id and attempt into the record. A head whose record holds them lists nothing, and a
// listing GitHub fails writes nothing of the suite while the head's runs are still recorded. A
// listing that runs past ten pages, a thousand runs, is asked for its first ten pages alone and
// then fails as GitHub's failure does: it writes nothing of the suite and is named at WARN with the
// bound, while the head's runs are still recorded. The control is a read that never lists: the
// first head's record holds no facts of suite 900.
func TestAReadListsTheWorkflowRunsOfASuiteTheRecordLacks(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	lacking, holding, failed := head(61), head(62), head(63)
	h.listHeads(lacking, holding)
	for _, pull := range []fakePull{lacking, holding, failed} {
		h.github.setCheckRuns(gitHubRepository, pull.sha, actionsRun(pull, 1, "ci-ok"))
		h.github.setWorkflowRuns(gitHubRepository, pull.sha, ciRun())
	}
	held := cistore.State{
		Checks: map[string]cistore.Check{
			"ci-ok": {Name: "ci-ok", CheckRunID: 1, URL: "https://github.com/" + gitHubRepository + "/runs/1", Status: "completed",
				Conclusion: "success", ObservedAt: "2026-11-05T03:01:00Z", AppID: contracts.GithubActionsAppID, SuiteID: "900"},
		},
		Suites:      map[string]cistore.Suite{},
		RunsWhole:   true,
		SuiteFacts:  map[string]cistore.SuiteFacts{"900": ciFacts},
		LastEventAt: h.ciClock.Now().UnixMilli(),
	}
	h.putRecordAt(gitHubOwner, gitHubName, holding, held)

	h.pass()

	if listed := h.workflowRunListings(0, lacking); listed != 1 {
		t.Fatalf("the read of the head whose record lacks suite 900 listed its workflow runs %d times, want once", listed)
	}
	record := h.recordOf(lacking, lacking.number)
	if record == nil {
		t.Fatal("the read left the head no record")
	}
	if facts := record.SuiteFacts["900"]; !slices.Equal(facts.Attempts, ciFacts.Attempts) || facts.Path != ciFacts.Path ||
		facts.Event != ciFacts.Event || facts.RunID != ciFacts.RunID || facts.Listed {
		t.Fatalf("the record holds suite 900 as %+v, want the listing's facts %+v", facts, ciFacts)
	}
	if listed := h.workflowRunListings(0, holding); listed != 0 {
		t.Fatalf("the read of the head whose record holds suite 900 listed its workflow runs %d times, want none", listed)
	}

	h.listHeads(failed)
	h.github.failNext(workflowRunsPath)
	sent := h.github.count()
	h.pass()

	if listed := h.workflowRunListings(sent, failed); listed != 1 {
		t.Fatalf("the read of the third head listed its workflow runs %d times, want once", listed)
	}
	for _, pull := range []fakePull{lacking, holding} {
		if listed := h.workflowRunListings(sent, pull); listed != 0 {
			t.Fatalf("the second pass listed the workflow runs of #%d, whose record holds suite 900, %d times, want none", pull.number, listed)
		}
	}
	record = h.recordOf(failed, failed.number)
	if record == nil || record.Checks["ci-ok"].CheckRunID != 1 {
		t.Fatalf("the head whose listing GitHub failed holds %+v, want its check run recorded", record)
	}
	if facts, known := record.SuiteFacts["900"]; known {
		t.Fatalf("a listing GitHub failed wrote suite 900 as %+v, want nothing", facts)
	}

	paged := head(64)
	h.listHeads(paged)
	h.github.setCheckRuns(gitHubRepository, paged.sha, actionsRun(paged, 1, "ci-ok"))
	runs := []object{ciRun()}
	for id := int64(1); len(runs) <= 1000; id++ {
		runs = append(runs, workflowRun(6000+id, 1000+id, "push", ".github/workflows/nightly.yaml", 1, "2026-11-05T02:00:00Z"))
	}
	h.github.setWorkflowRuns(gitHubRepository, paged.sha, runs...)
	sent = h.github.count()
	h.pass()

	if listed := h.workflowRunListings(sent, paged); listed != 10 {
		t.Fatalf("the read of a head with %d workflow runs asked for %d pages of them, want 10", len(runs), listed)
	}
	record = h.recordOf(paged, paged.number)
	if record == nil || record.Checks["ci-ok"].CheckRunID != 1 {
		t.Fatalf("the head whose listing ran past ten pages holds %+v, want its check run recorded", record)
	}
	if facts, known := record.SuiteFacts["900"]; known {
		t.Fatalf("a listing that ran past ten pages wrote suite 900 as %+v, want nothing", facts)
	}
	named := false
	for _, line := range h.lines("ci reconcile read no workflow run of a head") {
		reason, _ := line["error"].(string)
		named = named || line["pr"] == strconv.FormatInt(paged.number, 10) && strings.Contains(reason, "the listing did not end within 10 pages")
	}
	if !named {
		t.Fatalf("no WARN line names the listing of #%d that ran past ten pages:\n%s", paged.number, h.logs.String())
	}
}

// A read writes the whole listing of a head's check runs: a record an earlier writer rewrote, which
// holds the newest run of its name alone and no mark that its runs are whole, holds every run of the
// name after the read, the newest in Checks and the other in Runs, each with the start GitHub lists
// it with, and is marked whole. The control is a read that writes the runs as RecordRuns does: the
// record is still not whole.
func TestAWholeReadMakesTheRunsWhole(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	pull := head(64)
	h.listHeads(pull)
	first := atHead(gitHubRepository, pull.sha, checkRun(1, "ci-ok", "completed", "failure", otherApp, "2026-11-05T03:01:00Z"))
	first["started_at"] = "2026-11-05T03:00:10Z"
	second := atHead(gitHubRepository, pull.sha, checkRun(2, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:02:00Z"))
	second["started_at"] = "2026-11-05T03:00:20Z"
	h.github.setCheckRuns(gitHubRepository, pull.sha, first, second)
	h.putRecordAt(gitHubOwner, gitHubName, pull, cistore.State{
		Checks: map[string]cistore.Check{
			"ci-ok": {Name: "ci-ok", CheckRunID: 2, URL: "https://github.com/" + gitHubRepository + "/runs/2", Status: "completed",
				Conclusion: "success", ObservedAt: "2026-11-05T03:02:00Z", AppID: strconv.Itoa(otherApp)},
		},
		Suites:      map[string]cistore.Suite{},
		LastEventAt: h.ciClock.Now().UnixMilli(),
	})

	h.pass()

	record := h.recordOf(pull, pull.number)
	if record == nil || !record.RunsWhole {
		t.Fatalf("after the read the record is %+v, want its runs whole", record)
	}
	if newest := record.Checks["ci-ok"]; newest.CheckRunID != 2 || newest.StartedAt != "2026-11-05T03:00:20Z" {
		t.Fatalf("the record's ci-ok is run %d, started at %q, want the newest, run 2, started at 2026-11-05T03:00:20Z", newest.CheckRunID, newest.StartedAt)
	}
	if others := record.Runs["ci-ok"]; len(others) != 1 || others[0].CheckRunID != 1 || others[0].Conclusion != "failure" ||
		others[0].StartedAt != "2026-11-05T03:00:10Z" {
		t.Fatalf("the record's other runs of ci-ok are %+v, want run 1, failed, started at 2026-11-05T03:00:10Z", others)
	}
}

// A head whose record its webhooks carry, which a pass stamped with no GitHub read, is read whole
// once a settle asks for it (pull_request_heads.ci_read_whole_sha) and its newest event is
// UnreadGrace old: not while that event is newer, and then once, its workflow runs listed, after
// which the request is cleared and the next pass reads nothing. A head of a SHA-256 repository, 64
// hex digits, is read as a 40-digit one is. The control is the pass that stamps a carried head
// with no read whatever its row asks.
func TestTheSettlerAsksAWholeReadOfACarriedHead(t *testing.T) {
	t.Parallel()
	for _, pull := range []fakePull{head(65), {number: 66, sha: fmt.Sprintf("%064x", 66)}} {
		t.Run(fmt.Sprintf("a head of %d hex digits", len(pull.sha)), func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, verdictAppID)
			h.listHeads(pull)
			h.post("check_run", webhookFor("check_run", actionsRun(pull, 1, "ci-ok"), pull.number), "carried-1")
			h.github.setCheckRuns(gitHubRepository, pull.sha, actionsRun(pull, 1, "ci-ok"))
			h.github.setWorkflowRuns(gitHubRepository, pull.sha, ciRun())
			h.pass()
			if read := h.ciReadSHA(gitHubRepository, pull.number); read != pull.sha {
				t.Fatalf("the head its webhooks carry is stamped at %q, want %.7s", read, pull.sha)
			}
			if asked := h.github.sincePath(0, runsOf(pull)); len(asked) != 0 {
				t.Fatalf("the pass read the check runs of the head its webhooks carry: %+v", asked)
			}

			h.exec(`update pull_request_heads set event_at = now() where repo = $1 and number = $2`, gitHubRepository, pull.number)
			h.askWholeRead(pull)
			sent := h.github.count()
			h.pass()
			if more := h.github.count() - sent; more != 0 {
				t.Fatalf("a pass inside UnreadGrace of the head's newest event sent GitHub %d requests, want none: %+v", more, h.github.received()[sent:])
			}
			if asked := h.wholeReadAsked(pull); asked != pull.sha {
				t.Fatalf("a pass inside UnreadGrace left the request at %q, want %.7s", asked, pull.sha)
			}

			h.exec(`update pull_request_heads set event_at = $3 where repo = $1 and number = $2`, gitHubRepository, pull.number, longAgo)
			sent = h.github.count()
			h.pass()
			if asked := h.github.sincePath(sent, runsOf(pull)); len(asked) != 1 {
				t.Fatalf("the pass read the check runs of the head a settle asked a whole read of %d times, want once", len(asked))
			}
			if listed := h.workflowRunListings(sent, pull); listed != 1 {
				t.Fatalf("the whole read listed the head's workflow runs %d times, want once", listed)
			}
			if asked := h.wholeReadAsked(pull); asked != "" {
				t.Fatalf("after the whole read the request names %.7s, want it cleared", asked)
			}
			if record := h.recordOf(pull, pull.number); record == nil || !record.SuiteFacts["900"].Known() {
				t.Fatalf("after the whole read the record is %+v, want suite 900's facts", record)
			}
			if read := h.ciReadSHA(gitHubRepository, pull.number); read != pull.sha {
				t.Fatalf("after the whole read the head is stamped at %q, want %.7s", read, pull.sha)
			}

			sent = h.github.count()
			h.pass()
			if more := h.github.count() - sent; more != 0 {
				t.Fatalf("the pass after the request was cleared sent GitHub %d requests, want none: %+v", more, h.github.received()[sent:])
			}
		})
	}
}

// A whole read a settle asked for, whose writes change the head's record, marks the issues that
// hold its pull request owed a settle of their check states (markPullRequest), so the settler
// reads the record it asked for: the record watch marks a write that adds a suite's facts, not one
// that makes the runs whole. The control is a whole read that marks nothing: the issue holds no
// mark after it.
func TestAWholeReadMarksTheHeadsIssuesOwed(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	pull := head(66)
	h.listHeads(pull)
	h.post("check_run", webhookFor("check_run", actionsRun(pull, 1, "ci-ok"), pull.number), "carried-66")
	h.github.setCheckRuns(gitHubRepository, pull.sha, actionsRun(pull, 1, "ci-ok"))
	h.github.setWorkflowRuns(gitHubRepository, pull.sha, ciRun())
	h.pass()
	if read := h.ciReadSHA(gitHubRepository, pull.number); read != pull.sha {
		t.Fatalf("the head its webhooks carry is stamped at %q, want %.7s", read, pull.sha)
	}
	issue := h.issueInRepository(gitHubRepository, pull.number)
	h.askWholeRead(pull)
	after := h.lastMark()

	h.pass()

	if record := h.recordOf(pull, pull.number); record == nil || !record.RunsWhole || !record.SuiteFacts["900"].Known() {
		t.Fatalf("after the whole read the record is %+v, want its runs whole and suite 900's facts", record)
	}
	h.requireMarks(after, map[string]int{issue: 1}, "a whole read a settle asked for, which wrote the head's record")
}

// A whole read a settle asked for marks the head's issues owed even where its write changes
// nothing, as where an earlier pass wrote the record whole and stopped before its mark, and keeps
// the request until that mark lands: a pass whose mark fails leaves the request set, and the next
// pass, which reads the head whole again and writes nothing new, marks the issue and clears it.
// The controls are a pass that marks only a write that changed the record, and one that clears
// the request whether or not its mark landed: either leaves the issue with no mark and no request.
func TestAWholeReadKeepsItsRequestUntilItsMarkLands(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	pull := head(68)
	h.listHeads(pull)
	h.post("check_run", webhookFor("check_run", actionsRun(pull, 1, "ci-ok"), pull.number), "carried-68")
	h.github.setCheckRuns(gitHubRepository, pull.sha, actionsRun(pull, 1, "ci-ok"))
	h.github.setWorkflowRuns(gitHubRepository, pull.sha, ciRun())
	h.pass()
	issue := h.issueInRepository(gitHubRepository, pull.number)
	h.askWholeRead(pull)
	h.pass()
	if record := h.recordOf(pull, pull.number); record == nil || !record.RunsWhole || !record.SuiteFacts["900"].Known() {
		t.Fatalf("after the first whole read the record is %+v, want its runs whole and suite 900's facts", record)
	}

	h.askWholeRead(pull)
	h.failMarkOnce(issue)
	after := h.lastMark()
	h.pass()
	h.requireMarks(after, map[string]int{}, "a whole read whose mark failed")
	if asked := h.wholeReadAsked(pull); asked != pull.sha {
		t.Fatalf("after a whole read whose mark failed the request names %q, want %.7s", asked, pull.sha)
	}

	h.pass()
	h.requireMarks(after, map[string]int{issue: 1}, "the whole read after the one whose mark failed, which wrote nothing new")
	if asked := h.wholeReadAsked(pull); asked != "" {
		t.Fatalf("after the whole read whose mark landed the request names %.7s, want it cleared", asked)
	}
}

// A whole read a settle asked for of a stamped head keeps the request where the look into the
// bucket after its writes fails (carriesHead), and leaves the head unread at the version it read
// (ci_read_sha and ci_read_version): those writes can make the record whole, and a settle then
// clears the request itself, after which a head still stamped would be taken up by no pass. The
// head waits out that failure's retry. Where no settle runs, the pass after the retry reads it whole
// again, marks its issue and clears the request; where a settle clears the request first
// (delivery.ClearCIWholeRead), the pass after the retry still takes the head up and stamps it at
// the version it read. The controls are a pass that clears the request before that look, under
// which the request is gone after the failed look; and one that keeps the stamp, under which the
// head is still stamped after the failed look.
func TestAWholeReadKeepsItsRequestWhereTheLookAfterItsWritesFails(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		settled bool
	}{
		{name: "with no settle between the passes"},
		{name: "with a settle that clears the request", settled: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, verdictAppID)
			advance := h.clockAt(h.ciClock.Now())
			pull := head(69)
			h.listHeads(pull)
			h.post("check_run", webhookFor("check_run", actionsRun(pull, 1, "ci-ok"), pull.number), "carried-69")
			h.github.setCheckRuns(gitHubRepository, pull.sha, actionsRun(pull, 1, "ci-ok"))
			h.github.setWorkflowRuns(gitHubRepository, pull.sha, ciRun())
			writer := h.bindAnswerWriter()
			h.pass()
			if read := h.ciReadSHA(gitHubRepository, pull.number); read != pull.sha {
				t.Fatalf("the head its webhooks carry is stamped at %q, want %.7s", read, pull.sha)
			}
			stamped := h.ciReadVersion(gitHubRepository, pull.number)
			if !stamped.Valid {
				t.Fatal("the head its webhooks carry is stamped at no version")
			}
			issue := h.issueInRepository(gitHubRepository, pull.number)

			h.askWholeRead(pull)
			writer.failLookAfterWrite = true
			sent := h.github.count()
			h.pass()
			if writer.failLookAfterWrite || writer.failNextLook {
				t.Fatalf("the pass made no look into the bucket after a whole read's writes (writes %t, look pending %t)", !writer.failLookAfterWrite, writer.failNextLook)
			}
			if asked := h.github.sincePath(sent, runsOf(pull)); len(asked) != 1 {
				t.Fatalf("the pass read the check runs of the head a settle asked a whole read of %d times, want once", len(asked))
			}
			if asked := h.wholeReadAsked(pull); asked != pull.sha {
				t.Fatalf("after a whole read whose look after its writes failed the request names %q, want %.7s", asked, pull.sha)
			}
			if read, version := h.ciReadSHA(gitHubRepository, pull.number), h.ciReadVersion(gitHubRepository, pull.number); read != "" || version.Valid {
				t.Fatalf("after a whole read whose look after its writes failed the head is stamped at %q, version %+v, want it unread", read, version)
			}
			if row.settled {
				if err := delivery.ClearCIWholeRead(h.ctx, h.pool, gitHubRepository, int(pull.number), pull.sha); err != nil {
					t.Fatalf("clear the request of #%d as a settle clears it: %v", pull.number, err)
				}
			}

			sent = h.github.count()
			h.pass()
			if asked := h.github.sincePath(sent, runsOf(pull)); len(asked) != 0 {
				t.Fatalf("a pass inside the failed look's retry read the head's check runs %d times, want none", len(asked))
			}
			if line := h.passLine(); number(t, line, "heads_unread") != 0 {
				t.Fatalf("the pass line inside the failed look's retry is %v, want no head taken up", line)
			}

			advance(verifyRetry)
			after := h.lastMark()
			sent = h.github.count()
			h.pass()
			if row.settled {
				if line := h.passLine(); number(t, line, "heads_unread") != 1 {
					t.Fatalf("the pass line after the failed look's retry is %v, want the head whose request a settle cleared taken up", line)
				}
				if read, version := h.ciReadSHA(gitHubRepository, pull.number), h.ciReadVersion(gitHubRepository, pull.number); read != pull.sha || version != stamped {
					t.Fatalf("after the pass that took the head up it is stamped at %q, version %+v, want %.7s at version %d", read, version, pull.sha, stamped.Int64)
				}
				return
			}
			if asked := h.github.sincePath(sent, runsOf(pull)); len(asked) != 1 {
				t.Fatalf("the pass after the failed look's retry read the head's check runs %d times, want once", len(asked))
			}
			h.requireMarks(after, map[string]int{issue: 1}, "the whole read after the one whose look failed")
			if asked := h.wholeReadAsked(pull); asked != "" {
				t.Fatalf("after the whole read whose look answered the request names %.7s, want it cleared", asked)
			}
		})
	}
}

// A whole read of a head whose record holds no run of a GitHub Actions suite that the head's
// listing of workflow runs does not give, as a first read holds none, leaves that suite held as
// listed with no facts, so the read after it, asked for again, lists nothing for it. The control
// is a read that marks listed only the suites whose runs the record held before it: the suite is
// neither known nor listed, and the next read lists again.
func TestAWholeReadHoldsASuiteTheListingDoesNotGiveAsListed(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	pull := head(67)
	h.listHeads(pull)
	h.github.setCheckRuns(gitHubRepository, pull.sha, actionsRun(pull, 1, "ci-ok"))

	h.pass()

	if listed := h.workflowRunListings(0, pull); listed != 1 {
		t.Fatalf("the first read listed the head's workflow runs %d times, want once", listed)
	}
	record := h.recordOf(pull, pull.number)
	if record == nil {
		t.Fatal("the read left the head no record")
	}
	if facts := record.SuiteFacts["900"]; !facts.Listed || facts.Known() {
		t.Fatalf("the record holds suite 900, which the listing did not give, as %+v, want it listed with no facts", facts)
	}

	h.askWholeRead(pull)
	sent := h.github.count()
	h.pass()
	if asked := h.github.sincePath(sent, runsOf(pull)); len(asked) != 1 {
		t.Fatalf("the asked read read the head's check runs %d times, want once", len(asked))
	}
	if listed := h.workflowRunListings(sent, pull); listed != 0 {
		t.Fatalf("the read after the suite was listed listed the head's workflow runs %d times, want none", listed)
	}
}
