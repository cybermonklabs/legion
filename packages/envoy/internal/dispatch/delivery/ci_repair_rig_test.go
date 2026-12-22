package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/metrics"
)

// The CI repair's rig: the CI intake's rig (newCIRig) with the repair step over it, as production
// builds them (cmd/dispatch's ciRepairStep): a GitHub stand-in that counts each request by kind,
// caller and User-Agent (githubtest.Counter) and answers what the test sets, the step's own GitHub
// client marked envoy-dispatch-ci-repair and counting on a counter of its own, a publisher on a
// NATS client of its own, and a clock the test moves. Rows reach the record only through the lane:
// the test publishes GitHub's deliveries and the intake applies them and the step's answers.

const (
	repairRepo       = "octo-org/octo-repo"
	repairRepoID     = 1
	repairUserAgent  = "envoy-dispatch-ci-repair"
	actionsAppID     = 15368
	otherRepairAppID = 9999
)

// repairSHA is a head commit of the test's own.
func repairSHA(n int) string { return fmt.Sprintf("%040x", 0xc0000000+n) }

// gitHubAnswer is the stand-in's answer to one request: a status and a body.
type gitHubAnswer struct {
	status int
	body   string
}

// repairClock is the step's and the publisher's clock, which the test moves.
type repairClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *repairClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *repairClock) set(at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = at
}

type repairRig struct {
	*ciRig
	gh           *githubtest.Counter
	step         *cievents.RepairStep
	publisher    *lanerepair.Publisher
	clock        *repairClock
	stepLogs     *lockedBuffer
	mu           sync.Mutex
	answers      map[string]gitHubAnswer
	noInstall    bool
	calls        []githubrate.Call
	beforeAnswer func(string)
	statusReads  []statusRead
}

type statusRead struct {
	Owner, Repo, SHA, Context string
}

func (rig *repairRig) readStatuses() []statusRead {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	return append([]statusRead(nil), rig.statusReads...)
}

// newRepairRig is a repair rig whose intake is not started: the test starts it (start). A stand-in
// consumer holds every message of the interest-retained stream, so a test reads back what the
// intake has acknowledged: a delivery's publish time, and the repair's messages.
func newRepairRig(t *testing.T) *repairRig {
	return newRepairRigWithOptions(t, ciRigOptions{})
}

func newRepairRigWithOptions(t *testing.T, options ciRigOptions) *repairRig {
	t.Helper()
	rig := &repairRig{ciRig: newCIRig(t, cievents.Default(), options), answers: map[string]gitHubAnswer{},
		stepLogs: &lockedBuffer{}, clock: &repairClock{now: time.Now().UTC()}}
	rig.standIn()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
		rig.mu.Lock()
		refused := rig.noInstall
		rig.mu.Unlock()
		if refused {
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`{"id":1,"app_slug":"ci-repair-test","permissions":{"checks":"read","statuses":"read","actions":"read","metadata":"read"}}`))
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"token":"ghs_cirepair","expires_at":%q,"permissions":{"checks":"read","statuses":"read","actions":"read","metadata":"read"}}`,
			time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	})
	mux.HandleFunc("/", rig.answer)
	rig.gh = githubtest.NewCounter(t, githubtest.Spec{Handle: mux.ServeHTTP})
	counted := githubrate.NewCounter()
	counted.SetRecorder(func(call githubrate.Call) {
		rig.mu.Lock()
		defer rig.mu.Unlock()
		rig.calls = append(rig.calls, call)
	})
	_, key := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.cirepair", PEM: key}, rig.gh.URL(),
		githubapp.WithHTTPClient(rig.gh.HTTPClient(githubrate.CallerOf)), githubapp.WithRateCounter(counted),
		githubapp.WithUserAgent(repairUserAgent), githubapp.WithRequestDeadline(githubtest.RequestDeadlineAtTheGiveUp(t)))
	if err != nil {
		t.Fatalf("new GitHub client: %v", err)
	}
	busClient, err := bus.Connect([]string{rig.url})
	if err != nil {
		t.Fatalf("connect the repair's bus client: %v", err)
	}
	t.Cleanup(func() { bustest.Close(t, busClient) })
	rig.publisher = &lanerepair.Publisher{GitHub: client, Bus: busClient, Readers: cievents.Readers(), Now: rig.clock.Now}
	rig.step = rig.newStep(rig.metrics)
	return rig
}

// newStep is a repair step over the rig, with production's waits, logging to the rig's step log and
// keeping its gauge on registry.
func (rig *repairRig) newStep(registry *metrics.Registry) *cievents.RepairStep {
	return rig.stepWith(cievents.DefaultWaits, registry)
}

// stepWith is newStep with waits in place of production's.
func (rig *repairRig) stepWith(waits cievents.Waits, registry *metrics.Registry) *cievents.RepairStep {
	step := cievents.NewRepairStep(rig.pool, rig.publisher, waits, slog.New(slog.NewJSONHandler(rig.stepLogs, nil)), registry)
	step.Now = rig.clock.Now
	return step
}

// answer serves the answer the test set for the request: by "<METHOD> <path>", a listing page by
// "<path>?page=<n>", and a GraphQL status read by "graphql <context>"; 404 for any other.
func (rig *repairRig) answer(w http.ResponseWriter, r *http.Request) {
	key := r.Method + " " + r.URL.Path
	if page := r.URL.Query().Get("page"); page != "" {
		key += "?page=" + page
	}
	if strings.HasSuffix(r.URL.Path, "/graphql") {
		body, _ := io.ReadAll(r.Body)
		var request struct {
			Variables struct {
				Owner   string `json:"owner"`
				Repo    string `json:"name"`
				SHA     string `json:"oid"`
				Context string `json:"context"`
			} `json:"variables"`
		}
		_ = json.Unmarshal(body, &request)
		rig.mu.Lock()
		rig.statusReads = append(rig.statusReads, statusRead(request.Variables))
		rig.mu.Unlock()
		key = "graphql " + request.Variables.Context
	}
	if rig.beforeAnswer != nil {
		rig.beforeAnswer(key)
	}
	rig.mu.Lock()
	a, ok := rig.answers[key]
	rig.mu.Unlock()
	if !ok {
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(a.status)
	_, _ = w.Write([]byte(a.body))
}

// set answers key with status and body.
func (rig *repairRig) set(key string, status int, body string) {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	rig.answers[key] = gitHubAnswer{status: status, body: body}
}

// refuseInstallation makes the stand-in answer 404 to the installation lookup, as GitHub does for a
// repository the App is not installed on: the token mint fails.
func (rig *repairRig) refuseInstallation() {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	rig.noInstall = true
}

// callers are the caller kinds the step's client counted its calls under, in order.
func (rig *repairRig) callers() []string {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	var callers []string
	for _, call := range rig.calls {
		callers = append(callers, call.Caller)
	}
	return callers
}

// ciReads are the requests of the stand-in that read a CI object: every request but the
// installation lookup and the token mint.
func (rig *repairRig) ciReads() []githubtest.Request {
	var reads []githubtest.Request
	for _, r := range rig.gh.Requests() {
		if !strings.HasSuffix(r.Path, "/installation") && !strings.HasSuffix(r.Path, "/access_tokens") {
			reads = append(reads, r)
		}
	}
	return reads
}

// paths are the paths of the CI reads, in order, each with its page where it has one.
func (rig *repairRig) paths() []string {
	var paths []string
	for _, r := range rig.ciReads() {
		path := r.Method + " " + r.Path
		if strings.Contains(r.Query, "page=") {
			path += "?" + r.Query
		}
		paths = append(paths, path)
	}
	return paths
}

// pass runs one pass of the step at the moment at, and waits until the intake has applied every
// message on the stream.
func (rig *repairRig) pass(at time.Time) {
	rig.t.Helper()
	rig.clock.set(at)
	rig.step.Run(context.Background(), time.Now().Add(time.Minute))
	rig.settle()
}

// settle waits until the intake has applied every message the stream holds.
func (rig *repairRig) settle() {
	rig.t.Helper()
	info, err := rig.js.StreamInfo(bus.Stream)
	if err != nil {
		rig.t.Fatalf("read %s: %v", bus.Stream, err)
	}
	if info.State.LastSeq > 0 {
		rig.awaitAckFloor(info.State.LastSeq)
	}
}

// deliver publishes GitHub's delivery of kind with body and waits until the intake applied it;
// it answers the delivery's publish time.
func (rig *repairRig) deliver(kind, id, body string) time.Time {
	rig.t.Helper()
	seq := rig.publishDelivery(kind, id, body)
	rig.awaitAckFloor(seq)
	msg, err := rig.js.GetMsg(bus.Stream, seq)
	if err != nil {
		rig.t.Fatalf("read message %d: %v", seq, err)
	}
	return msg.Time.UTC()
}

// openHead makes sha the current head of open pull request number.
func (rig *repairRig) openHead(number int, sha string) {
	rig.t.Helper()
	if _, err := rig.pool.Exec(context.Background(), `insert into pull_request_heads (repo, number, head_sha, state, event_at)
		values ($1, $2, $3, 'open', now())`, repairRepo, number, sha); err != nil {
		rig.t.Fatalf("open pull request %d at %s: %v", number, sha, err)
	}
}

// githubTime is t as GitHub spells a time.
func githubTime(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// nullable is s as a JSON string, null where it is empty.
func nullable(s string) string {
	if s == "" {
		return "null"
	}
	return fmt.Sprintf("%q", s)
}

// runSeed is a check run as GitHub's REST answer and delivery carry it.
type runSeed struct {
	id, suite, app     int64
	sha                string
	status, conclusion string
	at                 time.Time
}

// json is the run's object: name job-<id>, of the workflow run suite+1000 at GitHub Actions' URL,
// of App app (otherRepairAppID for 0, so a test meets GitHub Actions' needs only where it names it).
func (s runSeed) json() string {
	app := s.app
	if app == 0 {
		app = otherRepairAppID
	}
	completed := "null"
	if s.status == "completed" {
		completed = fmt.Sprintf("%q", githubTime(s.at))
	}
	return fmt.Sprintf(`{"id":%d,"name":"job-%d","head_sha":%q,"status":%q,"conclusion":%s,"started_at":%q,`+
		`"completed_at":%s,"html_url":"https://github.com/%s/actions/runs/%d/job/%d","app":{"id":%d,"slug":"app-%d"},`+
		`"check_suite":{"id":%d},"output":{"title":null,"summary":null}}`,
		s.id, s.id, s.sha, s.status, nullable(s.conclusion), githubTime(s.at), completed, repairRepo, s.suite+1000, s.id,
		app, app, s.suite)
}

// delivery is GitHub's check_run delivery of the run.
func (s runSeed) delivery(action string) string {
	return fmt.Sprintf(`{"action":%q,"check_run":%s,"repository":{"id":%d,"full_name":%q}}`, action, s.json(), repairRepoID, repairRepo)
}

// suiteSeed is a check suite as GitHub's REST answer and delivery carry it.
type suiteSeed struct {
	id, app            int64
	sha                string
	status, conclusion string
	latest             int
	updated            time.Time
}

func (s suiteSeed) json() string {
	app := s.app
	if app == 0 {
		app = otherRepairAppID
	}
	return fmt.Sprintf(`{"id":%d,"head_sha":%q,"head_branch":"feature","status":%q,"conclusion":%s,`+
		`"app":{"id":%d,"slug":"app-%d"},"latest_check_runs_count":%d,"updated_at":%q,"pull_requests":[{"number":1}]}`,
		s.id, s.sha, s.status, nullable(s.conclusion), app, app, s.latest, githubTime(s.updated))
}

func (s suiteSeed) delivery(action string) string {
	return fmt.Sprintf(`{"action":%q,"check_suite":%s,"repository":{"id":%d,"full_name":%q}}`, action, s.json(), repairRepoID, repairRepo)
}

// attemptSeed is a workflow run's attempt as GitHub's REST answer and delivery carry it.
type attemptSeed struct {
	run, suite         int64
	attempt            int
	sha                string
	status, conclusion string
	started, updated   time.Time
}

func (s attemptSeed) json() string {
	return fmt.Sprintf(`{"id":%d,"run_attempt":%d,"check_suite_id":%d,"head_sha":%q,"head_branch":"feature",`+
		`"event":"pull_request","path":".github/workflows/ci.yaml","status":%q,"conclusion":%s,"run_started_at":%q,"updated_at":%q}`,
		s.run, s.attempt, s.suite, s.sha, s.status, nullable(s.conclusion), githubTime(s.started), githubTime(s.updated))
}

func (s attemptSeed) delivery(action string) string {
	return fmt.Sprintf(`{"action":%q,"workflow_run":%s,"repository":{"id":%d,"full_name":%q,"default_branch":"main"}}`,
		action, s.json(), repairRepoID, repairRepo)
}

// jobDelivery is GitHub's workflow_job delivery of job id (its check run's id) of run's attempt.
func jobDelivery(id, run int64, attempt int, sha, status string, at time.Time) string {
	conclusion, completed := "null", "null"
	if status == "completed" {
		conclusion, completed = `"success"`, fmt.Sprintf("%q", githubTime(at))
	}
	return fmt.Sprintf(`{"action":%q,"workflow_job":{"id":%d,"run_id":%d,"run_attempt":%d,"head_sha":%q,"status":%q,`+
		`"conclusion":%s,"started_at":%q,"completed_at":%s},"repository":{"id":%d,"full_name":%q}}`,
		status, id, run, attempt, sha, status, conclusion, githubTime(at), completed, repairRepoID, repairRepo)
}

// runRead is the path of the read of check run id.
func runRead(id int64) string { return fmt.Sprintf("GET /repos/%s/check-runs/%d", repairRepo, id) }

// suiteRead is the path of the read of check suite id.
func suiteRead(id int64) string { return fmt.Sprintf("GET /repos/%s/check-suites/%d", repairRepo, id) }

// listingPage is the path of page n of suite id's runs listing.
func listingPage(id int64, n int) string {
	return fmt.Sprintf("GET /repos/%s/check-suites/%d/check-runs?page=%d", repairRepo, id, n)
}

// storedRunFacts is what the record holds of check run id: whether it holds a row, whether that row
// is a stub, its status, its read status, and whether it is gone.
type storedRunFacts struct {
	held, stub, gone bool
	status           string
	readStatus       *int32
	readAt           *time.Time
}

func (rig *repairRig) storedRun(id int64) storedRunFacts {
	rig.t.Helper()
	var f storedRunFacts
	err := rig.pool.QueryRow(context.Background(), `select true, stub, gone, coalesce(status, ''), read_status, read_at
		from ci_check_runs where check_run_id = $1`, id).Scan(&f.held, &f.stub, &f.gone, &f.status, &f.readStatus, &f.readAt)
	if err != nil && !strings.Contains(err.Error(), "no rows") {
		rig.t.Fatalf("read check run %d: %v", id, err)
	}
	return f
}

// storedSuite is storedRunFacts for check suite id.
func (rig *repairRig) storedSuite(id int64) storedRunFacts {
	rig.t.Helper()
	var f storedRunFacts
	err := rig.pool.QueryRow(context.Background(), `select true, stub, gone, coalesce(status, ''), read_status, read_at
		from ci_check_suites where check_suite_id = $1`, id).Scan(&f.held, &f.stub, &f.gone, &f.status, &f.readStatus, &f.readAt)
	if err != nil && !strings.Contains(err.Error(), "no rows") {
		rig.t.Fatalf("read check suite %d: %v", id, err)
	}
	return f
}

// head is the record of the head sha.
func (rig *repairRig) head(sha string) cievents.Head {
	rig.t.Helper()
	head, err := cievents.Read(context.Background(), rig.pool, repairRepo, sha)
	if err != nil {
		rig.t.Fatalf("read the record of %s: %v", sha, err)
	}
	return head
}

// gapReasons are the reasons of the head's gaps of suite id (every gap for 0).
func gapReasons(head cievents.Head, suite int64) []string {
	var reasons []string
	for _, gap := range head.Missing {
		if suite == 0 || gap.SuiteID == suite {
			reasons = append(reasons, gap.Reason)
		}
	}
	return reasons
}

// answerCount is the value of envoy_dispatch_ci_repair_answers_total for need and result, "" where the
// registry holds no such sample.
func (rig *repairRig) answerCount(need, result string) string {
	return rig.metricValue("envoy_dispatch_ci_repair_answers_total", fmt.Sprintf(`need="%s"`, need), fmt.Sprintf(`result="%s"`, result))
}

// repairMessages are the payloads of the stream's messages on the repair subject, oldest first.
func (rig *repairRig) repairMessages() []map[string]json.RawMessage {
	rig.t.Helper()
	info, err := rig.js.StreamInfo(bus.Stream)
	if err != nil {
		rig.t.Fatalf("read %s: %v", bus.Stream, err)
	}
	var payloads []map[string]json.RawMessage
	for seq := info.State.FirstSeq; seq <= info.State.LastSeq && info.State.LastSeq > 0; seq++ {
		msg, err := rig.js.GetMsg(bus.Stream, seq)
		if err != nil || msg.Subject != contracts.GithubCIRepairSubject("octo-org", "octo-repo") {
			continue
		}
		var envelope contracts.Envelope
		if err := json.Unmarshal(msg.Data, &envelope); err != nil {
			rig.t.Fatalf("decode repair message %d: %v", seq, err)
		}
		payload := map[string]json.RawMessage{}
		if err := json.Unmarshal([]byte(envelope.Payload), &payload); err != nil {
			rig.t.Fatalf("decode repair payload %d: %v", seq, err)
		}
		payloads = append(payloads, payload)
	}
	return payloads
}

// gaveUpLogs are the step's give-up log lines, each as "<kind> <object_id>".
func (rig *repairRig) gaveUpLogs() []string {
	var lines []string
	for _, record := range loggedRecords(rig.stepLogs) {
		if record["msg"] == "dispatch ci repair: gave up" {
			lines = append(lines, fmt.Sprintf("%v %v", record["kind"], record["object_id"]))
		}
	}
	return lines
}
