package cireconcile

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/cirecord"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const (
	workflowRunsPath = "/repos/" + gitHubRepository + "/actions/runs"
	pullOfRerun      = 7
)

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

var ciFacts = cirecord.SuiteFacts{
	Name: "CI", Path: ".github/workflows/ci.yaml", Event: "pull_request", RunID: "5001",
	Attempts: []cirecord.Attempt{{Number: 1, StartedAt: "2026-11-05T03:00:00Z"}},
}

func ciRun() object {
	return workflowRun(5001, 900, "pull_request", ".github/workflows/ci.yaml", 1, "2026-11-05T03:00:00Z")
}

// A read of a head whose record lacks the facts of a GitHub Actions suite of its runs, as one with
// no record lacks them, lists the head's workflow runs once and writes the suite's workflow name,
// file, event, run id and attempt into the record. A head whose record holds them lists nothing, and a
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
	held := cirecord.State{
		Checks: map[string]cirecord.Check{
			"ci-ok": {Name: "ci-ok", CheckRunID: 1, URL: "https://github.com/" + gitHubRepository + "/runs/1", Status: "completed",
				Conclusion: "success", ObservedAt: "2026-11-05T03:01:00Z", AppID: contracts.GithubActionsAppID, SuiteID: "900"},
		},
		Suites:      map[string]cirecord.Suite{},
		RunsWhole:   true,
		SuiteFacts:  map[string]cirecord.SuiteFacts{"900": ciFacts},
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
	if facts := record.SuiteFacts["900"]; !slices.Equal(facts.Attempts, ciFacts.Attempts) || facts.Name != ciFacts.Name || facts.Path != ciFacts.Path ||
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
	h.putRecordAt(gitHubOwner, gitHubName, pull, cirecord.State{
		Checks: map[string]cirecord.Check{
			"ci-ok": {Name: "ci-ok", CheckRunID: 2, URL: "https://github.com/" + gitHubRepository + "/runs/2", Status: "completed",
				Conclusion: "success", ObservedAt: "2026-11-05T03:02:00Z", AppID: strconv.Itoa(otherApp)},
		},
		Suites:      map[string]cirecord.Suite{},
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

// A results read asks for a whole read because GitHub lists a run that the record lacks. A read that
// began before it can have listed the head without that run, so the request must outlive that read's
// end. Requests repeated before a read are one request: each read costs GitHub calls.
func TestAWholeReadLeavesARequestMadeWhileItRan(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	pull := head(69)
	h.listHeads(pull)
	h.post("check_run", webhookFor("check_run", actionsRun(pull, 1, "ci-ok"), pull.number), "carried-69")
	h.github.setCheckRuns(gitHubRepository, pull.sha, actionsRun(pull, 1, "ci-ok"))
	h.github.setWorkflowRuns(gitHubRepository, pull.sha, ciRun())
	h.pass()
	readsOnce := func(after string) {
		t.Helper()
		sent := h.github.count()
		h.pass()
		h.pass()
		if read := h.github.sincePath(sent, runsOf(pull)); len(read) != 1 {
			t.Fatalf("%s two passes read the head's check runs %d times, want once", after, len(read))
		}
		if asked := h.wholeReadAsked(pull); asked != "" {
			t.Fatalf("%s the request names %.7s after its read, want it cleared", after, asked)
		}
	}
	h.askWholeRead(pull)
	h.askWholeRead(pull)
	readsOnce("after a request made twice")

	h.askWholeRead(pull)
	reading, answer, ended := make(chan struct{}), make(chan struct{}), make(chan struct{})
	letGo := sync.OnceFunc(func() { close(answer) })
	h.github.onRequest(runsOf(pull), func() {
		close(reading)
		<-answer
	})
	go func() {
		defer close(ended)
		h.reconciler.Pass(h.ctx)
	}()
	defer func() {
		letGo()
		testwait.Receive(t, "the end of the pass that reads the head", ended)
	}()
	testwait.Receive(t, "the whole read's request for the head's check runs", reading)
	h.askWholeRead(pull)
	letGo()
	testwait.Receive(t, "the end of the pass that read the head", ended)
	if asked := h.wholeReadAsked(pull); asked != pull.sha {
		t.Fatalf("after a whole read the request made while it ran names %q, want %.7s", asked, pull.sha)
	}
	readsOnce("after a request made during a read")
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
				if err := delivery.ClearCIWholeRead(h.ctx, h.pool, gitHubRepository, int(pull.number), pull.sha, 1); err != nil {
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
				h.putRecordAt(gitHubOwner, gitHubName, pull, h.marked(cirecord.State{
					Checks: map[string]cirecord.Check{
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

func TestARerunWithNoJobWhoseStartWasLostSettlesUnresolved(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.listHead()
	settlements := h.subscribe()
	const path = ".github/workflows/tests.yaml"
	run := checkRun(1, "test", "completed", "failure", githubActionsApp, "2026-11-05T03:01:00Z")
	again := checkSuite(900, "completed", "cancelled", githubActionsApp, "2026-11-05T03:10:05Z")
	again["latest_check_runs_count"] = 0
	h.github.setCheckRuns(gitHubRepository, headSHA, run)
	h.github.setCheckSuites(gitHubRepository, headSHA, again)
	rerun := workflowRun(700, 900, "pull_request", path, 2, "2026-11-05T03:10:00Z")
	rerun["updated_at"] = "2026-11-05T03:10:05Z"
	h.github.setWorkflowRuns(gitHubRepository, headSHA, rerun)
	h.post("workflow_run", webhookBody("workflow_run", object{
		"id": 700, "name": "tests", "path": path, "event": "pull_request", "check_suite_id": 900, "head_sha": headSHA,
		"status": "completed", "run_attempt": 1, "run_started_at": "2026-11-05T03:00:00Z", "updated_at": "2026-11-05T03:01:05Z",
	}), "first-attempt")
	h.post("check_run", webhookBody("check_run", run), "first-attempt-run")
	h.post("check_suite", webhookBody("check_suite", checkSuite(900, "completed", "failure", githubActionsApp, "2026-11-05T03:01:05Z")), "first-attempt-suite")
	if first := h.settlement(settlements, "on the first attempt"); !reflect.DeepEqual(first.RunCounts, &cirecord.RunCounts{Failed: 1}) {
		t.Fatalf("the first attempt settled with %+v, want its failure", first.RunCounts)
	}
	h.post("check_suite", webhookBody("check_suite", again), "rerun-suite")
	unresolved := &cirecord.RunCounts{Unresolved: 1}
	if settled := h.settlement(settlements, "on a count of zero later than the end of the only attempt on record"); !reflect.DeepEqual(settled.RunCounts, unresolved) {
		t.Fatalf("beside the count of zero the head settled with %+v, want the earlier failure unresolved", settled.RunCounts)
	}

	h.askWholeRead(fakePull{number: 7, sha: headSHA})
	h.pass()

	read, _, _ := h.record()
	if attempts := read.SuiteFacts["900"].Attempts; len(attempts) != 2 {
		t.Fatalf("after a read that listed the rerun the record knows attempts %+v, want both", attempts)
	}
	if counts := cirecord.SummaryOf(read).RunCounts; !reflect.DeepEqual(counts, unresolved) {
		t.Fatalf("the read left %+v, want the earlier failure unresolved, since a rerun with no job says nothing of it", counts)
	}
	h.noSettlement(settlements, "once the read changed no run")
}

func TestASuiteCountedAtZeroBesideItsRunHidesNoFailureOfTheCommit(t *testing.T) {
	t.Parallel()
	for _, zeroFirst := range []bool{true, false} {
		t.Run(fmt.Sprintf("the zero arrives first %t", zeroFirst), func(t *testing.T) {
			t.Parallel()
			h := newVerifyHarness(t, verdictAppID)
			h.listHead()
			settlements := h.subscribe()
			cancelled := inActionsSuite(900, checkRun(1, "names", "completed", "cancelled", githubActionsApp, "2026-11-05T03:01:00Z"))
			failed := inActionsSuite(800, checkRun(41, "test", "completed", "failure", githubActionsApp, "2026-11-05T03:20:00Z"))
			empty := checkSuite(900, "completed", "startup_failure", githubActionsApp, "2026-11-05T03:10:05Z")
			empty["latest_check_runs_count"] = 0
			ended := checkSuite(800, "completed", "failure", githubActionsApp, "2026-11-05T03:20:05Z")
			names := workflowRun(700, 900, "pull_request_target", ".github/workflows/names.yaml", 1, "2026-11-05T03:05:00Z")
			ci := workflowRun(701, 800, "pull_request", ".github/workflows/ci.yaml", 4, "2026-11-05T03:15:00Z")
			names["head_sha"], names["conclusion"], names["updated_at"] = headSHA, "startup_failure", "2026-11-05T03:10:05Z"
			ci["head_sha"], ci["conclusion"], ci["updated_at"] = headSHA, "failure", "2026-11-05T03:20:05Z"
			h.github.setCheckRuns(gitHubRepository, headSHA, cancelled, failed)
			h.github.setCheckSuites(gitHubRepository, headSHA, empty, ended)
			h.github.setWorkflowRuns(gitHubRepository, headSHA, names, ci)
			startupFailure := func() {
				h.post("workflow_run", webhookBody("workflow_run", names), "names-workflow")
				h.post("check_run", webhookBody("check_run", cancelled), "names-run")
				h.post("check_suite", webhookBody("check_suite", empty), "names-suite")
			}
			rerunFails := func() {
				h.post("workflow_run", webhookBody("workflow_run", ci), "ci-workflow")
				h.post("workflow_job", webhookBody("workflow_job", object{"id": 41, "run_id": 701, "run_attempt": 4, "head_sha": headSHA, "status": "completed", "conclusion": "failure"}), "ci-job")
				h.post("check_run", webhookBody("check_run", failed), "ci-run")
				h.post("check_suite", webhookBody("check_suite", ended), "ci-suite")
			}
			if zeroFirst {
				startupFailure()
				rerunFails()
			} else {
				rerunFails()
				startupFailure()
			}
			h.waitForRequestOf(headSHA, 0)
			h.verifyPass()

			settled := h.settlement(settlements, "beside a suite that GitHub counts at zero and the record holds a run of")
			if !reflect.DeepEqual(settled.RunCounts, &cirecord.RunCounts{Failed: 1, Cancelled: 1}) || len(settled.FailingChecks) != 1 || settled.FailingChecks[0].Name != "test" {
				t.Fatalf("the head settled with %+v and failing %+v, want the failure of test beside the cancelled run", settled.RunCounts, settled.FailingChecks)
			}
			h.noSettlement(settlements, "once the failure was told")
		})
	}
}

func TestAReadBringsTheEndOfARerunWhoseMessageWasLostOrIsLater(t *testing.T) {
	t.Parallel()
	const path = ".github/workflows/tests.yaml"
	for _, tc := range []struct {
		name        string
		messageLate bool
	}{{"the message was lost", false}, {"the message is three seconds later", true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, verdictAppID)
			h.listHead()
			settlements := h.subscribe()
			passed := checkRun(2, "test", "completed", "success", githubActionsApp, "2026-11-05T03:12:00Z")
			ended := checkSuite(900, "completed", "success", githubActionsApp, "2026-11-05T03:12:05Z")
			rerun := workflowRun(700, 900, "pull_request", path, 2, "2026-11-05T03:10:00Z")
			rerun["head_sha"], rerun["updated_at"] = headSHA, "2026-11-05T03:12:05Z"
			suiteTime := "2026-11-05T03:12:05Z"
			if tc.messageLate {
				rerun["updated_at"], suiteTime = "2026-11-05T03:12:08Z", "2026-11-05T03:12:08Z"
			}
			started := workflowRun(700, 900, "pull_request", path, 2, "2026-11-05T03:10:00Z")
			started["head_sha"], started["status"], started["updated_at"] = headSHA, "in_progress", "2026-11-05T03:10:01Z"
			h.post("workflow_run", webhookBody("workflow_run", started), "rerun-start")
			h.post("workflow_job", webhookBody("workflow_job", object{"id": 2, "run_id": 700, "run_attempt": 2, "head_sha": headSHA, "status": "completed", "conclusion": "success"}), "rerun-job")
			h.post("check_run", webhookBody("check_run", passed), "rerun-run")
			h.post("check_suite", webhookBody("check_suite", ended), "rerun-suite")
			if tc.messageLate {
				h.post("workflow_run", webhookBody("workflow_run", rerun), "rerun-end")
			}
			h.noSettlement(settlements, "before the rerun's completion is known to be its own")
			held, _, _ := h.record()
			h.advanceSummaryTo(time.UnixMilli(held.LastEventAt).Add(10*time.Minute + listenerTick))
			if reads := h.readRequests(); len(reads) != 1 {
				t.Fatalf("at the ten-minute hold the head asked for %+v, want one read", reads)
			}
			listed := checkSuite(900, "completed", "success", githubActionsApp, suiteTime)
			h.github.setCheckRuns(gitHubRepository, headSHA, passed)
			h.github.setCheckSuites(gitHubRepository, headSHA, listed)
			h.github.setWorkflowRuns(gitHubRepository, headSHA, rerun)

			h.verifyPass()

			if settled := h.settlement(settlements, "once the read listed the rerun and its suite"); !reflect.DeepEqual(settled.RunCounts, &cirecord.RunCounts{Passed: 1}) {
				t.Fatalf("the rerun settled with %+v, want its pass", settled.RunCounts)
			}
		})
	}
}

func TestAReadThatListsTheSuiteBeforeTheRerunEndedTiesNoEarlierCompletionToIt(t *testing.T) {
	t.Parallel()
	const path = ".github/workflows/tests.yaml"
	h := newHarness(t, verdictAppID)
	h.listHead()
	settlements := h.subscribe()
	first, second := workflowRun(700, 900, "pull_request", path, 1, "2026-11-05T03:00:00Z"), workflowRun(700, 900, "pull_request", path, 2, "2026-11-05T03:05:59Z")
	for _, run := range []object{first, second} {
		run["head_sha"], run["status"], run["updated_at"] = headSHA, "in_progress", run["run_started_at"]
	}
	failed, rerun := checkRun(1, "test", "completed", "failure", githubActionsApp, "2026-11-05T03:05:00Z"), checkRun(3, "lint", "completed", "success", githubActionsApp, "2026-11-05T03:09:00Z")
	kept := checkRun(2, "test", "completed", "failure", githubActionsApp, "2026-11-05T03:05:00Z")
	earlier := checkSuite(900, "completed", "failure", githubActionsApp, "2026-11-05T03:06:00Z")
	h.post("workflow_run", webhookBody("workflow_run", first), "first-start")
	h.post("check_run", webhookBody("check_run", failed), "first-run")
	h.post("workflow_run", webhookBody("workflow_run", second), "rerun-start")
	h.post("workflow_job", webhookBody("workflow_job", object{"id": 3, "run_id": 700, "run_attempt": 2, "head_sha": headSHA, "status": "completed", "conclusion": "success"}), "rerun-job")
	h.post("check_run", webhookBody("check_run", rerun), "rerun-run")
	h.post("check_suite", webhookBody("check_suite", earlier), "first-suite")
	h.noSettlement(settlements, "while the rerun's end is unknown")
	held, _, _ := h.record()
	h.advanceSummaryTo(time.UnixMilli(held.LastEventAt).Add(10*time.Minute + listenerTick))
	ended := workflowRun(700, 900, "pull_request", path, 2, "2026-11-05T03:05:59Z")
	ended["head_sha"], ended["updated_at"] = headSHA, "2026-11-05T03:10:00Z"
	h.github.setCheckRuns(gitHubRepository, headSHA, failed, kept, rerun)
	h.github.setCheckSuites(gitHubRepository, headSHA, earlier)
	h.github.setWorkflowRuns(gitHubRepository, headSHA, ended)

	h.verifyPass()

	h.noSettlement(settlements, "on the first attempt's completion, which the read listed before the rerun ended")
	if read, _, _ := h.record(); !slices.ContainsFunc(read.SuiteFacts["900"].Attempts, func(attempt cirecord.Attempt) bool {
		return attempt.Number == 2 && attempt.EndedAt == "2026-11-05T03:10:00Z"
	}) {
		t.Fatalf("the read recorded the attempts %+v, want the rerun's own end", read.SuiteFacts["900"].Attempts)
	}
}

func TestARecordMadeAfterARerunSettlesOnceAReadPlacesItsJobs(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name           string
		verify, marked bool
		quiet, within  time.Duration
		passed         int
	}{
		{"by Dispatch's read, verification true", true, false, 9 * time.Minute, 4 * time.Minute, 1},
		{"by Dispatch's read, verification false", false, false, 9 * time.Minute, 4 * time.Minute, 1},
		{"by another App's webhook, verification true", true, true, 0, rerunSettlesIn, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHarnessBeforeTheListener(t, verdictAppID)
			settlements := h.rerunHarnessSettled(row.verify, rerunFirst())
			rerun := rerunAllJobs("failure")
			h.rerunListed(rerun)
			h.rerunDelivered(rerun)
			h.wantRerunSettled(settlements, rerunSettlesIn, 1, 1, 2)

			h.expireRecord(gitHubRepository, pullOfRerun, headSHA)
			if row.marked {
				if _, err := h.listener.Record(h.ctx, contracts.CIObservation{Owner: gitHubOwner, Repo: gitHubName, Number: pullNumber, SHA: headSHA, AppID: "271000",
					CheckName: "scan", CheckRunID: 900, URL: "https://example-host/runs/900", Status: "completed", Conclusion: "success",
					StartedAt: "2026-11-05T03:00:00Z", CompletedAt: "2026-11-05T03:01:00Z", ObservedAt: "2026-11-05T03:01:00Z"}); err != nil {
					t.Fatal(err)
				}
			} else {
				h.pass()
			}
			if made, _, held := h.record(); !held || made.Webhook != row.marked || len(made.JobAttempts) != 0 {
				t.Fatalf("the new record: held %t, marked by a webhook %t, with the attempts %v; want one with no job's attempt", held, made.Webhook, made.JobAttempts)
			}
			h.wantRerunHeld(settlements, row.quiet)
			h.wantRerunSettled(settlements, row.within, row.passed, 1, 2)
		})
	}
}

func TestARerunSettlesWhereTheEndOfAnEarlierAttemptsJobWasLost(t *testing.T) {
	t.Parallel()
	unended := func(j *rerunJob) { j.conclusion, j.ended = "", "" }
	for _, row := range []struct {
		name  string
		rerun rerunAttempt
	}{
		{"the failed jobs run again", rerunFailedJobs("failure")},
		{"every job runs again", rerunAllJobs("failure")},
		{"every job runs again and one job's attempt is lost", rerunAllJobs("failure").but("build", func(j *rerunJob) { j.noteLost = true })},
	} {
		for _, verify := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, verification %t", row.name, verify), func(t *testing.T) {
				t.Parallel()
				h := newHarnessBeforeTheListener(t, verdictAppID)
				h.verify = verify
				h.startListener()
				h.pass()
				h.listHead()
				settlements := h.subscribe()
				h.rerunListed(row.rerun)
				h.rerunDelivered(rerunFirst().but("build", unended))
				h.rerunDelivered(row.rerun)
				h.wantRerunSettled(settlements, rerunSettlesIn, 1, 1, 2)
			})
		}
	}
}

func errorOf(_ cirecord.Decision, err error) error { return err }

func TestAReadPlacesTheJobsARerunKeptWhileAnotherWorkflowRuns(t *testing.T) {
	t.Parallel()
	eachVerification(t, func(t *testing.T, h *harness, settlements *nats.Subscription) {
		const slow = "48668200"
		other := func(ended string) {
			t.Helper()
			run := contracts.SuiteEventObservation{Owner: gitHubOwner, Repo: gitHubName, Number: pullNumber, SHA: headSHA, SuiteID: slow,
				Event: "pull_request", Path: ".github/workflows/slow.yaml", RunID: "48668201", Attempt: 1, RunStartedAt: "2026-11-05T02:50:00Z", RunEndedAt: ended}
			job := contracts.CIObservation{Owner: gitHubOwner, Repo: gitHubName, Number: pullNumber, SHA: headSHA, AppID: contracts.GithubActionsAppID,
				CheckName: "slow", CheckRunID: 901, SuiteID: slow, URL: "https://github.com/" + gitHubRepository + "/actions/runs/48668201/job/901",
				Status: "in_progress", StartedAt: "2026-11-05T02:51:00Z", ObservedAt: "2026-11-05T02:51:00Z"}
			if ended != "" {
				job.Status, job.Conclusion, job.CompletedAt, job.ObservedAt = "completed", "success", ended, ended
			}
			if err := errors.Join(errorOf(h.listener.RecordSuiteEvent(h.ctx, run)), errorOf(h.listener.Record(h.ctx, job))); err != nil {
				t.Fatal(err)
			}
			if ended == "" {
				return
			}
			if _, err := h.listener.RecordSuite(h.ctx, contracts.CIObservation{Owner: gitHubOwner, Repo: gitHubName, Number: pullNumber, SHA: headSHA, SuiteID: slow,
				AppID: contracts.GithubActionsAppID, Status: "completed", Conclusion: "success", ObservedAt: ended, SuiteLatestRuns: 1}); err != nil {
				t.Fatal(err)
			}
		}
		other("")
		h.rerunListed(rerunFailedJobs("failure"))
		h.rerunDelivered(rerunFailedJobs("failure"))
		h.wantRerunHeld(settlements, 13*time.Minute)
		if listed := h.github.countPath(rerunJobsPath); listed != 1 {
			t.Fatalf("while the other workflow ran GitHub was asked for the re-run's jobs %d times, want once", listed)
		}
		other("2026-11-05T03:10:00Z")
		h.wantRerunSettled(settlements, listenerDebounce+time.Minute, 2, 1, 2)
	})
}
