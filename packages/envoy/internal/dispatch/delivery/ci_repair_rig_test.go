package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/testnatsstream"
)

const (
	repairRepo       = "octo-org/octo-repo"
	repairRepoID     = 1
	repairUserAgent  = "envoy-dispatch-ci-repair"
	actionsAppID     = 15368
	otherRepairAppID = 9999
)

func repairSHA(n int) string { return fmt.Sprintf("%040x", 0xc0000000+n) }

type gitHubAnswer struct {
	status int
	body   string
}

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
		githubapp.WithUserAgent(repairUserAgent), githubapptest.WithRequestDeadline(githubtest.RequestDeadlineAtTheGiveUp(t)))
	if err != nil {
		t.Fatalf("new GitHub client: %v", err)
	}
	busClient, err := envoybustest.Connect([]string{rig.url})
	if err != nil {
		t.Fatalf("connect the repair's bus client: %v", err)
	}
	t.Cleanup(func() { envoybustest.Close(t, busClient) })
	rig.publisher = &lanerepair.Publisher{GitHub: client, Bus: busClient, Readers: cievents.Readers(), Now: rig.clock.Now, RawStream: testnatsstream.NotificationsStream}
	rig.step = rig.newStep()
	return rig
}

func (rig *repairRig) newStep() *cievents.RepairStep {
	step := cievents.NewRepairStep(rig.pool, rig.publisher, cievents.DefaultWaits, slog.New(slog.NewJSONHandler(rig.stepLogs, nil)), metrics.New())
	step.Now = rig.clock.Now
	return step
}

func (rig *repairRig) noteStatusRead(read statusRead) {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	rig.statusReads = append(rig.statusReads, read)
}

var (
	commitCheckRuns = regexp.MustCompile(`/commits/([0-9a-f]{40})/check-runs$`)
	aliasedField    = regexp.MustCompile(`(\w+):(repository|object|context)\(`)
)

func (rig *repairRig) statusesOf(query string, variables map[string]string) []byte {
	data := map[string]any{}
	var repository, contexts map[string]any
	var read statusRead
	for _, field := range aliasedField.FindAllStringSubmatch(query, -1) {
		switch alias := field[1]; field[2] {
		case "repository":
			read.Owner, read.Repo = variables["o"+alias[1:]], variables["n"+alias[1:]]
			repository = map[string]any{}
			data[alias] = repository
		case "object":
			read.SHA, contexts = variables[alias], map[string]any{}
			repository[alias] = map[string]any{"status": contexts}
		case "context":
			read.Context = variables[alias]
			rig.noteStatusRead(read)
			contexts[alias] = rig.statusContext(read.Context)
		}
	}
	body, err := json.Marshal(map[string]any{"data": data})
	if err != nil {
		rig.t.Errorf("answer a query for several statuses: %v", err)
	}
	return body
}

func (rig *repairRig) statusContext(name string) json.RawMessage {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	var single struct {
		Data struct {
			Repository struct {
				Object struct {
					Status struct {
						Context json.RawMessage `json:"context"`
					} `json:"status"`
				} `json:"object"`
			} `json:"repository"`
		} `json:"data"`
	}
	if a := rig.answers["graphql "+name]; a.status != http.StatusOK || json.Unmarshal([]byte(a.body), &single) != nil {
		return nil
	}
	return single.Data.Repository.Object.Status.Context
}

func (rig *repairRig) checkRunsOf(sha string, query url.Values) (list gitHubAnswer, ok bool) {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	byID := map[int64]json.RawMessage{}
	for key, a := range rig.answers {
		var run struct {
			ID      int64  `json:"id"`
			HeadSHA string `json:"head_sha"`
		}
		if strings.HasPrefix(key, "GET /repos/"+repairRepo+"/check-runs/") && a.status == http.StatusOK &&
			json.Unmarshal([]byte(a.body), &run) == nil && run.HeadSHA == sha {
			byID[run.ID] = json.RawMessage(a.body)
		}
	}
	page, _ := strconv.Atoi(query.Get("page"))
	size, _ := strconv.Atoi(query.Get("per_page"))
	runs := []json.RawMessage{}
	for i, id := range slices.Backward(slices.Sorted(maps.Keys(byID))) {
		if before := len(byID) - 1 - i; before >= (page-1)*size && before < page*size {
			runs = append(runs, byID[id])
		}
	}
	body, err := json.Marshal(map[string]any{"total_count": len(byID), "check_runs": runs})
	if err != nil {
		rig.t.Errorf("list the check runs of %s: %v", sha, err)
	}
	return gitHubAnswer{status: http.StatusOK, body: string(body)}, len(byID) != 0
}

func (rig *repairRig) answer(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && r.URL.Path == "/rate_limit" {
		reset := time.Now().Add(time.Hour).Unix()
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"resources":{"core":{"limit":15000,"used":1,"remaining":14999,"reset":%d},"graphql":{"limit":12500,"used":1,"remaining":12499,"reset":%d}}}`, reset, reset)
		return
	}
	key := r.Method + " " + r.URL.Path
	if page := r.URL.Query().Get("page"); page != "" {
		key += "?page=" + page
	}
	if strings.HasSuffix(r.URL.Path, "/graphql") {
		body, _ := io.ReadAll(r.Body)
		var request struct {
			Query     string            `json:"query"`
			Variables map[string]string `json:"variables"`
		}
		_ = json.Unmarshal(body, &request)
		name, single := request.Variables["context"]
		if !single {
			if rig.beforeAnswer != nil {
				rig.beforeAnswer("graphql")
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(rig.statusesOf(request.Query, request.Variables))
			return
		}
		rig.noteStatusRead(statusRead{request.Variables["owner"], request.Variables["name"], request.Variables["oid"], name})
		key = "graphql " + name
	}
	if rig.beforeAnswer != nil {
		rig.beforeAnswer(key)
	}
	rig.mu.Lock()
	a, ok := rig.answers[key]
	rig.mu.Unlock()
	if commit := commitCheckRuns.FindStringSubmatch(r.URL.Path); !ok && commit != nil {
		a, ok = rig.checkRunsOf(commit[1], r.URL.Query())
	}
	if !ok {
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(a.status)
	_, _ = w.Write([]byte(a.body))
}

func (rig *repairRig) set(key string, status int, body string) {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	rig.answers[key] = gitHubAnswer{status: status, body: body}
}

func (rig *repairRig) refuseInstallation() {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	rig.noInstall = true
}

func (rig *repairRig) callers() []string {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	var callers []string
	for _, call := range rig.calls {
		callers = append(callers, call.Caller)
	}
	return callers
}

func (rig *repairRig) ciReads() []githubtest.Request {
	var reads []githubtest.Request
	for _, r := range rig.gh.Requests() {
		if !strings.HasSuffix(r.Path, "/installation") && !strings.HasSuffix(r.Path, "/access_tokens") && r.Path != "/rate_limit" {
			reads = append(reads, r)
		}
	}
	return reads
}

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

func (rig *repairRig) pass(at time.Time) {
	rig.t.Helper()
	rig.clock.set(at)
	rig.step.Run(context.Background(), time.Now().Add(time.Minute))
	rig.settle()
}

func (rig *repairRig) settle() {
	rig.t.Helper()
	info, err := rig.js.StreamInfo(testnatsstream.NotificationsStream)
	if err != nil {
		rig.t.Fatalf("read %s: %v", testnatsstream.NotificationsStream, err)
	}
	if info.State.LastSeq > 0 {
		rig.awaitAckFloor(info.State.LastSeq)
	}
}

func (rig *repairRig) deliver(kind, id, body string) time.Time {
	rig.t.Helper()
	seq := rig.publishDelivery(kind, id, body)
	rig.awaitAckFloor(seq)
	msg, err := rig.js.GetMsg(testnatsstream.NotificationsStream, seq)
	if err != nil {
		rig.t.Fatalf("read message %d: %v", seq, err)
	}
	return msg.Time.UTC()
}

func (rig *repairRig) openHead(number int, sha string) {
	rig.t.Helper()
	if _, err := rig.pool.Exec(context.Background(), `insert into pull_request_heads (repo, number, head_sha, state, event_at)
		values ($1, $2, $3, 'open', now())`, repairRepo, number, sha); err != nil {
		rig.t.Fatalf("open pull request %d at %s: %v", number, sha, err)
	}
}

func githubTime(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func nullable(s string) string {
	if s == "" {
		return "null"
	}
	return fmt.Sprintf("%q", s)
}

type runSeed struct {
	id, suite, app     int64
	sha                string
	status, conclusion string
	at                 time.Time
}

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

func (s runSeed) delivery(action string) string {
	return fmt.Sprintf(`{"action":%q,"check_run":%s,"repository":{"id":%d,"full_name":%q}}`, action, s.json(), repairRepoID, repairRepo)
}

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

func jobDelivery(id, run int64, attempt int, sha, status string, at time.Time) string {
	conclusion, completed := "null", "null"
	if status == "completed" {
		conclusion, completed = `"success"`, fmt.Sprintf("%q", githubTime(at))
	}
	return fmt.Sprintf(`{"action":%q,"workflow_job":{"id":%d,"run_id":%d,"run_attempt":%d,"head_sha":%q,"status":%q,`+
		`"conclusion":%s,"started_at":%q,"completed_at":%s},"repository":{"id":%d,"full_name":%q}}`,
		status, id, run, attempt, sha, status, conclusion, githubTime(at), completed, repairRepoID, repairRepo)
}

func runRead(id int64) string { return fmt.Sprintf("GET /repos/%s/check-runs/%d", repairRepo, id) }

func suiteRead(id int64) string { return fmt.Sprintf("GET /repos/%s/check-suites/%d", repairRepo, id) }

func listingPage(id int64, n int) string {
	return fmt.Sprintf("GET /repos/%s/check-suites/%d/check-runs?page=%d", repairRepo, id, n)
}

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

func (rig *repairRig) head(sha string) cievents.Head {
	rig.t.Helper()
	head, err := cievents.Read(context.Background(), rig.pool, repairRepo, sha)
	if err != nil {
		rig.t.Fatalf("read the record of %s: %v", sha, err)
	}
	return head
}

func gapReasons(head cievents.Head, suite int64) []string {
	var reasons []string
	for _, gap := range head.Missing {
		if suite == 0 || gap.SuiteID == suite {
			reasons = append(reasons, gap.Reason)
		}
	}
	return reasons
}

func (rig *repairRig) answerCount(need, result string) string {
	return rig.metricValue("envoy_dispatch_ci_repair_answers_total", fmt.Sprintf(`need="%s"`, need), fmt.Sprintf(`result="%s"`, result))
}

func (rig *repairRig) repairMessages() []map[string]json.RawMessage {
	rig.t.Helper()
	info, err := rig.js.StreamInfo(testnatsstream.NotificationsStream)
	if err != nil {
		rig.t.Fatalf("read %s: %v", testnatsstream.NotificationsStream, err)
	}
	var payloads []map[string]json.RawMessage
	for seq := info.State.FirstSeq; seq <= info.State.LastSeq && info.State.LastSeq > 0; seq++ {
		msg, err := rig.js.GetMsg(testnatsstream.NotificationsStream, seq)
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

func (rig *repairRig) gaveUpLogs() []string {
	var lines []string
	for _, record := range loggedRecords(rig.stepLogs) {
		if record["msg"] == "dispatch ci repair: gave up" {
			lines = append(lines, fmt.Sprintf("%v %v", record["kind"], record["object_id"]))
		}
	}
	return lines
}
