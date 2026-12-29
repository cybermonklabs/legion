package cireconcile

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const workflowRunsPath = "/repos/" + gitHubRepository + "/actions/runs"

func workflowRun(id, suiteID int64, event, path string, attempt int, startedAt string) object {
	return object{
		"id": id, "name": "CI", "check_suite_id": suiteID, "event": event, "path": path,
		"run_attempt": attempt, "run_started_at": startedAt, "status": "completed", "conclusion": "success",
		"html_url": "https://github.com/" + gitHubRepository + "/actions/runs/" + strconv.FormatInt(id, 10),
	}
}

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

func (h *harness) askWholeRead(pull fakePull) {
	h.t.Helper()
	if err := delivery.RequestCIWholeReads(h.ctx, h.pool, []delivery.CIWholeRead{{Repo: gitHubRepository, Number: int(pull.number), SHA: pull.sha}}); err != nil {
		h.t.Fatalf("ask a whole read of #%d: %v", pull.number, err)
	}
	if asked := h.wholeReadAsked(pull); asked != pull.sha {
		h.t.Fatalf("the request of #%d names %q, want %.7s", pull.number, asked, pull.sha)
	}
}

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

type ciStamp struct {
	sha     pgtype.Text
	version pgtype.Int8
}

func (h *harness) ciReadStamp(repository string, number int64) ciStamp {
	h.t.Helper()
	var stamp ciStamp
	if err := h.pool.QueryRow(h.ctx, `select ci_read_sha, ci_read_version from pull_request_heads where repo = $1 and number = $2`,
		repository, number).Scan(&stamp.sha, &stamp.version); err != nil {
		h.t.Fatalf("read the stamp of %s#%d: %v", repository, number, err)
	}
	return stamp
}

func actionsRun(pull fakePull, id int64, name string) object {
	return atHead(gitHubRepository, pull.sha, checkRun(id, name, "completed", "success", githubActionsApp, "2026-11-05T03:01:00Z"))
}

var ciFacts = cistore.SuiteFacts{
	Path: ".github/workflows/ci.yaml", Event: "pull_request", RunID: "5001",
	Attempts: []cistore.Attempt{{Number: 1, StartedAt: "2026-11-05T03:00:00Z"}},
}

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

func TestAPassThatLostItsLeaseLeavesALaterWholeReadRequest(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	pull := head(67)
	h.listHeads(pull)
	h.post("check_run", webhookFor("check_run", actionsRun(pull, 1, "ci-ok"), pull.number), "carried-67")
	h.github.setCheckRuns(gitHubRepository, pull.sha, actionsRun(pull, 1, "ci-ok"))
	h.github.setWorkflowRuns(gitHubRepository, pull.sha, ciRun())
	h.pass()
	h.askWholeRead(pull)

	h.passWhoseLeaseASuccessorTakes(runsOf(pull), h.replica().Pass, func() {
		if asked := h.wholeReadAsked(pull); asked != "" {
			t.Errorf("after the successor's whole read the request names %.7s, want it cleared", asked)
		}
		h.askWholeRead(pull)
	})

	if asked := h.wholeReadAsked(pull); asked != pull.sha {
		t.Fatalf("after the late pass the request asked since is %q, want %.7s", asked, pull.sha)
	}
}

// A whole read a settle asked for, whose writes change the head's record, marks the issues that
// hold its pull request owed a settle of their check states (markPullRequest), so the settler
// reads the record it asked for: the record watch marks a write that adds a suite's facts, not one
// that makes the runs whole. The mark and the end of the request commit together. The control is a
// whole read that marks nothing: the issue holds no mark after it.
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
	marks := &markWitness{h: h, pull: pull, after: after}
	h.reconciler.Pool = storetest.Traced(t, h.pool, marks, nil)

	h.pass()

	if marks.early != 0 || marks.seen == 0 {
		t.Fatalf("the whole read marked the head's issues %d times, %d of them where a settle could read the mark while the request was still set: "+
			"it would ask for nothing, and the clear would then remove the request", marks.seen, marks.early)
	}
	if record := h.recordOf(pull, pull.number); record == nil || !record.RunsWhole || !record.SuiteFacts["900"].Known() {
		t.Fatalf("after the whole read the record is %+v, want its runs whole and suite 900's facts", record)
	}
	h.requireMarks(after, map[string]int{issue: 1}, "a whole read a settle asked for, which wrote the head's record")
}

type markWitness struct {
	h           *harness
	pull        fakePull
	after       int64
	seen, early int
}

func (w *markWitness) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, w, data.SQL == markHeadQuery)
}

func (w *markWitness) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if marks, _ := ctx.Value(w).(bool); !marks {
		return
	}
	w.seen++
	if len(w.h.marksSince(w.after)) != 0 && w.h.wholeReadAsked(w.pull) != "" {
		w.early++
	}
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
// (ci_read_sha and ci_read_version both null): those writes can make the record whole, and a
// settle then clears the request itself, after which a head still stamped would be taken up by no
// pass. It leaves the head unread also where the pass's own bound ends during that look. The head
// waits out that failure's retry. Where no settle runs, the pass after the retry reads it whole
// again, marks its issue and clears the request; where a settle clears the request first
// (delivery.ClearCIWholeRead), the pass after the retry still takes the head up and stamps it at
// the version it read. The controls are a pass that clears the request before that look, under
// which the request is gone after the failed look; one that keeps the stamp, under which the head
// is still stamped after the failed look; and one that leaves the head unread on the pass's own
// context, under which the head whose pass's bound ended during that look is still stamped.
func TestAWholeReadKeepsItsRequestWhereTheLookAfterItsWritesFails(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		settled   bool
		boundEnds bool
	}{
		{name: "with no settle between the passes"},
		{name: "with a settle that clears the request", settled: true},
		{name: "with the pass's bound ending during the failed look and a settle that clears the request", settled: true, boundEnds: true},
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
			stamped := h.ciReadStamp(gitHubRepository, pull.number)
			if stamped.sha != (pgtype.Text{String: pull.sha, Valid: true}) || !stamped.version.Valid {
				t.Fatalf("the head its webhooks carry is stamped %+v, want %.7s at a version", stamped, pull.sha)
			}
			issue := h.issueInRepository(gitHubRepository, pull.number)

			h.askWholeRead(pull)
			writer.failLookAfterWrite = true
			if row.boundEnds {
				h.reconciler.PassTimeout = Interval
				h.boundByTheTest()
				writer.duringFailedLook = h.endBound
			}
			sent := h.github.count()
			h.pass()
			if writer.failLookAfterWrite || writer.failNextLook || writer.duringFailedLook != nil {
				t.Fatalf("the pass made no look into the bucket after a whole read's writes (writes %t, look pending %t, end of the bound pending %t)",
					!writer.failLookAfterWrite, writer.failNextLook, writer.duringFailedLook != nil)
			}
			if asked := h.github.sincePath(sent, runsOf(pull)); len(asked) != 1 {
				t.Fatalf("the pass read the check runs of the head a settle asked a whole read of %d times, want once", len(asked))
			}
			if asked := h.wholeReadAsked(pull); asked != pull.sha {
				t.Fatalf("after a whole read whose look after its writes failed the request names %q, want %.7s", asked, pull.sha)
			}
			if left := h.ciReadStamp(gitHubRepository, pull.number); left != (ciStamp{}) {
				t.Fatalf("after a whole read whose look after its writes failed the head is stamped %+v, want ci_read_sha and ci_read_version null", left)
			}
			if row.settled {
				if err := delivery.ClearCIWholeRead(h.ctx, h.pool, gitHubRepository, int(pull.number), pull.sha); err != nil {
					t.Fatalf("clear the request of #%d as a settle clears it: %v", pull.number, err)
				}
				if asked := h.wholeReadAsked(pull); asked != "" {
					t.Fatalf("after the settle's clear the request names %.7s, want it cleared", asked)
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
				if got := h.ciReadStamp(gitHubRepository, pull.number); got != stamped {
					t.Fatalf("after the pass that took the head up it is stamped %+v, want %+v, the stamp it held before the whole read", got, stamped)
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

func TestARequestedWholeReadWaitsAfterWorkflowListingFailure(t *testing.T) {
	t.Parallel()
	testRequestedWorkflowListingFailure(t, false)
}

func TestAParentsWholeReadWaitsAfterWorkflowListingFailure(t *testing.T) {
	t.Parallel()
	testRequestedWorkflowListingFailure(t, true)
}

func testRequestedWorkflowListingFailure(t *testing.T, via bool) {
	t.Helper()
	for _, marks := range []bool{true, false} {
		for _, failure := range []string{"server error", "forbidden", "page limit"} {
			t.Run(fmt.Sprintf("marks=%t/%s", marks, failure), func(t *testing.T) {
				t.Parallel()
				h := newHarness(t, verdictAppID)
				advance := h.clockAt(h.ciClock.Now())
				pull := fakePull{number: 7, sha: headSHA}
				h.github.setGrant(map[string]string{"checks": "read", "contents": "read", "metadata": "read", "pull_requests": "read", "statuses": "read"})
				repository := gitHubRepository
				h.listHead()
				if via {
					pull.sha = fmt.Sprintf("%040x", 22416)
					repository = "acme-upstream/widgets"
					h.seedHead(repository, pull.number, pull.sha, "open", longAgo)
					h.exec(`update pull_request_heads set read_via = $2 where repo = $1 and number = $3`,
						repository, gitHubRepository, pull.number)
				}
				h.putRecordAt(gitHubOwner, gitHubName, pull, h.marked(cistore.State{
					Checks: map[string]cistore.Check{
						"old": {Name: "old", CheckRunID: 1, Status: "completed", Conclusion: "success",
							AppID: contracts.GithubActionsAppID, SuiteID: "900", ObservedAt: "2026-11-05T03:01:00Z"},
					},
					RunsWhole: true, LastEventAt: h.ciClock.Now().UnixMilli(),
				}))
				h.pass()
				if read := h.ciReadSHA(repository, pull.number); read != pull.sha {
					t.Fatalf("the initial head is stamped at %q, want %s", read, pull.sha)
				}
				if !marks {
					record := h.recordOf(pull, pull.number)
					record.Webhook, record.WebhookAt = false, 0
					h.putRecordAt(gitHubOwner, gitHubName, pull, *record)
					h.reconciler.markedAt = time.Time{}
				}
				issue := h.issueInRepository(repository, pull.number)
				ask := func() {
					t.Helper()
					if err := delivery.RequestCIWholeReads(h.ctx, h.pool, []delivery.CIWholeRead{
						{Repo: repository, Number: int(pull.number), SHA: pull.sha},
					}); err != nil {
						t.Fatalf("request the whole read: %v", err)
					}
				}
				request := func() string {
					t.Helper()
					var sha *string
					if err := h.pool.QueryRow(h.ctx,
						`select ci_read_whole_sha from pull_request_heads where repo = $1 and number = $2`,
						repository, pull.number).Scan(&sha); err != nil {
						t.Fatalf("read the whole-read request: %v", err)
					}
					if sha == nil {
						return ""
					}
					return *sha
				}
				ask()
				h.github.setCheckRuns(gitHubRepository, pull.sha, actionsRun(pull, 2, "fresh"))
				h.github.setCheckSuites(gitHubRepository, pull.sha,
					atHead(gitHubRepository, pull.sha, checkSuite(901, "completed", "success", githubActionsApp, "2026-11-05T03:02:00Z")))
				h.github.setStatuses(gitHubRepository, pull.sha,
					object{"id": 3, "context": "fresh-status", "state": "success", "created_at": "2026-11-05T03:02:00Z"})
				h.github.setWorkflowRuns(gitHubRepository, pull.sha, ciRun())
				switch failure {
				case "server error":
					h.github.answerStatus(workflowRunsPath, http.StatusBadGateway)
				case "forbidden":
					h.github.answerStatus(workflowRunsPath, http.StatusForbidden)
				case "page limit":
					runs := []object{ciRun()}
					for id := int64(1); len(runs) <= 1000; id++ {
						runs = append(runs, workflowRun(6000+id, 1000+id, "push",
							".github/workflows/nightly.yaml", 1, "2026-11-05T02:00:00Z"))
					}
					h.github.setWorkflowRuns(gitHubRepository, pull.sha, runs...)
				}
				for attempt, wait := range []time.Duration{10 * time.Minute, 20 * time.Minute} {
					before := h.github.count()
					h.pass()
					if h.passLine()["listener_marks"] != marks {
						t.Fatalf("listener marks = %v, want %t", h.passLine()["listener_marks"], marks)
					}
					listings := 1
					if failure == "page limit" {
						listings = 10
					}
					if got := h.workflowRunListings(before, pull); got != listings {
						t.Fatalf("attempt %d made %d workflow listings, want %d", attempt+1, got, listings)
					}
					record := h.recordOf(pull, pull.number)
					if record == nil || record.Checks["fresh"].CheckRunID != 2 {
						t.Fatalf("the failed workflow listing lost the useful check-run observation: %+v", record)
					}
					if record.Suites["901"].Status != "completed" || record.Statuses["fresh-status"].State != "success" {
						t.Fatalf("the failed workflow listing lost useful suite or status observations: %+v", record)
					}
					if facts, found := record.SuiteFacts["900"]; found {
						t.Fatalf("the failed workflow listing recorded suite facts or a Listed mark: %+v", facts)
					}
					if got := request(); got != pull.sha {
						t.Fatalf("the failed workflow listing completed the whole-read request: %q", got)
					}
					var givenUp *string
					if err := h.pool.QueryRow(h.ctx,
						`select ci_gave_up_sha from pull_request_heads where repo = $1 and number = $2`,
						repository, pull.number).Scan(&givenUp); err != nil {
						t.Fatalf("read the head's give-up: %v", err)
					}
					if !via && givenUp != nil {
						t.Fatalf("a workflow-only failure gave up the readable head: %s", *givenUp)
					}
					ask()
					advance(wait - time.Second)
					before = h.github.count()
					h.pass()
					if got := len(h.github.sincePath(before, runsOf(pull))); got != 0 {
						t.Fatalf("attempt %d repeated the whole read before its %s retry: %d calls", attempt+1, wait, got)
					}
					advance(time.Second)
				}
				h.github.answerStatus(workflowRunsPath, 0)
				h.github.setWorkflowRuns(gitHubRepository, pull.sha, ciRun())
				after := h.lastMark()
				before := h.github.count()
				h.pass()
				if got := h.workflowRunListings(before, pull); got != 1 {
					t.Fatalf("the successful retry made %d workflow listings, want once", got)
				}
				if record := h.recordOf(pull, pull.number); record == nil || !record.SuiteFacts["900"].Known() {
					t.Fatalf("the successful retry did not record the workflow facts: %+v", record)
				}
				if got := request(); got != "" {
					t.Fatalf("the successful retry left the whole-read request pending: %s", got)
				}
				h.requireMarks(after, map[string]int{issue: 1}, "the successful workflow-list retry")
			})
		}
	}
}

func TestAFailedWorkflowListingAdvancesTheRecordsExpiry(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.besideAListenerThatMarksRecords()
	advance := h.clockAt(h.ciClock.Now())
	pull := head(68)
	h.listHeads(pull)
	h.post("check_run", webhookFor("check_run", actionsRun(pull, 1, "ci-ok"), pull.number), "expiry-wf-1")
	h.pass()
	if row := h.ciRow(gitHubRepository, pull.number); row.read != pull.sha || !row.expiresWithin(55*time.Minute, 65*time.Minute) {
		t.Fatalf("precondition: head is %+v, want it stamped with a finite expiry", row)
	}
	h.expireRecord(gitHubRepository, pull.number, pull.sha)
	h.askWholeRead(pull)
	h.github.setCheckRuns(gitHubRepository, pull.sha, actionsRun(pull, 2, "ci-ok"))
	h.github.answerStatus(workflowRunsPath, http.StatusForbidden)

	h.pass()

	if row := h.ciRow(gitHubRepository, pull.number); row.read != "" || !row.expiresWithin(55*time.Minute, 65*time.Minute) {
		t.Fatalf("after successful partial writes, head is %+v, want it unread with the recreated record's expiry", row)
	}
	if asked := h.wholeReadAsked(pull); asked != pull.sha {
		t.Fatalf("the failed workflow listing cleared the whole-read request: %q", asked)
	}

	probes := h.probeWrites()
	before := h.github.count()
	advance(Interval)
	h.pass()

	if looked := probes.looked()[probeKey(gitHubRepository, pull.number, pull.sha)]; looked != 0 {
		t.Fatalf("checkExpired probed the waiting head %d times, want none", looked)
	}
	if asked := h.github.sincePath(before, runsOf(pull)); len(asked) != 0 {
		t.Fatalf("the pass read the head %d times inside its workflow wait", len(asked))
	}

	h.github.answerStatus(workflowRunsPath, 0)
	h.github.setWorkflowRuns(gitHubRepository, pull.sha, ciRun())
	advance(10 * time.Minute)
	h.pass()

	if asked := h.wholeReadAsked(pull); asked != "" {
		t.Fatalf("the successful retry left the whole-read request pending: %q", asked)
	}
	if record := h.recordOf(pull, pull.number); record == nil || !record.SuiteFacts["900"].Known() {
		t.Fatalf("the successful retry did not record workflow facts: %+v", record)
	}
}

// A listing of a head's workflow runs writes the completion of each completed attempt it lists,
// the run's updated_at, into the record, as a workflow_run delivery does, so the listener reads a
// check still open in it 2 minutes after the run ended; a running attempt writes none.
func TestAListingWritesACompletedAttemptsCompletion(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	pull := head(66)
	h.listHeads(pull)
	h.github.setCheckRuns(gitHubRepository, pull.sha, actionsRun(pull, 1, "ci-ok"))
	ended := ciRun()
	ended["updated_at"] = "2026-11-05T03:09:00Z"
	running := workflowRun(5002, 901, "pull_request", ".github/workflows/lint.yaml", 1, "2026-11-05T03:00:00Z")
	running["status"], running["conclusion"], running["updated_at"] = "in_progress", nil, "2026-11-05T03:01:00Z"
	h.github.setWorkflowRuns(gitHubRepository, pull.sha, ended, running)

	h.pass()

	record := h.recordOf(pull, pull.number)
	if record == nil {
		t.Fatal("the read left the head no record")
	}
	for suite, want := range map[string]string{
		"900": `[{"number":1,"started_at":"2026-11-05T03:00:00Z","completed_at":"2026-11-05T03:09:00Z"}]`,
		"901": `[{"number":1,"started_at":"2026-11-05T03:00:00Z"}]`,
	} {
		got, err := json.Marshal(record.SuiteFacts[suite].Attempts)
		if err != nil {
			t.Fatalf("encode the attempts of suite %s: %v", suite, err)
		}
		if string(got) != want {
			t.Errorf("the record holds the attempts of suite %s as %s, want %s", suite, got, want)
		}
	}
}

// A read of a head that a re-run's suite holds short of its runs and that another suite holds for
// its missing completion places the re-run's runs in their attempt, from its workflow run's jobs, and
// writes the other suite's completion, in one read: the head is ready after it, with no second read
// for the placement. The control is the re-run's suite alone.
func TestAReadPlacesAShortRerunBesideASuiteMissingItsCompletion(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		pull    fakePull
		missing bool
	}{
		{"beside a suite missing its completion", head(74), true},
		{"alone", head(75), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, verdictAppID)
			pull := row.pull
			h.listHeads(pull)
			h.github.setGrant(map[string]string{"checks": "read", "contents": "read", "metadata": "read", "pull_requests": "read", "statuses": "read", "actions": "read"})
			run := func(suite, id int64, name, completedAt string) object {
				listed := atHead(gitHubRepository, pull.sha, checkRun(id, name, "completed", "success", githubActionsApp, completedAt))
				listed["check_suite"] = object{"id": suite}
				return listed
			}
			suite := func(id int64, runs int, completedAt string) object {
				listed := atHead(gitHubRepository, pull.sha, checkSuite(id, "completed", "success", githubActionsApp, completedAt))
				listed["latest_check_runs_count"] = runs
				return listed
			}
			job := func(id int64, name string) object {
				return object{
					"id": id, "name": name, "run_attempt": 2, "status": "completed", "head_sha": pull.sha,
					"check_run_url": fmt.Sprintf("https://api.github.com/repos/%s/check-runs/%d", gitHubRepository, id),
				}
			}
			st := cistore.State{
				Checks: map[string]cistore.Check{
					"build": {
						Name: "build", CheckRunID: 21, URL: "https://github.com/" + gitHubRepository + "/runs/21", Status: "completed", Conclusion: "success",
						ObservedAt: "2026-11-05T03:15:00Z", AppID: contracts.GithubActionsAppID, SuiteID: "900",
						StartedAt: "2026-11-05T03:15:00Z", CompletedAt: "2026-11-05T03:15:00Z", RunAttempt: 2,
					},
					"test": {
						Name: "test", CheckRunID: 12, URL: "https://github.com/" + gitHubRepository + "/runs/12", Status: "completed", Conclusion: "success",
						ObservedAt: "2026-11-05T03:05:00Z", AppID: contracts.GithubActionsAppID, SuiteID: "900",
						StartedAt: "2026-11-05T03:05:00Z", CompletedAt: "2026-11-05T03:05:00Z",
					},
				},
				Suites: map[string]cistore.Suite{"900": {
					ID: "900", AppID: contracts.GithubActionsAppID, Status: "completed", Conclusion: "success",
					ObservedAt: "2026-11-05T03:20:00Z", LatestRuns: 2, CompletedAttempt: 2,
				}},
				SuiteFacts: map[string]cistore.SuiteFacts{"900": {Path: ".github/workflows/ci.yaml", Event: "pull_request", RunID: "5001", Attempts: []cistore.Attempt{
					{Number: 1, StartedAt: "2026-11-05T03:00:00Z", CompletedAt: "2026-11-05T03:09:00Z"},
					{Number: 2, StartedAt: "2026-11-05T03:10:00Z", CompletedAt: "2026-11-05T03:20:00Z"},
				}}},
				LastEventAt: h.ciClock.Now().UnixMilli(),
			}
			runs := []object{
				run(900, 11, "build", "2026-11-05T03:05:00Z"), run(900, 12, "test", "2026-11-05T03:05:00Z"),
				run(900, 21, "build", "2026-11-05T03:15:00Z"), run(900, 22, "test", "2026-11-05T03:16:00Z"),
			}
			suites := []object{suite(900, 2, "2026-11-05T03:20:00Z")}
			if row.missing {
				st.Checks["lint"] = cistore.Check{
					Name: "lint", CheckRunID: 31, URL: "https://github.com/" + gitHubRepository + "/runs/31", Status: "completed", Conclusion: "success",
					ObservedAt: "2026-11-05T03:11:00Z", AppID: contracts.GithubActionsAppID, SuiteID: "901",
					StartedAt: "2026-11-05T03:11:00Z", CompletedAt: "2026-11-05T03:11:00Z",
				}
				st.SuiteFacts["901"] = cistore.SuiteFacts{Path: ".github/workflows/lint.yaml", Event: "pull_request", RunID: "5002", Attempts: []cistore.Attempt{
					{Number: 1, StartedAt: "2026-11-05T03:10:00Z", CompletedAt: "2026-11-05T03:12:00Z"},
				}}
				runs = append(runs, run(901, 31, "lint", "2026-11-05T03:11:00Z"))
				suites = append(suites, suite(901, 1, "2026-11-05T03:12:00Z"))
			}
			h.putRecordAt(gitHubOwner, gitHubName, pull, h.marked(st))
			h.github.setCheckRuns(gitHubRepository, pull.sha, runs...)
			h.github.setCheckSuites(gitHubRepository, pull.sha, suites...)
			h.github.setRunJobs(gitHubRepository, 5001, job(21, "build"), job(22, "test"))
			if record := h.recordOf(pull, pull.number); record == nil || cistore.SettlementReady(*record) {
				t.Fatalf("the record before the read is %+v, want one held", record)
			}
			h.writeReadRequest(pull)
			from := len(h.github.received())

			h.verifyPass()

			if left := h.readRequests(); len(left) != 0 {
				t.Fatalf("the verify pass left the read requests %+v, want the one answered:\n%s", left, h.logs.String())
			}
			if record := h.recordOf(pull, pull.number); record == nil || !cistore.SettlementReady(*record) {
				t.Errorf("the record after the read is %+v, want it ready", record)
			}
			if listed := len(h.github.sincePath(from, "/repos/"+gitHubRepository+"/actions/runs/5001/jobs")); listed != 1 {
				t.Errorf("the read listed the re-run's jobs %d times, want once", listed)
			}
		})
	}
}

// A read of a head held for a GitHub Actions suite whose check_suite completion never came writes
// the suite's completion with GitHub's count of its runs (latest_check_runs_count), so a head GitHub
// lists one of the suite's two runs of stays held, short of the other, and is not taken for settled;
// its read request stays, for the verify loop to read the head again on its backoff
// (TestAReadThatGitHubAnswersShortOfASuitesCountIsReadAgainOnTheBackoff). The control is GitHub
// listing both runs: the head is ready after the read, and the request is answered.
func TestAReadOfASuiteMissingItsCompletionKeepsGitHubsCountOfItsRuns(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		pull  fakePull
		both  bool
		ready bool
	}{
		{"GitHub lists one of the suite's two runs", head(77), false, false},
		{"GitHub lists both runs", head(78), true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, verdictAppID)
			pull := row.pull
			h.listHeads(pull)
			h.github.setGrant(map[string]string{"checks": "read", "contents": "read", "metadata": "read", "pull_requests": "read", "statuses": "read", "actions": "read"})
			run := func(id int64, name string) object {
				listed := atHead(gitHubRepository, pull.sha, checkRun(id, name, "completed", "success", githubActionsApp, "2026-11-05T03:11:00Z"))
				listed["check_suite"] = object{"id": 901}
				return listed
			}
			suite := atHead(gitHubRepository, pull.sha, checkSuite(901, "completed", "success", githubActionsApp, "2026-11-05T03:12:00Z"))
			suite["latest_check_runs_count"] = 2
			st := cistore.State{
				Checks: map[string]cistore.Check{"lint": {
					Name: "lint", CheckRunID: 31, URL: "https://github.com/" + gitHubRepository + "/runs/31", Status: "completed", Conclusion: "success",
					ObservedAt: "2026-11-05T03:11:00Z", AppID: contracts.GithubActionsAppID, SuiteID: "901",
					StartedAt: "2026-11-05T03:11:00Z", CompletedAt: "2026-11-05T03:11:00Z",
				}},
				SuiteFacts: map[string]cistore.SuiteFacts{"901": {Path: ".github/workflows/lint.yaml", Event: "pull_request", RunID: "5002", Attempts: []cistore.Attempt{
					{Number: 1, StartedAt: "2026-11-05T03:10:00Z", CompletedAt: "2026-11-05T03:12:00Z"},
				}}},
				LastEventAt: h.ciClock.Now().UnixMilli(),
			}
			runs := []object{run(31, "lint")}
			if row.both {
				runs = append(runs, run(32, "format"))
			}
			h.putRecordAt(gitHubOwner, gitHubName, pull, h.marked(st))
			h.github.setCheckRuns(gitHubRepository, pull.sha, runs...)
			h.github.setCheckSuites(gitHubRepository, pull.sha, suite)
			if record := h.recordOf(pull, pull.number); record == nil || cistore.SettlementReady(*record) {
				t.Fatalf("the record before the read is %+v, want one held", record)
			}
			h.writeReadRequest(pull)

			h.verifyPass()

			kept := 0
			if !row.ready {
				kept = 1
			}
			if left := h.readRequests(); len(left) != kept {
				t.Fatalf("the verify pass left the read requests %+v, want %d:\n%s", left, kept, h.logs.String())
			}
			record := h.recordOf(pull, pull.number)
			if record == nil {
				t.Fatal("the read left the head no record")
			}
			if got := record.Suites["901"]; got.Status != "completed" || got.LatestRuns != 2 {
				t.Errorf("the read wrote suite 901 as %+v, want it completed with GitHub's count of 2 runs", got)
			}
			if ready := cistore.SettlementReady(*record); ready != row.ready {
				t.Errorf("the record after the read is ready %v, want %v: %+v", ready, row.ready, record)
			}
		})
	}
}

// A read of a head that GitHub answers short of a completed suite's count of runs in its first
// attempt, as when GitHub lists a job's check run some time after the suite completed, keeps the
// read request and reads the head again on the verify loop's backoff, with no webhook between, up
// to 3 reads more: GitHub's later listing of the missing run lets the head settle, and Dispatch
// verifies that settlement. A head GitHub still lists short at the last of them is left to the
// listener's asks: its request is deleted, and the loop logs what the suite lacks. The control is
// GitHub listing both runs at the first read: the head is read once.
func TestAReadThatGitHubAnswersShortOfASuitesCountIsReadAgainOnTheBackoff(t *testing.T) {
	t.Parallel()
	const shortLine = "ci verify read a head GitHub still lists short of a suite's runs; it leaves the head to the listener's asks"
	for _, row := range []struct {
		name   string
		pull   fakePull
		first  int
		later  int
		reads  int
		settle bool
	}{
		{"GitHub lists one run, then both", head(93), 1, 2, 2, true},
		{"GitHub lists both runs at once", head(94), 2, 2, 1, true},
		{"GitHub lists one run at every read", head(95), 1, 1, 4, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newVerifyHarness(t, verdictAppID)
			pull := row.pull
			advance := h.clockAt(h.ciClock.Now())
			list := h.shortSuiteHead(pull, row.first)
			settlements := h.subscribeTo(pull.number)
			h.writeReadRequest(pull)

			h.verifyPass()
			list(row.later)
			for range 6 {
				advance(verifyRetryMax)
				h.verifyPass()
			}

			if reads := strings.Count(h.logs.String(), "ci verify read a held head from GitHub"); reads != row.reads {
				t.Fatalf("the verify loop read the head %d times, want %d:\n%s", reads, row.reads, h.logs.String())
			}
			if left := h.readRequests(); len(left) != 0 {
				t.Fatalf("the reads left the read requests %+v, want none:\n%s", left, h.logs.String())
			}
			if logged := strings.Contains(h.logs.String(), shortLine); logged == row.settle {
				t.Fatalf("the verify loop logged the head left short %t, want %t:\n%s", logged, !row.settle, h.logs.String())
			}
			if !row.settle {
				return
			}
			settled, _, published := h.rerunSettlement(settlements, 10*time.Minute)
			if !published || settled.SHA != pull.sha || settled.Passed.Count != 2 {
				t.Fatalf("the head settled %t as %+v, want its verified settlement with lint and format passed:\n%s", published, settled, h.logs.String())
			}
		})
	}
}

func (h *harness) shortSuiteHead(pull fakePull, first int) (list func(n int)) {
	h.t.Helper()
	h.listHeads(pull)
	h.github.setGrant(map[string]string{"checks": "read", "contents": "read", "metadata": "read", "pull_requests": "read", "statuses": "read", "actions": "read"})
	run := func(id int64, name string) object {
		listed := atHead(gitHubRepository, pull.sha, checkRun(id, name, "completed", "success", githubActionsApp, "2026-11-05T03:11:00Z"))
		listed["check_suite"] = object{"id": 901}
		return listed
	}
	list = func(n int) {
		h.github.setCheckRuns(gitHubRepository, pull.sha, []object{run(31, "lint"), run(32, "format")}[:n]...)
	}
	suite := atHead(gitHubRepository, pull.sha, checkSuite(901, "completed", "success", githubActionsApp, "2026-11-05T03:12:00Z"))
	suite["latest_check_runs_count"] = 2
	st := cistore.State{
		Checks: map[string]cistore.Check{"lint": {
			Name: "lint", CheckRunID: 31, URL: "https://github.com/" + gitHubRepository + "/runs/31", Status: "completed", Conclusion: "success",
			ObservedAt: "2026-11-05T03:11:00Z", AppID: contracts.GithubActionsAppID, SuiteID: "901",
			StartedAt: "2026-11-05T03:11:00Z", CompletedAt: "2026-11-05T03:11:00Z",
		}},
		SuiteFacts: map[string]cistore.SuiteFacts{"901": {Path: ".github/workflows/lint.yaml", Event: "pull_request", RunID: "5002", Attempts: []cistore.Attempt{
			{Number: 1, StartedAt: "2026-11-05T03:10:00Z", CompletedAt: "2026-11-05T03:12:00Z"},
		}}},
		LastEventAt: h.ciClock.Now().UnixMilli(),
	}
	h.putRecordAt(gitHubOwner, gitHubName, pull, h.marked(st))
	list(first)
	h.github.setCheckSuites(gitHubRepository, pull.sha, suite)
	return list
}

// A head GitHub keeps listing short of a suite's runs is read again on the verify loop's backoff,
// 1, 2 and 4 minutes after each read (verifyRetryAfter), not at each listing of the read requests:
// with a verify pass a minute, each of which lists them, the reads come at minutes 0, 1, 3 and 7,
// the last of them leaving the head to the listener's asks.
func TestAShortHeadIsReadAgainOnTheBackoffNotAtEachListing(t *testing.T) {
	t.Parallel()
	const readLine = "ci verify read a held head from GitHub"
	h := newVerifyHarness(t, verdictAppID)
	pull := head(92)
	advance := h.clockAt(h.ciClock.Now())
	h.shortSuiteHead(pull, 1)
	h.writeReadRequest(pull)
	var at []string
	for minute := 0; minute <= 10; minute++ {
		before := strings.Count(h.logs.String(), readLine)
		h.verifyPass()
		if strings.Count(h.logs.String(), readLine) > before {
			at = append(at, strconv.Itoa(minute))
		}
		advance(time.Minute)
	}
	if got, want := strings.Join(at, " "), "0 1 3 7"; got != want {
		t.Fatalf("the verify loop read the head at minutes %s, want %s:\n%s", got, want, h.logs.String())
	}
}

// sleepMovesClock is a verify pass's clock that the pass's own pace moves: each pause it leaves
// before a request to GitHub (Reconciler.pace) moves the fake on by that pause, and the pass's and
// each request's bounds fire once the pauses reach them, with no wall time spent.
type sleepMovesClock struct {
	*clocktest.Fake
}

func (c sleepMovesClock) Sleep(ctx context.Context, d time.Duration) error {
	c.Advance(d)
	return ctx.Err()
}

// The verify loop paces its reads of a backlog of read requests: 286 heads of one installation,
// each overdue for a read, as a rollout of the listener's asks finds them, cost at most 300
// requests to GitHub in any minute, and every request but the first comes at least the pace after
// the one before, the first request of each read included. The pace between requests
// (Reconciler.Pace, RequestPace in production) moves a fake clock, which is the verify loop's own,
// so the minute is the pace's and not the test's wall time; the loop's passes are 5 seconds of that
// clock apart. A count of fewer than two requests for each head fails, since it could not show the
// pace.
func TestABacklogOfReadRequestsIsReadAtTheRequestPace(t *testing.T) {
	t.Parallel()
	const backlog = 286
	h := newHarness(t, verdictAppID)
	h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	fake := clocktest.New(harnessStart)
	h.reconciler.passClock = sleepMovesClock{fake}
	h.reconciler.now = fake.Now
	h.reconciler.Pace = RequestPace
	var (
		mu sync.Mutex
		at []time.Time
	)
	h.github.mu.Lock()
	h.github.beforeAnswer = func(request *http.Request) {
		if path := request.URL.Path; strings.HasSuffix(path, "/installation") || strings.Contains(path, "/access_tokens") {
			return
		}
		mu.Lock()
		at = append(at, fake.Now())
		mu.Unlock()
	}
	h.github.mu.Unlock()
	for _, pull := range heads(backlog) {
		h.github.setCheckRuns(gitHubRepository, pull.sha,
			atHead(gitHubRepository, pull.sha, checkRun(1000+pull.number, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:06:00Z")))
		h.writeReadRequest(pull)
	}
	for pass := 0; ; pass++ {
		left := h.readRequests()
		if len(left) == 0 {
			break
		}
		if pass == 600 {
			t.Fatalf("%d read requests are left after %d verify passes, want the backlog read:\n%s", len(left), pass, h.logs.String())
		}
		h.verifyPass()
		fake.Advance(VerifyInterval)
	}
	mu.Lock()
	times := slices.Clone(at)
	mu.Unlock()
	if len(times) < 2*backlog {
		t.Fatalf("GitHub answered %d requests of the backlog's reads, want at least %d, two for each head: the test cannot judge the pace", len(times), 2*backlog)
	}
	slices.SortFunc(times, time.Time.Compare)
	for i := 1; i < len(times); i++ {
		if gap := times[i].Sub(times[i-1]); gap < RequestPace {
			t.Fatalf("request %d of the backlog's reads came %s after the one before, want every request but the first to wait the pace, %s", i+1, gap, RequestPace)
		}
	}
	busiest, from := 0, 0
	for last := range times {
		for times[last].Sub(times[from]) >= time.Minute {
			from++
		}
		busiest = max(busiest, last-from+1)
	}
	t.Logf("the backlog's %d reads sent %d requests to GitHub, at most %d in a minute", backlog, len(times), busiest)
	if busiest > 300 {
		t.Fatalf("the backlog's reads sent %d requests to GitHub in one minute, want at most 300", busiest)
	}
}

// A verify pass paces its answers to verify requests as it does its reads of read requests: every
// request to GitHub of the pass but its first comes at least the pace after the one before, the first
// request of each answer included. The pace moves a fake clock, the pass's own (passClock). Fewer
// requests in all than twice the heads fails, since it could not show the pace.
func TestAVerifyPassPacesItsAnswersToVerifyRequests(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	fake := clocktest.New(harnessStart)
	h.reconciler.passClock = sleepMovesClock{fake}
	h.reconciler.Pace = RequestPace
	pulls := []fakePull{head(81), head(82), head(83), head(84)}
	for _, pull := range pulls {
		h.seedHead(gitHubRepository, pull.number, pull.sha, "open", longAgo)
	}
	sent := h.github.timesOnFake(fake)
	h.askVerify(h.ciBucket(), pulls...)
	h.verifyPass()
	times := sent()
	if len(times) < 2*len(pulls) {
		t.Fatalf("GitHub received %d requests of the verify answers, want at least %d: with fewer the test cannot judge the pace:\n%s", len(times), 2*len(pulls), h.logs.String())
	}
	for i := 1; i < len(times); i++ {
		if gap := times[i].at.Sub(times[i-1].at); gap < RequestPace {
			t.Fatalf("request %d of the verify answers (%s) came %s after the one before, want every request but the first to wait the pace, %s", i+1, times[i].path, gap, RequestPace)
		}
	}
}

// Each page of a re-run's job list waits the pace after the request before it, as every other
// request of a read does (readRerunJobs): with more jobs than a page holds, each of the list's two
// pages comes at least the pace after the request to GitHub before it. The pace moves a fake clock,
// the pass's own (passClock).
func TestEachPageOfARerunsJobListWaitsThePace(t *testing.T) {
	t.Parallel()
	const more = runJobsPerPage + 20
	h := newHarnessBeforeTheListener(t, verdictAppID)
	settlements := h.rerunHarnessSettled(false, rerunFirst().withMoreJobs(more, false))
	fake := clocktest.New(harnessStart)
	h.reconciler.passClock = sleepMovesClock{fake}
	h.reconciler.Pace = RequestPace
	sent := h.github.timesOnFake(fake)
	rerun := rerunFailedJobs("success").withMoreJobs(more, true)
	h.rerunListed(rerun)
	h.rerunDelivered(rerun)
	h.wantRerunSettled(settlements, rerunSettlesIn, 2+more, 0, 2)
	times, pages := sent(), 0
	for i, request := range times {
		if request.path != rerunJobsPath {
			continue
		}
		pages++
		if i == 0 {
			t.Fatalf("page %d of the run's jobs was the first request to GitHub after the re-run, want the read's requests before it", pages)
		}
		if gap := request.at.Sub(times[i-1].at); gap < RequestPace {
			t.Fatalf("page %d of the run's jobs came %s after the request before it (%s), want at least the pace, %s", pages, gap, times[i-1].path, RequestPace)
		}
	}
	if pages != 2 {
		t.Fatalf("GitHub was asked for %d pages of the run's jobs, want 2", pages)
	}
}

type sentAt struct {
	path string
	at   time.Time
}

func (f *fakeGitHub) timesOnFake(fake *clocktest.Fake) (sent func() []sentAt) {
	var (
		mu    sync.Mutex
		times []sentAt
	)
	f.mu.Lock()
	f.beforeAnswer = func(request *http.Request) {
		if path := request.URL.Path; strings.HasSuffix(path, "/installation") || strings.Contains(path, "/access_tokens") {
			return
		}
		mu.Lock()
		times = append(times, sentAt{path: request.URL.Path, at: fake.Now()})
		mu.Unlock()
	}
	f.mu.Unlock()
	return func() []sentAt {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(times)
	}
}
