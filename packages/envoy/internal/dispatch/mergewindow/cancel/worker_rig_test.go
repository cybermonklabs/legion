package cancel_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/cancel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const (
	decisionLine = "dispatch: merge group cancel decision"
	outcomeLine  = "dispatch: merge group cancel outcome"
	requestLine  = "dispatch: merge group cancel request"
	scopeLine    = "dispatch: merge group cancel token scope"
	waitsLine    = "dispatch: merge group cancel waits"
)

var appKey = sync.OnceValues(func() (*rsa.PrivateKey, error) { return rsa.GenerateKey(rand.Reader, 2048) })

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

func (r *rig) worker(name string, db cancel.DB) *cancel.Worker {
	r.t.Helper()
	transport := &http.Transport{}
	r.t.Cleanup(transport.CloseIdleConnections)
	client, err := githubapp.NewCancelClient(&auth.AppConfig{ID: testAppID, ClientID: testClientID, PEM: r.pem}, r.gh.server.URL,
		githubapp.WithHTTPClient(&http.Client{Transport: namedTransport{name: name, base: transport}}),
		githubapp.WithLimits(r.limits), githubapptest.WithRequestDeadline(githubtest.RequestDeadlineAtTheGiveUp(r.t)))
	if err != nil {
		r.t.Fatalf("new cancel client: %v", err)
	}
	return &cancel.Worker{
		DB: deliveringDB{DB: db, r: r}, GitHub: client, Entries: []cancel.Entry{{Repo: testRepo, Workflow: testWorkflow}}, Clock: r.clock,
		Log: slog.New(slog.NewJSONHandler(r.logs, nil)).With("worker", name),
	}
}

type deliveringDB struct {
	cancel.DB
	r *rig
}

func (d deliveringDB) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if strings.Contains(sql, "from merge_group_cancel_runs") {
		d.r.deliverWebhooks(context.WithoutCancel(ctx))
	}
	return d.DB.Query(ctx, sql, args...)
}

func (r *rig) deliverWebhooks(ctx context.Context) {
	r.gh.mu.Lock()
	lost := r.gh.webhooksLost
	runs := make([]fakeRun, len(r.gh.runs))
	for i, run := range r.gh.runs {
		runs[i] = *run
	}
	r.gh.mu.Unlock()
	now := r.clock.Now()
	for _, run := range runs {
		if lost || run.WebhooksLost || !strings.HasPrefix("refs/heads/"+run.HeadBranch, cancel.QueueRefPrefix) || now.Before(run.ListedFrom) {
			continue
		}
		if _, err := cancel.RecordRun(ctx, r.db.Pool, cancel.RunRecord{
			Repo: testRepo, Workflow: testWorkflow, ID: run.ID, Attempt: 1, Event: run.event(), HeadBranch: run.HeadBranch,
			HeadSHA: run.HeadSHA, Status: run.Status, UpdatedAt: run.CreatedAt,
		}, now); err != nil {
			r.t.Errorf("deliver run %d's workflow_run: %v", run.ID, err)
		}
	}
}

func (r *rig) loseWebhooks() {
	r.gh.change(func(f *fakeGitHub) { f.webhooksLost = true })
}

func (r *rig) forgetDeliveries() {
	r.t.Helper()
	r.loseWebhooks()
	if _, err := r.db.Pool.Exec(r.t.Context(), `delete from merge_group_cancel_runs`); err != nil {
		r.t.Fatalf("delete the recorded runs: %v", err)
	}
}

type namedTransport struct {
	name string
	base http.RoundTripper
}

func (t namedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set(workerHeader, t.name)
	return t.base.RoundTrip(r)
}

func (r *rig) otherPool() *pgxpool.Pool {
	r.t.Helper()
	pool, err := pgxpool.NewWithConfig(context.Background(), r.db.Pool.Config().Copy())
	if err != nil {
		r.t.Fatalf("open another pool on the database: %v", err)
	}
	r.t.Cleanup(pool.Close)
	return pool
}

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

func startedOf(guid string, asking *fakeRun) cancel.Delivery {
	return cancel.Delivery{
		Key: "github." + guid, GUID: guid, Repo: testRepo, Workflow: testWorkflow, Action: cancel.ChecksRequested,
		HeadRef: "refs/heads/" + asking.HeadBranch, HeadSHA: asking.HeadSHA, BaseRef: "refs/heads/main", BaseSHA: baseSHA,
		IssuedAt: t0.Add(-time.Second),
	}
}

func destroyedOf(guid string, of *fakeRun, reason string) cancel.Delivery {
	return cancel.Delivery{
		Key: "github." + guid, GUID: guid, Repo: testRepo, Workflow: testWorkflow, Action: cancel.Destroyed,
		HeadRef: "refs/heads/" + of.HeadBranch, HeadSHA: of.HeadSHA, BaseRef: "refs/heads/main", BaseSHA: baseSHA,
		Reason: reason, IssuedAt: t0.Add(-time.Second),
	}
}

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

func (r *rig) verdicts(guid string) map[int64]string {
	r.t.Helper()
	verdicts := map[int64]string{}
	for _, line := range r.lines(decisionLine, guid) {
		verdicts[int64(line["run_id"].(float64))] = line["verdict"].(string)
	}
	return verdicts
}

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

func (r *rig) outcome(guid string) map[string]any {
	r.t.Helper()
	lines := r.lines(outcomeLine, guid)
	if len(lines) == 0 {
		r.t.Fatalf("no outcome line of %s in the log:\n%s", guid, r.logs.String())
	}
	return lines[len(lines)-1]
}

func (r *rig) requireOutcome(id int64, guid string, want cancel.Outcome) {
	r.t.Helper()
	if got := decision(r.t, r.db.Pool, id); got != string(want) {
		r.t.Fatalf("event %s is decided %q, want %q; outcome line %v", guid, got, want, r.lines(outcomeLine, guid))
	}
	if _, ok := logtest.LineWhere(r.lines(outcomeLine, guid), func(line map[string]any) bool { return line["outcome"] == string(want) }); !ok {
		r.t.Fatalf("the outcome lines of %s are %v, want one of outcome %q", guid, r.lines(outcomeLine, guid), want)
	}
}

func timeOf(t *testing.T, v any) time.Time {
	t.Helper()
	text, _ := v.(string)
	at, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		t.Fatalf("%v is no time: %v", v, err)
	}
	return at
}

func (r *rig) requirePosts(want ...int64) {
	r.t.Helper()
	if got := r.gh.posts(); !slices.Equal(got, want) {
		r.t.Fatalf("force-cancels of %v, want %v; requests:\n%s", got, want, r.sentText())
	}
}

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

func (r *rig) lookups() []request {
	var lookups []request
	for _, req := range r.gh.of("list") {
		if req.Query.Has("head_sha") && !req.Query.Has("status") && req.Query.Get("event") == "merge_group" {
			lookups = append(lookups, req)
		}
	}
	return lookups
}

func moments(reqs []request) []time.Duration {
	at := make([]time.Duration, len(reqs))
	for i, req := range reqs {
		at[i] = req.At.Sub(t0)
	}
	return at
}

func every(first, last, step time.Duration) []time.Duration {
	var at []time.Duration
	for d := first; d <= last; d += step {
		at = append(at, d)
	}
	return at
}

func sha(n int) string { return fmt.Sprintf("%040x", n) }

func branchOf(pr, parent int) string {
	return fmt.Sprintf("gh-readonly-queue/main/pr-%d-%s", pr, sha(parent))
}

func ago(minutes int) time.Time { return t0.Add(-time.Duration(minutes) * time.Minute) }

func groupRun(id int64, pr, parent, head int, created time.Time) *fakeRun {
	return &fakeRun{ID: id, HeadBranch: branchOf(pr, parent), HeadSHA: sha(head), Status: "in_progress", CreatedAt: created}
}

func replacement(id int64, of *fakeRun, created time.Time) *fakeRun {
	return &fakeRun{
		ID: id, Event: "workflow_dispatch", HeadBranch: of.HeadBranch, HeadSHA: of.HeadSHA, Status: "queued", CreatedAt: created,
		DisplayTitle: fmt.Sprintf("CI replacement: run %d, work test, attempt 1, head %s", of.ID, of.HeadSHA), Actor: "github-actions[bot]",
	}
}

func gone(time.Time) string { return "" }

func until(at time.Time, before, after string) func(time.Time) string {
	return func(now time.Time) string {
		if now.Before(at) {
			return before
		}
		return after
	}
}

func (r *rig) removal(id int64) *fakeRun {
	a := groupRun(id, 7, 1, int(id), ago(10))
	r.gh.add(a)
	r.gh.change(func(f *fakeGitHub) { f.refs[a.HeadBranch] = gone })
	return a
}

func (r *rig) olderAndAsking(older, asking int64) (*fakeRun, *fakeRun) {
	a, b := groupRun(older, 7, 1, int(older), ago(10)), groupRun(asking, 7, 2, int(asking), ago(5))
	r.gh.add(a, b)
	return a, b
}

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

func markUnknownSQL(sql string) bool { return strings.Contains(sql, "set state = 'unknown'") }

func recordAnswerSQL(sql string) bool {
	return strings.Contains(sql, "then 'answered' else 'unknown'")
}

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

func (r *rig) runReads(worker string) []int64 {
	return r.readsBy(worker, "run_read")
}

func (r *rig) storedReads(worker string) []int64 {
	return r.readsBy(worker, "stored_run_read")
}

func (r *rig) readsBy(worker, call string) []int64 {
	r.t.Helper()
	var sent []request
	for _, req := range r.gh.sent() {
		if req.Worker == worker {
			sent = append(sent, req)
		}
	}
	var lines []map[string]any
	for _, line := range r.lines(requestLine, "") {
		if line["worker"] == worker {
			lines = append(lines, line)
		}
	}
	if len(sent) != len(lines) {
		r.t.Fatalf("worker %s sent %d requests and wrote %d request lines:\n%s", worker, len(sent), len(lines), r.sentText())
	}
	var reads []int64
	for i, req := range sent {
		if req.Kind == "run" && lines[i]["call"] == call {
			reads = append(reads, req.Run)
		}
	}
	return reads
}

func (r *rig) readsOfRun(id int64) []request {
	var reads []request
	for _, req := range r.gh.of("run") {
		if req.Run == id {
			reads = append(reads, req)
		}
	}
	return reads
}

func kinds(reqs []request) map[string]int {
	counted := map[string]int{}
	for _, req := range reqs {
		counted[req.Kind]++
	}
	return counted
}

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

func workersOf(reqs []request) []string {
	var workers []string
	for _, req := range reqs {
		if !slices.Contains(workers, req.Worker) {
			workers = append(workers, req.Worker)
		}
	}
	return workers
}
