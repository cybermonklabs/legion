package cievents

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/testnatsstream"
)

type needAnswer struct {
	status int
	body   string
	cut    bool
	next   int
}

const needsRigLimit = 15000

type needsRig struct {
	*world
	step    *RepairStep
	github  *githubtest.Counter
	server  *testnats.Server
	js      natsgo.JetStreamContext
	epoch   int64
	logs    *logtest.Buffer
	metrics *metrics.Registry
	applied uint64

	mu          sync.Mutex
	now         time.Time
	answers     map[string][]needAnswer
	asked       []string
	used        int
	graphQLUsed int
	limitsFail  bool
	during      func(key string)
	suitesOf    func(query []byte) (status int, answer []byte)
	keepLooks   bool
}

const ownApp = 4242

const secondInstallationsRepo = "second-org/second-repo"

func newNeedsRig(t *testing.T) *needsRig {
	t.Helper()
	rig := &needsRig{world: newWorld(t), logs: &logtest.Buffer{}, metrics: metrics.New(), answers: map[string][]needAnswer{}, used: 1, graphQLUsed: 1}
	server, client, js, epoch := needsLane(t)
	rig.server, rig.js, rig.epoch = server, js, epoch
	rig.position(0, time.Now(), time.Now())
	rig.github = githubtest.NewCounter(t, githubtest.Spec{Handle: rig.serve})
	_, key := githubtest.Key(t)
	app, err := githubapp.New(&auth.AppConfig{ID: ownApp, ClientID: "Iv1.cievents", PEM: key}, rig.github.URL(),
		githubapp.WithHTTPClient(rig.github.HTTPClient(githubrate.CallerOf)), githubapp.WithRateCounter(githubrate.NewCounter()),
		githubapptest.WithRequestDeadline(githubtest.RequestDeadlineAtTheGiveUp(t)))
	if err != nil {
		t.Fatal(err)
	}
	rig.step = NewRepairStep(rig.pool, &lanerepair.Publisher{Bus: client, GitHub: app, Readers: Readers(), Now: rig.clock},
		DefaultWaits, slog.New(slog.NewJSONHandler(rig.logs, nil)), rig.metrics)
	rig.step.Now, rig.step.ReadPace = rig.clock, time.Millisecond
	return rig
}

func (rig *needsRig) clock() time.Time {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	return rig.now
}

func (rig *needsRig) set(key string, answers ...needAnswer) {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	rig.answers[key] = answers
}

func (rig *needsRig) serve(w http.ResponseWriter, r *http.Request) {
	key := r.Method + " " + r.URL.Path
	switch {
	case strings.HasSuffix(key, "/installation") && strings.Contains(key, "/repos/"+uninstalledRepo+"/"):
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
		return
	case strings.HasSuffix(key, "/installation"):
		id := 1
		if strings.Contains(key, "/repos/"+secondInstallationsRepo+"/") {
			id = 2
		}
		fmt.Fprintf(w, `{"id":%d,"app_slug":"cievents","permissions":{"checks":"read","metadata":"read"}}`, id)
		return
	case strings.HasSuffix(key, "/access_tokens"):
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_cievents","expires_at":%q,"permissions":{"checks":"read","metadata":"read"}}`,
			time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		return
	case key == "GET /app/installations":
		fmt.Fprint(w, `[]`)
		return
	case key == "GET /rate_limit":
		rig.mu.Lock()
		used, fail := rig.graphQLUsed, rig.limitsFail
		rig.mu.Unlock()
		if fail {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		reset := time.Now().Add(time.Hour).Unix()
		fmt.Fprintf(w, `{"resources":{"core":{"limit":%d,"used":%d,"remaining":%d,"reset":%d},"graphql":{"limit":12500,"used":%d,"remaining":%d,"reset":%d}}}`,
			needsRigLimit, rig.used, needsRigLimit-rig.used, reset, used, 12500-used, reset)
		return
	case r.URL.Path == "/graphql":
		body, err := io.ReadAll(r.Body)
		if err != nil {
			rig.t.Errorf("read a GraphQL query: %v", err)
		}
		if bytes.Contains(body, []byte("checkSuites")) {
			if rig.suitesOf == nil {
				rig.t.Errorf("a pass asks about the suites of commits: %s", body)
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			status, answer := rig.suitesOf(body)
			w.WriteHeader(status)
			_, _ = w.Write(answer)
			return
		}
		asked := askedStatuses(rig.t, body)
		if asked[0].path[0] != "repository" {
			_, _ = w.Write(statusesAnswer(asked, rig.statusOf))
			return
		}
		key = statusRead(asked[0].sha, asked[0].context)
	case r.URL.RawQuery != "":
		key += "?" + r.URL.RawQuery
	}
	rig.mu.Lock()
	rig.asked = append(rig.asked, key)
	answer := needAnswer{status: http.StatusNotFound, body: `{"message":"Not Found"}`}
	if queued := rig.answers[key]; len(queued) != 0 {
		answer, rig.answers[key] = queued[0], queued[1:]
	}
	during := rig.during
	rig.mu.Unlock()
	if during != nil {
		during(key)
	}
	if answer.cut {
		<-r.Context().Done()
		return
	}
	if answer.next > 0 {
		githubtest.LinkNextPage(w, r, answer.next)
	}
	w.WriteHeader(answer.status)
	fmt.Fprint(w, answer.body)
}

func (rig *needsRig) statusOf(of askedStatus) string {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	key := statusRead(of.sha, of.context)
	rig.asked = append(rig.asked, key)
	queued := rig.answers[key]
	if len(queued) == 0 {
		return noStatusHeld
	}
	rig.answers[key] = queued[1:]
	if queued[0].body != statusContextAnswer(of.context) {
		return noStatusHeld
	}
	return ""
}

func (rig *needsRig) reads() []string {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	return slices.Clone(rig.asked)
}

func (rig *needsRig) passAt(at time.Time, lasts time.Duration) (read []string) {
	rig.t.Helper()
	rig.mu.Lock()
	rig.now = at
	before := len(rig.asked)
	rig.mu.Unlock()
	if !rig.keepLooks {
		rig.exec(`delete from ci_repair_looks`)
	}
	rig.step.Run(rig.t.Context(), time.Now().Add(lasts))
	return rig.reads()[before:]
}

func (rig *needsRig) apply() []contracts.CIRepair {
	rig.t.Helper()
	var answers []contracts.CIRepair
	rig.applied, answers = applyAnswers(rig.t, rig.js, rig.pool, rig.applied)
	return answers
}

func runJSON(id, suite, app int64, sha, status, conclusion string, at time.Time) string {
	completed, ended := "null", "null"
	if status == "completed" {
		completed, ended = fmt.Sprintf("%q", githubTime(at)), fmt.Sprintf("%q", conclusion)
	}
	return fmt.Sprintf(`{"id":%d,"name":"job %d","head_sha":%q,"status":%q,"conclusion":%s,"started_at":%q,"completed_at":%s,`+
		`"html_url":"https://github.com/%s/runs/%d","app":{"id":%d,"slug":"app"},"check_suite":{"id":%d}}`,
		id, id, sha, status, ended, githubTime(at), completed, testRepo, id, app, suite)
}

func listingJSON(runs ...string) string {
	return fmt.Sprintf(`{"total_count":%d,"check_runs":[%s]}`, len(runs), strings.Join(runs, ","))
}

func runRead(id int64) string { return fmt.Sprintf("GET /repos/%s/check-runs/%d", testRepo, id) }

func suiteListing(id int64) string {
	return fmt.Sprintf("GET /repos/%s/check-suites/%d/check-runs?filter=latest&page=1&per_page=100", testRepo, id)
}

func statusRead(sha, context string) string { return "status " + sha + " " + context }

func (w *world) oneAttempt(suite int64, sha string, latest int) {
	w.t.Helper()
	began, ended := mins(10), mins(20)
	w.attempt(attemptSeed{run: suite + 1000, attempt: 1, suite: suite, sha: sha, status: "completed", startedAt: &began, updatedAt: ended,
		firstStored: began, firstDelivery: &began, lastDeliv: &ended})
	w.doneSuite(suite, sha, latest, 1, ended)
}

func (w *world) rerunSuite(suite int64, sha string, latest int, first, second []int64, jobs bool) {
	w.t.Helper()
	run := suite + 1000
	for attempt := 1; attempt <= 2; attempt++ {
		began, ended := mins(10*attempt), mins(10*attempt+5)
		w.attempt(attemptSeed{run: run, attempt: attempt, suite: suite, sha: sha, status: "completed", startedAt: &began, updatedAt: ended,
			firstStored: began, firstDelivery: &began, lastDeliv: &ended})
	}
	for _, id := range first {
		w.doneRun(id, suite, sha, testApp, mins(12))
	}
	for _, id := range second {
		w.doneRun(id, suite, sha, testApp, mins(22))
		if jobs {
			w.job(id, run, 2, sha, "completed", mins(22))
		}
	}
	w.doneSuite(suite, sha, latest, 2, mins(26))
}

// One pass reads each object that the record proves incomplete, once, and names it: the overdue run
// and the unresolved run by their ids, the suite short of its newest attempt's runs and the re-run
// suite with no workflow job by the newest attempt's listing (filter=latest), and the context of a
// status marker by its name at the full commit. Each request counts under ci_repair. The pass reads
// nothing of a resolved run, of a re-run suite whose newest attempt is whole, of a running suite, or
// of a head with no evidence, and lists no commit's checks or statuses. The answers reach the
// record, and the next pass reads nothing more. Mutants: one of the five starts is off; the head's check runs are listed; every held run is read; a suite's runs count over every attempt.
func TestThePassReadsEachNeedOnceAndCountsItUnderCIRepair(t *testing.T) {
	t.Parallel()
	rig := newNeedsRig(t)
	overdue, unresolved, short, unplaced, marked := headSHA(301), headSHA(302), headSHA(303), headSHA(304), headSHA(305)
	whole, running, silent := headSHA(306), headSHA(307), headSHA(308)
	for i, sha := range []string{overdue, unresolved, short, unplaced, marked, whole, running, silent} {
		rig.openHead(testRepo, 301+i, sha)
	}
	done := mins(20)
	rig.openRun(1, 101, overdue, testApp, mins(10))
	rig.doneRun(11, 101, overdue, testApp, mins(15))
	rig.oneAttempt(101, overdue, 2)
	rig.run(runRow{ID: 2, HeadSHA: unresolved, runState: runState{AppID: testApp, CheckSuiteID: 102, Status: "completed", Conclusion: "failure",
		CompletedAt: &done}, FirstDeliveryAt: &done, LastDeliveryAt: &done, Unresolved: true, UnresolvedAt: &done})
	rig.doneRun(21, 102, unresolved, testApp, mins(20))
	rig.oneAttempt(102, unresolved, 2)
	rig.rerunSuite(103, short, 2, []int64{31, 32}, []int64{33}, true)
	rig.rerunSuite(104, unplaced, 1, []int64{41}, []int64{42}, false)
	rig.statusMarker(marked, "ci/marked", mins(20))
	rig.rerunSuite(106, whole, 1, []int64{61, 62}, []int64{63}, true)
	rig.openRun(71, 107, running, testApp, mins(10))
	rig.suite(suiteSeed{id: 107, sha: running, status: "in_progress", updatedAt: mins(10), firstStored: mins(10), firstDelivery: new(mins(10)), lastDeliv: new(mins(29))})
	rig.attempt(attemptSeed{run: 1107, attempt: 1, suite: 107, sha: running, status: "in_progress", startedAt: new(mins(10)), updatedAt: mins(10),
		firstStored: mins(10), firstDelivery: new(mins(10)), lastDeliv: new(mins(29))})
	rig.exec(`update ci_check_suites set created_at = first_stored_at`)
	listed := func(id, suite int64, sha string) string {
		return runJSON(id, suite, testApp, sha, "completed", "success", mins(22))
	}
	rig.set(runRead(1), needAnswer{status: 200, body: runJSON(1, 101, testApp, overdue, "completed", "success", mins(18))})
	rig.set(runRead(2), needAnswer{status: 200, body: runJSON(2, 102, testApp, unresolved, "completed", "success", mins(21))})
	rig.set(suiteListing(103), needAnswer{status: 200, body: listingJSON(listed(33, 103, short), listed(34, 103, short))})
	rig.set(suiteListing(104), needAnswer{status: 200, body: listingJSON(listed(42, 104, unplaced))})
	rig.set(statusRead(marked, "ci/marked"), needAnswer{status: 200, body: statusContextAnswer("ci/marked")})

	want := []string{runRead(1), runRead(2), suiteListing(103), suiteListing(104), statusRead(marked, "ci/marked")}
	slices.Sort(want)
	got := rig.passAt(mins(29), time.Minute)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("the pass read\n%s\nwant each owed object once:\n%s\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"), rig.logs)
	}
	for _, r := range rig.github.Requests() {
		if r.Caller != RepairCaller {
			t.Errorf("%s %s counts under %q, want %s", r.Method, r.Path, r.Caller, RepairCaller)
		}
	}
	results := map[string]string{}
	for _, answer := range rig.apply() {
		if answer.ListingLast {
			results[answer.Need+" "+answer.HeadSHA] = answer.ListingResult
		}
	}
	if results["3 "+short] != contracts.ListingChanged || results["3 "+unplaced] != contracts.ListingChanged || len(results) != 2 {
		t.Errorf("the listings' results are %v, want both to say that they changed the record", results)
	}
	for _, sha := range []string{overdue, unresolved, short, unplaced, marked} {
		head, err := Read(t.Context(), rig.pool, testRepo, sha)
		if err != nil {
			t.Fatal(err)
		}
		if len(head.Missing) != 0 {
			t.Errorf("with its answer applied the head %s still misses %+v", sha, head.Missing)
		}
	}
	if got := rig.passAt(mins(38), time.Minute); len(got) != 0 {
		t.Errorf("the next pass read %v, want nothing: each object was answered", got)
	}
}

// A need's answer is compared with rows that the copy stream wrote, so its read takes the copy
// stream's position. The marker of a context stands at the copy stream's first message, and the
// notification stream is older and holds none. Control: a read that takes the notification stream's
// position counts as older than the marker, and the context stays incomplete.
func TestANeedsReadIsComparedWithTheCopyStream(t *testing.T) {
	t.Parallel()
	rig := newNeedsRig(t)
	sha := headSHA(311)
	rig.openHead(testRepo, 311, sha)
	if _, err := rig.js.Publish(cievidence.CopiesSubjectPrefix+"octo-org.octo-repo.status.success", []byte("marker")); err != nil {
		t.Fatal(err)
	}
	ackCopies(t, rig.js)
	rig.statusMarker(sha, "ci/marked", mins(20))
	rig.exec(`update ci_commit_statuses set stream_epoch = $1, stream_seq = 1`, rig.epoch)
	rig.set(statusRead(sha, "ci/marked"), needAnswer{status: 200, body: statusContextAnswer("ci/marked")})
	if got := rig.passAt(mins(30), time.Minute); len(got) != 1 {
		t.Fatalf("the pass read %v, want the marked context", got)
	}
	for _, answer := range rig.apply() {
		if answer.BoundaryEpoch != rig.epoch || answer.Boundary != 1 {
			t.Errorf("the answer stands at %d/%d, want the copy stream's %d/1", answer.BoundaryEpoch, answer.Boundary, rig.epoch)
		}
	}
	head, err := Read(t.Context(), rig.pool, testRepo, sha)
	if err != nil {
		t.Fatal(err)
	}
	if statuses := statusesOf(head, "ci/marked"); len(statuses) != 1 || statuses[0].State != "failure" || len(head.Missing) != 0 {
		t.Errorf("with the answer applied the record holds %+v and misses %+v, want GitHub's failure", statuses, head.Missing)
	}
}

// A repair answer that cannot be used leaves its object incomplete, and the object is asked again.
// The record holds a success of the context, and then a marker in place of a newer status. The first
// read gets a server error, the second no answer before the pass's deadline, and the third
// "context: null". After each, the context reads as incomplete and never as the older success. The
// fourth read gets GitHub's failure, which the record then holds, and no pass asks again. Mutant:
// the older success stays the state after an answer that cannot be used.
func TestAFailedOrEmptyRepairAnswerKeepsTheObjectIncomplete(t *testing.T) {
	t.Parallel()
	rig := newNeedsRig(t)
	sha := headSHA(321)
	rig.openHead(testRepo, 321, sha)
	success := testStatus{sha: sha, context: "ci/marked", state: "success", id: 9, created: testStart, by: botA}
	applyEach(t, rig.pool, success.delivery(t, 1), statusMarker(t, sha, "ci/marked", 2))
	key := statusRead(sha, "ci/marked")
	rig.set(key, needAnswer{status: http.StatusBadGateway, body: `{"message":"Server Error"}`}, needAnswer{cut: true},
		needAnswer{status: 200, body: statusContextAnswer("")}, needAnswer{status: 200, body: statusContextAnswer("ci/marked")})
	began := at(2)
	for i, row := range []struct {
		name  string
		after time.Duration
		lasts time.Duration
		state string
	}{
		{name: "a server error", after: time.Minute, lasts: time.Minute},
		{name: "a read cut by the deadline", after: 12 * time.Minute, lasts: 5 * time.Second},
		{name: "no such context", after: 13 * time.Minute, lasts: time.Minute},
		{name: "GitHub's failure", after: 30 * time.Minute, lasts: time.Minute, state: "failure"},
	} {
		if got := rig.passAt(began.Add(row.after), row.lasts); !slices.Equal(got, []string{key}) {
			t.Fatalf("%s: pass %d read %v, want the context once", row.name, i+1, got)
		}
		rig.apply()
		head, err := Read(t.Context(), rig.pool, testRepo, sha)
		if err != nil {
			t.Fatal(err)
		}
		states := statusesOf(head, "ci/marked")
		incomplete := slices.ContainsFunc(head.Missing, func(g Gap) bool { return g.Name == "ci/marked" })
		if row.state == "" && (!incomplete || slices.ContainsFunc(states, func(s cievidence.Status) bool { return s.State != "" })) {
			t.Errorf("after %s the record holds %+v and misses %+v, want ci/marked incomplete with no state", row.name, states, head.Missing)
		}
		if row.state != "" && (incomplete || len(states) != 1 || string(states[0].State) != row.state) {
			t.Errorf("after %s the record holds %+v and misses %+v, want ci/marked as %s", row.name, states, head.Missing, row.state)
		}
	}
	if got := rig.passAt(began.Add(5*time.Hour), time.Minute); len(got) != 0 {
		t.Errorf("once GitHub's status is held a pass read %v, want nothing", got)
	}
}

func (rig *needsRig) position(worker int, fetched, committed time.Time) {
	rig.t.Helper()
	rig.exec(`insert into ci_event_positions (durable, worker, stream_epoch, last_applied_seq, last_applied_published_at, last_commit_at,
			fetched_published_at) values ($1, $2, $3, 0, $4, $5, $4)
		on conflict (durable, worker) do update set fetched_published_at = excluded.fetched_published_at, last_commit_at = excluded.last_commit_at`,
		copyPositionKey(cievidence.CopiesStream), worker, rig.epoch, fetched, committed)
}

// While a copy waits for the intake, the pass reads only what fell due before the newest copy that
// the intake fetched, since a copy that waits may complete the object. With no commit for more than
// two minutes the intake is stuck, and the pass reads nothing. A worker with nothing open does not
// hold the others back. Mutants: the cutoff is now; the test for a stuck intake is dropped; every
// worker's newest copy counts.
func TestAnIntakeThatIsBehindOrStuckHoldsTheReads(t *testing.T) {
	t.Parallel()
	rig := newNeedsRig(t)
	sha := headSHA(331)
	rig.openHead(testRepo, 331, sha)
	rig.openRun(1, 131, sha, otherApp, mins(0))
	rig.doneSuite(131, sha, 1, 1, mins(20))
	if _, err := rig.js.Publish(cievidence.CopiesSubjectPrefix+"octo-org.octo-repo.check_run.completed", []byte("waits")); err != nil {
		t.Fatal(err)
	}
	now := mins(30)
	for _, row := range []struct {
		name               string
		fetched, committed time.Time
		want               int
	}{
		{"the newest copy came before the run fell due", mins(21), now, 0},
		{"no commit for three minutes", now, now.Add(-3 * time.Minute), 0},
		{"the newest copy came after the run fell due", mins(23), now, 1},
	} {
		rig.position(0, row.fetched, row.committed)
		rig.position(1, mins(1), row.committed)
		if got := rig.passAt(now, time.Minute); len(got) != row.want {
			t.Errorf("%s: the pass read %v, want %d reads", row.name, got, row.want)
		}
	}
}

// A listing whose answers the broker never stores reaches no intake, so the step counts it as failed
// itself, once, and the suite stays owed.
func TestAListingThatIsNotPublishedCountsAsFailedOnce(t *testing.T) {
	t.Parallel()
	rig := newNeedsRig(t)
	sha := headSHA(341)
	rig.openHead(testRepo, 341, sha)
	rig.doneRun(1, 141, sha, otherApp, mins(10))
	rig.doneSuite(141, sha, 2, 1, mins(20))
	rig.set(suiteListing(141), needAnswer{status: 200, body: listingJSON(
		runJSON(1, 141, otherApp, sha, "completed", "success", mins(10)), runJSON(2, 141, otherApp, sha, "completed", "success", mins(10)))})
	info, err := rig.js.StreamInfo(testnatsstream.NotificationsStream)
	if err != nil {
		t.Fatal(err)
	}
	full := info.Config
	full.MaxMsgSize = 1
	if _, err := rig.js.UpdateStream(&full); err != nil {
		t.Fatal(err)
	}
	if got := rig.passAt(mins(30), time.Minute); len(got) != 1 {
		t.Fatalf("the pass read %v, want the short suite's listing", got)
	}
	text := string(rig.metrics.Text("envoy_dispatch_ci_repair_answers_total"))
	if !strings.Contains(text, `envoy_dispatch_ci_repair_answers_total{need="3",result="failed"} 1`) {
		t.Errorf("the answers count reads\n%s\nwant one failed listing", text)
	}
	if due := rig.due(mins(30)); !slices.Contains(due, "suite_runs 141/1 need 3") {
		t.Errorf("the suite is no longer owed: %v", due)
	}
}

// Two objects that stay open after their suites completed give up. The gauge counts both from the pass that finds them, and each
// has one log line in the process's passes.
func TestAPassReportsEachGiveUpOnce(t *testing.T) {
	t.Parallel()
	rig := newNeedsRig(t)
	for n := range 2 {
		sha := headSHA(351 + n)
		rig.openHead(testRepo, 351+n, sha)
		rig.openRun(int64(1+n), int64(151+n), sha, otherApp, mins(-1))
		rig.suite(suiteSeed{id: int64(151 + n), app: otherApp, sha: sha, status: "completed", conclusion: "success", latest: 1, updatedAt: mins(0),
			firstStored: mins(0), firstDelivery: new(mins(0)), lastDeliv: new(mins(0))})
		rig.readRun(int64(1+n), mins(1430), 200)
	}
	for _, minute := range []int{1435, 1441, 1446} {
		rig.passAt(mins(minute), time.Minute)
	}
	text := string(rig.metrics.Text("envoy_dispatch_ci_repair_gave_up_objects"))
	if !strings.Contains(text, `envoy_dispatch_ci_repair_gave_up_objects{can_hold="false",head_open="true"} 2`) {
		t.Errorf("the gauge reads\n%s\nwant 2 objects given up at open heads", text)
	}
	if lines := strings.Count(rig.logs.String(), `"msg":"dispatch ci repair: gave up"`); lines != 2 {
		t.Errorf("three passes logged %d give-ups, want one for each object:\n%s", lines, rig.logs)
	}
	if got := rig.reads(); len(got) != 0 {
		t.Errorf("the passes read %v, want nothing of an object read ten minutes before or given up", got)
	}
}

// A listing fails where one of its pages failed. It changed the record where it names a run that the
// record lacks, holds with another state, or does not place in the listed attempt.
func TestAListingsResultComparesItsRunsWithTheRecord(t *testing.T) {
	t.Parallel()
	ended := mins(5)
	held := map[int64]listedRun{1: {status: "completed", conclusion: "success", completedAt: &ended, placed: true},
		2: {status: "completed", conclusion: "success", completedAt: &ended}}
	run := func(id int64, conclusion string) lanerepair.Answer {
		return lanerepair.Answer{Kind: contracts.GithubCheckRun, ID: id, Status: http.StatusOK,
			Body: json.RawMessage(runJSON(id, 1, otherApp, headSHA(1), "completed", conclusion, ended))}
	}
	for _, row := range []struct {
		name    string
		answers []lanerepair.Answer
		want    string
	}{
		{"every run is held", []lanerepair.Answer{run(1, "success")}, contracts.ListingNothingNew},
		{"no run is listed", []lanerepair.Answer{{Kind: contracts.GithubCheckSuite, ID: 1, Status: http.StatusOK}}, contracts.ListingNothingNew},
		{"another conclusion", []lanerepair.Answer{run(1, "failure")}, contracts.ListingChanged},
		{"a run with no attempt", []lanerepair.Answer{run(1, "success"), run(2, "success")}, contracts.ListingChanged},
		{"a run that is not held", []lanerepair.Answer{run(3, "success")}, contracts.ListingChanged},
		{"a page failed", []lanerepair.Answer{run(3, "success"), {Kind: contracts.GithubCheckSuite, ID: 1, Status: http.StatusBadGateway}}, contracts.ListingFailed},
	} {
		if got := listingResult(row.answers, held); got != row.want {
			t.Errorf("%s: the listing's result is %q, want %q", row.name, got, row.want)
		}
	}
}

const waitsForALock = `select count(*) from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock'`

func (rig *needsRig) hold(lock string) (release func()) {
	rig.t.Helper()
	ctx := context.WithoutCancel(rig.t.Context())
	tx, err := rig.pool.Begin(ctx)
	if err != nil {
		rig.t.Fatalf("open the holder of a lock: %v", err)
	}
	release = sync.OnceFunc(func() {
		if err := tx.Rollback(ctx); err != nil {
			rig.t.Errorf("release the lock of %q: %v", lock, err)
		}
	})
	rig.t.Cleanup(release)
	if _, err := tx.Exec(ctx, lock); err != nil {
		rig.t.Fatalf("take the lock of %q: %v", lock, err)
	}
	return release
}

func (rig *needsRig) closedConnections() int64 {
	stat := rig.pool.Stat()
	return stat.NewConnsCount() - int64(stat.TotalConns())
}

func (rig *needsRig) holds(when, query string, want int) {
	rig.t.Helper()
	var got int
	if err := rig.pool.QueryRow(rig.t.Context(), query).Scan(&got); err != nil {
		rig.t.Fatalf("%s: %v", when, err)
	}
	if got != want {
		rig.t.Errorf("%s: %q counts %d, want %d", when, query, got, want)
	}
}

func (rig *needsRig) quietRunGivenUp(n int, readAt time.Time) {
	rig.t.Helper()
	sha := headSHA(n)
	rig.openHead(testRepo, n, sha)
	rig.openRun(int64(n), int64(n), sha, otherApp, mins(-1))
	rig.suite(suiteSeed{id: int64(n), app: otherApp, sha: sha, status: "completed", conclusion: "success", latest: 1, updatedAt: mins(0),
		firstStored: mins(0), firstDelivery: new(mins(0)), lastDeliv: new(mins(0))})
	rig.readRun(int64(n), readAt, 200)
}

func (rig *needsRig) wantGaveUp(when string, objects, lines int) {
	rig.t.Helper()
	text := string(rig.metrics.Text("envoy_dispatch_ci_repair_gave_up_objects"))
	if want := fmt.Sprintf(`envoy_dispatch_ci_repair_gave_up_objects{can_hold="false",head_open="true"} %d`, objects); !strings.Contains(text, want+"\n") {
		rig.t.Errorf("%s the gauge reads\n%s\nwant %s", when, text, want)
	}
	if got := strings.Count(rig.logs.String(), `"msg":"dispatch ci repair: gave up"`); got != lines {
		rig.t.Errorf("%s the passes logged %d give-ups, want %d", when, got, lines)
	}
}

// Each of the three reads of ci_repair_needs hangs in turn on a lock that no other part of the pass
// needs: the view's own for the list of what is due and for the objects that gave up, and one that
// refuses writes to the gaps for the end of a gap and the note of its reads. The same pass publishes the stored answer
// and reads the lost object. PostgreSQL has ended the read while the lock still stands, and the pool
// closed no connection for it. One WARN and the counter name the read. In the last row both reads of
// the view run out in one pass, as they do in every pass over a large enough record. The gauge of the
// objects that gave up keeps its value, no object is reported twice, and no gap is marked. A gap whose
// mark is missing has none of its statuses read, or their 24 hours would count from the gap. The next
// pass does what was left. GitHub answers no question about the suites of a commit, so no pass reads a
// commit whole. The pass is shorter than the time after which PostgreSQL ends the idle
// holder of the lock. Controls: one of the reads has no limit; the context's end stands in for the
// statement's limit; the gauge falls to 0, or the seen objects are forgotten, after a read that ran out
// of time; the statuses of an unmarked gap are read.
func TestASlowReadOfTheNeedsStopsNothingElseInAPass(t *testing.T) {
	t.Parallel()
	const (
		viewLock = `alter view ci_repair_needs set (security_invoker = on)`
		gapsLock = `lock table ci_event_gaps in share mode`
		marked   = `select count(*) from ci_event_gaps where reads_started_at is not null`
		limit    = 300 * time.Millisecond
		pass     = 10 * time.Second
	)
	lost, unsettled, held := runRead(2), runRead(1001), statusRead(headSHA(761), "ci/old")
	for _, row := range []struct {
		name, lock        string
		slow              []string
		reads, left       []string
		gaveUp, gaveUpLog int
	}{
		{name: "each read of the view", slow: []string{readOfAllCommits, readOfComparison, readOfGapReads}, lock: viewLock,
			reads: []string{lost}, left: []string{unsettled, held}, gaveUp: 1},
		{name: "the end of a gap and the note of its reads", slow: []string{readOfGapEnds, readOfGapReads}, lock: gapsLock,
			reads: []string{lost, unsettled}, left: []string{held}, gaveUp: 2, gaveUpLog: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newStreamRig(t, 0, 0)
			rig.quietRunGivenUp(3001, mins(1430))
			rig.loseCopies(2)
			rig.receipt(1, headSHA(7600), contracts.GithubCheckRun, 1, "", 0)
			rig.set(runRead(1), rig.answer(1, headSHA(7600)))
			rig.step.publishRefused = func() error { return errors.New("the broker refuses the publish") }
			if got := rig.passAt(rig.at(0), time.Minute); !slices.Equal(got, runReads(1)) || rig.stored() != 1 {
				t.Fatalf("the first pass read %q and left %d answers stored, want the first lost run and its answer\n%s", got, rig.stored(), rig.logs)
			}
			rig.wantGaveUp("after the first pass", 1, 0)

			rig.receipt(2, headSHA(7601), contracts.GithubCheckRun, 2, "", 0)
			rig.set(lost, rig.answer(2, headSHA(7601)))
			rig.doneSuite(2000, rig.openedHead, 1, 1, rig.at(-60))
			rig.unsettledRun(1001, 2000, rig.openedHead, rig.at(-60))
			rig.set(unsettled, rig.answer(1001, rig.openedHead))
			rig.deliver(rig.openedHead, "ci/old", testStart, rig.at(-120))
			rig.suitesOf = func([]byte) (int, []byte) { return http.StatusBadGateway, []byte(`{"message":"Server Error"}`) }
			rig.gap(rig.epoch, rig.at(-30), true)
			rig.set(held, githubFailure("ci/old"))
			rig.quietRunGivenUp(3002, rig.at(-10))

			failures, closed := rig.logs.Lines(`"level":"ERROR"`), rig.closedConnections()
			rig.step.needsReads.limits = map[string]time.Duration{}
			for _, read := range row.slow {
				rig.step.needsReads.limits[read] = limit
			}
			release := rig.hold(row.lock)
			published := false
			unlock := sync.OnceFunc(func() {
				rig.holds("while the lock stands", waitsForALock, 0)
				release()
			})
			rig.step.publishRefused = func() error { published = true; unlock(); return nil }
			got := rig.passAt(rig.at(5), pass)
			if !published {
				t.Fatalf("the pass published no stored answer\n%s", rig.logs)
			}
			unlock()
			rig.step.publishRefused = nil

			slices.Sort(got)
			if want := slices.Sorted(slices.Values(row.reads)); !slices.Equal(got, want) || rig.stored() != 0 {
				t.Errorf("the pass read %q and left %d answers stored, want %q and none\n%s", got, rig.stored(), want, rig.logs)
			}
			if after := rig.logs.Lines(`"level":"ERROR"`); after != failures {
				t.Errorf("the pass logged a failure:\n%s", strings.TrimPrefix(after, failures))
			}
			if after := rig.closedConnections(); after != closed {
				t.Errorf("the pool closed %d connections, want none", after-closed)
			}
			lines := rig.logs.Lines("ran out of time")
			if n := len(row.slow); strings.Count(lines, "\n") != n || strings.Count(lines, `"level":"WARN"`) != n {
				t.Errorf("the pass logged %q, want one WARN for each of %q", lines, row.slow)
			}
			for _, read := range row.slow {
				if !strings.Contains(lines, fmt.Sprintf(`"read":%q,"limit_seconds":%g`, read, limit.Seconds())) {
					t.Errorf("the pass logged %q, want the read %s and its limit", lines, read)
				}
			}
			rig.wantGaveUp("after the slow read", row.gaveUp, row.gaveUpLog)
			rig.holds("after the slow read", marked, 0)

			rig.applyWithReceipts()
			left := rig.passAt(rig.at(10), time.Minute)
			slices.Sort(left)
			if want := slices.Sorted(slices.Values(row.left)); !slices.Equal(left, want) {
				t.Errorf("the next pass read %q, want %q\n%s", left, want, rig.logs)
			}
			rig.wantGaveUp("after the next pass", 2, 1)
			rig.holds("after the next pass", marked, 1)
			for _, read := range []string{readOfGapEnds, readOfAllCommits, readOfComparison, readOfGroup, readOfWaits, readOfGapReads, readOfReruns} {
				rig.wantTimeouts(read, slices.Contains(row.slow, read))
			}
		})
	}
}

func (rig *needsRig) wantTimeouts(read string, once bool) {
	rig.t.Helper()
	n := 0
	if once {
		n = 1
	}
	text := string(rig.metrics.Text("envoy_dispatch_ci_repair_needs_read_timeouts_total"))
	if want := fmt.Sprintf("envoy_dispatch_ci_repair_needs_read_timeouts_total{read=%q} %d\n", read, n); !strings.Contains(text, want) {
		rig.t.Errorf("the counter reads\n%s\nwant %s", text, want)
	}
}

// A pass that ends while a read of the needs runs has not met the read's limit: it logs the failure of
// the list and counts nothing. Control: the end of the pass counts as the limit.
func TestAPassThatEndsInAReadOfTheNeedsCountsNoLimit(t *testing.T) {
	t.Parallel()
	rig := newNeedsRig(t)
	release := rig.hold(`alter view ci_repair_needs set (security_invoker = on)`)
	rig.passAt(time.Now(), time.Second)
	release()
	if rig.logs.Lines("dispatch ci repair: read the needs that no commit's change shows") == "" {
		t.Errorf("the pass did not end in the read for all commits:\n%s", rig.logs)
	}
	if lines := rig.logs.Lines("ran out of time"); lines != "" {
		t.Errorf("the pass logged a limit: %s", lines)
	}
	rig.wantTimeouts(readOfAllCommits, false)
}
