package cireconcile

import (
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
)

var expiryCensusRoutes = [...]string{
	installationRoute, tokenRoute, repositoryRoute, pullRoute, checkRunsRoute,
	checkSuitesRoute, statusRoute, workflowRunsRoute, runJobsRoute, graphQLRoute,
}

const (
	expiryCensusHeads     = 40
	expiryCensusChanged   = 15
	expiryCensusMaxPasses = 8
	expiryCensusMintHeads = UnreadPerPass + 100
	expiryCensusMintPath  = "/app/installations/1/access_tokens"
	expiryCensusRunAt     = "2026-11-05T04:01:00Z"
)

// TestExpiryReadRequestsPerPath counts the fake's HTTP response status because
// its request log cannot distinguish a 304 from a conditional request that got a 200.
func TestExpiryReadRequestsPerPath(t *testing.T) {
	requestPath := os.Getenv("REQUEST_CENSUS_OUT")
	if requestPath == "" {
		t.Skip("set REQUEST_CENSUS_OUT to collect the expiry request census")
	}
	requests := openExpiryCensus(t, requestPath)
	var repairs *os.File
	if path := os.Getenv("REPAIR_CENSUS_OUT"); path != "" {
		repairs = openExpiryCensus(t, path)
	}
	planted := os.Getenv("REQUEST_CENSUS_PLANT") == "1"

	// Not parallel: the scenarios append to the same census files.
	for _, scenario := range []string{"successive", "wave", "closure", "replacement", "restart", "restart_busy", "mint_failure", "mint_failure_waiting"} {
		t.Run(scenario, func(t *testing.T) {
			h := newHarness(t, verdictAppID)
			h.github.setGrant(map[string]string{
				"actions": "read", "checks": "read", "contents": "read", "metadata": "read",
				"pull_requests": "read", "statuses": "read",
			})
			traffic := newExpiryCensusTraffic(h, scenario, planted)
			h.besideAListenerThatMarksRecords()
			switch scenario {
			case "successive":
				runSuccessiveExpiryCensus(h, traffic, planted)
			case "mint_failure", "mint_failure_waiting":
				runMintFailureExpiryCensus(h, scenario == "mint_failure_waiting")
			default:
				runExpiryWaveCensus(h, traffic, repairs, scenario, planted)
			}
			traffic.writeRows(h, requests, scenario)
		})
	}
}

func openExpiryCensus(t *testing.T, path string) *os.File {
	t.Helper()
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := file.Close(); err != nil {
			t.Error(err)
		}
	})
	return file
}

type expiryCensusReply struct {
	route, uri, etag string
	status           int
}

type expiryCensusTraffic struct {
	server  *httptest.Server
	mu      sync.Mutex
	replies []expiryCensusReply
}

func newExpiryCensusTraffic(h *harness, scenario string, planted bool) *expiryCensusTraffic {
	h.t.Helper()
	traffic := &expiryCensusTraffic{}
	var change sync.Once
	first := head(1)
	traffic.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if planted && r.Method == http.MethodGet {
			switch {
			case scenario == "successive" && r.URL.Path == runsOf(first) && r.Header.Get("If-None-Match") != "":
				change.Do(func() {
					r = r.Clone(r.Context())
					r.Header.Del("If-None-Match")
				})
			case scenario == "closure" && r.URL.Path == suitesOf(first):
				change.Do(func() {
					r = r.Clone(r.Context())
					r.URL.Path = "/repos/" + gitHubRepository + "/actions/runs/1/jobs"
					r.URL.RawPath = ""
					r.RequestURI = r.URL.RequestURI()
				})
			}
		}
		_, route := h.github.mux.Handler(r)
		answer := httptest.NewRecorder()
		answer.Header().Set("Content-Type", "application/json")
		h.github.serve(answer, r)
		traffic.mu.Lock()
		traffic.replies = append(traffic.replies, expiryCensusReply{
			route: route, uri: r.URL.RequestURI(), status: answer.Code, etag: answer.Header().Get("ETag"),
		})
		traffic.mu.Unlock()
		maps.Copy(w.Header(), answer.Header())
		w.WriteHeader(answer.Code)
		if _, err := io.Copy(w, answer.Body); err != nil {
			h.t.Errorf("send the fake GitHub response to %s: %v", r.URL.RequestURI(), err)
		}
	}))
	h.t.Cleanup(traffic.server.Close)
	traffic.connect(h)
	return traffic
}

func (traffic *expiryCensusTraffic) connect(h *harness) {
	h.reconciler.GitHub = h.github.clientAt(traffic.server.URL, h.reconciler.Limits)
}

func (traffic *expiryCensusTraffic) checkRunReplies() []expiryCensusReply {
	traffic.mu.Lock()
	defer traffic.mu.Unlock()
	var runs []expiryCensusReply
	for _, reply := range traffic.replies {
		if reply.route == checkRunsRoute {
			runs = append(runs, reply)
		}
	}
	return runs
}

func (traffic *expiryCensusTraffic) repeatCheckRun(h *harness) {
	h.t.Helper()
	runs := traffic.checkRunReplies()
	if len(runs) == 0 || runs[0].etag == "" {
		h.t.Fatal("the first expiry pass returned no check-run ETag to replay after restart")
	}
	request, err := http.NewRequestWithContext(h.ctx, http.MethodGet, traffic.server.URL+runs[0].uri, nil)
	if err != nil {
		h.t.Fatal(err)
	}
	request.Header.Set("If-None-Match", runs[0].etag)
	response, err := traffic.server.Client().Do(request)
	if err != nil {
		h.t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusNotModified {
		h.t.Fatalf("the planted repeat returned %d, want 304", response.StatusCode)
	}
}

func (traffic *expiryCensusTraffic) writeRows(h *harness, file *os.File, scenario string) {
	h.t.Helper()
	traffic.mu.Lock()
	defer traffic.mu.Unlock()
	if got, want := len(traffic.replies), h.github.count(); got != want || got == 0 {
		h.t.Fatalf("recorded %d responses to %d fake GitHub requests, want complete coverage", got, want)
	}
	type count struct{ charged, total int }
	counts := make(map[string]count, len(expiryCensusRoutes))
	for _, route := range expiryCensusRoutes {
		counts[route] = count{}
	}
	for _, reply := range traffic.replies {
		value, known := counts[reply.route]
		if !known {
			h.t.Fatalf("no census row for fake GitHub route %q at %s", reply.route, reply.uri)
		}
		value.total++
		if reply.status != http.StatusNotModified {
			value.charged++
		}
		counts[reply.route] = value
	}
	for _, route := range expiryCensusRoutes {
		value := counts[route]
		if _, err := fmt.Fprintf(file, "row=%s\tpath=%s\tcharged=%d\ttotal=%d\n", scenario, route, value.charged, value.total); err != nil {
			h.t.Fatal(err)
		}
	}
}

func runSuccessiveExpiryCensus(h *harness, traffic *expiryCensusTraffic, planted bool) {
	h.t.Helper()
	pull := head(1)
	h.listHeads(pull)
	h.post("check_run", webhookFor("check_run", runAt(pull, 1, "ci-ok", "completed", "success", "2026-11-05T03:01:00Z"), pull.number), "census-webhook")
	h.pass()
	if h.ciReadSHA(gitHubRepository, pull.number) != pull.sha {
		h.t.Fatal("the initial webhook did not produce a stamped head")
	}
	setExpiryCensusRun(h, pull)
	for read := 1; read <= 2; read++ {
		h.expireRecord(gitHubRepository, pull.number, pull.sha)
		h.pass()
		if !expiryCensusRepaired(h, pull) {
			h.t.Fatalf("expiry read %d did not record the failed check", read)
		}
	}
	wantSecond := http.StatusNotModified
	if planted {
		wantSecond = http.StatusOK
	}
	runs := traffic.checkRunReplies()
	if len(runs) != 2 || runs[0].status != http.StatusOK || runs[1].status != wantSecond {
		h.t.Fatalf("check-run replies = %+v, want first 200 and second %d", runs, wantSecond)
	}
}

func runExpiryWaveCensus(h *harness, traffic *expiryCensusTraffic, repairs *os.File, scenario string, planted bool) {
	h.t.Helper()
	h.storeHeads(gitHubRepository, 1, expiryCensusHeads, true, `now() - interval '1 hour' + make_interval(secs => n)`)
	pulls := heads(expiryCensusHeads)
	for _, pull := range pulls {
		setExpiryCensusRun(h, pull)
	}
	unchanged, changed := pulls[:expiryCensusHeads-expiryCensusChanged], pulls[expiryCensusHeads-expiryCensusChanged:]
	issues := make(map[int64]string, len(changed))
	if scenario == "closure" || scenario == "replacement" {
		for _, pull := range changed {
			issues[pull.number] = h.issueInRepository(gitHubRepository, pull.number)
		}
	}
	mark := h.lastMark()
	h.pass()
	if len(issues) != 0 {
		writeExpiryCensusRepairs(h, repairs, scenario, "before", changed, issues, mark)
	}

	switch scenario {
	case "closure":
		closed := h.exec(`update pull_request_heads set state = 'closed' where repo = $1 and number between $2 and $3`,
			gitHubRepository, changed[0].number, changed[len(changed)-1].number)
		if closed.RowsAffected() != expiryCensusChanged {
			h.t.Fatalf("closed %d pull requests, want %d", closed.RowsAffected(), expiryCensusChanged)
		}
	case "replacement":
		for i, pull := range changed {
			replacement := head(pull.number + 1000)
			replacement.number = pull.number
			if err := h.pushTo(gitHubRepository, pull.number, pull.sha, replacement.sha); err != nil {
				h.t.Fatalf("replace the head of pull request %d: %v", pull.number, err)
			}
			updated := h.exec(`update pull_request_heads set event_at = now() - interval '20 minutes' where repo = $1 and number = $2 and head_sha = $3`,
				gitHubRepository, replacement.number, replacement.sha)
			if updated.RowsAffected() != 1 {
				h.t.Fatalf("the replacement of pull request %d did not become current", pull.number)
			}
			setExpiryCensusRun(h, replacement)
			changed[i] = replacement
		}
	case "restart", "restart_busy":
		h.restart()
		traffic.connect(h)
		if scenario == "restart_busy" {
			busy := head(expiryCensusHeads + 1)
			h.listHeads(busy)
			setExpiryCensusRun(h, busy)
			pulls = append(pulls, busy)
		} else if planted {
			traffic.repeatCheckRun(h)
		}
	}

	followup := scenario == "replacement" || scenario == "restart" || scenario == "restart_busy"
	for pass := 1; pass < expiryCensusMaxPasses && (followup || expiryCensusDue(h) != 0); pass++ {
		followup = false
		h.pass()
	}
	if due := expiryCensusDue(h); due != 0 {
		h.t.Errorf("%d heads still due after %d passes", due, expiryCensusMaxPasses)
	}
	if len(issues) != 0 {
		writeExpiryCensusRepairs(h, repairs, scenario, "end", changed, issues, mark)
	} else {
		unchanged = pulls
	}
	for _, pull := range unchanged {
		if !expiryCensusRepaired(h, pull) {
			h.t.Errorf("pull request %d has no repaired record for %s after the wave", pull.number, pull.sha)
		}
	}
}

func runMintFailureExpiryCensus(h *harness, waiting bool) {
	h.t.Helper()
	h.storeHeads(gitHubRepository, 1, expiryCensusMintHeads, true, `now() - interval '30 minutes' - make_interval(secs => n)`)
	if waiting {
		h.exec(`update pull_request_heads set ci_read_version = 0 where repo = $1 and number between 1 and $2`, gitHubRepository, expiryCensusMintHeads)
	}
	h.github.answerStatus(expiryCensusMintPath, http.StatusBadGateway)
	h.pass()
}

func expiryCensusDue(h *harness) int {
	h.t.Helper()
	var due int
	if err := h.pool.QueryRow(h.ctx, `select count(*) from pull_request_heads
		where repo = $1 and number between 1 and $2
		  and (state = 'open' or (ci_read_sha = head_sha and ci_read_version = 0))
		  and (ci_record_expires_at is null or ci_record_expires_at <= now())`, gitHubRepository, expiryCensusHeads+1).Scan(&due); err != nil {
		h.t.Fatal(err)
	}
	return due
}

func setExpiryCensusRun(h *harness, pull fakePull) {
	h.github.setCheckRuns(gitHubRepository, pull.sha, runAt(pull, 1, "ci-ok", "completed", "failure", expiryCensusRunAt))
}

func expiryCensusRepaired(h *harness, pull fakePull) bool {
	state := h.stateAt(gitHubRepository, pull.number, pull.sha)
	return state != nil && state.Checks["ci-ok"].Conclusion == "failure" && state.Checks["ci-ok"].CheckRunID == 1
}

func writeExpiryCensusRepairs(h *harness, file *os.File, scenario, phase string, pulls []fakePull, issues map[int64]string, mark int64) {
	h.t.Helper()
	if file == nil {
		return
	}
	marks := h.marksSince(mark)
	for _, pull := range pulls {
		repaired, marked := 0, 0
		if expiryCensusRepaired(h, pull) {
			repaired = 1
		}
		if marks[issues[pull.number]] > 0 {
			marked = 1
		}
		if _, err := fmt.Fprintf(file, "outcome=%s\tpr=%d\tphase=%s\trepaired=%d\tmarked=%d\n", scenario, pull.number, phase, repaired, marked); err != nil {
			h.t.Fatal(err)
		}
	}
}
