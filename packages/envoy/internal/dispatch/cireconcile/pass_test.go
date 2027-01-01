package cireconcile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// webhookBody is one GitHub webhook body carrying payload as its event, with the repository and
// the pull request GitHub names for it: the delivery the listener would have had.
func webhookBody(event string, payload object) string {
	return webhookFor(event, payload, 7)
}

// webhookFor is webhookBody for a run of pull request number.
func webhookFor(event string, payload object, number int64) string {
	// The webhook attributes the object to its pull request as GitHub's own delivery does; a
	// listing carries no such field, which is why a read takes the number from the pull request
	// whose head it reads. It is no part of the observation either body maps to.
	attributed := object{"pull_requests": []any{object{"number": number}}}
	for key, value := range payload {
		attributed[key] = value
	}
	body, err := json.Marshal(object{
		"action": "completed",
		event:    attributed,
		"sender": object{"login": "ci", "type": "Bot"},
		"repository": object{
			"name":           gitHubName,
			"owner":          object{"login": gitHubOwner},
			"full_name":      gitHubRepository,
			"default_branch": "main",
		},
	})
	if err != nil {
		panic(err)
	}
	return string(body)
}

// unfinished is a run GitHub has not finished, as its listing answers it: completed_at stays null
// until a run ends, so the run is timed by its start.
func unfinished(run object) object {
	delete(run, "completed_at")
	return run
}

// failingWriter is a CI record writer with its first writes of check runs made to fail, so a
// test can see what a read does with a head whose observations did not land: NATS refusing a
// write, or a connection gone while the pass ran. Every other call goes to the writer it wraps,
// which is the listener's own bucket.
type failingWriter struct {
	Writer

	mu      sync.Mutex
	records int
}

func (w *failingWriter) RecordHeadRuns(ctx context.Context, head contracts.CIHead, listing cirecord.HeadListing) (bool, error) {
	w.mu.Lock()
	failing := w.records > 0
	if failing {
		w.records--
	}
	w.mu.Unlock()
	if failing {
		return false, errors.New("the CI record store refused the write")
	}
	return w.Writer.RecordHeadRuns(ctx, head, listing)
}

// failWrites makes the pass and the verify loop bind a writer whose first records writes of check
// runs fail. Every pass binds its writer through Open, so the wrapping goes around Open.
func (h *harness) failWrites(records int) *failingWriter {
	h.t.Helper()
	failing := &failingWriter{records: records}
	bind := h.reconciler.Open
	h.reconciler.Open = func() (Writer, error) {
		bound, err := bind()
		if err != nil {
			return nil, err
		}
		failing.Writer = bound
		return failing, nil
	}
	return failing
}

// A read of an unread head records by the record's own rules, which every read shares (record):
// a run GitHub has not finished holds the head. The read records completed Actions suites,
// not queued suites or suites of another App. It drops untrusted verdict checks and records
// commit statuses if the token can read them. No webhook writes the record, so the head
// stays unread for the next pass and the pass counts it as waiting.
func TestAReadOfAnUnreadHeadKeepsTheRecordsRules(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.github.setGrant(map[string]string{"checks": "read", "contents": "read", "metadata": "read", "pull_requests": "read", "statuses": "read"})
	h.listHead()
	h.github.setCheckRuns(gitHubRepository, headSHA,
		checkRun(1, "build", "completed", "success", otherApp, "2026-11-05T03:01:00Z"),
		unfinished(checkRun(2, "deploy", "in_progress", "", otherApp, "2026-11-05T03:02:00Z")),
		checkRun(3, "tester", "completed", "success", otherApp, "2026-11-05T03:03:00Z"),
	)
	h.github.setCheckSuites(gitHubRepository, headSHA,
		checkSuite(900, "queued", "", githubActionsApp, "2026-11-05T03:00:00Z"),
		checkSuite(901, "completed", "success", githubActionsApp, "2026-11-05T03:01:05Z"),
		checkSuite(902, "completed", "success", otherApp, "2026-11-05T03:01:10Z"),
	)
	h.github.setStatuses(gitHubRepository, headSHA,
		object{"id": 1, "context": "ci", "state": "failure", "created_at": "2026-11-05T03:01:30Z", "target_url": "https://example.invalid/ci", "description": "red"},
		object{"id": 2, "context": "local/lint", "state": "pending", "created_at": "2026-11-05T03:01:40Z"},
	)
	settlements := h.subscribe()

	h.readHead()

	state, _, ok := h.record()
	if !ok {
		t.Fatal("the head has no record after the pass")
	}
	if got := state.Checks["deploy"]; got.Status != "in_progress" {
		t.Fatalf("the record holds deploy as %+v, want in_progress", got)
	}
	if _, held := state.Checks["tester"]; held {
		t.Fatalf("the record holds the tester verdict another App created: %+v", state.Checks)
	}
	if _, held := state.Suites["900"]; held {
		t.Fatalf("the record holds the suite that has not completed: %+v", state.Suites)
	}
	if _, held := state.Suites["901"]; !held {
		t.Fatalf("the record lacks the completed Actions suite: %+v", state.Suites)
	}
	if _, held := state.Suites["902"]; held {
		t.Fatalf("the record holds a completed suite of another App: %+v", state.Suites)
	}
	if got := state.Statuses["ci"]; got.State != "failure" {
		t.Fatalf("the record holds the ci status as %+v, want failure", got)
	}
	if _, held := state.Statuses["local/lint"]; held {
		t.Fatalf("the record holds a pending status: %+v", state.Statuses)
	}
	h.noSettlement(settlements, "while the record holds a running deploy")
}

// githubActionsApp is GitHub Actions' own App id, which its check suites carry.
const githubActionsApp = 15368

// GitHub's answer for a fork's pull request whose workflow waits for a person to approve it:
// GitHub Actions' suite completed with the conclusion action_required, no run
// (latest_check_runs_count 0) and no pull request listed, beside a workflow that needed no approval
// and passed. The read records both, and the record holds the head (cistore's suiteHolds), so no
// settlement is published, green or otherwise. Once the person approves and GitHub holds the approved
// suite's failed run, that read writes it, and the head settles red, naming the failure. The
// control is a hold rule that holds no completed suite, under which the first read publishes a
// green settlement.
func TestAWorkflowRunWaitingForApprovalHoldsTheHeadUntilItsRunIsRead(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	advance := h.clockAt(h.ciClock.Now())
	h.listHead()
	settlements := h.subscribe()
	waiting := checkSuite(900, "completed", "action_required", githubActionsApp, "2026-11-30T05:32:05Z")
	waiting["latest_check_runs_count"] = 0
	waiting["pull_requests"] = []any{}
	ran := checkSuite(901, "completed", "success", githubActionsApp, "2026-11-30T05:33:00Z")
	ran["latest_check_runs_count"] = 1
	ran["pull_requests"] = []any{}
	lint := inActionsSuite(901, checkRun(1, "lint", "completed", "success", githubActionsApp, "2026-11-30T05:33:00Z"))
	h.github.setCheckRuns(gitHubRepository, headSHA, lint)
	h.github.setCheckSuites(gitHubRepository, headSHA, waiting, ran)

	h.readHead()

	h.noSettlement(settlements, "while a workflow run waits for approval")
	state, _, ok := h.record()
	if !ok || state.Suites["900"].Conclusion != "action_required" {
		t.Fatalf("the record holds the suites %+v, want suite 900 waiting for approval", state.Suites)
	}

	// The person approves the run; GitHub runs the suite, and its job fails.
	approved := checkSuite(900, "completed", "failure", githubActionsApp, "2026-11-30T06:10:00Z")
	approved["latest_check_runs_count"] = 1
	approved["pull_requests"] = []any{}
	h.github.setCheckRuns(gitHubRepository, headSHA, lint, checkRun(2, "test", "completed", "failure", githubActionsApp, "2026-11-30T06:09:00Z"))
	h.github.setCheckSuites(gitHubRepository, headSHA, approved, ran)
	advance(10 * time.Minute)
	h.readHead()

	settled := h.settlement(settlements, "after the read that followed the approval")
	if settled.Failed.Count != 1 || len(settled.FailingChecks) != 1 || settled.FailingChecks[0].Name != "test" {
		t.Fatalf("settlement = %+v, want the approved suite's test run failing", settled)
	}
}

// GitHub's answer for a head in the pull request's own repository where a bot's review started a
// workflow that waits for approval nobody gives: GitHub Actions' suite completed with the
// conclusion action_required and no run, listing its pull request, beside a workflow that ran and
// passed.
// With ENVOY_CI_VERIFY on, as in production, the verify read before the announcement records that
// suite, and the head settles green on the run that passed: the suite lists its pull request, so it
// holds nothing. The control is a hold that ignores the pull request GitHub listed, under which
// the head never settles.
func TestASameRepositoryHeadsBotReviewWaitDoesNotHoldItsSettlement(t *testing.T) {
	t.Parallel()
	h := newVerifyHarness(t, verdictAppID)
	h.listHead()
	settlements := h.subscribe()
	waiting := checkSuite(900, "completed", "action_required", githubActionsApp, "2026-11-30T05:32:05Z")
	waiting["latest_check_runs_count"] = 0
	waiting["pull_requests"] = []any{object{"number": float64(7)}}
	ran := checkSuite(901, "completed", "success", githubActionsApp, "2026-11-30T05:33:00Z")
	ran["latest_check_runs_count"] = 1
	ran["pull_requests"] = []any{object{"number": float64(7)}}
	lint := inActionsSuite(901, checkRun(1, "lint", "completed", "success", githubActionsApp, "2026-11-30T05:33:00Z"))
	h.github.setCheckRuns(gitHubRepository, headSHA, lint)
	h.github.setCheckSuites(gitHubRepository, headSHA, waiting, ran)
	h.post("check_run", webhookBody("check_run", lint), "d1")
	h.post("check_suite", webhookBody("check_suite", ran), "d2")

	settled := h.settleThroughVerify(settlements)

	if settled.Passed.Count != 1 || settled.Failed.Count != 0 {
		t.Fatalf("settlement = %+v, want lint passed", settled)
	}
	if state, _, ok := h.record(); !ok || state.Suites["900"].Conclusion != "action_required" {
		t.Fatalf("the record holds the suites %+v, want the verify read to have recorded suite 900", state.Suites)
	}
}

// The verify loop's reads of the listener's read requests count under the verify loop's caller
// kind (verifyCaller), as its answers to verify requests do, apart from the pass's own reads
// (ci_reconcile), so the rate reading and the GitHub series on /metrics say what the verify loop
// costs. The control is the same read untagged, whose calls count as other.
func TestReadRequestCallsCountUnderTheCIVerifyCallerKind(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	// The counter judges each window by the reset the stand-in names, stamped from the stand-in's
	// clock: on the wall clock that reset is long past, and the counter would count no call.
	counter := githubrate.NewCounterWithClock(h.github.clock.Now)
	h.github.countable = true
	h.reconciler.GitHub = h.github.client(h.reconciler.Limits, githubapp.WithRateCounter(counter))
	h.listHead()
	h.github.setCheckRuns(gitHubRepository, headSHA, checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z"))
	h.writeReadRequest(fakePull{number: 7, sha: headSHA})

	h.verifyPass()

	if listed := h.readRequests(); len(listed) != 0 {
		t.Fatalf("the read request was not answered: %+v", listed)
	}
	core, _ := counter.Own(strconv.FormatInt(h.github.installationID(), 10))
	if len(core) != 1 || core[VerifyCaller] != 2 {
		t.Fatalf("the read request's calls counted %v, want only its two reads (check runs, check suites) under %s",
			core, VerifyCaller)
	}
}

// A read request for a head whose `synchronize` delivery was lost: Dispatch's row still holds the
// pull request's old head, learned before the listener asked, and the request names the new one.
// The verify loop reads the requested head rather than deleting the request. The control is a
// rule that deletes every request whose head the row does not hold, under which the new head is
// never read.
func TestAReadRequestForAHeadTheRowHasNotLearnedIsRead(t *testing.T) {
	t.Parallel()
	h := newHarness(t, verdictAppID)
	h.github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	old, fresh := head(83), head(84)
	h.seedHead(gitHubRepository, old.number, old.sha, "open", longAgo)
	h.github.setCheckRuns(gitHubRepository, fresh.sha, atHead(gitHubRepository, fresh.sha, checkRun(1, "ci-ok", "completed", "success", otherApp, "2026-11-05T03:01:00Z")))
	h.writeReadRequest(fakePull{number: old.number, sha: fresh.sha})

	h.verifyPass()

	if asked := h.github.sincePath(0, runsOf(fresh)); len(asked) != 1 {
		t.Fatalf("the verify loop read the head the row has not learned %d times, want once", len(asked))
	}
	if listed := h.readRequests(); len(listed) != 0 {
		t.Fatalf("the answered read request is left in the bucket: %+v", listed)
	}
}

// marksProject is the project of the issues a test gives its pull requests to (newIssue).
const marksProject = "CIM"

// exec runs one statement on the harness's database, failing the test on an error.
func (h *harness) exec(sql string, args ...any) pgconn.CommandTag {
	h.t.Helper()
	tag, err := h.pool.Exec(h.ctx, sql, args...)
	if err != nil {
		h.t.Fatalf("%s: %v", strings.TrimSpace(sql), err)
	}
	return tag
}

// newIssue makes an issue of marksProject, making the project with the first one, and answers its
// key: an issue a test gives pull requests to (attribute).
func (h *harness) newIssue() string {
	h.t.Helper()
	h.exec(`insert into projects (key, name, default_assignee) values ($1, 'CI marks', 'alice') on conflict (key) do nothing`, marksProject)
	h.issues++
	key := fmt.Sprintf("%s-%d", marksProject, h.issues)
	h.exec(`insert into issues (key, project_key, number, title, created_by, rank) values ($1, $2, $3, 'holds a pull request', '{"kind":"user","id":"alice"}', $4)`,
		key, marksProject, h.issues, fmt.Sprintf("U%04d", h.issues))
	return key
}

// attribute gives issue repository's pull request number: the row's issue_key, which is how a mark
// of the pull request (check_states_owe_ci_pull_request) reaches an issue. The write marks the issue
// itself, so a test reads the marks made after it (lastMark).
func (h *harness) attribute(repository string, number int64, issue string) {
	h.t.Helper()
	if tag := h.exec(`update pull_request_heads set issue_key = $3 where repo = $1 and number = $2`, repository, number, issue); tag.RowsAffected() != 1 {
		h.t.Fatalf("attribute %s#%d to %s: %d rows written, want one", repository, number, issue, tag.RowsAffected())
	}
}

// issueInRepository is a new issue that holds repository's pull request number (newIssue,
// attribute).
func (h *harness) issueInRepository(repository string, number int64) string {
	h.t.Helper()
	issue := h.newIssue()
	h.attribute(repository, number, issue)
	return issue
}

// lastMark is the id of the newest mark check_states_owed holds, zero where it holds none: the
// marks a step makes are those after it (marksSince).
func (h *harness) lastMark() int64 {
	h.t.Helper()
	var id int64
	if err := h.pool.QueryRow(h.ctx, `select coalesce(max(id), 0) from check_states_owed`).Scan(&id); err != nil {
		h.t.Fatalf("read the newest mark: %v", err)
	}
	return id
}

// marksSince is how many marks each issue has had since the mark after, which lastMark read.
func (h *harness) marksSince(after int64) map[string]int {
	h.t.Helper()
	rows, err := h.pool.Query(h.ctx, `select issue_key, count(*) from check_states_owed where id > $1 group by issue_key`, after)
	if err != nil {
		h.t.Fatalf("read the marks: %v", err)
	}
	defer rows.Close()
	marks := map[string]int{}
	for rows.Next() {
		var issue string
		var count int
		if err := rows.Scan(&issue, &count); err != nil {
			h.t.Fatalf("read a mark: %v", err)
		}
		marks[issue] = count
	}
	if err := rows.Err(); err != nil {
		h.t.Fatalf("read the marks: %v", err)
	}
	return marks
}

// requireMarks fails the test unless the marks since after are want, by issue.
func (h *harness) requireMarks(after int64, want map[string]int, why string) {
	h.t.Helper()
	if got := h.marksSince(after); !maps.Equal(got, want) {
		h.t.Fatalf("%s: the issues marked since are %v, want %v", why, got, want)
	}
}

// failMarkOnce makes the first mark of issue after it fail (check_states_owed refuses the insert),
// and lets every later one through: a sequence moves whatever the transaction that draws from it
// does, so the failure does not come back when that transaction rolls back.
func (h *harness) failMarkOnce(issue string) {
	h.t.Helper()
	h.exec(`
		create sequence fail_mark_once;
		create function fail_mark_once() returns trigger language plpgsql as $$
		begin
			if nextval('fail_mark_once') = 1 then
				raise exception 'the test fails the first mark of %', new.issue_key;
			end if;
			return new;
		end $$;
		create trigger fail_mark_once before insert on check_states_owed
			for each row when (new.issue_key = '` + issue + `') execute function fail_mark_once();`)
}

// ciRow is what one pull request's head row says of its CI: the head stamped read (ci_read_sha),
// the head given up for good (ci_gave_up_sha), when the head's record leaves the CI bucket
// (ci_record_expires_at), and whether that time has passed on the database's clock.
type ciRow struct {
	read, gaveUp string
	expires      pgtype.Timestamptz
	passed       bool
}

func (h *harness) ciRow(repository string, number int64) ciRow {
	h.t.Helper()
	var row ciRow
	if err := h.pool.QueryRow(h.ctx, `
		select coalesce(ci_read_sha, ''), coalesce(ci_gave_up_sha, ''), ci_record_expires_at, coalesce(ci_record_expires_at <= now(), false)
		from pull_request_heads where repo = $1 and number = $2
	`, repository, number).Scan(&row.read, &row.gaveUp, &row.expires, &row.passed); err != nil {
		h.t.Fatalf("read the CI columns of %s#%d: %v", repository, number, err)
	}
	return row
}

// expireRecord stands for the bucket's MaxAge passing over the record of repository's pull request
// number at sha with no put renewing it: the server removes the key, as the purge here does, and
// the deadline a pass or the record watch put on the head's row has passed.
func (h *harness) expireRecord(repository string, number int64, sha string) {
	h.t.Helper()
	owner, name, ok := strings.Cut(repository, "/")
	if !ok {
		h.t.Fatalf("%q is no owner/name", repository)
	}
	if err := h.ciBucket().Purge(cirecord.Key(owner, name, strconv.FormatInt(number, 10), sha)); err != nil {
		h.t.Fatalf("expire the record of %s#%d at %s: %v", repository, number, sha, err)
	}
	h.exec(`update pull_request_heads set ci_record_expires_at = now() - interval '1 second' where repo = $1 and number = $2`, repository, number)
}

// storeHeads stores the open pull requests from to to of repository, each at its own head (head),
// its event long ago, stamped read at that head where stamped says, with expires, an SQL
// expression of n, the pull request's number, as the deadline of its record: the rows passes took
// up and the deadlines record writes kept, stored at once for more heads than a pass takes.
func (h *harness) storeHeads(repository string, from, to int64, stamped bool, expires string) {
	h.t.Helper()
	h.exec(`
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, event_at, checked_at,
		  ci_read_sha, ci_read_version, ci_record_expires_at)
		select $1, n, lpad(to_hex(n), 40, '0'), 'topic-' || n, 'main', 'open', $2, now(),
		  case when $3::boolean then lpad(to_hex(n), 40, '0') end,
		  case when $3::boolean then 1 end, `+expires+`
		from generate_series($4::integer, $5::integer) n
	`, repository, longAgo, stamped, from, to)
}

// pushTo moves repository's pull request number from the head before to after, as the write of a
// `synchronize` event does (delivery.UpsertPullRequestHead with the event's before), which records
// before as a former head of the open pull request. The row keeps its issue. It may run on another
// goroutine than the test's, so it answers its error.
func (h *harness) pushTo(repository string, number int64, before, after string) error {
	read, at := time.Now(), time.Now()
	return delivery.UpsertPullRequestHead(h.ctx, h.pool, nil, delivery.PullRequestHead{
		Repo: repository, Number: int(number), HeadSHA: after, HeadRef: fmt.Sprintf("topic-%d", number), BaseRef: "main",
		State: "open", AttributionSource: "none", Title: "the work",
		URL: fmt.Sprintf("https://github.com/%s/pull/%d", repository, number), EventAt: &at, CheckedAt: &read,
		FromEvent: true, Before: before,
	})
}

// push is pushTo on the test's goroutine, which also requires before recorded as a former head.
func (h *harness) push(repository string, number int64, before, after string) {
	h.t.Helper()
	if err := h.pushTo(repository, number, before, after); err != nil {
		h.t.Fatalf("push %s#%d from %s to %s: %v", repository, number, before, after, err)
	}
	h.requireFormerHead(repository, number, before)
}

func (h *harness) writeHeadAtSameSecond(before, after string, reopened bool) {
	h.t.Helper()
	if err := delivery.UpsertPullRequestHead(h.ctx, h.pool, nil, delivery.PullRequestHead{
		Repo: gitHubRepository, Number: 7, HeadSHA: after, HeadRef: "topic-7", BaseRef: "main",
		State: "open", EventAt: &longAgo, FromEvent: before != "" || reopened, Before: before, Reopened: reopened,
	}); err != nil {
		h.t.Fatalf("write the pull request head from %s to %s: %v", before, after, err)
	}
}

func (h *harness) requireHeadAtSameSecond(sha string) {
	h.t.Helper()
	var stored string
	var at time.Time
	if err := h.pool.QueryRow(h.ctx, `select head_sha, event_at from pull_request_heads
		where repo = $1 and number = 7`, gitHubRepository).Scan(&stored, &at); err != nil || stored != sha || !at.Equal(longAgo) {
		h.t.Fatalf("stored head at the original event time = %s at %v, %v; want %s at %v", stored, at, err, sha, longAgo)
	}
}

// requireFormerHead fails the test unless sha is a former head of repository's pull request number
// (pull_request_former_heads), and the row holds another head.
func (h *harness) requireFormerHead(repository string, number int64, sha string) {
	h.t.Helper()
	var former bool
	if err := h.pool.QueryRow(h.ctx, `
		select exists (select 1 from pull_request_former_heads f join pull_request_heads h using (repo, number)
		               where f.repo = $1 and f.number = $2 and f.head_sha = $3 and h.head_sha <> $3)
	`, repository, number, sha).Scan(&former); err != nil {
		h.t.Fatalf("read the former heads of %s#%d: %v", repository, number, err)
	}
	if !former {
		h.t.Fatalf("%s is no former head of %s#%d", sha, repository, number)
	}
}

func TestAMergedPullRequestsKeptFormerHeadIsNotReadAsOpen(t *testing.T) {
	t.Parallel()
	const number = 70
	database := storetest.Open(t)
	h := &harness{t: t, ctx: t.Context(), pool: database.Pool}
	before, after := head(number).sha, head(number+1).sha
	h.storeHeads(gitHubRepository, number, number, false, "null")
	h.push(gitHubRepository, number, before, after)

	requireHead := func(state string, former bool) {
		t.Helper()
		row, found, err := authoritativeHead(h.ctx, h.pool, gitHubRepository, number, before)
		if err != nil || !found || row.state != state || row.sha != after || row.former != former {
			t.Fatalf("read the former head with the pull request %s: row=%+v, found=%t, error=%v; want current head %s and former=%t",
				state, row, found, err, after, former)
		}
	}
	requireHead("open", true)

	h.exec(`update pull_request_heads set state = 'merged', event_at = now() where repo = $1 and number = $2`,
		gitHubRepository, number)
	h.requireFormerHead(gitHubRepository, number, before)
	requireHead("merged", false)
}

// pushWhileLocked starts a push of repository's pull request number from before to after (pushTo)
// on a goroutine of its own, from a hook that holds the lock of the pull request's head
// (writeUnderHeadLock), and returns once the push waits for its turn in memory, or a session of
// this test's database waits on an advisory lock -- the push queued behind the one the hook
// holds -- or once the push has committed, which that lock would not let it do. It answers whether
// the push had committed (early), and the channel the push's error arrives on. Its one bound is the
// test binary's deadline.
func (h *harness) pushWhileLocked(repository string, number int64, before, after string) (early bool, done <-chan error) {
	h.t.Helper()
	pushed := make(chan error, 1)
	finished := make(chan struct{})
	go func() {
		pushed <- h.pushTo(repository, number, before, after)
		close(finished)
	}()
	testwait.Until(h.t, "a push queued behind the lock of the pull request's head, or its commit", func() (int, bool) {
		select {
		case <-finished:
			return 0, true
		default:
		}
		waiting := storetest.WritersInMemory(h.t, h.pool) + h.advisoryLockWaiters()
		return waiting, waiting > 0
	})
	select {
	case <-finished:
		return true, pushed
	default:
		return false, pushed
	}
}

func (h *harness) advisoryLockWaiters() (waiting int) {
	h.t.Helper()
	if err := h.pool.QueryRow(h.ctx, `
		select count(*) from pg_stat_activity where datname = current_database() and `+lockwaittest.WaitingOn("advisory")+`
	`).Scan(&waiting); err != nil {
		h.t.Fatalf("read the sessions waiting on an advisory lock: %v", err)
	}
	return waiting
}

// requestedAt is the requests the stand-in was sent since from that name sha, the commit a read of
// a head names in its path: what a pass or a verify read cost GitHub for that head.
func (h *harness) requestedAt(from int, sha string) []fakeRequest {
	h.t.Helper()
	var asked []fakeRequest
	for _, request := range h.github.received()[from:] {
		if strings.Contains(request.url, sha) {
			asked = append(asked, request)
		}
	}
	return asked
}
