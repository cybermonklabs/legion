package cancel_test

//ci:reads .github/merge-group-cancels.cases.json TestMergeGroupCancelCases drives the cancel worker with every shared case of merge-group-cancels.sh and the shared decision (readSharedCases)

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/cancel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/mergegroupcancel"
)

// The worker's own lines, which every row reads.
const (
	decisionLine = "dispatch: merge group cancel decision"
	outcomeLine  = "dispatch: merge group cancel outcome"
	requestLine  = "dispatch: merge group cancel request"
	scopeLine    = "dispatch: merge group cancel token scope"
	waitsLine    = "dispatch: merge group cancel waits"
)

// appKey is the cancel App's one key every rig signs with, generated once per test binary on
// first use: each rig has a fake GitHub of its own, so no row needs a key of its own, and
// rsa.PrivateKey signs safely from many goroutines.
var appKey = sync.OnceValues(func() (*rsa.PrivateKey, error) { return rsa.GenerateKey(rand.Reader, 2048) })

// rig is one row's world: a database of its own, a fake GitHub, the fake clock every worker reads
// and the log every worker writes, one JSON object a line.
type rig struct {
	t      *testing.T
	db     *store.Store
	clock  *clocktest.Fake
	gh     *fakeGitHub
	logs   *logtest.Buffer
	pem    string
	limits *ratelimit.Store
}

func newRig(t *testing.T) *rig {
	t.Helper()
	db := storetest.Open(t)
	key, err := appKey()
	if err != nil {
		t.Fatalf("generate the App key: %v", err)
	}
	clock := clocktest.New(t0)
	return &rig{
		t: t, db: db, clock: clock, gh: startFakeGitHub(t, clock, &key.PublicKey), logs: &logtest.Buffer{},
		pem:    string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})),
		limits: ratelimit.New(db.Pool),
	}
}

// worker is a worker with a memory of its own, as a second process's is: its own cancel client and
// token cache, its own HTTP connections, whose requests the fake attributes to name, on db.
func (r *rig) worker(name string, db cancel.DB) *cancel.Worker {
	r.t.Helper()
	transport := &http.Transport{}
	r.t.Cleanup(transport.CloseIdleConnections)
	client, err := githubapp.NewCancelClient(&auth.AppConfig{ID: testAppID, ClientID: testClientID, PEM: r.pem}, r.gh.server.URL,
		githubapp.WithHTTPClient(&http.Client{Transport: namedTransport{name: name, base: transport}}),
		githubapp.WithLimits(r.limits), githubapp.WithRequestDeadline(githubapptest.RequestDeadlineAtTheGiveUp(r.t)))
	if err != nil {
		r.t.Fatalf("new cancel client: %v", err)
	}
	return &cancel.Worker{
		DB: db, GitHub: client, Entries: []cancel.Entry{{Repo: testRepo, Workflow: testWorkflow}}, Clock: r.clock,
		Log: slog.New(slog.NewJSONHandler(r.logs, nil)).With("worker", name),
	}
}

// namedTransport names its worker on each request it sends.
type namedTransport struct {
	name string
	base http.RoundTripper
}

func (t namedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set(workerHeader, t.name)
	return t.base.RoundTrip(r)
}

// otherPool is a pool of its own on the rig's database, as another process holds: closing it is a
// process that stops making statements.
func (r *rig) otherPool() *pgxpool.Pool {
	r.t.Helper()
	pool, err := pgxpool.NewWithConfig(context.Background(), r.db.Pool.Config().Copy())
	if err != nil {
		r.t.Fatalf("open another pool on the database: %v", err)
	}
	r.t.Cleanup(pool.Close)
	return pool
}

// record records d as the intake does, received at the fake's moment, and answers its event's id.
func (r *rig) record(d cancel.Delivery) int64 {
	r.t.Helper()
	return r.recordAt(d, r.clock.Now())
}

func (r *rig) recordAt(d cancel.Delivery, receivedAt time.Time) int64 {
	r.t.Helper()
	record(r.t, r.db.Pool, d, receivedAt)
	var id int64
	if err := r.db.Pool.QueryRow(r.t.Context(), `select id from merge_group_cancel_events where delivery_key = $1 and workflow = $2`,
		d.Key, d.Workflow).Scan(&id); err != nil {
		r.t.Fatalf("read the event of %s: %v", d.GUID, err)
	}
	return id
}

// startedOf is the checks_requested delivery guid of the group whose run asking is.
func startedOf(guid string, asking *fakeRun) cancel.Delivery {
	return cancel.Delivery{
		Key: "github." + guid, GUID: guid, Repo: testRepo, Workflow: testWorkflow, Action: cancel.ChecksRequested,
		HeadRef: "refs/heads/" + asking.HeadBranch, HeadSHA: asking.HeadSHA, BaseRef: "refs/heads/main", BaseSHA: baseSHA,
		IssuedAt: t0.Add(-time.Second),
	}
}

// destroyedOf is the destroyed delivery guid of the group whose run of is, for reason.
func destroyedOf(guid string, of *fakeRun, reason string) cancel.Delivery {
	return cancel.Delivery{
		Key: "github." + guid, GUID: guid, Repo: testRepo, Workflow: testWorkflow, Action: cancel.Destroyed,
		HeadRef: "refs/heads/" + of.HeadBranch, HeadSHA: of.HeadSHA, BaseRef: "refs/heads/main", BaseSHA: baseSHA,
		Reason: reason, IssuedAt: t0.Add(-time.Second),
	}
}

// drain runs w's passes, moving the clock to each due time a pass answers, until one answers none,
// and answers the moments the passes started.
func (r *rig) drain(w *cancel.Worker) []time.Time {
	r.t.Helper()
	var started []time.Time
	for range 40 {
		started = append(started, r.clock.Now())
		next := w.Pass(r.t.Context())
		if next.IsZero() {
			return started
		}
		if !next.After(r.clock.Now()) {
			r.t.Fatalf("a pass at %s answered %s, no later than itself: %v", r.clock.Now().Sub(t0), next.Sub(t0), r.gh.sent())
		}
		r.clock.Set(next)
	}
	r.t.Fatalf("the passes at %v never ended", started)
	return nil
}

// lines is the worker lines of msg about delivery guid (every delivery for "").
func (r *rig) lines(msg, guid string) []map[string]any {
	r.t.Helper()
	var lines []map[string]any
	for _, line := range logtest.JSONLines(r.t, r.logs.String()) {
		if line["msg"] == msg && (guid == "" || line["delivery_guid"] == guid) {
			lines = append(lines, line)
		}
	}
	return lines
}

// verdicts is each run the decision lines of guid judged, and the verdict of its last line.
func (r *rig) verdicts(guid string) map[int64]string {
	r.t.Helper()
	verdicts := map[int64]string{}
	for _, line := range r.lines(decisionLine, guid) {
		verdicts[int64(line["run_id"].(float64))] = line["verdict"].(string)
	}
	return verdicts
}

// why is the reason guid's last decision line gives run.
func (r *rig) why(guid string, run int64) string {
	r.t.Helper()
	why := ""
	for _, line := range r.lines(decisionLine, guid) {
		if int64(line["run_id"].(float64)) == run {
			why, _ = line["why"].(string)
		}
	}
	return why
}

// outcome is guid's last outcome line.
func (r *rig) outcome(guid string) map[string]any {
	r.t.Helper()
	lines := r.lines(outcomeLine, guid)
	if len(lines) == 0 {
		r.t.Fatalf("no outcome line of %s in the log:\n%s", guid, r.logs.String())
	}
	return lines[len(lines)-1]
}

// requireOutcome fails the row unless event id of guid is decided want, in the table and in its
// outcome line.
func (r *rig) requireOutcome(id int64, guid string, want cancel.Outcome) {
	r.t.Helper()
	if got := decision(r.t, r.db.Pool, id); got != string(want) {
		r.t.Fatalf("event %s is decided %q, want %q; outcome line %v", guid, got, want, r.lines(outcomeLine, guid))
	}
	if _, ok := logtest.LineWhere(r.lines(outcomeLine, guid), func(line map[string]any) bool { return line["outcome"] == string(want) }); !ok {
		r.t.Fatalf("the outcome lines of %s are %v, want one of outcome %q", guid, r.lines(outcomeLine, guid), want)
	}
}

// timeOf is the time a log line's value v writes.
func timeOf(t *testing.T, v any) time.Time {
	t.Helper()
	text, _ := v.(string)
	at, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		t.Fatalf("%v is no time: %v", v, err)
	}
	return at
}

// requirePosts fails the row unless the fake was sent force-cancels of exactly want, in order.
func (r *rig) requirePosts(want ...int64) {
	r.t.Helper()
	if got := r.gh.posts(); !slices.Equal(got, want) {
		r.t.Fatalf("force-cancels of %v, want %v; requests:\n%s", got, want, r.sentText())
	}
}

// requireVerdicts fails the row unless guid's decision lines judged exactly the runs of want, each
// as want says.
func (r *rig) requireVerdicts(guid string, want map[int64]string) {
	r.t.Helper()
	got := r.verdicts(guid)
	if len(got) != len(want) {
		r.t.Fatalf("the decision lines of %s judged %v, want %v", guid, got, want)
	}
	for run, verdict := range want {
		if got[run] != verdict {
			r.t.Fatalf("the decision lines of %s judged %v, want %v", guid, got, want)
		}
	}
}

func (r *rig) sentText() string {
	var text strings.Builder
	for _, req := range r.gh.sent() {
		text.WriteString(req.String() + "\n")
	}
	return text.String()
}

// requireEveryRequestLogged fails the row unless each request the fake was sent has its request
// line, naming the cancel App, the call, the template and the authentication, and unless no line
// of the log holds a token.
func (r *rig) requireEveryRequestLogged() {
	r.t.Helper()
	lines := r.lines(requestLine, "")
	if sent := r.gh.sent(); len(lines) != len(sent) {
		r.t.Errorf("%d request lines for %d requests:\n%s", len(lines), len(sent), r.sentText())
	}
	for _, line := range lines {
		if line["app_id"] != float64(testAppID) || line["call"] == "" || line["template"] == "" || line["auth"] == "unknown" || line["delivery_guid"] == nil {
			r.t.Errorf("a request line names no App, call, template, authentication or delivery: %v", line)
		}
	}
	if strings.Contains(r.logs.String(), "ghs_") {
		r.t.Errorf("the log holds a token:\n%s", r.logs.Lines("ghs_"))
	}
}

// lookups is the asking run's reads: the listings of one branch and head with no status.
func (r *rig) lookups() []request {
	var lookups []request
	for _, req := range r.gh.of("list") {
		if req.Query.Has("head_sha") && !req.Query.Has("status") && req.Query.Get("event") == "merge_group" {
			lookups = append(lookups, req)
		}
	}
	return lookups
}

// moments is the fake moments of reqs, from t0.
func moments(reqs []request) []time.Duration {
	at := make([]time.Duration, len(reqs))
	for i, req := range reqs {
		at[i] = req.At.Sub(t0)
	}
	return at
}

// every is the moments from first to last, step apart.
func every(first, last, step time.Duration) []time.Duration {
	var at []time.Duration
	for d := first; d <= last; d += step {
		at = append(at, d)
	}
	return at
}

// sha is a commit named by n, and branchOf the queue branch of pull request pr's group on parent.
func sha(n int) string { return fmt.Sprintf("%040x", n) }

func branchOf(pr, parent int) string {
	return fmt.Sprintf("gh-readonly-queue/main/pr-%d-%s", pr, sha(parent))
}

// ago is minutes before t0.
func ago(minutes int) time.Time { return t0.Add(-time.Duration(minutes) * time.Minute) }

// groupRun is the in_progress merge_group run id of pull request pr's group on parent at head.
func groupRun(id int64, pr, parent, head int, created time.Time) *fakeRun {
	return &fakeRun{ID: id, HeadBranch: branchOf(pr, parent), HeadSHA: sha(head), Status: "in_progress", CreatedAt: created}
}

// replacement is a queued replacement run id of run of, as dispatch://INFRA-7845 dispatches one: on
// its branch at its head, by github-actions[bot], titled for it.
func replacement(id int64, of *fakeRun, created time.Time) *fakeRun {
	return &fakeRun{
		ID: id, Event: "workflow_dispatch", HeadBranch: of.HeadBranch, HeadSHA: of.HeadSHA, Status: "queued", CreatedAt: created,
		DisplayTitle: fmt.Sprintf("CI replacement: run %d, work test, attempt 1, head %s", of.ID, of.HeadSHA), Actor: "github-actions[bot]",
	}
}

// gone is a ref answer for a branch that is gone at every moment, at names one commit at every
// moment, and until names before until and after from it.
func gone(time.Time) string { return "" }

func until(at time.Time, before, after string) func(time.Time) string {
	return func(now time.Time) string {
		if now.Before(at) {
			return before
		}
		return after
	}
}

// removal is a destroyed row's world: run of a group on pull request 7, unfinished, whose branch is
// gone at every read unless the row says otherwise.
func (r *rig) removal(id int64) *fakeRun {
	a := groupRun(id, 7, 1, int(id), ago(10))
	r.gh.add(a)
	r.gh.change(func(f *fakeGitHub) { f.refs[a.HeadBranch] = gone })
	return a
}

// traceCase is one row of TestMergeGroupCancelCases: its name and its run on a rig of its own.
type traceCase struct {
	name string
	run  func(t *testing.T, r *rig)
}

// traceRows are every row of TestMergeGroupCancelCases: startedRows are the rows of a
// checks_requested event, removalRows of a destroyed one, and lifeRows of the worker's claims,
// calls and reads.
var traceRows = [][]traceCase{startedRows, removalRows, lifeRows}

var startedRows = []traceCase{
	{"asking-ref-and-head", func(t *testing.T, r *rig) {
		a := groupRun(101, 7, 1, 101, ago(10))
		d := groupRun(102, 7, 2, 102, ago(7)) // the asking group's branch at another head
		b := groupRun(103, 7, 2, 103, ago(5))
		r.gh.add(a, d, b)
		id := r.record(startedOf("guid-b", b))
		r.drain(r.worker("a", r.db.Pool))
		lookups := r.lookups()
		if len(lookups) != 1 || lookups[0].Query.Get("branch") != b.HeadBranch || lookups[0].Query.Get("head_sha") != b.HeadSHA {
			t.Fatalf("the asking run was read by %v, want one read of branch %s (refs/heads/ stripped, nothing else) at head %s", lookups, b.HeadBranch, b.HeadSHA)
		}
		r.requirePosts(101, 102)
		r.requireVerdicts("guid-b", map[int64]string{101: "cancel", 102: "cancel", 103: "keep"})
		if why := r.why("guid-b", 103); why != "this is the asking run" {
			t.Fatalf("the asking run is kept because %q, want as the asking run", why)
		}
		r.requireOutcome(id, "guid-b", cancel.OutcomeCancelled)
		if line := r.outcome("guid-b"); line["asking_run_id"] != float64(103) || line["received_at"] == nil || line["head_ref"] != "refs/heads/"+b.HeadBranch {
			t.Fatalf("the outcome line %v names no asking run 103, receipt or head ref", line)
		}
		scopes := r.lines(scopeLine, "guid-b")
		if len(scopes) != 2 || scopes[0]["permissions"] != "actions: read, contents: read" || scopes[1]["permissions"] != "actions: write" ||
			scopes[0]["token_repository"] != testRepo {
			t.Fatalf("token scope lines %v, want the read token's then the write token's, each of %s", scopes, testRepo)
		}
		post, ok := logtest.LineWhere(r.lines(requestLine, "guid-b"), func(line map[string]any) bool { return line["call"] == "force_cancel" })
		if !ok || post["method"] != "POST" || post["template"] != "/repos/{owner}/{repo}/actions/runs/{id}/force-cancel" ||
			post["auth"] != "installation_token" || post["installation"] != float64(testInstallation) || post["answer"] != float64(http.StatusAccepted) ||
			post["rate_resource"] != "core" || post["rate_limit"] != float64(15000) || post["rate_remaining"] == "unknown" || post["rate_reset"] != float64(1796530932) {
			t.Fatalf("the force-cancel's request line is %v, want its template, installation token, answer and GitHub's rate headers", post)
		}
		mint, ok := logtest.LineWhere(r.lines(requestLine, "guid-b"), func(line map[string]any) bool {
			return line["template"] == "/app/installations/{installation}/access_tokens"
		})
		if !ok || mint["auth"] != "app_jwt" || mint["method"] != "POST" {
			t.Fatalf("the token mint's request line is %v, want the App's JWT", mint)
		}
	}},
	{"older-groups-only", func(t *testing.T, r *rig) {
		a := groupRun(201, 7, 1, 201, ago(10))
		done := groupRun(202, 7, 2, 202, ago(9))
		done.Status = "completed"
		queued := groupRun(203, 7, 3, 203, ago(8))
		queued.Status = "queued"
		other := groupRun(204, 8, 1, 204, ago(10))
		b := groupRun(205, 7, 4, 205, ago(5))
		sameSecond := groupRun(206, 7, 5, 206, ago(5).Add(400*time.Millisecond))
		later := groupRun(207, 7, 6, 207, ago(1))
		later.Status = "waiting"
		r.gh.add(a, done, queued, other, b, sameSecond, later)
		id := r.record(startedOf("guid-b", b))
		r.drain(r.worker("a", r.db.Pool))
		r.requirePosts(201, 203)
		r.requireVerdicts("guid-b", map[int64]string{201: "cancel", 203: "cancel", 204: "keep", 205: "keep", 206: "keep", 207: "keep"})
		listed := map[string]bool{}
		for _, req := range r.gh.of("list") {
			if req.Query.Has("status") {
				listed[req.Query.Get("event")+" "+req.Query.Get("status")] = true
			}
		}
		for _, event := range []string{"merge_group", "workflow_dispatch"} {
			for _, status := range []string{"requested", "pending", "waiting", "queued", "in_progress"} {
				if !listed[event+" "+status] {
					t.Fatalf("no listing of %s runs %s: %v", event, status, listed)
				}
			}
		}
		r.requireOutcome(id, "guid-b", cancel.OutcomeCancelled)
	}},
	{"older-group-and-replacement", func(t *testing.T, r *rig) {
		a := groupRun(301, 7, 1, 301, ago(10))
		b := groupRun(303, 7, 2, 303, ago(5))
		r.gh.add(a, replacement(302, a, ago(8)), b)
		id := r.record(startedOf("guid-b", b))
		r.drain(r.worker("a", r.db.Pool))
		r.requirePosts(301, 302)
		r.requireVerdicts("guid-b", map[int64]string{301: "cancel", 302: "cancel", 303: "keep"})
		r.requireOutcome(id, "guid-b", cancel.OutcomeCancelled)
	}},
	{"unrelated-dispatch-kept", func(t *testing.T, r *rig) {
		a := groupRun(401, 7, 1, 401, ago(10))
		unrelated := &fakeRun{
			ID: 402, Event: "workflow_dispatch", HeadBranch: a.HeadBranch, HeadSHA: a.HeadSHA, Status: "in_progress", CreatedAt: ago(8),
			DisplayTitle: "CI replacement: run 1, work changes, attempt 1, head " + a.HeadSHA, Actor: "github-actions[bot]",
		}
		elsewhere := &fakeRun{ID: 403, Event: "workflow_dispatch", HeadBranch: "feature/widgets", HeadSHA: sha(403), Status: "in_progress", CreatedAt: ago(6)}
		b := groupRun(404, 7, 2, 404, ago(5))
		r.gh.add(a, unrelated, elsewhere, b)
		id := r.record(startedOf("guid-b", b))
		r.drain(r.worker("a", r.db.Pool))
		r.requirePosts(401)
		r.requireVerdicts("guid-b", map[int64]string{401: "cancel", 402: "keep", 404: "keep"})
		if reads := r.gh.of("run"); len(reads) != 1 || reads[0].Run != 1 || reads[0].Status != http.StatusNotFound {
			t.Fatalf("run reads %v, want the one read of run 1 the dispatch's title names, answered 404", reads)
		}
		r.requireOutcome(id, "guid-b", cancel.OutcomeCancelled)
	}},
	{"completed-group-live-replacement", func(t *testing.T, r *rig) {
		a := groupRun(501, 7, 1, 501, ago(10))
		a.Status = "completed"
		live := replacement(502, a, ago(8))
		live.Status = "in_progress"
		b := groupRun(503, 7, 2, 503, ago(5))
		r.gh.add(a, live, b)
		id := r.record(startedOf("guid-b", b))
		r.drain(r.worker("a", r.db.Pool))
		if reads := r.gh.of("run"); len(reads) != 1 || reads[0].Run != 501 {
			t.Fatalf("run reads %v, want the one read of the completed group run 501 the replacement names", reads)
		}
		r.requirePosts(502)
		r.requireVerdicts("guid-b", map[int64]string{501: "keep", 502: "cancel", 503: "keep"})
		r.requireOutcome(id, "guid-b", cancel.OutcomeCancelled)
	}},
	{"late-replacement-kept-until-removal", func(t *testing.T, r *rig) {
		a := groupRun(601, 7, 1, 601, ago(10))
		b := groupRun(602, 7, 2, 602, ago(5))
		late := replacement(603, a, ago(4))
		r.gh.add(a, b, late)
		r.gh.change(func(f *fakeGitHub) { f.refs[a.HeadBranch] = gone })
		w := r.worker("a", r.db.Pool)
		started := r.record(startedOf("guid-b", b))
		r.drain(w)
		r.requirePosts(601)
		r.requireVerdicts("guid-b", map[int64]string{601: "cancel", 602: "keep", 603: "keep"})
		r.requireOutcome(started, "guid-b", cancel.OutcomeCancelled)
		r.clock.Set(t0.Add(time.Minute))
		destroyed := r.record(destroyedOf("guid-a-destroyed", a, "dequeued"))
		r.drain(w)
		r.requirePosts(601, 603)
		r.requireVerdicts("guid-a-destroyed", map[int64]string{601: "cancel", 603: "cancel"})
		r.requireOutcome(destroyed, "guid-a-destroyed", cancel.OutcomeCancelled)
	}},
	{"asking-on-third-read", func(t *testing.T, r *rig) {
		a := groupRun(701, 7, 1, 701, ago(10))
		b := groupRun(702, 7, 2, 702, ago(5))
		b.ListedFrom = t0.Add(30 * time.Second)
		r.gh.add(a, b)
		id := r.record(startedOf("guid-b", b))
		passes := r.drain(r.worker("a", r.db.Pool))
		want := every(0, 30*time.Second, 15*time.Second)
		if got := moments(r.lookups()); !slices.Equal(got, want) {
			t.Fatalf("the asking run was read at %v, want at %v", got, want)
		}
		if got := moments(r.gh.of("cancel")); !slices.Equal(got, []time.Duration{30 * time.Second}) || len(passes) != 3 {
			t.Fatalf("force-cancels at %v by passes at %v, want one at 30s by the third pass", got, passes)
		}
		r.requirePosts(701)
		if waits := r.lines(waitsLine, "guid-b"); len(waits) != 2 {
			t.Fatalf("waits lines %v, want two, each naming the next read 15 s on", waits)
		}
		r.requireOutcome(id, "guid-b", cancel.OutcomeCancelled)
	}},
	{"asking-on-last-read", func(t *testing.T, r *rig) {
		a := groupRun(801, 7, 1, 801, ago(10))
		b := groupRun(802, 7, 2, 802, ago(5))
		b.ListedFrom = t0.Add(3 * time.Minute)
		r.gh.add(a, b)
		id := r.record(startedOf("guid-b", b))
		r.drain(r.worker("a", r.db.Pool))
		if got, want := moments(r.lookups()), every(0, 3*time.Minute, 15*time.Second); !slices.Equal(got, want) || len(want) != 13 {
			t.Fatalf("the asking run was read at %v, want the 13 reads %v", got, want)
		}
		r.requirePosts(801)
		if got := moments(r.gh.of("cancel")); !slices.Equal(got, []time.Duration{3 * time.Minute}) {
			t.Fatalf("force-cancels at %v, want one at the last read, 3m0s", got)
		}
		r.requireOutcome(id, "guid-b", cancel.OutcomeCancelled)
	}},
	{"asking-missing-at-bound", func(t *testing.T, r *rig) {
		a := groupRun(901, 7, 1, 901, ago(10))
		b := groupRun(902, 7, 2, 902, ago(5)) // never listed
		r.gh.add(a)
		id := r.record(startedOf("guid-b", b))
		r.drain(r.worker("a", r.db.Pool))
		if got, want := moments(r.lookups()), every(0, 3*time.Minute, 15*time.Second); !slices.Equal(got, want) {
			t.Fatalf("the asking run was read at %v, want at %v", got, want)
		}
		if lists := r.gh.of("list"); len(lists) != 13 {
			t.Fatalf("%d listings, want the 13 reads of the asking run and nothing else", len(lists))
		}
		r.requirePosts()
		r.requireOutcome(id, "guid-b", cancel.OutcomeHandedOff)
		if lines := r.logs.Lines("no merge_group run of the group's branch and head was listed by the three-minute bound"); !strings.Contains(lines, "guid-b") {
			t.Fatalf("no hand-off line of guid-b:\n%s", r.logs.String())
		}
	}},
	{"events-out-of-order", func(t *testing.T, r *rig) {
		a := groupRun(1001, 7, 1, 1001, ago(10))
		b := groupRun(1002, 7, 2, 1002, ago(5))
		c := groupRun(1003, 7, 3, 1003, ago(1))
		r.gh.add(a, b, c)
		w := r.worker("a", r.db.Pool)
		eventC := r.record(startedOf("guid-c", c))
		r.drain(w)
		r.requirePosts(1001, 1002)
		r.requireOutcome(eventC, "guid-c", cancel.OutcomeCancelled)
		r.clock.Advance(time.Second)
		eventA := r.record(startedOf("guid-a", a))
		r.drain(w)
		r.requirePosts(1001, 1002)
		r.requireVerdicts("guid-a", map[int64]string{1001: "keep", 1002: "keep", 1003: "keep"})
		r.requireOutcome(eventA, "guid-a", cancel.OutcomeKept)
		r.clock.Advance(time.Second)
		eventB := r.record(startedOf("guid-b", b))
		r.drain(w)
		r.requirePosts(1001, 1002)
		r.requireVerdicts("guid-b", map[int64]string{1001: "cancel", 1002: "keep", 1003: "keep"})
		r.requireOutcome(eventB, "guid-b", cancel.OutcomeCancelled)
	}},
}

var removalRows = []traceCase{
	{"removed-head-and-replacements", func(t *testing.T, r *rig) {
		a := r.removal(1101)
		done := &fakeRun{ID: 1103, HeadBranch: a.HeadBranch, HeadSHA: a.HeadSHA, Status: "completed", CreatedAt: ago(9)}
		elsewhere := &fakeRun{ID: 1104, HeadBranch: branchOf(9, 2), HeadSHA: a.HeadSHA, Status: "in_progress", CreatedAt: ago(7)}
		r.gh.add(replacement(1102, a, ago(8)), done, elsewhere)
		id := r.record(destroyedOf("guid-a", a, "dequeued"))
		passes := r.drain(r.worker("a", r.db.Pool))
		if want := []time.Time{t0, t0.Add(10 * time.Second)}; !slices.Equal(passes, want) {
			t.Fatalf("passes at %v, want the first snapshot's and the second's, ten seconds apart", passes)
		}
		for _, req := range r.gh.of("list") {
			if req.Query.Get("branch") != a.HeadBranch || req.Query.Get("head_sha") != a.HeadSHA || req.Query.Has("status") {
				t.Fatalf("listing %s, want the destroyed group's branch and head, every status", req)
			}
		}
		if compares := r.gh.of("compare"); len(compares) != 1 || compares[0].Path != repoAPI+"/compare/"+a.HeadSHA+"..."+baseSHA {
			t.Fatalf("compares %v, want one of the destroyed head with the base", compares)
		}
		r.requirePosts(1101, 1102)
		r.requireVerdicts("guid-a", map[int64]string{1101: "cancel", 1102: "cancel", 1103: "keep"})
		r.requireOutcome(id, "guid-a", cancel.OutcomeCancelled)
		line := r.outcome("guid-a")
		for _, snapshot := range []string{"first_snapshot", "second_snapshot"} {
			if read, ok := line[snapshot].(map[string]any); !ok || read["branch"] != "gone" || read["base"] != baseSHA || read["at"] == nil {
				t.Fatalf("the outcome line's %s is %v, want the branch gone, the base and the read's time", snapshot, line[snapshot])
			}
		}
	}},
	{"merged-head-kept", func(t *testing.T, r *rig) {
		a := r.removal(1201)
		r.gh.change(func(f *fakeGitHub) { f.merged[a.HeadSHA] = true })
		id := r.record(destroyedOf("guid-a", a, "dequeued"))
		r.drain(r.worker("a", r.db.Pool))
		r.requirePosts()
		r.requireVerdicts("guid-a", map[int64]string{1201: "keep"})
		if why := r.why("guid-a", 1201); !strings.Contains(why, "base contains this head") {
			t.Fatalf("run 1201 is kept because %q, want because the base contains its head", why)
		}
		r.requireOutcome(id, "guid-a", cancel.OutcomeKept)
	}},
	{"either-snapshot-keeps-head", func(t *testing.T, r *rig) {
		a := r.removal(1301)
		r.gh.change(func(f *fakeGitHub) { f.refs[a.HeadBranch] = until(t0.Add(10*time.Second), sha(1399), a.HeadSHA) })
		id := r.record(destroyedOf("guid-a", a, "invalidated"))
		r.drain(r.worker("a", r.db.Pool))
		r.requirePosts()
		r.requireVerdicts("guid-a", map[int64]string{1301: "keep"})
		if why := r.why("guid-a", 1301); !strings.Contains(why, "a read names the branch at this head") {
			t.Fatalf("run 1301 is kept because %q, want because the second snapshot names its head", why)
		}
		r.requireOutcome(id, "guid-a", cancel.OutcomeKept)
	}},
	{"missing-base-is-unknown", func(t *testing.T, r *rig) {
		a := r.removal(1401)
		b := groupRun(1402, 8, 1, 1402, ago(10))
		r.gh.add(b)
		r.gh.change(func(f *fakeGitHub) {
			f.refs[b.HeadBranch] = gone
			f.refs["main"] = func(now time.Time) string {
				switch {
				case now.Before(t0.Add(10 * time.Second)):
					return baseSHA
				case now.Before(t0.Add(time.Minute)):
					return ""
				}
				return "!500"
			}
		})
		w := r.worker("a", r.db.Pool)
		missing := r.record(destroyedOf("guid-a", a, "dequeued"))
		r.drain(w)
		r.clock.Set(t0.Add(time.Minute))
		failed := r.record(destroyedOf("guid-b", b, "dequeued"))
		r.drain(w)
		r.requirePosts()
		if compares := r.gh.of("compare"); len(compares) != 0 {
			t.Fatalf("compares %v with no base read", compares)
		}
		r.requireOutcome(missing, "guid-a", cancel.OutcomeHandedOff)
		r.requireOutcome(failed, "guid-b", cancel.OutcomeHandedOff)
		if second := r.outcome("guid-a")["second_snapshot"].(map[string]any); second["base"] != "unknown" {
			t.Fatalf("the missing base's snapshot is %v, want its base unknown", second)
		}
		baseReads := 0
		for _, req := range r.gh.of("ref") {
			if strings.HasSuffix(req.Path, "/main") && req.Status == http.StatusInternalServerError {
				baseReads++
			}
		}
		if baseReads != 6 {
			t.Fatalf("%d failed base reads, want three attempts at each of the two snapshots", baseReads)
		}
		for _, guid := range []string{"guid-a", "guid-b"} {
			if verdicts := r.verdicts(guid); len(verdicts) != 1 {
				t.Fatalf("decision lines of %s: %v", guid, verdicts)
			}
			for _, line := range r.lines(decisionLine, guid) {
				if line["unknown"] != true || line["verdict"] != "keep" {
					t.Fatalf("decision line %v, want an unknown keep", line)
				}
			}
		}
	}},
	{"reused-branch-other-head-kept", func(t *testing.T, r *rig) {
		a := r.removal(1501)
		again := &fakeRun{ID: 1502, HeadBranch: a.HeadBranch, HeadSHA: sha(1599), Status: "in_progress", CreatedAt: ago(2)}
		r.gh.add(again)
		id := r.record(destroyedOf("guid-a", a, "dequeued"))
		r.drain(r.worker("a", r.db.Pool))
		r.requirePosts(1501)
		r.requireVerdicts("guid-a", map[int64]string{1501: "cancel"})
		for _, req := range r.gh.of("list") {
			if req.Query.Get("head_sha") != a.HeadSHA {
				t.Fatalf("listing %s, want the destroyed head alone", req)
			}
		}
		r.requireOutcome(id, "guid-a", cancel.OutcomeCancelled)
	}},
	{"reason-merged", func(t *testing.T, r *rig) {
		a := r.removal(1601)
		id := r.record(destroyedOf("guid-a", a, "merged"))
		r.drain(r.worker("a", r.db.Pool))
		if sent := r.gh.sent(); len(sent) != 0 {
			t.Fatalf("reason merged sent %v, want no request", sent)
		}
		r.requireOutcome(id, "guid-a", cancel.OutcomeKept)
		if line := r.outcome("guid-a"); line["reason"] != "merged" {
			t.Fatalf("the outcome line %v names no reason merged", line)
		}
	}},
	{"reason-dequeued", reasonRow("dequeued")},
	{"reason-invalidated", reasonRow("invalidated")},
	{"reason-absent", reasonRow("")},
	{"reason-unknown", reasonRow("unknownword")},
	{"branch-goes-before-60s", func(t *testing.T, r *rig) {
		a := r.removal(2101)
		r.gh.change(func(f *fakeGitHub) { f.refs[a.HeadBranch] = until(t0.Add(35*time.Second), a.HeadSHA, "") })
		id := r.record(destroyedOf("guid-a", a, "dequeued"))
		r.drain(r.worker("a", r.db.Pool))
		var branchReads []request
		for _, req := range r.gh.of("ref") {
			if strings.HasSuffix(req.Path, a.HeadBranch) {
				branchReads = append(branchReads, req)
			}
		}
		if got, want := moments(branchReads), append(every(0, 35*time.Second, 5*time.Second), 45*time.Second); !slices.Equal(got, want) {
			t.Fatalf("the branch was read at %v, want at %v", got, want)
		}
		if lists := r.gh.of("list"); len(lists) == 0 || lists[0].At.Before(t0.Add(45*time.Second)) {
			t.Fatalf("listings %v, want none before the second snapshot at 45s", lists)
		}
		r.requirePosts(2101)
		r.requireOutcome(id, "guid-a", cancel.OutcomeCancelled)
	}},
	{"branch-stays-through-60s", func(t *testing.T, r *rig) {
		a := r.removal(2201)
		r.gh.change(func(f *fakeGitHub) { f.refs[a.HeadBranch] = func(time.Time) string { return a.HeadSHA } })
		id := r.record(destroyedOf("guid-a", a, "dequeued"))
		r.drain(r.worker("a", r.db.Pool))
		var branchReads []request
		for _, req := range r.gh.of("ref") {
			if strings.HasSuffix(req.Path, a.HeadBranch) {
				branchReads = append(branchReads, req)
			}
		}
		if got, want := moments(branchReads), every(0, time.Minute, 5*time.Second); !slices.Equal(got, want) {
			t.Fatalf("the branch was read at %v, want at %v", got, want)
		}
		if lists := r.gh.of("list"); len(lists) != 0 {
			t.Fatalf("listings %v while the branch named the destroyed head", lists)
		}
		r.requirePosts()
		r.requireOutcome(id, "guid-a", cancel.OutcomeKept)
		if last := r.outcome("guid-a")["last_read"].(map[string]any); last["branch"] != a.HeadSHA {
			t.Fatalf("the outcome line's last read is %v, want the branch at the destroyed head", last)
		}
	}},
	{"snapshots-ten-seconds-apart", func(t *testing.T, r *rig) {
		a := r.removal(2301)
		r.gh.change(func(f *fakeGitHub) { f.refs[a.HeadBranch] = until(t0.Add(10*time.Second), a.HeadSHA, "") })
		id := r.record(destroyedOf("guid-a", a, "dequeued"))
		passes := r.drain(r.worker("a", r.db.Pool))
		if want := []time.Time{t0, t0.Add(5 * time.Second), t0.Add(10 * time.Second), t0.Add(20 * time.Second)}; !slices.Equal(passes, want) {
			t.Fatalf("passes at %v, want %v", passes, want)
		}
		var first, second time.Time
		if err := r.db.Pool.QueryRow(t.Context(), `select first_snapshot_at, second_snapshot_at from merge_group_cancel_events where id = $1`, id).Scan(&first, &second); err != nil {
			t.Fatal(err)
		}
		if !first.Equal(t0.Add(10*time.Second)) || !second.Equal(t0.Add(20*time.Second)) {
			t.Fatalf("snapshots persisted at %s and %s, want 10s and 20s", first.Sub(t0), second.Sub(t0))
		}
		r.requirePosts(2301)
		r.requireOutcome(id, "guid-a", cancel.OutcomeCancelled)
	}},
	{"gone-then-back", func(t *testing.T, r *rig) {
		a := r.removal(2401)
		r.gh.change(func(f *fakeGitHub) { f.refs[a.HeadBranch] = until(t0.Add(10*time.Second), "", a.HeadSHA) })
		id := r.record(destroyedOf("guid-a", a, "dequeued"))
		r.drain(r.worker("a", r.db.Pool))
		r.requirePosts()
		r.requireVerdicts("guid-a", map[int64]string{2401: "keep"})
		r.requireOutcome(id, "guid-a", cancel.OutcomeKept)
		line := r.outcome("guid-a")
		if line["first_snapshot"].(map[string]any)["branch"] != "gone" || line["second_snapshot"].(map[string]any)["branch"] != a.HeadSHA {
			t.Fatalf("the outcome line %v, want the first snapshot gone and the second at the head", line)
		}
	}},
	{"head-then-gone", func(t *testing.T, r *rig) {
		a := r.removal(2501)
		r.gh.change(func(f *fakeGitHub) { f.refs[a.HeadBranch] = until(t0.Add(5*time.Second), a.HeadSHA, "") })
		id := r.record(destroyedOf("guid-a", a, "dequeued"))
		r.drain(r.worker("a", r.db.Pool))
		for _, req := range r.gh.sent() {
			if (req.Kind == "list" || req.Kind == "cancel") && req.At.Before(t0.Add(15*time.Second)) {
				t.Fatalf("%s before the second snapshot, ten seconds after the first that no longer named the head", req)
			}
		}
		r.requirePosts(2501)
		r.requireOutcome(id, "guid-a", cancel.OutcomeCancelled)
		if line := r.outcome("guid-a"); !timeOf(t, line["first_snapshot"].(map[string]any)["at"]).Equal(t0.Add(5 * time.Second)) {
			t.Fatalf("the outcome line %v, want the first snapshot at 5s", line)
		}
	}},
}

// reasonRow is the row of a destroyed event of reason: judged by the keep rules, it cancels the
// group's unfinished run whose head the base does not contain and no snapshot names.
func reasonRow(reason string) func(t *testing.T, r *rig) {
	return func(t *testing.T, r *rig) {
		a := r.removal(1701)
		id := r.record(destroyedOf("guid-a", a, reason))
		r.drain(r.worker("a", r.db.Pool))
		r.requirePosts(1701)
		r.requireVerdicts("guid-a", map[int64]string{1701: "cancel"})
		r.requireOutcome(id, "guid-a", cancel.OutcomeCancelled)
		want := reason
		if want == "" {
			want = "absent"
		}
		if line := r.outcome("guid-a"); line["reason"] != want {
			t.Fatalf("the outcome line %v names reason %v, want %q", line, line["reason"], want)
		}
	}
}

// olderAndAsking adds pull request 7's older group run older and its asking group run asking.
func (r *rig) olderAndAsking(older, asking int64) (*fakeRun, *fakeRun) {
	a, b := groupRun(older, 7, 1, int(older), ago(10)), groupRun(asking, 7, 2, int(asking), ago(5))
	r.gh.add(a, b)
	return a, b
}

var lifeRows = []traceCase{
	{"all-pages-read", func(t *testing.T, r *rig) {
		for i := range 23 {
			run := groupRun(int64(2000+i), 100+i, 1, 2000+i, t0.Add(-30*time.Minute+time.Duration(i)*time.Minute))
			run.Status = "queued"
			r.gh.add(run)
		}
		a := groupRun(2100, 7, 1, 2100, ago(40))
		a.Status = "queued"
		b := groupRun(2101, 7, 2, 2101, ago(5))
		second, asking := groupRun(2102, 8, 1, 2102, ago(50)), groupRun(2103, 8, 2, 2103, ago(4))
		r.gh.add(a, b, second, asking)
		r.gh.change(func(f *fakeGitHub) {
			f.fault = func(req request, attempt int) int {
				switch {
				case req.Kind != "list":
				case req.At.Before(t0.Add(time.Minute)) && req.Query.Get("status") == "queued" && req.Query.Get("page") == "2" && attempt == 1:
					return http.StatusInternalServerError
				case !req.At.Before(t0.Add(time.Minute)) && req.Query.Get("status") == "in_progress" && req.Query.Get("event") == "merge_group":
					return http.StatusBadGateway
				}
				return 0
			}
		})
		w := r.worker("a", r.db.Pool)
		id := r.record(startedOf("guid-b", b))
		r.drain(w)
		var pages []string
		for _, req := range r.gh.of("list") {
			if req.Query.Get("status") == "queued" && req.Query.Get("event") == "merge_group" {
				pages = append(pages, req.Query.Get("page"))
			}
		}
		if !slices.Equal(pages, []string{"1", "2", "2", "3"}) {
			t.Fatalf("pages of the queued listing %v, want 1, 2 (refused once), 2 again and 3", pages)
		}
		r.requirePosts(2100)
		r.requireOutcome(id, "guid-b", cancel.OutcomeCancelled)
		r.clock.Set(t0.Add(time.Minute))
		failed := r.record(startedOf("guid-d", asking))
		r.drain(w)
		r.requirePosts(2100)
		r.requireOutcome(failed, "guid-d", cancel.OutcomeHandedOff)
		if verdicts := r.verdicts("guid-d"); len(verdicts) != 0 {
			t.Fatalf("decision lines %v of a listing that failed", verdicts)
		}
		if lines := r.logs.Lines("could not be decided on complete reads"); !strings.Contains(lines, "guid-d") {
			t.Fatalf("no hand-off line of guid-d:\n%s", r.logs.String())
		}
	}},
	{"thousand-results-split", func(t *testing.T, r *rig) {
		for i := range 1003 {
			run := groupRun(int64(100000+i), 1000+i, 1, 100000+i, t0.Add(-100*time.Minute+time.Duration(i)*5*time.Second))
			run.Status = "queued"
			r.gh.add(run)
		}
		a := groupRun(99999, 7, 1, 99999, ago(110))
		a.Status = "queued"
		b := groupRun(200000, 7, 2, 200000, ago(5))
		r.gh.add(a, b)
		id := r.record(startedOf("guid-b", b))
		r.drain(r.worker("a", r.db.Pool))
		r.requirePosts(99999)
		r.requireOutcome(id, "guid-b", cancel.OutcomeCancelled)
		verdicts := r.verdicts("guid-b")
		for i := range 1003 {
			if verdicts[int64(100000+i)] != "keep" {
				t.Fatalf("run %d of the 1,004 queued runs was not judged: %d judged", 100000+i, len(verdicts))
			}
		}
		windows := map[string]bool{}
		for _, req := range r.gh.of("list") {
			if req.Query.Get("status") == "queued" && req.Query.Get("event") == "merge_group" {
				windows[req.Query.Get("created")] = true
				if page := req.Query.Get("page"); len(page) > 2 && page != "100" {
					t.Fatalf("listing %s asks past GitHub's thousandth result", req)
				}
			}
		}
		if len(windows) < 3 {
			t.Fatalf("the queued listing read %d creation windows, want its window split until GitHub serves each whole", len(windows))
		}
	}},
	{"oversized-page-fails", func(t *testing.T, r *rig) {
		_, b := r.olderAndAsking(2801, 2802)
		r.gh.change(func(f *fakeGitHub) {
			f.fault = func(req request, _ int) int {
				if req.Kind == "list" && req.Query.Get("status") == "in_progress" && req.Query.Get("event") == "merge_group" {
					return oversized
				}
				return 0
			}
		})
		id := r.record(startedOf("guid-b", b))
		r.drain(r.worker("a", r.db.Pool))
		r.requirePosts()
		r.requireOutcome(id, "guid-b", cancel.OutcomeHandedOff)
		oversizedReads := 0
		for _, req := range r.gh.of("list") {
			if req.Query.Get("status") == "in_progress" && req.Query.Get("event") == "merge_group" {
				oversizedReads++
			}
		}
		if oversizedReads != 1 {
			t.Fatalf("the oversized page was asked %d times, want once: its size is the same at every attempt", oversizedReads)
		}
		if why, _ := r.outcome("guid-b")["why"].(string); !strings.Contains(why, "exceeds the 1048576-byte limit") {
			t.Fatalf("the outcome line says %q, want the page past the response limit", why)
		}
	}},
	{"already-completed-409", func(t *testing.T, r *rig) {
		a, b := r.olderAndAsking(2901, 2902)
		r.gh.change(func(f *fakeGitHub) { f.cancels[a.ID] = []int{http.StatusConflict} })
		w := r.worker("a", r.db.Pool)
		id := r.record(startedOf("guid-b", b))
		r.drain(w)
		r.requirePosts(2901)
		r.requireOutcome(id, "guid-b", cancel.OutcomeCancelled)
		if rows := calls(t, r.db.Pool, a.ID); len(rows) != 1 || rows[0].State != cancel.CallAnswered || rows[0].Status != http.StatusConflict {
			t.Fatalf("the call of run %d is %+v, want answered 409", a.ID, rows)
		}
		if errors := r.logs.Lines(`"level":"ERROR"`) + r.logs.Lines(`"level":"WARN"`); errors != "" {
			t.Fatalf("a 409 logged an error or a warning:\n%s", errors)
		}
		r.clock.Advance(time.Minute)
		sent := len(r.gh.sent())
		if recorded := record(t, r.db.Pool, startedOf("guid-b", b), r.clock.Now()); recorded != cancel.EventUnchanged {
			t.Fatalf("a repeated delivery was %s, want unchanged", recorded)
		}
		r.drain(w)
		if len(r.gh.sent()) != sent {
			t.Fatalf("a repeated delivery after a recorded 409 sent %v", r.gh.sent()[sent:])
		}
	}},
	{"repeat-retries-failed-only", func(t *testing.T, r *rig) {
		a := groupRun(3001, 7, 1, 3001, ago(10))
		queued := groupRun(3002, 7, 3, 3002, ago(8))
		queued.Status = "queued"
		b := groupRun(3003, 7, 2, 3003, ago(5))
		r.gh.add(a, queued, b)
		r.gh.change(func(f *fakeGitHub) { f.cancels[queued.ID] = []int{http.StatusInternalServerError, http.StatusAccepted} })
		w := r.worker("a", r.db.Pool)
		id := r.record(startedOf("guid-b", b))
		r.drain(w)
		r.requirePosts(3001, 3002)
		r.requireOutcome(id, "guid-b", cancel.OutcomeFailed)
		r.clock.Set(t0.Add(30 * time.Second))
		if recorded := record(t, r.db.Pool, startedOf("guid-b", b), r.clock.Now()); recorded != cancel.EventReopened {
			t.Fatalf("a repeated delivery of a failed event was %s, want reopened", recorded)
		}
		r.drain(w)
		r.requirePosts(3001, 3002, 3002)
		reread := 0
		for _, req := range r.gh.of("list") {
			if !req.At.Before(t0.Add(30 * time.Second)) {
				reread++
			}
		}
		if reread == 0 {
			t.Fatal("the repeated delivery tried the failed run again with no read of the runs as they stand")
		}
		r.requireOutcome(id, "guid-b", cancel.OutcomeCancelled)
	}},
	{"two-live-workers-one-event", func(t *testing.T, r *rig) {
		// The started event of pull request 7's group, beside a group of it queued after the
		// asking group, then the destroyed event of pull request 9's, whose first and second
		// snapshots are a pass each.
		started := func(r *rig) int64 {
			_, b := r.olderAndAsking(3101, 3102)
			r.gh.add(groupRun(3105, 7, 3, 3105, ago(1)))
			return r.record(startedOf("guid-b", b))
		}
		destroyed := func(r *rig) int64 {
			removed := groupRun(3103, 9, 1, 3103, ago(10))
			r.gh.add(removed, replacement(3104, removed, ago(8)))
			r.gh.change(func(f *fakeGitHub) { f.refs[removed.HeadBranch] = gone })
			r.clock.Set(t0.Add(time.Minute))
			return r.record(destroyedOf("guid-removed", removed, "dequeued"))
		}
		alone := newRig(t)
		solo := alone.worker("alone", alone.db.Pool)
		started(alone)
		alone.drain(solo)
		startedAlone := alone.gh.sent()
		destroyed(alone)
		alone.drain(solo)
		alone.requirePosts(3101, 3103, 3104)
		alone.requireEveryRequestLogged()

		one, two := r.worker("one", r.db.Pool), r.worker("two", r.otherPool())
		startedID := started(r)
		atOnceUntilDecided(t, r, one, two)
		r.requirePosts(3101)
		r.requireVerdicts("guid-b", map[int64]string{3101: "cancel", 3102: "keep", 3105: "keep"})
		if why := r.why("guid-b", 3105); why != "the run was not created strictly before the asking run, at whole-second precision" {
			t.Fatalf("run 3105, created after the asking run, is kept because %q, want for its creation after the asking run", why)
		}
		if got, want := kinds(r.gh.sent()), kinds(startedAlone); !maps.Equal(got, want) {
			t.Fatalf("two workers sent %v for the started event, want no more than one worker alone: %v", got, want)
		}
		destroyedID := destroyed(r)
		atOnceUntilDecided(t, r, one, two)
		sent := len(r.gh.sent())
		one.Pass(t.Context())
		two.Pass(t.Context())
		if len(r.gh.sent()) != sent {
			t.Fatalf("decided events sent %v", r.gh.sent()[sent:])
		}
		r.requirePosts(3101, 3103, 3104)
		// The runs' listings and reads, the ref and base reads, the compare and the force-cancels
		// are one worker's, whichever worker took each pass; the destroyed event's second pass may
		// fall to the worker that holds no token yet, which mints its own once.
		work := func(reqs []request) map[string]int {
			return kinds(slices.DeleteFunc(reqs, func(req request) bool { return req.Auth == "jwt" }))
		}
		if got, want := work(r.gh.sent()), work(alone.gh.sent()); !maps.Equal(got, want) {
			t.Fatalf("two workers sent %v, want no more than one worker alone: %v", got, want)
		}
		minted := map[string]int{}
		for _, req := range r.gh.of("mint") {
			minted[req.Worker]++
		}
		for worker, mints := range minted {
			if mints > 2 {
				t.Fatalf("worker %s minted %d tokens, want its read and its write token once each", worker, mints)
			}
		}
		r.requireOutcome(startedID, "guid-b", cancel.OutcomeCancelled)
		r.requireOutcome(destroyedID, "guid-removed", cancel.OutcomeCancelled)
	}},
	{"healthy-owner-keeps-its-event", func(t *testing.T, r *rig) {
		// Worker one's checks_requested event waits for the asking run, listed from 30 s, across
		// two deferred passes. Worker two, alive beside it, passes first at each due time and
		// claims and sends nothing, and worker one takes its event back at each due time under the
		// token of its first claim, no takeover.
		a, b := r.olderAndAsking(3301, 3302)
		b.ListedFrom = t0.Add(30 * time.Second)
		id := r.record(startedOf("guid-b", b))
		one, two := r.worker("one", r.db.Pool), r.worker("two", r.otherPool())
		if next := one.Pass(t.Context()); !next.Equal(t0.Add(15 * time.Second)) {
			t.Fatalf("worker one's first pass answered %s, want its next read at 15s", next.Sub(t0))
		}
		token := ""
		for _, moment := range []time.Duration{15 * time.Second, 30 * time.Second} {
			r.clock.Set(t0.Add(moment))
			events := due(t, r.db.Pool, r.clock.Now())
			if len(events) != 1 || events[0].ID != id || events[0].Owner == "" || events[0].WaitingWorker == "" ||
				!events[0].ClaimExpiresAt.Equal(r.clock.Now().Add(time.Minute)) || !events[0].RequestDeadline.Equal(r.clock.Now().Add(time.Minute)) {
				t.Fatalf("at %s the due events are %+v, want guid-b's waiting for worker one, held until a minute past its due time", moment, events)
			}
			if token == "" {
				token = events[0].Owner
			} else if events[0].Owner != token {
				t.Fatalf("at %s the event is held under %s, want worker one's first token %s", moment, events[0].Owner, token)
			}
			if next := two.Pass(t.Context()); !next.Equal(events[0].ClaimExpiresAt) {
				t.Fatalf("worker two's pass at %s answered %s, want worker one's hold's end, %s", moment, next.Sub(t0), events[0].ClaimExpiresAt.Sub(t0))
			}
			if after := due(t, r.db.Pool, r.clock.Now()); !reflect.DeepEqual(after, events) {
				t.Fatalf("worker two's pass at %s left the events %+v, want them as worker one left them: %+v", moment, after, events)
			}
			one.Pass(t.Context())
		}
		for _, req := range r.gh.sent() {
			if req.Worker == "two" {
				t.Fatalf("worker two sent %s while worker one held the event", req)
			}
		}
		if got := moments(r.lookups()); !slices.Equal(got, every(0, 30*time.Second, 15*time.Second)) {
			t.Fatalf("the asking run was read at %v, want at 0s, 15s and 30s", got)
		}
		r.requirePosts(a.ID)
		r.requireOutcome(id, "guid-b", cancel.OutcomeCancelled)
		if line := r.outcome("guid-b"); line["worker"] != "one" {
			t.Fatalf("the outcome line is %v, want worker one's", line)
		}
		if lines := r.logs.Lines("took the event over"); lines != "" {
			t.Fatalf("a takeover of a healthy owner's event:\n%s", lines)
		}
	}},
	{"stalled-owner-taken-over-after-its-hold", func(t *testing.T, r *rig) {
		// Worker one takes the destroyed group's first snapshot, leaves the event waiting for the
		// second at 10 s, and never passes again, as a process stopped with no release does.
		// Worker two claims nothing before worker one's hold, a minute past that due time, has
		// passed, then takes the event over and resumes from the persisted snapshot.
		a := r.removal(3501)
		id := r.record(destroyedOf("guid-a", a, "dequeued"))
		one, two := r.worker("one", r.db.Pool), r.worker("two", r.otherPool())
		if next := one.Pass(t.Context()); !next.Equal(t0.Add(10 * time.Second)) {
			t.Fatalf("worker one's first pass answered %s, want the second snapshot at 10s", next.Sub(t0))
		}
		hold := t0.Add(70 * time.Second)
		for _, moment := range []time.Duration{10 * time.Second, 69 * time.Second} {
			r.clock.Set(t0.Add(moment))
			if next := two.Pass(t.Context()); !next.Equal(hold) {
				t.Fatalf("worker two's pass at %s answered %s, want worker one's hold's end, 1m10s", moment, next.Sub(t0))
			}
		}
		for _, req := range r.gh.sent() {
			if req.Worker == "two" {
				t.Fatalf("worker two sent %s before worker one's hold passed", req)
			}
		}
		r.clock.Set(hold)
		r.drain(two)
		if lines := r.logs.Lines("took the event over"); !strings.Contains(lines, `"worker":"two"`) {
			t.Fatalf("no line of worker two taking the event over:\n%s", r.logs.String())
		}
		var refs []request
		for _, req := range r.gh.of("ref") {
			if req.Worker == "two" {
				refs = append(refs, req)
			}
		}
		if len(refs) != 2 || !refs[0].At.Equal(hold) {
			t.Fatalf("worker two read the refs %v, want the second snapshot's branch and base alone, at 1m10s", refs)
		}
		r.requirePosts(a.ID)
		if post := r.gh.of("cancel")[0]; post.Worker != "two" {
			t.Fatalf("the force-cancel is %s, want worker two's", post)
		}
		r.requireOutcome(id, "guid-a", cancel.OutcomeCancelled)
		if line := r.outcome("guid-a"); line["worker"] != "two" || !timeOf(t, line["first_snapshot"].(map[string]any)["at"]).Equal(t0) {
			t.Fatalf("the outcome line is %v, want worker two's, with worker one's first snapshot at 0s", line)
		}
	}},
	{"stopping-worker-releases-its-waiting-event", func(t *testing.T, r *rig) {
		// Worker one runs, takes the destroyed group's first snapshot and leaves the event waiting
		// for the second at 10 s; its process stops before then, and the worker releases the event
		// as it stops, so worker two takes it at its due time rather than once worker one's hold
		// has passed.
		a := r.removal(3502)
		id := r.record(destroyedOf("guid-a", a, "dequeued"))
		one := r.worker("one", r.db.Pool)
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		done := make(chan struct{})
		go func() {
			defer close(done)
			one.Run(ctx)
		}()
		second := t0.Add(10 * time.Second)
		testwait.Eventually(t, "worker one's event waiting for its second snapshot", func() bool {
			events := due(t, r.db.Pool, second)
			return len(events) == 1 && events[0].WaitingWorker != ""
		})
		stop()
		testwait.Receive(t, "worker one's Run, whose process stopped", done)
		released := due(t, r.db.Pool, second)
		if len(released) != 1 || released[0].Owner != "" || released[0].WaitingWorker != "" || !released[0].NextDueAt.Equal(second) || released[0].First == nil {
			t.Fatalf("after worker one stopped the events are %+v, want guid-a held by no pass, due at 10s with its first snapshot", released)
		}
		if lines := r.logs.Lines("the events this worker left waiting are released"); !strings.Contains(lines, `"worker":"one"`) {
			t.Fatalf("no line of worker one releasing the events it left waiting:\n%s", r.logs.String())
		}
		two := r.worker("two", r.otherPool())
		if next := two.Pass(t.Context()); !next.Equal(second) {
			t.Fatalf("worker two's pass answered %s, want the released event's due time, 10s", next.Sub(t0))
		}
		r.clock.Set(second)
		r.drain(two)
		if lines := r.logs.Lines("took the event over"); lines != "" {
			t.Fatalf("a takeover of a released event:\n%s", lines)
		}
		r.requirePosts(a.ID)
		if post := r.gh.of("cancel")[0]; post.Worker != "two" {
			t.Fatalf("the force-cancel is %s, want worker two's", post)
		}
		r.requireOutcome(id, "guid-a", cancel.OutcomeCancelled)
		if line := r.outcome("guid-a"); line["worker"] != "two" || !timeOf(t, line["first_snapshot"].(map[string]any)["at"]).Equal(t0) {
			t.Fatalf("the outcome line is %v, want worker two's, with worker one's first snapshot at 0s", line)
		}
	}},
	{"restart-keeps-recorded-202", restartRow(http.StatusAccepted)},
	{"restart-keeps-recorded-409", restartRow(http.StatusConflict)},
	{"unknown-attempt-now-completed", unknownRow(true)},
	{"unknown-attempt-still-unfinished", unknownRow(false)},
	{"lost-lease-stops-owner", func(t *testing.T, r *rig) {
		a, b := r.olderAndAsking(3601, 3602)
		lapsed := r.worker("lapsed", r.db.Pool)
		lapsed.SetClaimTiming(time.Minute, time.Hour)
		held := make(chan struct{}, 1)
		r.gh.change(func(f *fakeGitHub) {
			f.hold = func(req request) bool {
				if req.Worker != "lapsed" || req.Kind != "list" {
					return false
				}
				select {
				case held <- struct{}{}:
				default:
				}
				return true
			}
		})
		id := r.record(startedOf("guid-b", b))
		done := make(chan time.Time, 1)
		go func() { done <- lapsed.Pass(context.WithoutCancel(t.Context())) }()
		testwait.Receive(t, "the lapsed worker's held listing", held)
		next := r.worker("next", r.db.Pool)
		if due := next.Pass(t.Context()); !due.Equal(t0.Add(time.Minute)) {
			t.Fatalf("beside a live claim the next worker answered %s, want the claim's expiry and request deadline, 1m0s", due.Sub(t0))
		}
		before := len(r.gh.sent())
		for _, req := range r.gh.sent() {
			if req.Worker == "next" {
				t.Fatalf("the next worker sent %s while the claim lasted", req)
			}
		}
		r.clock.Set(t0.Add(61 * time.Second))
		r.drain(next)
		testwait.Receive(t, "the lapsed worker's pass", done)
		var lapsedSent []request
		for i, req := range r.gh.sent() {
			if req.Worker == "lapsed" {
				lapsedSent = append(lapsedSent, req)
				if i >= before {
					t.Fatalf("the lapsed worker sent %s after its claim's request deadline", req)
				}
			}
		}
		if lists := slices.DeleteFunc(lapsedSent, func(req request) bool { return req.Kind != "list" }); len(lists) != 1 {
			t.Fatalf("the lapsed worker listed %v, want the one listing its expired claim ended", lists)
		}
		// The listing the claim's request deadline cut has no answer, so its line names its answer
		// and every rate header unknown.
		cut, ok := logtest.LineWhere(r.lines(requestLine, "guid-b"), func(line map[string]any) bool {
			return line["worker"] == "lapsed" && line["call"] == "asking_lookup"
		})
		if !ok || cut["answer"] != "unknown" || cut["rate_remaining"] != "unknown" || cut["rate_limit"] != "unknown" ||
			cut["rate_resource"] != "unknown" || cut["installation"] != float64(testInstallation) {
			t.Fatalf("the cut listing's request line is %v, want its installation and an unknown answer and rate headers", cut)
		}
		r.requirePosts(a.ID)
		for _, req := range r.gh.of("cancel") {
			if req.Worker != "next" {
				t.Fatalf("%s, want the force-cancel from the worker that took the event", req)
			}
		}
		r.requireOutcome(id, "guid-b", cancel.OutcomeCancelled)
		if _, ok := logtest.LineWhere(r.lines(outcomeLine, "guid-b"), func(line map[string]any) bool {
			return line["outcome"] == "stopped" && line["worker"] == "lapsed"
		}); !ok {
			t.Fatalf("outcome lines %v, want the lapsed worker's stop", r.lines(outcomeLine, "guid-b"))
		}
	}},
	{"shutdown-releases-event", func(t *testing.T, r *rig) {
		// Worker one takes the destroyed group's first snapshot in a pass of its own; its next pass
		// takes the second, and its process stops while the fake holds the runs' listing.
		a := r.removal(3901)
		id := r.record(destroyedOf("guid-a", a, "dequeued"))
		one := r.worker("one", r.db.Pool)
		if next := one.Pass(t.Context()); !next.Equal(t0.Add(10 * time.Second)) {
			t.Fatalf("the first snapshot's pass answered %s, want the second snapshot due at 10s", next.Sub(t0))
		}
		r.clock.Set(t0.Add(12 * time.Second))
		r.stopMidRequest(one, "one", func(req request) bool { return req.Kind == "list" })
		released := r.requireReleased(id, "guid-a")
		if released.First == nil || released.Second == nil || !released.Second.At.Equal(t0.Add(12*time.Second)) {
			t.Fatalf("the released event holds snapshots %+v and %+v, want both, the second taken at 12s by the stopped pass", released.First, released.Second)
		}
		two := r.worker("two", r.otherPool())
		r.drain(two)
		for _, req := range r.gh.sent() {
			if req.Worker == "two" && req.Kind == "ref" {
				t.Fatalf("worker two sent %s, want it to resume from the snapshots the stopped pass persisted", req)
			}
		}
		r.requirePosts(a.ID)
		if post := r.gh.of("cancel")[0]; post.Worker != "two" || post.Status != http.StatusAccepted {
			t.Fatalf("the force-cancel is %s, want worker two's, answered 202", post)
		}
		r.requireOutcome(id, "guid-a", cancel.OutcomeCancelled)
		if line := r.outcome("guid-a"); line["worker"] != "two" {
			t.Fatalf("the outcome line is %v, want worker two's", line)
		}
	}},
	{"shutdown-mid-force-cancel", func(t *testing.T, r *rig) {
		// Worker one force-cancels the first of the two older groups' runs, and its process stops
		// while the fake holds the POST of the second, so no answer to it is read.
		a := groupRun(4001, 7, 1, 4001, ago(10))
		c := groupRun(4002, 7, 3, 4002, ago(8))
		b := groupRun(4003, 7, 2, 4003, ago(5))
		r.gh.add(a, c, b)
		id := r.record(startedOf("guid-b", b))
		r.clock.Set(t0.Add(5 * time.Second))
		r.stopMidRequest(r.worker("one", r.db.Pool), "one", func(req request) bool { return req.Kind == "cancel" && req.Run == c.ID })
		r.requireReleased(id, "guid-b")
		r.requirePosts(a.ID, c.ID)
		if rows := calls(t, r.db.Pool, a.ID, c.ID); len(rows) != 2 || !rows[0].Accepted() || rows[1].State != cancel.CallUnknown {
			t.Fatalf("the stopped pass's calls are %+v, want run %d answered 202 and run %d, whose POST the stop cut, unknown", rows, a.ID, c.ID)
		}
		two := r.worker("two", r.otherPool())
		r.drain(two)
		r.requirePosts(a.ID, c.ID, c.ID)
		if again := r.gh.of("cancel")[2]; again.Worker != "two" || again.Status != http.StatusAccepted {
			t.Fatalf("the repeat of run %d is %s, want worker two's, answered 202", c.ID, again)
		}
		if reads := r.runReads("two"); !slices.Equal(reads, []int64{c.ID}) {
			t.Fatalf("worker two read runs %v, want run %d once, before it asked again", reads, c.ID)
		}
		if lines := r.logs.Lines("result is unknown and the run is unfinished"); !strings.Contains(lines, `"worker":"two"`) {
			t.Fatalf("no line of worker two naming run %d's earlier result unknown:\n%s", c.ID, r.logs.String())
		}
		if lines := r.logs.Lines("recorded as accepted already"); !strings.Contains(lines, `"worker":"two"`) || !strings.Contains(lines, fmt.Sprint(a.ID)) {
			t.Fatalf("no line of worker two skipping run %d, recorded accepted:\n%s", a.ID, r.logs.String())
		}
		r.requireOutcome(id, "guid-b", cancel.OutcomeCancelled)
	}},
	{"takeover-mark-failure-lapses", func(t *testing.T, r *rig) {
		// A worker stops after GitHub took its force-cancel of run a and before Postgres recorded
		// the answer, as the unknown-attempt rows' worker does; the worker that takes the event
		// over cannot mark that row unknown, so it leaves its own claim to lapse.
		a, b := r.olderAndAsking(4101, 4102)
		crashing := r.otherPool()
		var crashed sync.Once
		r.gh.change(func(f *fakeGitHub) { f.onCancel = func(int64) { crashed.Do(crashing.Close) } })
		id := r.record(startedOf("guid-b", b))
		r.worker("stopped", crashing).Pass(t.Context())
		r.requirePosts(a.ID)
		stoppedRows := calls(t, r.db.Pool, a.ID)
		if len(stoppedRows) != 1 || stoppedRows[0].State != cancel.CallAttempting {
			t.Fatalf("the stopped worker's call is %+v, want left attempting", stoppedRows)
		}
		r.clock.Set(t0.Add(61 * time.Second))
		failing := &failingDB{DB: r.db.Pool, fail: markUnknownSQL}
		if due := r.worker("failing", failing).Pass(t.Context()); !due.Equal(t0.Add(121 * time.Second)) {
			t.Fatalf("the pass whose mark failed answered %s, want its own claim's expiry, 2m1s", due.Sub(t0))
		}
		if refused := failing.refused.Load(); refused != 1 {
			t.Fatalf("the store refused %d statements, want MarkUnknown's one", refused)
		}
		held := r.requireLapsed(id, "guid-b", "failing", t0.Add(121*time.Second))
		if held.Owner == stoppedRows[0].Owner {
			t.Fatalf("the event is held by the stopped worker's token %s, want the token of the pass that took it over", held.Owner)
		}
		if rows := calls(t, r.db.Pool, a.ID); len(rows) != 1 || rows[0] != stoppedRows[0] {
			t.Fatalf("the call after the failed mark is %+v, want it as the stopped worker left it: %+v", rows, stoppedRows)
		}
		for _, req := range r.gh.sent() {
			if req.Worker == "failing" {
				t.Fatalf("the pass whose mark failed sent %s, want no request", req)
			}
		}
		next := r.worker("next", r.db.Pool)
		r.takeOverAfterLapse(next, "next", t0.Add(121*time.Second))
		r.requirePosts(a.ID, a.ID)
		if again := r.gh.of("cancel")[1]; again.Worker != "next" || again.Status != http.StatusAccepted {
			t.Fatalf("the repeat is %s, want the next worker's, answered 202", again)
		}
		if reads := r.runReads("next"); !slices.Equal(reads, []int64{a.ID}) {
			t.Fatalf("the next worker read runs %v, want run %d once, before it asked again", reads, a.ID)
		}
		if lines := r.logs.Lines("result is unknown and the run is unfinished"); !strings.Contains(lines, `"worker":"next"`) {
			t.Fatalf("no line of the next worker naming the earlier result unknown:\n%s", r.logs.String())
		}
		r.requireOutcome(id, "guid-b", cancel.OutcomeCancelled)
	}},
	{"unrecorded-cut-answer-lapses", func(t *testing.T, r *rig) {
		// Worker one's process stops while the fake holds its force-cancel of run a, and the store
		// refuses the record of that call unknown, so the row stays attempting under its token.
		a, b := r.olderAndAsking(4201, 4202)
		id := r.record(startedOf("guid-b", b))
		r.clock.Set(t0.Add(5 * time.Second))
		failing := &failingDB{DB: r.db.Pool, fail: recordAnswerSQL}
		r.stopMidRequest(r.worker("one", failing), "one", func(req request) bool { return req.Kind == "cancel" })
		if refused := failing.refused.Load(); refused != 1 {
			t.Fatalf("the store refused %d statements, want RecordAnswer's one", refused)
		}
		held := r.requireLapsed(id, "guid-b", "one", t0.Add(65*time.Second))
		if rows := calls(t, r.db.Pool, a.ID); len(rows) != 1 || rows[0].State != cancel.CallAttempting || rows[0].Owner != held.Owner {
			t.Fatalf("the call after the refused record is %+v, want it attempting under worker one's token %s", rows, held.Owner)
		}
		next := r.worker("next", r.db.Pool)
		r.takeOverAfterLapse(next, "next", t0.Add(65*time.Second))
		r.requirePosts(a.ID, a.ID)
		if again := r.gh.of("cancel")[1]; again.Worker != "next" || again.Status != http.StatusAccepted {
			t.Fatalf("the repeat is %s, want the next worker's, answered 202", again)
		}
		if reads := r.runReads("next"); !slices.Equal(reads, []int64{a.ID}) {
			t.Fatalf("the next worker read runs %v, want run %d once, before it asked again", reads, a.ID)
		}
		r.requireOutcome(id, "guid-b", cancel.OutcomeCancelled)
	}},
	{"unrecorded-202-lapses", func(t *testing.T, r *rig) {
		// GitHub takes worker one's force-cancel of run a, and the store refuses the record of
		// its 202, so the row stays attempting under worker one's token; the run has completed by
		// the time the next worker reads it.
		a, b := r.olderAndAsking(4301, 4302)
		a.ReadStatus = "completed"
		id := r.record(startedOf("guid-b", b))
		failing := &failingDB{DB: r.db.Pool, fail: recordAnswerSQL}
		if due := r.worker("one", failing).Pass(t.Context()); !due.Equal(t0.Add(time.Minute)) {
			t.Fatalf("the pass whose record failed answered %s, want its claim's expiry, 1m0s", due.Sub(t0))
		}
		if refused := failing.refused.Load(); refused != 1 {
			t.Fatalf("the store refused %d statements, want RecordAnswer's one", refused)
		}
		held := r.requireLapsed(id, "guid-b", "one", t0.Add(time.Minute))
		if rows := calls(t, r.db.Pool, a.ID); len(rows) != 1 || rows[0].State != cancel.CallAttempting || rows[0].Owner != held.Owner {
			t.Fatalf("the call after the refused record is %+v, want it attempting under worker one's token %s", rows, held.Owner)
		}
		next := r.worker("next", r.db.Pool)
		r.takeOverAfterLapse(next, "next", t0.Add(time.Minute))
		r.requirePosts(a.ID)
		if reads := r.runReads("next"); !slices.Equal(reads, []int64{a.ID}) {
			t.Fatalf("the next worker read runs %v, want run %d once", reads, a.ID)
		}
		if lines := r.logs.Lines("result is unknown and the run has completed"); !strings.Contains(lines, `"worker":"next"`) {
			t.Fatalf("no line of the next worker finding the run completed:\n%s", r.logs.String())
		}
		r.requireOutcome(id, "guid-b", cancel.OutcomeCancelled)
	}},
	{"missing-actions-write", func(t *testing.T, r *rig) {
		_, b := r.olderAndAsking(3701, 3702)
		r.gh.change(func(f *fakeGitHub) {
			f.grant = map[string]string{"actions": "read", "contents": "read", "metadata": "read"}
		})
		id := r.record(startedOf("guid-b", b))
		r.drain(r.worker("a", r.db.Pool))
		r.requirePosts()
		if mints := len(r.gh.of("mint")); mints != 1 {
			t.Fatalf("%d mints, want the read token's alone", mints)
		}
		r.requireVerdicts("guid-b", map[int64]string{3701: "cancel", 3702: "keep"})
		r.requireOutcome(id, "guid-b", cancel.OutcomeHandedOff)
		if lines := r.logs.Lines("lacks actions: write, so no run is force-cancelled"); !strings.Contains(lines, "guid-b") {
			t.Fatalf("no line of the missing grant:\n%s", r.logs.String())
		}
	}},
	{"rate-hold-hands-to-ci", func(t *testing.T, r *rig) {
		_, b := r.olderAndAsking(3801, 3802)
		w := r.worker("a", r.db.Pool)
		for _, scope := range []string{githubapp.AppIDScope(testAppID), githubapp.InstallationScope(testInstallation)} {
			if err := r.limits.Record(t.Context(), scope, 30*time.Second); err != nil {
				t.Fatal(err)
			}
		}
		id := r.record(startedOf("guid-b", b))
		next := w.Pass(t.Context())
		if sent := r.gh.sent(); len(sent) != 0 {
			t.Fatalf("a held limit sent %v", sent)
		}
		if !next.After(t0.Add(20*time.Second)) || next.After(t0.Add(30*time.Second)) {
			t.Fatalf("a 30 s hold set the next pass at %s, want at the hold's end", next.Sub(t0))
		}
		if outcome := decision(t, r.db.Pool, id); outcome != "" {
			t.Fatalf("a held event is decided %q, want it open", outcome)
		}
		githubapptest.PassLimits(t, r.db)
		r.clock.Set(next)
		r.drain(w)
		r.requirePosts(3801)
		r.requireOutcome(id, "guid-b", cancel.OutcomeCancelled)

		r.clock.Advance(time.Minute)
		if err := r.limits.Record(t.Context(), githubapp.InstallationScope(testInstallation), time.Hour); err != nil {
			t.Fatal(err)
		}
		c := groupRun(3803, 7, 3, 3803, ago(1))
		r.gh.add(c)
		sent := len(r.gh.sent())
		held := r.record(startedOf("guid-c", c))
		r.drain(w)
		if len(r.gh.sent()) != sent {
			t.Fatalf("an hour's hold sent %v", r.gh.sent()[sent:])
		}
		r.requireOutcome(held, "guid-c", cancel.OutcomeHandedOff)
		if lines := r.logs.Lines("past the event's deadline"); !strings.Contains(lines, "guid-c") {
			t.Fatalf("no hand-off line of the hold:\n%s", r.logs.String())
		}
	}},
}

// restartRow is the row of a force-cancel GitHub answered status (202 or 409) and Postgres
// recorded, while the run still lists as unfinished: a worker started afresh makes no new
// force-cancel of it, neither for a repeated delivery nor for a later event that names it.
func restartRow(status int) func(t *testing.T, r *rig) {
	return func(t *testing.T, r *rig) {
		a, b := r.olderAndAsking(3201, 3202)
		c := groupRun(3203, 7, 3, 3203, ago(1))
		r.gh.add(c)
		r.gh.change(func(f *fakeGitHub) { f.cancels[a.ID] = []int{status} })
		before := r.worker("before", r.db.Pool)
		eventB := r.record(startedOf("guid-b", b))
		r.drain(before)
		r.requirePosts(a.ID)
		// A worker started afresh, with a memory of its own: a repeated delivery of B, then the
		// event of a later group C that names run a again, make no new force-cancel of it.
		after := r.worker("after", r.db.Pool)
		r.clock.Advance(time.Minute)
		repeated := record(t, r.db.Pool, startedOf("guid-b", b), r.clock.Now())
		r.drain(after)
		r.requirePosts(a.ID)
		eventC := r.record(startedOf("guid-c", c))
		r.drain(after)
		r.requirePosts(a.ID, b.ID)
		if repeated != cancel.EventUnchanged {
			t.Fatalf("a repeated delivery was %s, want unchanged", repeated)
		}
		r.requireOutcome(eventB, "guid-b", cancel.OutcomeCancelled)
		if rows := calls(t, r.db.Pool, a.ID); len(rows) != 1 || rows[0].Status != status || !rows[0].Accepted() {
			t.Fatalf("the call of run %d is %+v, want answered %d", a.ID, rows, status)
		}
		r.requireVerdicts("guid-c", map[int64]string{a.ID: "cancel", b.ID: "cancel", c.ID: "keep"})
		r.requireOutcome(eventC, "guid-c", cancel.OutcomeCancelled)
		if lines := r.logs.Lines("recorded as accepted already"); !strings.Contains(lines, fmt.Sprint(a.ID)) || !strings.Contains(lines, "guid-c") {
			t.Fatalf("no line of the recorded force-cancel:\n%s", r.logs.String())
		}
	}
}

// unknownRow is the row of a worker that stops after GitHub took its force-cancel and before
// Postgres recorded the answer: the worker that takes the event over reads the run, and makes the
// force-cancel again only while the run is unfinished.
func unknownRow(completed bool) func(t *testing.T, r *rig) {
	return func(t *testing.T, r *rig) {
		a, b := r.olderAndAsking(3401, 3402)
		if completed {
			a.ReadStatus = "completed"
		}
		r.gh.change(func(f *fakeGitHub) { f.cancels[a.ID] = []int{http.StatusAccepted, http.StatusConflict} })
		crashing := r.otherPool()
		var crashed sync.Once
		r.gh.change(func(f *fakeGitHub) { f.onCancel = func(int64) { crashed.Do(crashing.Close) } })
		stopped := r.worker("stopped", crashing)
		id := r.record(startedOf("guid-b", b))
		stopped.Pass(t.Context())
		r.requirePosts(a.ID)
		if rows := calls(t, r.db.Pool, a.ID); len(rows) != 1 || rows[0].State != cancel.CallAttempting {
			t.Fatalf("the stopped worker's call is %+v, want left attempting", rows)
		}
		r.clock.Set(t0.Add(61 * time.Second))
		next := r.worker("next", r.db.Pool)
		r.drain(next)
		if completed {
			r.requirePosts(a.ID)
		} else {
			r.requirePosts(a.ID, a.ID)
			if cancels := r.gh.of("cancel"); cancels[1].Worker != "next" || cancels[1].Status != http.StatusConflict {
				t.Fatalf("the repeat is %s, want the next worker's, answered 409", cancels[1])
			}
		}
		var reads []request
		for _, req := range r.gh.of("run") {
			if req.Run == a.ID && req.Worker == "next" {
				reads = append(reads, req)
			}
		}
		if len(reads) != 1 {
			t.Fatalf("the next worker read run %d %d times, want once before it judged a repeat", a.ID, len(reads))
		}
		earlier := "result is unknown and the run is unfinished"
		if completed {
			earlier = "result is unknown and the run has completed"
		}
		if lines := r.logs.Lines(earlier); !strings.Contains(lines, "guid-b") {
			t.Fatalf("no line naming the earlier result unknown:\n%s", r.logs.String())
		}
		if lines := r.logs.Lines("took the event over"); !strings.Contains(lines, `"worker":"next"`) {
			t.Fatalf("no takeover line:\n%s", r.logs.String())
		}
		r.requireOutcome(id, "guid-b", cancel.OutcomeCancelled)
	}
}

// stopMidRequest runs a pass of w, the worker named name, whose process stops while the fake holds
// a request of w's that holding names: the pass's context is cancelled once the fake holds the
// request, and stopMidRequest returns once the pass has.
func (r *rig) stopMidRequest(w *cancel.Worker, name string, holding func(request) bool) {
	r.t.Helper()
	held := make(chan struct{}, 1)
	r.gh.change(func(f *fakeGitHub) {
		f.hold = func(req request) bool {
			if req.Worker != name || !holding(req) {
				return false
			}
			select {
			case held <- struct{}{}:
			default:
			}
			return true
		}
	})
	ctx, stop := context.WithCancel(r.t.Context())
	defer stop()
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.Pass(ctx)
	}()
	testwait.Receive(r.t, "the request of "+name+" the fake holds", held)
	stop()
	testwait.Receive(r.t, "the pass of "+name+", whose process stopped", done)
	r.gh.change(func(f *fakeGitHub) { f.hold = nil })
}

// requireReleased fails the row unless event id of guid is open, held by no pass and due at once,
// with no outcome line, and the stopped pass's line says its process is stopping. It answers the
// event.
func (r *rig) requireReleased(id int64, guid string) cancel.Event {
	r.t.Helper()
	now := r.clock.Now()
	events := due(r.t, r.db.Pool, now)
	if len(events) != 1 || events[0].ID != id || events[0].Owner != "" || !events[0].ClaimExpiresAt.IsZero() ||
		!events[0].RequestDeadline.IsZero() || !events[0].NextDueAt.Equal(now) {
		r.t.Fatalf("the open events due at %s are %+v, want %s alone, held by no pass and due at once; decided %q, outcome lines %v",
			now.Sub(t0), events, guid, decision(r.t, r.db.Pool, id), r.lines(outcomeLine, guid))
	}
	if lines := r.lines(outcomeLine, guid); len(lines) != 0 {
		r.t.Fatalf("the outcome lines of %s are %v, want none from a pass whose process stopped", guid, lines)
	}
	if _, ok := logtest.LineWhere(r.lines(waitsLine, guid), func(line map[string]any) bool {
		why, _ := line["why"].(string)
		return strings.Contains(why, "the process is stopping")
	}); !ok {
		r.t.Fatalf("no line of %s saying the process is stopping:\n%s", guid, r.logs.String())
	}
	return events[0]
}

// failingDB is a store that refuses each statement fail names, as one whose connection dropped
// would: the statement is not sent and answers errRefused. Every other statement goes to DB. Exec
// and Query are the routes of the statements a row refuses (RecordAnswer's, MarkUnknown's).
type failingDB struct {
	cancel.DB
	fail    func(sql string) bool
	refused atomic.Int32
}

var errRefused = errors.New("the test's store refused the statement")

func (d *failingDB) refuses(sql string) bool {
	if !d.fail(sql) {
		return false
	}
	d.refused.Add(1)
	return true
}

func (d *failingDB) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if d.refuses(sql) {
		return pgconn.CommandTag{}, errRefused
	}
	return d.DB.Exec(ctx, sql, args...)
}

func (d *failingDB) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if d.refuses(sql) {
		return nil, errRefused
	}
	return d.DB.Query(ctx, sql, args...)
}

// markUnknownSQL and recordAnswerSQL name MarkUnknown's statement and RecordAnswer's, by text each
// alone holds. A row counts what its store refused, so a statement that no longer holds its text
// fails the row rather than passing it unrefused.
func markUnknownSQL(sql string) bool { return strings.Contains(sql, "set state = 'unknown'") }

func recordAnswerSQL(sql string) bool {
	return strings.Contains(sql, "then 'answered' else 'unknown'")
}

// requireLapsed fails the row unless event id of guid is open and still held under an owner token,
// its claim and request deadline lapsing at expiry, with no release, and worker logged that it left
// its claim to lapse. It answers the event.
func (r *rig) requireLapsed(id int64, guid, worker string, expiry time.Time) cancel.Event {
	r.t.Helper()
	var held *cancel.Event
	for _, e := range due(r.t, r.db.Pool, r.clock.Now()) {
		if e.ID == id {
			held = &e
		}
	}
	if held == nil || held.Owner == "" || !held.ClaimExpiresAt.Equal(expiry) || !held.RequestDeadline.Equal(expiry) {
		r.t.Fatalf("event %s is %+v, want it open and still held, its claim and request deadline lapsing at %s; decided %q",
			guid, held, expiry.Sub(t0), decision(r.t, r.db.Pool, id))
	}
	if lines := r.logs.Lines("the claim is left to lapse"); !strings.Contains(lines, `"worker":"`+worker+`"`) || !strings.Contains(lines, guid) {
		r.t.Fatalf("no line of worker %s leaving its claim on %s to lapse:\n%s", worker, guid, r.logs.String())
	}
	if waits := r.lines(waitsLine, guid); len(waits) != 0 {
		r.t.Fatalf("lines %v of %s released, want the claim left to lapse", waits, guid)
	}
	return *held
}

// takeOverAfterLapse holds next, the worker named name, to the lapsing claim on the one open
// event: a pass before expiry claims nothing, sends nothing and answers expiry. It then moves the
// clock to expiry, drains next's passes and fails the row unless next took the event over.
func (r *rig) takeOverAfterLapse(next *cancel.Worker, name string, expiry time.Time) {
	r.t.Helper()
	sent := len(r.gh.sent())
	if due := next.Pass(r.t.Context()); !due.Equal(expiry) {
		r.t.Fatalf("beside the lapsing claim worker %s answered %s, want the claim's expiry, %s", name, due.Sub(t0), expiry.Sub(t0))
	}
	if early := r.gh.sent()[sent:]; len(early) != 0 {
		r.t.Fatalf("worker %s sent %v while the lapsing claim lasted", name, early)
	}
	r.clock.Set(expiry)
	r.drain(next)
	if lines := r.logs.Lines("took the event over"); !strings.Contains(lines, `"worker":"`+name+`"`) {
		r.t.Fatalf("no line of worker %s taking the event over:\n%s", name, r.logs.String())
	}
}

// runReads is the run of each read by ID worker sent, in order.
func (r *rig) runReads(worker string) []int64 {
	var reads []int64
	for _, req := range r.gh.of("run") {
		if req.Worker == worker {
			reads = append(reads, req.Run)
		}
	}
	return reads
}

// kinds counts reqs by what each asked for.
func kinds(reqs []request) map[string]int {
	counted := map[string]int{}
	for _, req := range reqs {
		counted[req.Kind]++
	}
	return counted
}

// atOnceUntilDecided runs the workers' passes at once (atOnce), moving the clock to the earliest due
// time they answer, until none answers one.
func atOnceUntilDecided(t *testing.T, r *rig, workers ...*cancel.Worker) {
	t.Helper()
	for range 10 {
		next := atOnce(t, r, workers...)
		if next.IsZero() {
			return
		}
		r.clock.Set(next)
	}
	t.Fatalf("the workers' passes never ended:\n%s", r.sentText())
}

// atOnce runs one pass of each worker at once, each request held at the fake until a pass has
// returned or every worker has sent, so every pass reads the events before any decides one. It
// fails the row unless one worker alone sent requests, and answers the earliest due time a pass
// answered.
func atOnce(t *testing.T, r *rig, workers ...*cancel.Worker) time.Time {
	t.Helper()
	before := len(r.gh.sent())
	gate := make(chan struct{})
	r.gh.change(func(f *fakeGitHub) {
		f.hold = func(request) bool {
			select {
			case <-gate:
			case <-f.closing:
			}
			return false
		}
	})
	var returned atomic.Int32
	passes := make(chan time.Time, len(workers))
	for _, w := range workers {
		go func() {
			next := w.Pass(context.WithoutCancel(t.Context()))
			returned.Add(1)
			passes <- next
		}()
	}
	testwait.Eventually(t, "a pass to return, or every worker to send", func() bool {
		return returned.Load() > 0 || len(workersOf(r.gh.sent()[before:])) == len(workers)
	})
	close(gate)
	var next time.Time
	for range workers {
		if due := testwait.Receive(t, "a worker's pass", passes); !due.IsZero() && (next.IsZero() || due.Before(next)) {
			next = due
		}
	}
	r.gh.change(func(f *fakeGitHub) { f.hold = nil })
	if sent := r.gh.sent()[before:]; len(workersOf(sent)) > 1 {
		t.Fatalf("workers %v sent requests in one round at once, want one worker alone; force-cancels %v:\n%v", workersOf(sent), r.gh.posts(), sent)
	}
	return next
}

// workersOf is the workers reqs came from.
func workersOf(reqs []request) []string {
	var workers []string
	for _, req := range reqs {
		if !slices.Contains(workers, req.Worker) {
			workers = append(workers, req.Worker)
		}
	}
	return workers
}

// sharedCase is one case of .github/merge-group-cancels.cases.json, the table the bash decision
// and mergegroupcancel answer alike.
type sharedCase struct {
	Name   string `json:"name"`
	Mode   string `json:"mode"`
	Asking struct {
		ID         int64  `json:"id"`
		HeadBranch string `json:"headBranch"`
		HeadSha    string `json:"headSha"`
	} `json:"asking"`
	Removed struct {
		Ref     string `json:"ref"`
		HeadSha string `json:"headSha"`
		Reason  string `json:"reason"`
	} `json:"removed"`
	Runs []struct {
		ID           int64     `json:"databaseId"`
		Event        string    `json:"event"`
		HeadBranch   string    `json:"headBranch"`
		HeadSha      string    `json:"headSha"`
		Status       string    `json:"status"`
		CreatedAt    time.Time `json:"createdAt"`
		DisplayTitle string    `json:"displayTitle"`
		Actor        string    `json:"actor"`
	} `json:"runs"`
	Reads   []string `json:"reads"`
	Merged  []string `json:"merged"`
	Unknown bool     `json:"unknown"`
	Cancels []int64  `json:"cancels"`
}

func readSharedCases(t *testing.T) []sharedCase {
	t.Helper()
	data, err := os.ReadFile("../../../../../../.github/merge-group-cancels.cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var table struct {
		Cases []sharedCase `json:"cases"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&table); err != nil {
		t.Fatal(err)
	}
	modes := map[string]int{}
	for _, tc := range table.Cases {
		modes[tc.Mode]++
	}
	if modes["started"] == 0 || modes["removal"] == 0 || len(modes) != 2 {
		t.Fatalf("the shared table's modes are %v, want started and removal cases alone", modes)
	}
	return table.Cases
}

// runSharedCase drives the worker with tc's inputs: its runs on the fake, and the event of its
// mode. A started case is the asking group's checks_requested, received at t0. A removal case is
// the destroyed event of its ref and head (its removed head, or where it names none, as CI's act
// does not, the head of the earliest run on the ref), received a minute before the first read, so
// a read that names that head is the 60 s bound's; its two reads are the two snapshots, ten
// seconds apart, and its merged heads are the ones the compare finds in the base. The worker's
// force-cancels are the case's cancels, in order.
func runSharedCase(t *testing.T, r *rig, tc sharedCase) {
	for _, run := range tc.Runs {
		r.gh.add(&fakeRun{
			ID: run.ID, Event: run.Event, HeadBranch: run.HeadBranch, HeadSHA: run.HeadSha, Status: run.Status,
			CreatedAt: run.CreatedAt, DisplayTitle: run.DisplayTitle, Actor: run.Actor,
		})
	}
	var d cancel.Delivery
	received := t0
	switch tc.Mode {
	case "started":
		d = startedOf("guid-shared", &fakeRun{HeadBranch: tc.Asking.HeadBranch, HeadSHA: tc.Asking.HeadSha})
	case "removal":
		head := tc.Removed.HeadSha
		if head == "" {
			var earliest time.Time
			for _, run := range tc.Runs {
				if run.HeadBranch == tc.Removed.Ref && (head == "" || run.CreatedAt.Before(earliest)) {
					head, earliest = run.HeadSha, run.CreatedAt
				}
			}
		}
		if len(tc.Reads) != 2 {
			t.Fatalf("the case has %d reads, want 2", len(tc.Reads))
		}
		var reads [2]mergegroupcancel.Read
		for i, lines := range tc.Reads {
			var err error
			if reads[i], err = mergegroupcancel.ParseRead(tc.Removed.Ref, lines); err != nil {
				t.Fatalf("read %d: %v", i+1, err)
			}
		}
		second := t0.Add(10 * time.Second)
		r.gh.change(func(f *fakeGitHub) {
			f.refs[tc.Removed.Ref] = until(second, reads[0].BranchTip, reads[1].BranchTip)
			f.refs["main"] = until(second, reads[0].BaseTip, reads[1].BaseTip)
			for _, head := range tc.Merged {
				f.merged[head] = true
			}
		})
		d = destroyedOf("guid-shared", &fakeRun{HeadBranch: tc.Removed.Ref, HeadSHA: head}, tc.Removed.Reason)
		received = t0.Add(-time.Minute)
	default:
		t.Fatalf("unknown mode %q", tc.Mode)
	}
	id := r.recordAt(d, received)
	r.drain(r.worker("shared", r.db.Pool))
	r.requirePosts(tc.Cancels...)
	outcome := decision(t, r.db.Pool, id)
	switch {
	case tc.Unknown && outcome != string(cancel.OutcomeHandedOff):
		t.Fatalf("an unknown decision's event is %q, want handed_off", outcome)
	case len(tc.Cancels) > 0 && outcome != string(cancel.OutcomeCancelled):
		t.Fatalf("the event is %q, want cancelled", outcome)
	case len(tc.Cancels) == 0 && outcome == string(cancel.OutcomeCancelled):
		t.Fatalf("the event is cancelled with no run to cancel")
	}
	var cancelled []int64
	for _, line := range r.lines(decisionLine, "guid-shared") {
		if line["verdict"] == "cancel" {
			cancelled = append(cancelled, int64(line["run_id"].(float64)))
		}
	}
	if !slices.Equal(cancelled, tc.Cancels) {
		t.Fatalf("the decision lines cancel %v, want %v", cancelled, tc.Cancels)
	}
	r.outcome("guid-shared")
}

// TestMergeGroupCancelCases holds the claiming cancel worker to the trace's rows (traceRows) and to
// every case of the shared table, each on a database of its own, a fake GitHub that records every
// request with its identity, and the fake clock. Each row reads the actual requests and the
// worker's decision, outcome and request lines.
func TestMergeGroupCancelCases(t *testing.T) {
	t.Parallel()
	for _, rows := range traceRows {
		for _, row := range rows {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				r := newRig(t)
				row.run(t, r)
				r.requireEveryRequestLogged()
			})
		}
	}
	for _, tc := range readSharedCases(t) {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			runSharedCase(t, r, tc)
			r.requireEveryRequestLogged()
		})
	}
}
