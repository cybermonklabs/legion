package delivery

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type windowTestCI struct {
	mu      sync.Mutex
	head    cievents.Head
	present bool
	err     error
	during  func()
}

func (c *windowTestCI) Read(context.Context, string, string) (cievents.Head, error) {
	c.mu.Lock()
	during := c.during
	c.mu.Unlock()
	if during != nil {
		during()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.present {
		return cievents.Head{}, c.err
	}
	head := c.head
	if head.Runs == nil {
		head = windowGreenRecord
	}
	head.Known = true
	return head, c.err
}

func (c *windowTestCI) set(head cievents.Head, present bool, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.head, c.present, c.err = head, present, err
}

var windowGreenRecord = cievents.Head{Known: true, Generation: 1, Runs: []cievidence.CheckRun{
	{ID: 1, Name: "ci-ok", AppID: 15368, CheckSuiteID: 1, Status: cievidence.RunCompleted, Conclusion: cievidence.ConclusionSuccess, StartedAt: windowRunStart},
	{ID: 2, Name: "CodeQL", AppID: 15368, CheckSuiteID: 2, Status: cievidence.RunCompleted, Conclusion: cievidence.ConclusionSuccess, StartedAt: windowRunStart}}}

type windowTestPageCI struct {
	read      func(string) (cievents.Head, error)
	readHeads func([]cievents.HeadRef) ([]cievents.Head, error)
}

func (c windowTestPageCI) Read(_ context.Context, _ string, head string) (cievents.Head, error) {
	return c.read(head)
}

func (c windowTestPageCI) ReadHeads(_ context.Context, heads []cievents.HeadRef) ([]cievents.Head, error) {
	return c.readHeads(heads)
}

func TestWindowReconcileChecksEachOpenPageAndFallsBackForAnIncompleteRead(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	for _, tc := range []struct {
		name      string
		fallback  []string
		wantCause string
	}{
		{name: "current"},
		{name: "stale", fallback: []string{"head-7"}},
		{name: "missing", fallback: []string{"head-7"}},
		{name: "unreadable", fallback: []string{"head-7", "head-8"}, wantCause: "the read of its head's CI record failed: individual CI read refused"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r, fake := newWindowTestReconcile(t, nil)
			seedWindowHead(t, ctx, r.pool, repo, 8, "main")
			fake.mu.Lock()
			fake.pulls = append(fake.pulls, windowTestPull(8, "main"))
			fake.mu.Unlock()
			var individual []string
			pages := 0
			r.ci = windowTestPageCI{
				read: func(head string) (cievents.Head, error) {
					individual = append(individual, head)
					if tc.name == "unreadable" && head == "head-7" {
						return cievents.Head{}, errors.New("individual CI read refused")
					}
					return windowGreenRecord, nil
				},
				readHeads: func(heads []cievents.HeadRef) ([]cievents.Head, error) {
					pages++
					if want := []cievents.HeadRef{{Repo: repo, SHA: "head-7"}, {Repo: repo, SHA: "head-8"}}; !slices.Equal(heads, want) {
						t.Fatalf("read page heads %+v, want %+v", heads, want)
					}
					first := windowGreenRecord
					switch tc.name {
					case "stale":
						if _, err := r.pool.Exec(ctx, `insert into ci_head_evidence (repo, head_sha, generation) values ($1, 'head-7', 1)`, repo); err != nil {
							t.Fatal(err)
						}
						first.Runs = slices.Clone(first.Runs)
						first.Runs[0].Conclusion = cievidence.ConclusionFailure
					case "missing":
						first = cievents.Head{}
					case "unreadable":
						return nil, errors.New("page CI read refused")
					}
					return []cievents.Head{first, windowGreenRecord}, nil
				},
			}
			if err := r.Pass(ctx); err != nil {
				t.Fatal(err)
			}
			if pages != 1 || !slices.Equal(individual, tc.fallback) {
				t.Fatalf("read %d CI pages and individual heads %v, want one page and %v", pages, individual, tc.fallback)
			}
			for _, number := range []int{7, 8} {
				var failed []string
				var current bool
				err := r.pool.QueryRow(ctx, `select failed_checks, ci_window_evidence_current(repo, head_sha, settlement)
					from pull_request_event_window_checks where repo = $1 and number = $2`, repo, number).Scan(&failed, &current)
				if number == 7 && tc.wantCause != "" {
					if !errors.Is(err, pgx.ErrNoRows) {
						t.Fatalf("the refused check read stored failed checks %v, error %v", failed, err)
					}
					cause := storedUnreadCause(t, r, number, "event-checks@head-7")
					if cause == nil || *cause != tc.wantCause {
						t.Fatalf("the stored check-read cause was %v, want %q", windowValue(cause), tc.wantCause)
					}
				} else if err != nil || len(failed) != 0 || !current {
					t.Fatalf("pull request #%d stored failed checks %v, current %t, error %v, want a current green record", number, failed, current, err)
				}
			}
		})
	}
}

func TestWindowRereadsACurrentPageStampWhenRepairEvidenceChanges(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const repo, head = "acme/widgets", "7777777777777777777777777777777777777777"
	r, _ := newWindowTestReconcile(t, nil)
	if err := UpsertPullRequestHead(ctx, r.pool, nil, PullRequestHead{
		Repo: repo, Number: 7, HeadSHA: head, HeadRef: "branch-7", BaseRef: "main", State: "open",
	}); err != nil {
		t.Fatal(err)
	}
	reader := cievents.StoreReader{Queryer: r.pool}
	r.ci = reader
	cieventstest.New(t, r.pool).Head(cieventstest.Run{
		Repo: repo, SHA: head, Name: "ci-ok", ID: 101, SuiteID: 201, Conclusion: "success",
	})
	page := readWindowPage(ctx, r.pool, reader, repo, []string{head, "head-8"}, "")[head]
	if page == nil || page.view.Passed["ci-ok"] != "success" {
		t.Fatalf("the page did not read a successful check for %s: %+v", head, page)
	}
	encoded, err := json.Marshal(page.view)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(ctx, `update ci_check_runs
		set body_omitted = true, last_delivery_at = now() - interval '25 hours', read_at = now()
		where check_run_id = 101`); err != nil {
		t.Fatal(err)
	}
	var stampCurrent, gaveUp bool
	if err := r.pool.QueryRow(ctx, `select ci_window_evidence_current($1, $2, $3),
		exists (select from ci_repair_needs where repo = $1 and head_sha = $2 and gave_up_at <= now())`,
		repo, head, encoded).Scan(&stampCurrent, &gaveUp); err != nil {
		t.Fatal(err)
	}
	if !stampCurrent || !gaveUp {
		t.Fatalf("want a current evidence stamp and a repair that gave up, got %t and %t", stampCurrent, gaveUp)
	}
	parsed, err := settingRepo(repo)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.readChecksWithPage(ctx, parsed, 7, head, &windowPassCost{}, page); err != nil {
		t.Fatal(err)
	}
	var unread bool
	if err := r.pool.QueryRow(ctx, `select settlement->'not_passed' ? 'ci-ok'
		from pull_request_event_window_checks where repo = $1 and number = 7 and head_sha = $2`,
		repo, head).Scan(&unread); err != nil {
		t.Fatal(err)
	}
	if !unread {
		t.Fatal("the page's formerly successful check was stored after its repair gave up")
	}
}

func TestWindowRereadsAPageWhenAStatusHeadOpensAcrossALaneGap(t *testing.T) {
	t.Parallel()
	w := newEventWindowTest(t)
	const repo = "acme/widgets"
	oldHead, head := w.sha, repairSHA(812)
	w.status(head, 100, "success", w.at.Add(-time.Minute))
	w.exec(`insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at)
		values ($1, 101, 101, $2, $3, $3)`, w.epoch, w.at.Add(160*time.Second), w.at.Add(161*time.Second))
	reader := cievents.StoreReader{Queryer: w.pool}
	page := readWindowPage(w.ctx, w.pool, reader, repo, []string{head, oldHead}, "")[head]
	if page == nil || page.view.Passed[windowStatusName] != "success" {
		t.Fatalf("the page did not read a successful status at the unopened head: %+v", page)
	}
	if err := UpsertPullRequestHead(w.ctx, w.pool, nil, PullRequestHead{
		Repo: repo, Number: 7, HeadSHA: head, HeadRef: "branch-7", BaseRef: "main", State: "open",
	}); err != nil {
		t.Fatal(err)
	}
	parsed, err := settingRepo(repo)
	if err != nil {
		t.Fatal(err)
	}
	r := NewWindowReconcile(w.pool, nil, reader, nil, nil)
	if err := r.readChecksWithPage(w.ctx, parsed, 7, head, &windowPassCost{}, page); err != nil {
		t.Fatal(err)
	}
	var cause string
	if err := w.pool.QueryRow(w.ctx, `select coalesce(settlement->'not_passed'->>$3, '')
		from pull_request_event_window_checks where repo = $1 and number = 7 and head_sha = $2`,
		repo, head, windowStatusName).Scan(&cause); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(cause, "older than a gap of the CI lane") {
		t.Fatalf("status at the newly opened head has unread cause %q, want the lane gap", cause)
	}
}

var windowRunStart = contracts.CIOKEvidenceEnd.Add(-time.Hour)

func recordGreenChecks(t *testing.T, ctx context.Context, pool *store.Pool, number int, head string) {
	t.Helper()
	recordWindowView(t, ctx, pool, number, head, windowGreenRecord)
}

type windowTestGitHub struct {
	mu                   sync.Mutex
	requests             atomic.Int64
	reply                func(http.ResponseWriter, string, string) bool
	rulesETag            string
	restRetry            bool
	pulls                []map[string]any
	pullsPerPage         int
	direct               map[int]map[string]any
	rest                 map[int]map[string]any
	readers              map[string]bool
	nextReviews          map[int][]any
	spelling             string
	base                 string
	comparison           string
	failListOf           string
	stackRefused         bool
	directRefused        bool
	refuseDirectReads    int
	readinessRepos       map[string]bool
	readinessPages       map[string]map[string]any
	readinessQueryTime   func(repo, query string)
	readinessRuleTime    func(branch string)
	readinessBranchRules []any
	readinessRulesFail   bool
	readinessPageRefused bool
	readinessReviewNode  map[string]any
	readinessClassic     bool
	readinessClassicGone bool
	classicBranchReads   int
	approvalCheckRefused bool
	refuseInternal       bool
	nodeRefused          map[int]string
	omitDirect           map[int]bool
	beforeQuery          func()
	beforeQueue          func()
	beforeList           func()
	beforeQueueOf        func(ctx context.Context, repo string)
	beforeDirect         func()
	beforeDirectContext  func(context.Context)
	beforeDirectOf       func(repo string)
	beforeReviews        func()
	beforeREST           func()
	queue                []any
	directReads          int
	queueReads           int
	listReads            int
	queueRefused         bool
	queueRateLimited     bool
	restRateLimited      bool
	limitedInstallation  int64
	limitRules           bool
	restRefused          bool
	restForbidden        bool
	restRead             map[string]int
	app                  *fakeGitHub
	reviewsPastBound     bool
	reviewsRefused       bool
	reviewsGone          bool
	reviewPages          int
	reviewPageHead       string
	holdReviews          func()
	requestID            string
	initialReads         map[int]int
}

func (g *windowTestGitHub) internal() string {
	if g.requestID == "" {
		return "Something went wrong while executing your query."
	}
	return "Something went wrong while executing your query. Please include `" + g.requestID + "` when reporting this issue."
}

func (g *windowTestGitHub) refusal(path ...any) map[string]any {
	if g.refuseInternal {
		return map[string]any{"type": "INTERNAL", "message": g.internal(), "path": path}
	}
	return map[string]any{"type": "FORBIDDEN", "message": "Resource not accessible by integration", "path": path}
}

func (g *windowTestGitHub) refuseNode(pull map[string]any, field string, path ...any) (any, map[string]any) {
	if field != "." {
		path = append(path, field)
	}
	refusal := g.refusal(path...)
	if field != "latestOpinionatedReviews" && field != "stack" {
		return nil, refusal
	}
	refused := maps.Clone(pull)
	refused[field] = nil
	return refused, refusal
}

func (g *windowTestGitHub) restReadCount() int {
	total := 0
	for _, reads := range g.restRead {
		total += reads
	}
	return total
}

func (g *windowTestGitHub) nameWithOwner(variables map[string]any) string {
	if g.spelling != "" {
		return g.spelling
	}
	return fmt.Sprintf("%v/%v", variables["owner"], variables["name"])
}

func windowTestPull(number int, base string) map[string]any {
	head := fmt.Sprintf("head-%d", number)
	return map[string]any{"number": number, "state": "OPEN", "headRefOid": head, "headRefName": fmt.Sprintf("branch-%d", number), "baseRefName": base, "isDraft": false,
		"stack": nil,
		"latestOpinionatedReviews": map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{
			map[string]any{"databaseId": number, "state": "APPROVED", "submittedAt": "2026-01-01T00:00:00Z", "author": map[string]any{"login": "alice"}, "commit": map[string]any{"oid": head}},
		}}}
}

var windowTestStart = time.Date(2026, 9, 3, 12, 1, 0, 0, time.UTC)

var windowTestSecondDue = windowTestStart.Add(WindowReconcileInterval)

func newWindowTestReconcile(t *testing.T, ci cievents.Reader, repos ...string) (*WindowReconcile, *windowTestGitHub) {
	t.Helper()
	return windowTestReconcile(t, ci, true, repos...)
}

func newWindowTestReconcileWithoutRateLedger(t *testing.T, ci cievents.Reader) (*WindowReconcile, *windowTestGitHub) {
	t.Helper()
	return windowTestReconcile(t, ci, false)
}

func windowTestReconcile(t *testing.T, ci cievents.Reader, rateLedger bool, repos ...string) (*WindowReconcile, *windowTestGitHub) {
	t.Helper()
	return windowTestReconcileWithClock(t, ci, rateLedger, nil, repos...)
}

func newWindowTestReconcileWithClock(t *testing.T, ci cievents.Reader, rateClock clock.Clock, repos ...string) (*WindowReconcile, *windowTestGitHub) {
	t.Helper()
	return windowTestReconcileWithClock(t, ci, true, rateClock, repos...)
}

func windowTestReconcileWithClock(t *testing.T, ci cievents.Reader, rateLedger bool, rateClock clock.Clock, repos ...string) (*WindowReconcile, *windowTestGitHub) {
	t.Helper()
	if len(repos) == 0 {
		repos = []string{"acme/widgets"}
	}
	pool, ctx := deliveryTestPool(t)
	cieventstest.ServeForTest(t, pool)
	seedWindowHead(t, ctx, pool, "acme/widgets", 7, "main")
	fake := newFakeGitHub(t)
	state := &windowTestGitHub{pulls: []map[string]any{windowTestPull(7, "main")}, direct: map[int]map[string]any{}, rest: map[int]map[string]any{},
		restRead: map[string]int{}, initialReads: map[int]int{}, app: fake}
	fake.handle("POST /graphql", func(w http.ResponseWriter, req *http.Request) {
		var body struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		selection := windowFixtureQuery(t, w, body.Query)
		if selection == nil {
			return
		}
		repositoryFields := selection.at("repository")
		scope := fmt.Sprintf("%v/%v", body.Variables["owner"], body.Variables["name"])
		rollup := strings.Contains(body.Query, "statusCheckRollup")
		readinessRollup := strings.Contains(body.Query, "readinessHead:statusCheckRollup") ||
			strings.Contains(body.Query, "object(oid:$oid)")
		if reads, writers := strings.Count(body.Query, "latestOpinionatedReviews("), strings.Count(body.Query, "writersOnly:true"); reads != writers {
			t.Errorf("the window reconcile read reviews %d times and asked for the writers' alone %d times: %s", reads, writers, body.Query)
		}
		state.mu.Lock()
		allowRollup := state.readinessRepos[scope] && readinessRollup &&
			!strings.Contains(body.Query, "updatedAt headRefOid headRefName")
		readinessQueryTime := state.readinessQueryTime
		beforeQuery, beforeQueue, beforeQueueOf, beforeDirect, beforeDirectContext, beforeDirectOf, holdReviews := state.beforeQuery, state.beforeQueue, state.beforeQueueOf, state.beforeDirect, state.beforeDirectContext, state.beforeDirectOf, state.holdReviews
		beforeList, beforeReviews := state.beforeList, state.beforeReviews
		queueOf := state.nameWithOwner(body.Variables)
		state.mu.Unlock()
		if rollup && !allowRollup {
			t.Errorf("a legacy or unconfigured reconcile read asked GitHub for a check rollup: %s", scope)
		}
		if readinessQueryTime != nil {
			readinessQueryTime(scope, body.Query)
		}
		if beforeQuery != nil {
			beforeQuery()
		}
		if beforeQueue != nil && strings.Contains(body.Query, "mergeQueue") {
			beforeQueue()
		}
		if beforeList != nil && strings.Contains(body.Query, "pullRequests(states:OPEN") {
			beforeList()
		}
		if beforeQueueOf != nil && strings.Contains(body.Query, "mergeQueue") {
			beforeQueueOf(req.Context(), queueOf)
		}
		if beforeDirect != nil && strings.Contains(body.Query, "pullRequest(number:$n0)") {
			beforeDirect()
		}
		if beforeDirectContext != nil && strings.Contains(body.Query, "pullRequest(number:$n0)") {
			beforeDirectContext(req.Context())
		}
		if beforeDirectOf != nil && strings.Contains(body.Query, "pullRequest(number:$n0)") {
			beforeDirectOf(queueOf)
		}
		if beforeReviews != nil && strings.Contains(body.Query, "pullRequest(number:$number)") {
			beforeReviews()
		}
		if holdReviews != nil && strings.Contains(body.Query, "pullRequest(number:$number)") {
			holdReviews()
			<-req.Context().Done()
			return
		}
		state.mu.Lock()
		defer state.mu.Unlock()
		if state.reply != nil && state.reply(w, req.URL.Path, body.Query) {
			return
		}
		data := selection.projectObject(map[string]any{"rateLimit": map[string]any{"cost": 1, "remaining": 4999}}, nil)
		var errs []any
		if state.limitedInstallation != 0 && !state.limitRules && installationIDFromToken(req) == state.limitedInstallation {
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
			mustEncode(t, w, map[string]any{"data": nil, "errors": []any{map[string]any{"type": "RATE_LIMITED", "message": "API rate limit exceeded for installation"}}})
			return
		}
		switch {
		case strings.Contains(body.Query, "mergeQueue") && state.queueRateLimited:
			state.queueReads++
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
			mustEncode(t, w, map[string]any{"data": nil, "errors": []any{map[string]any{"type": "RATE_LIMITED", "message": "API rate limit exceeded for installation"}}})
			return
		case strings.Contains(body.Query, "mergeQueue") && state.queueRefused:
			state.queueReads++
			mustEncode(t, w, map[string]any{"data": nil, "errors": []any{map[string]any{"type": "INTERNAL", "message": state.internal()}}})
			return
		case strings.Contains(body.Query, "mergeQueue"):
			state.queueReads++
			base := state.base
			if base == "" {
				base = "base"
			}
			data["repository"] = repositoryFields.projectObject(map[string]any{"nameWithOwner": state.nameWithOwner(body.Variables),
				"defaultBranchRef": map[string]any{"name": "main", "target": map[string]any{"oid": base}},
				"mergeQueue":       map[string]any{"entries": map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": append([]any{}, state.queue...)}}}, nil)
		case strings.Contains(body.Query, "pullRequest(number:$number)") && state.reviewsRefused:
			state.reviewPages++
			mustEncode(t, w, map[string]any{"data": nil, "errors": []any{state.refusal()}})
			return
		case strings.Contains(body.Query, "pullRequest(number:$number)") && state.reviewsGone:
			state.reviewPages++
			data["repository"] = repositoryFields.projectObject(map[string]any{"pullRequest": nil}, state.readers)
		case strings.Contains(body.Query, "pullRequest(number:$number)"):
			state.reviewPages++
			number, _ := body.Variables["number"].(float64)
			page := map[string]any{"hasNextPage": false}
			nodes := state.nextReviews[int(number)]
			if state.reviewsPastBound {
				page = map[string]any{"hasNextPage": state.reviewPages < windowReviewPages, "endCursor": fmt.Sprintf("page-%d", state.reviewPages)}
				nodes = []any{}
			}
			pull := map[string]any{"headRefOid": state.reviewPageHead, "latestOpinionatedReviews": map[string]any{"pageInfo": page, "nodes": nodes}}
			data["repository"] = repositoryFields.projectObject(map[string]any{"pullRequest": pull}, state.readers)
		case strings.Contains(body.Query, "pullRequests(states:OPEN"):
			state.listReads++
			if strings.Contains(body.Query, "mergeable") && !strings.Contains(body.Query, "stack{") {
				t.Error("the list does not ask for the pull request's stack")
			}
			if fmt.Sprintf("%v/%v", body.Variables["owner"], body.Variables["name"]) == state.failListOf {
				mustEncode(t, w, map[string]any{"data": nil, "errors": []any{map[string]any{"type": "INTERNAL", "message": state.internal()}}})
				return
			}
			cursor, _ := body.Variables["cursor"].(string)
			start, _ := strconv.Atoi(cursor)
			end := min(start+cmp.Or(state.pullsPerPage, 100), len(state.pulls))
			source := make([]any, end-start)
			for i, pull := range state.pulls[start:end] {
				source[i] = pull
			}
			repository := repositoryFields.projectObject(map[string]any{"nameWithOwner": state.nameWithOwner(body.Variables),
				"pullRequests": map[string]any{"totalCount": len(state.pulls), "pageInfo": map[string]any{"hasNextPage": end < len(state.pulls), "endCursor": strconv.Itoa(end)}, "nodes": source}}, state.readers)
			list, _ := repository["pullRequests"].(map[string]any)
			nodes, _ := list["nodes"].([]any)
			for i, value := range nodes {
				pull := state.pulls[start+i]
				node, _ := value.(map[string]any)
				if number, _ := pull["number"].(int); state.nodeRefused[number] != "" {
					refused, refusal := state.refuseNode(node, state.nodeRefused[number], "repository", "pullRequests", "nodes", i)
					if refused != nil {
						state.initialReads[number]++
					}
					nodes[i], errs = refused, append(errs, refusal)
					continue
				}
				if number, read := windowListRead(node); read {
					state.initialReads[number]++
				}
			}
			if state.stackRefused && len(nodes) > 0 && nodes[0] != nil {
				refused := maps.Clone(nodes[0].(map[string]any))
				refused["stack"] = nil
				nodes[0] = refused
				errs = append(errs, state.refusal("repository", "pullRequests", "nodes", 0, "stack"))
			}
			if state.approvalCheckRefused && len(nodes) > 0 && nodes[0] != nil {
				refused := maps.Clone(nodes[0].(map[string]any))
				refused["approvalCheck"] = nil
				nodes[0] = refused
				errs = append(errs, state.refusal("repository", "pullRequests", "nodes", 0, "approvalCheck"))
			}
			data["repository"] = repository
		case strings.Contains(body.Query, "node(id:$id)"):
			if state.readinessReviewNode != nil && body.Variables["id"] == state.readinessReviewNode["id"] {
				node := maps.Clone(state.readinessReviewNode)
				node["__typename"] = "PullRequestReview"
				maps.Copy(data, selection.projectObject(map[string]any{"node": node}, nil))
			}
		case strings.Contains(body.Query, "object(oid:$oid)"):
			if state.readinessPageRefused {
				mustEncode(t, w, map[string]any{"data": nil, "errors": []any{map[string]any{"type": "INTERNAL", "message": state.internal()}}})
				return
			}
			key := fmt.Sprintf("%v:%v", body.Variables["oid"], body.Variables["after"])
			object := map[string]any{"__typename": "Commit", "statusCheckRollup": state.readinessPages[key]}
			data["repository"] = repositoryFields.projectObject(map[string]any{"object": object}, nil)
		case state.directRefused || state.refuseDirectReads > 0 && strings.Contains(body.Query, "latestOpinionatedReviews("):
			if !state.directRefused {
				state.refuseDirectReads--
			}
			state.directReads++
			for _, n := range windowAliasNumbers(body.Variables) {
				state.initialReads[n]++
			}
			mustEncode(t, w, map[string]any{"data": nil, "errors": []any{map[string]any{"type": "INTERNAL", "message": state.internal()}}})
			return
		default:
			state.directReads++
			repository := repositoryFields.projectObject(map[string]any{"nameWithOwner": state.nameWithOwner(body.Variables)}, nil)
			for i, n := range windowAliasNumbers(body.Variables) {
				state.initialReads[n]++
				alias := fmt.Sprintf("p%d", i)
				if state.omitDirect[n] {
					continue
				}
				field := repositoryFields.field(alias)
				if field.name != "pullRequest" {
					continue
				}
				fields := field.children
				if field := state.nodeRefused[n]; field != "" {
					pull := state.direct[n]
					if pull == nil {
						pull = windowTestPull(n, "main")
					}
					refused, refusal := state.refuseNode(fields.projectObject(pull, state.readers), field, "repository", alias)
					repository[alias], errs = refused, append(errs, refusal)
					continue
				}
				if pull, found := state.direct[n]; found {
					repository[alias] = fields.projectObject(pull, state.readers)
					continue
				}
				if strings.Contains(body.Query, "statusCheckRollup") {
					if i := slices.IndexFunc(state.pulls, func(p map[string]any) bool { return p["number"] == n }); i >= 0 {
						repository[alias] = fields.projectObject(state.pulls[i], state.readers)
						continue
					}
				}
				repository[alias] = nil
				errs = append(errs, map[string]any{"type": "NOT_FOUND", "message": fmt.Sprintf("Could not resolve to a PullRequest with the number of %d.", n), "path": []any{"repository", alias}})
			}
			data["repository"] = repository
		}
		response := map[string]any{"data": data}
		if errs != nil {
			response["errors"] = errs
		}
		mustEncode(t, w, response)
	})
	fake.handle("GET /repos/{owner}/{repo}/compare/{basehead}", func(w http.ResponseWriter, _ *http.Request) {
		state.mu.Lock()
		defer state.mu.Unlock()
		answerWindowComparison(t, w, state.comparison)
	})
	fake.handle("GET /repos/{owner}/{repo}/rules/branches/{branch}", func(w http.ResponseWriter, req *http.Request) {
		state.mu.Lock()
		etag := state.rulesETag
		limited := state.limitRules && state.limitedInstallation != 0 && installationIDFromToken(req) == state.limitedInstallation
		branch, ruleTime := req.PathValue("branch"), state.readinessRuleTime
		rules, fail := state.readinessBranchRules, state.readinessRulesFail
		state.mu.Unlock()
		if fail {
			w.WriteHeader(http.StatusInternalServerError)
			mustEncode(t, w, map[string]any{"message": "Server Error " + readinessRepairCanary})
			return
		}
		if branch != "main" && ruleTime == nil {
			http.NotFound(w, req)
			return
		}
		if ruleTime != nil {
			ruleTime(branch)
		}
		if limited {
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
			w.WriteHeader(http.StatusForbidden)
			mustEncode(t, w, map[string]any{"message": "API rate limit exceeded for installation"})
			return
		}
		if etag != "" {
			w.Header().Set("ETag", etag)
			if req.Header.Get("If-None-Match") == etag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
		}
		if rules != nil {
			mustEncode(t, w, rules)
			return
		}
		mustEncode(t, w, []any{
			map[string]any{"type": "required_status_checks", "parameters": map[string]any{"required_status_checks": []any{map[string]any{"context": "ci-ok"}}}},
			map[string]any{"type": "code_scanning", "parameters": map[string]any{"code_scanning_tools": []any{map[string]any{"tool": "CodeQL"}}}},
		})
	})
	fake.handle("GET /repos/{owner}/{repo}/branches/{branch}", func(w http.ResponseWriter, req *http.Request) {
		state.mu.Lock()
		state.classicBranchReads++
		classic, gone := state.readinessClassic, state.readinessClassicGone
		state.mu.Unlock()
		if gone {
			w.WriteHeader(http.StatusForbidden)
			mustEncode(t, w, map[string]any{"message": "Resource not accessible by integration"})
			return
		}
		mustEncode(t, w, map[string]any{"name": req.PathValue("branch"), "protected": true,
			"protection": map[string]any{"enabled": classic, "required_status_checks": map[string]any{"enforcement_level": "off", "contexts": []any{}, "checks": []any{}}}})
	})
	fake.handle("GET /repos/{owner}/{repo}/pulls/{number}", func(w http.ResponseWriter, req *http.Request) {
		state.mu.Lock()
		key := fmt.Sprintf("%s/%s#%s", req.PathValue("owner"), req.PathValue("repo"), req.PathValue("number"))
		state.restRead[key]++
		if state.restRetry && state.restRead[key] == 1 {
			state.mu.Unlock()
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		hook := state.beforeREST
		state.mu.Unlock()
		if hook != nil {
			hook()
		}
		state.mu.Lock()
		defer state.mu.Unlock()
		if state.restRefused {
			w.WriteHeader(http.StatusInternalServerError)
			mustEncode(t, w, map[string]any{"message": "Server Error"})
			return
		}
		if state.restForbidden {
			w.WriteHeader(http.StatusForbidden)
			mustEncode(t, w, map[string]any{"message": "Resource not accessible by integration"})
			return
		}
		if state.restRateLimited {
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(http.StatusForbidden)
			mustEncode(t, w, map[string]any{"message": "API rate limit exceeded"})
			return
		}
		number, _ := strconv.Atoi(req.PathValue("number"))
		pull, ok := state.rest[number]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			mustEncode(t, w, map[string]any{"message": "Not Found"})
			return
		}
		mustEncode(t, w, pull)
	})
	fake.handle("GET /repos/{owner}/{repo}/pulls/{number}/commits", func(w http.ResponseWriter, req *http.Request) {
		number, _ := strconv.Atoi(req.PathValue("number"))
		state.mu.Lock()
		pull := state.rest[number]
		state.mu.Unlock()
		head := fmt.Sprintf("head-%d", number)
		if named, ok := pull["head"].(map[string]any); ok {
			if sha, ok := named["sha"].(string); ok && sha != "" {
				head = sha
			}
		}
		mustEncode(t, w, []any{map[string]any{"sha": head, "commit": map[string]any{"message": "the work"}}})
	})
	options := []githubapp.Option{githubapptest.WithRequestDeadline(githubtest.RequestDeadlineAtTheGiveUp(t))}
	if rateLedger {
		options = append(options, githubapp.WithLimits(ratelimit.New(pool)))
	}
	if rateClock != nil {
		options = append(options, githubapptest.WithRateLimitClock(rateClock))
	}
	client := newAppClient(t, githubtest.Spec{
		Handle: func(w http.ResponseWriter, req *http.Request) {
			if req.URL.Path != "/graphql" {
				state.mu.Lock()
				answered := state.reply != nil && state.reply(w, req.URL.Path, "")
				state.mu.Unlock()
				if answered {
					return
				}
			}
			fake.mux.ServeHTTP(w, req)
		},
		Record: func(*http.Request) { state.requests.Add(1) },
	}, options...)
	r := NewWindowReconcile(pool, client, ci, repos, nil)
	if rateClock == nil {
		rateClock = clocktest.New(windowTestStart)
	}
	r.clock = rateClock
	return r, state
}

func callPastPageRetries(t *testing.T, r *WindowReconcile, call func() error, spans ...time.Duration) error {
	t.Helper()
	waits, ok := r.clock.(*clocktest.Fake)
	if !ok {
		t.Fatalf("the reconcile's clock is %T, want the fake newWindowTestReconcile gives it", r.clock)
	}
	done := make(chan struct{})
	var err error
	go func() {
		err = call()
		close(done)
	}()
	for i, span := range spans {
		at := waits.Now().Add(span)
		finished := testwait.Until(t, fmt.Sprintf("the call to return or arm page retry wait %d of %d, %s", i+1, len(spans), span), func() (bool, bool) {
			select {
			case <-done:
				return true, true
			default:
				return false, slices.ContainsFunc(waits.Armed(), at.Equal)
			}
		})
		if finished {
			t.Fatalf("call returned %v before arming retry wait %d of %d (%s)", err, i+1, len(spans), span)
		}
		waits.Set(at)
	}
	testwait.Receive(t, "the call past its page reads' waits", done)
	return err
}

func seedWindowHead(t *testing.T, ctx context.Context, pool *store.Pool, repo string, number int, base string) {
	t.Helper()
	head := PullRequestHead{Repo: repo, Number: number, HeadSHA: fmt.Sprintf("head-%d", number), HeadRef: fmt.Sprintf("branch-%d", number), BaseRef: base, State: "open"}
	if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
		t.Fatalf("seed the head row of %s#%d: %v", repo, number, err)
	}
}

func windowFactsOf(t *testing.T, r *WindowReconcile, n int) WindowPullRequest {
	t.Helper()
	got, err := ReadWindow(t.Context(), r.pool, "acme/widgets")
	if err != nil {
		t.Fatalf("ReadWindow: %v", err)
	}
	for _, p := range got.PullRequests {
		if p.Head.Number == n {
			return p
		}
	}
	t.Fatalf("ReadWindow answered no #%d: %+v", n, got)
	return WindowPullRequest{}
}

func factsRow(t *testing.T, r *WindowReconcile, n int) string {
	t.Helper()
	var row string
	err := r.pool.QueryRow(t.Context(), `
		select 'head=' || f.head_sha || ' queued=' || f.queued::text
			|| ' failed=[' || coalesce(array_to_string(c.failed_checks, ' '), '') || '] checks=' || coalesce(c.head_sha, '')
			|| ' unread=[' || array_to_string(
				case when coalesce(c.unread, true) then array_prepend('checks', f.unread) else f.unread end, ' ') || ']'
		from pull_request_window_facts f
		left join pull_request_event_window_checks c on (c.repo, c.number, c.head_sha) = (f.repo, f.number, f.head_sha)
		where f.repo = 'acme/widgets' and f.number = $1`, n).Scan(&row)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("read the facts of #%d: %v", n, err)
	}
	return row
}

func TestWindowReconcileRecordsALostApproval(t *testing.T) {
	t.Parallel()
	r, _ := newWindowTestReconcile(t, &windowTestCI{present: true})
	conn, err := r.pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(t.Context(), "listen "+mergewindow.MergeWindowChannel); err != nil {
		t.Fatal(err)
	}
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	p := windowFactsOf(t, r, 7)
	if len(p.Reviews) != 1 || p.Reviews[0].Reviewer != "alice" || p.Reviews[0].State != "APPROVED" || p.Reviews[0].CommitSHA != "head-7" {
		t.Fatalf("#7's reviews after the pass = %+v, want alice's approval at head-7", p.Reviews)
	}
	notification, err := conn.Conn().WaitForNotification(testwait.Context(t))
	if err != nil || notification.Channel != mergewindow.MergeWindowChannel {
		t.Fatalf("notification = %v, %v; want one on %s", notification, err, mergewindow.MergeWindowChannel)
	}
	read, err := ReadWindow(t.Context(), r.pool, "acme/widgets")
	if err != nil || read.Repository == nil || !slices.Equal(read.Repository.RequiredChecks, []string{"CodeQL", "ci-ok"}) || read.Repository.BaseSHA != "base" {
		t.Fatalf("the repository after the pass = %+v, %v; want base and the required CodeQL and ci-ok", read.Repository, err)
	}
}

// A head's failed checks come from Dispatch's CI record, never from GitHub: a record of 150 runs
// whose ci-ok, a check the repository requires (seedWindowRepository, as an earlier complete pass
// leaves it), failed writes ci-ok at the head, and Ready finds #7 not ready with nothing unread. A
// failed read, a record that holds no row of the head, and one that holds the head no more after an
// earlier pass (expired) each write no checks fact, keep the fields as they were and mark checks
// unread, so Ready has something unread to name. A later record, whose newer run of ci-ok passed,
// clears the entry and gives the real list.
func TestWindowReconcileReadsFailedChecksFromTheCIRecord(t *testing.T) {
	t.Parallel()
	runs := []windowRecordRun{{"ci-ok", 1, "failure"}}
	for i := range 149 {
		runs = append(runs, windowRecordRun{fmt.Sprintf("check-%d", i), int64(i + 2), "success"})
	}
	failing := windowRecord(1, runs...)
	for _, mode := range []string{"present", "failed read", "absent", "expired"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			ci := &windowTestCI{head: failing, present: true}
			r, _ := newWindowTestReconcile(t, ci)
			seedWindowRepository(t, t.Context(), r.pool)
			want := "head=head-7 queued=false failed=[ci-ok] checks=head-7 unread=[]"
			switch mode {
			case "failed read":
				ci.set(cievents.Head{}, false, errors.New("the CI record could not be read"))
				want = "head=head-7 queued=false failed=[] checks= unread=[checks]"
			case "absent":
				ci.set(cievents.Head{}, false, nil)
				want = "head=head-7 queued=false failed=[] checks= unread=[checks]"
			case "expired":
				if err := r.Pass(t.Context()); err != nil {
					t.Fatalf("the pass before the record expired: %v", err)
				}
				ci.set(cievents.Head{}, false, nil)
				want = "head=head-7 queued=false failed=[ci-ok] checks=head-7 unread=[checks]"
			}
			if err := r.Pass(t.Context()); err != nil {
				t.Fatalf("Pass: %v", err)
			}
			if got := factsRow(t, r, 7); got != want {
				t.Fatalf("#7's facts = %s, want %s", got, want)
			}
			p := windowFactsOf(t, r, 7)
			ready := mergewindow.Ready(mergewindow.PullRequest{Number: 7, Head: p.Head.HeadSHA, FactsHead: p.Facts.HeadSHA,
				Approvals:    []mergewindow.Approval{{Reviewer: "alice", Commit: "head-7"}},
				FailedChecks: p.Facts.FailedChecks, ChecksHead: p.Facts.ChecksHead, Unread: p.Facts.Unread}, []string{"ci-ok"}, mergewindow.ApprovalCheck{})
			if ready.Ready || (mode == "present") != (ready.Unread == "") {
				t.Fatalf("Ready(#7) = %+v; want not ready, with something unread unless the record was read", ready)
			}
			ci.set(windowRecord(2, windowRecordRun{"ci-ok", 1, "failure"}, windowRecordRun{"ci-ok", 2, "success"}), true, nil)
			if err := r.Pass(t.Context()); err != nil {
				t.Fatalf("the pass after the record came: %v", err)
			}
			if got, want := factsRow(t, r, 7), "head=head-7 queued=false failed=[] checks=head-7 unread=[]"; got != want {
				t.Fatalf("#7's facts after the record came = %s, want %s", got, want)
			}
		})
	}
}

func windowAliasNumbers(variables map[string]any) []int {
	var numbers []int
	for i := 0; ; i++ {
		n, ok := variables[fmt.Sprintf("n%d", i)].(float64)
		if !ok {
			return numbers
		}
		numbers = append(numbers, int(n))
	}
}

func windowListRead(node map[string]any) (int, bool) {
	number, _ := node["number"].(int)
	reviews, _ := node["latestOpinionatedReviews"].(map[string]any)
	page, _ := reviews["pageInfo"].(map[string]any)
	nodes, _ := reviews["nodes"].([]any)
	return number, page["hasNextPage"] == true || slices.ContainsFunc(nodes, func(node any) bool {
		review, _ := node.(map[string]any)
		return review["state"] == "APPROVED"
	})
}

func TestWindowReconcileReadsAStackItsEventsMissed(t *testing.T) {
	t.Parallel()
	for _, refused := range []bool{false, true} {
		t.Run(fmt.Sprintf("refused=%t", refused), func(t *testing.T) {
			t.Parallel()
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 8, "main")
			seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 9, "branch-8")
			stacked := windowTestPull(9, "branch-8")
			stacked["stack"] = map[string]any{"number": 3, "baseRefName": "main", "size": 2}
			fake.mu.Lock()
			fake.pulls, fake.stackRefused = []map[string]any{stacked}, refused
			fake.mu.Unlock()
			for range 2 {
				if err := r.Pass(t.Context()); err != nil {
					t.Fatalf("Pass: %v", err)
				}
			}
			p := windowFactsOf(t, r, 9)
			if refused {
				if !slices.Contains(p.Facts.Unread, "stack") || p.Facts.StackNumber != nil || p.Facts.StackHead != "" {
					t.Fatalf("#9's facts after a refused stack = %+v, want its stack unread and no stack written", p.Facts)
				}
			} else {
				if p.Facts.StackNumber == nil || *p.Facts.StackNumber != 3 || p.Facts.StackBaseRef == nil || *p.Facts.StackBaseRef != "main" ||
					p.Facts.StackHead != "head-9" || p.Facts.StackBase != "branch-8" || slices.Contains(p.Facts.Unread, "stack") {
					t.Fatalf("#9's facts = %+v, want stack 3 of trunk main known at head-9 and branch-8", p.Facts)
				}
				windowFactsOf(t, r, 8)
			}
			fake.mu.Lock()
			defer fake.mu.Unlock()
			if reads := fake.restReadCount(); reads != 0 {
				t.Fatalf("two passes read a pull request over REST %d times, want none", reads)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestAFailedReconcileMarksNothingUnread(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true}, "acme/widgets", "acme/other")
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("the first pass: %v", err)
	}
	readAt := func(repo string) time.Time {
		t.Helper()
		var at time.Time
		if err := r.pool.QueryRow(t.Context(), `select read_at from merge_window_repositories where repo = $1`, repo).Scan(&at); err != nil {
			t.Fatalf("read_at of %s: %v", repo, err)
		}
		return at
	}
	widgets, other := readAt("acme/widgets"), readAt("acme/other")
	fake.mu.Lock()
	fake.failListOf = "acme/widgets"
	fake.mu.Unlock()
	err := r.Pass(t.Context())
	if err == nil || !strings.Contains(err.Error(), "acme/widgets") || strings.Contains(err.Error(), "acme/other") {
		t.Fatalf("the pass whose list of acme/widgets failed = %v, want an error naming acme/widgets alone", err)
	}
	if got, want := factsRow(t, r, 7), "head=head-7 queued=false failed=[] checks=head-7 unread=[]"; got != want {
		t.Fatalf("#7's facts after a failed list = %s, want %s as the first pass left them", got, want)
	}
	if got := readAt("acme/widgets"); !got.Equal(widgets) {
		t.Fatalf("acme/widgets' read_at = %v after a failed read, want %v", got, widgets)
	}
	if got := readAt("acme/other"); !got.After(other) {
		t.Fatalf("acme/other's read_at = %v, want it after %v: the failure of acme/widgets stopped its read", got, other)
	}
}

func onInstallationTwo(t *testing.T, r *WindowReconcile, fake *windowTestGitHub) {
	t.Helper()
	checked := time.Now()
	if err := UpsertPullRequestHead(t.Context(), r.pool, nil, PullRequestHead{Repo: "acme/other", Number: 7, HeadSHA: "head-7", HeadRef: "branch-7",
		BaseRef: "main", State: "open", CheckedAt: &checked, AttributionComplete: true}); err != nil {
		t.Fatalf("seed acme/other#7's head row: %v", err)
	}
	fake.app.handle("GET /repos/acme/other/installation", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{"id": 2, "app_slug": "delivery-test", "permissions": fake.app.permissions})
	})
}

func requireOnlyLimit(t *testing.T, r *WindowReconcile, scope string) {
	t.Helper()
	limits := ratelimit.New(r.pool)
	for _, held := range []string{githubapp.AppScope, githubapp.GraphQLScope, githubapp.InstallationScope(1), githubapp.InstallationScope(2), "graphql:installation:1", "graphql:installation:2"} {
		_, found, err := limits.InForce(t.Context(), held)
		if err != nil {
			t.Fatalf("read the limit under %s: %v", held, err)
		}
		if found != (held == scope) {
			t.Errorf("a limit in force under %s: %v; want one under %s alone", held, found, scope)
		}
	}
}

func TestWindowReconcileRefreshReadsAnotherInstallationPastARateLimit(t *testing.T) {
	t.Parallel()
	repos := []string{"acme/widgets", "acme/other"}
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true}, repos...)
	onInstallationTwo(t, r, fake)
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("the first pass: %v", err)
	}
	for _, repo := range repos {
		payload := fmt.Sprintf(`{"kind":"review","action":"submitted","repo":%q,"number":"7","head_sha":"head-7","author":"bob","review_id":"77","state":"approved","commit_id":"head-7","submitted_at":"2026-01-01T00:07:00Z"}`, repo)
		if _, err := RecordWindowEnvelope(t.Context(), r.pool, repos, payload); err != nil {
			t.Fatal(err)
		}
	}
	fake.mu.Lock()
	fake.direct[7] = windowTestPull(7, "main")
	fake.direct[7]["latestOpinionatedReviews"].(map[string]any)["nodes"] = []any{
		map[string]any{"databaseId": 77, "state": "APPROVED", "submittedAt": "2026-01-01T00:07:00Z", "author": map[string]any{"login": "bob"}, "commit": map[string]any{"oid": "head-7"}},
	}
	fake.limitedInstallation = 1
	fake.mu.Unlock()

	err := r.Refresh(t.Context())
	if _, limited := githubapp.AsRateLimit(err); !limited || !strings.Contains(err.Error(), "acme/widgets") || strings.Contains(err.Error(), "acme/other") {
		t.Fatalf("the refresh = %v, want a rate limit naming acme/widgets alone", err)
	}
	var counted bool
	if err := r.pool.QueryRow(t.Context(), `select write_access from pull_request_reviews where repo = 'acme/other' and number = 7 and reviewer = 'bob'`).Scan(&counted); err != nil || !counted {
		t.Fatalf("bob's approval of acme/other#7: write access %t (%v), want it read writers-only past installation 1's limit", counted, err)
	}
	if windowReviewsUnread(t, r, "acme/other", 7) {
		t.Fatal("acme/other#7's reviews are unread after the refresh read them")
	}
	if !windowReviewsUnread(t, r, "acme/widgets", 7) {
		t.Fatal("acme/widgets#7's approval, whose read the limit stopped, is not unread")
	}
	requireOnlyLimit(t, r, "graphql:installation:1")
}

// If this test fails because it is brittle, delete it.
func TestTheDirectReadMarksOnlyThePullRequestGitHubRefused(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	for _, n := range []int{20, 21} {
		seedWindowHead(t, t.Context(), r.pool, "acme/widgets", n, "main")
		if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"}, fmt.Sprintf(`{"kind":"review","action":"submitted","repo":"acme/widgets","number":"%d","head_sha":"head-%d","author":"bob","review_id":"%d","state":"approved","commit_id":"head-%d","submitted_at":"2026-01-01T00:00:00Z"}`, n, n, n, n)); err != nil {
			t.Fatal(err)
		}
	}
	fake.mu.Lock()
	fake.pulls, fake.direct[21] = nil, windowTestPull(21, "main")
	fake.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if got, want := factsRow(t, r, 20), "head=head-20 queued=false failed=[] checks= unread=[checks reviews state]"; got != want {
		t.Fatalf("#20's facts = %s, want %s", got, want)
	}
	if got, want := factsRow(t, r, 21), "head=head-21 queued=false failed=[] checks=head-21 unread=[]"; got != want {
		t.Fatalf("#21's facts = %s, want %s", got, want)
	}
	if read, err := ReadWindow(t.Context(), r.pool, "acme/widgets"); err != nil || read.Repository == nil {
		t.Fatalf("the repository after the pass = %+v, %v; want its complete read recorded", read.Repository, err)
	}
}

func TestAClosedPullRequestLeavesTheRetainedSet(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"}, `{"kind":"review","action":"submitted","repo":"acme/widgets","number":"30","head_sha":"head-30","author":"bob","review_id":"30","state":"approved","commit_id":"head-30","submitted_at":"2026-01-01T00:00:00Z"}`); err != nil {
		t.Fatal(err)
	}
	closed := windowTestPull(30, "main")
	closed["state"] = "MERGED"
	fake.mu.Lock()
	fake.direct[30] = closed
	fake.mu.Unlock()
	for range 2 {
		if err := r.Pass(t.Context()); err != nil {
			t.Fatalf("Pass: %v", err)
		}
	}
	var reviews int
	if err := r.pool.QueryRow(t.Context(), `select count(*) from pull_request_reviews where repo = 'acme/widgets' and number = 30`).Scan(&reviews); err != nil || reviews != 0 {
		t.Fatalf("the merged #30 keeps %d reviews (%v), want none", reviews, err)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.directReads != 1 {
		t.Fatalf("two passes read the merged #30 directly %d times, want once", fake.directReads)
	}
}

func TestBothWritersKeyAReviewerByOneSpelling(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, writer, login, want string
	}{
		{"the intake, a bot", "intake", "legion-reviewer[bot]", "legion-reviewer"},
		{"the intake, a person", "intake", "alice", "alice"},
		{"the reconcile, a bot as GraphQL names it", "reconcile", "legion-reviewer", "legion-reviewer"},
		{"the reconcile, a bot named as REST names it", "reconcile", "legion-reviewer[bot]", "legion-reviewer"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			switch row.writer {
			case "intake":
				payload, err := json.Marshal(map[string]string{"kind": "review", "action": "submitted", "repo": "acme/widgets", "number": "7", "head_sha": "head-7",
					"author": row.login, "review_id": "70", "state": "approved", "commit_id": "head-7", "submitted_at": "2026-01-01T00:00:00Z"})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"}, string(payload)); err != nil {
					t.Fatal(err)
				}
			case "reconcile":
				pull := windowTestPull(7, "main")
				pull["latestOpinionatedReviews"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{
					map[string]any{"databaseId": 70, "state": "APPROVED", "submittedAt": "2026-01-01T00:00:00Z", "author": map[string]any{"login": row.login}, "commit": map[string]any{"oid": "head-7"}},
				}}
				fake.mu.Lock()
				fake.pulls = []map[string]any{pull}
				fake.mu.Unlock()
				if err := r.Pass(t.Context()); err != nil {
					t.Fatalf("Pass: %v", err)
				}
			}
			rows, err := r.pool.Query(t.Context(), `select reviewer from pull_request_reviews where repo = 'acme/widgets' and number = 7 order by reviewer`)
			if err != nil {
				t.Fatal(err)
			}
			reviewers, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(reviewers, []string{row.want}) {
				t.Fatalf("the %s wrote %q's review under %q, want %q", row.writer, row.login, reviewers, row.want)
			}
		})
	}
}

func TestAnIncompleteStackMarksOnlyItsStackUnread(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	pull := windowTestPull(7, "main")
	pull["stack"] = map[string]any{"number": 3, "baseRefName": nil, "size": 2}
	fake.mu.Lock()
	fake.pulls = []map[string]any{pull}
	fake.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("an incomplete stack failed the read of the repository: %v", err)
	}
	p := windowFactsOf(t, r, 7)
	if !slices.Contains(p.Facts.Unread, "stack") || p.Facts.StackHead != "" || p.Facts.StackNumber != nil {
		t.Fatalf("#7's facts after an incomplete stack = %+v, want its stack unread and none written", p.Facts)
	}
	if len(p.Reviews) != 1 {
		t.Fatalf("#7's reviews = %+v, want alice's approval read beside the stack", p.Reviews)
	}
}

func TestAPullRequestNoEventReachedGetsItsHeadRow(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	fake.mu.Lock()
	fake.pulls = []map[string]any{windowTestPull(11, "main")}
	fake.rest[11] = map[string]any{
		"number": 11, "title": "an approved change", "body": "", "html_url": "https://github.com/acme/widgets/pull/11",
		"state": "open", "merged": false, "updated_at": "2026-03-01T00:00:00Z",
		"head": map[string]any{"ref": "branch-11", "sha": "head-11", "repo": map[string]any{"full_name": "acme/widgets"}},
		"base": map[string]any{"ref": "main"},
	}
	fake.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	p := windowFactsOf(t, r, 11)
	if p.Head.HeadSHA != "head-11" || p.Head.BaseRef != "main" || len(p.Reviews) != 1 {
		t.Fatalf("#11 = %+v; want its head row at head-11 on main and alice's approval", p)
	}
	fake.mu.Lock()
	reads := fake.restReadCount()
	fake.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if got := fake.restReadCount(); got != reads {
		t.Fatalf("a second pass read #11 over REST again (%d reads, want %d): its head row is written", got, reads)
	}
}

func TestWindowPassCountsEachAnswer(t *testing.T) {
	t.Parallel()
	const repo = "acme/WIDGETS"
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true}, repo)
	seedProjectRepository(t, t.Context(), r.pool, deliveryProject, "Delivery", deliveryRepo)
	fake.spelling = "acme/widgets"
	fake.rulesETag = `"rules-v1"`
	fake.restRetry = true
	fake.pulls = append(fake.pulls, windowTestPull(11, "main"))
	fake.rest[11] = map[string]any{
		"number": 11, "title": "an approved change", "html_url": "https://github.com/acme/widgets/pull/11",
		"state": "open", "updated_at": "2026-03-01T00:00:00Z",
		"head": map[string]any{"ref": "branch-11", "sha": "head-11", "repo": map[string]any{"full_name": "acme/widgets"}},
		"base": map[string]any{"ref": "main"},
	}
	var logs logtest.Buffer
	r.logger = slog.New(slog.NewJSONHandler(&logs, nil))
	const message = "dispatch: merge window reconcile pass"
	const rules = "GET /repos/{owner}/{repo}/rules/branches/{branch}"
	const pull = "GET /repos/{owner}/{repo}/pulls/{number}"
	want := [][]githubapp.RequestCount{
		{
			{Endpoint: "GET /repos/{owner}/{repo}/installation", Repository: repo, Answer: 200, Count: 2},
			{Endpoint: pull, Repository: repo, Installation: "1", Answer: 200, Count: 1},
			{Endpoint: pull, Repository: repo, Installation: "1", Answer: 502, Count: 1},
			{Endpoint: pull + "/commits", Repository: repo, Installation: "1", Answer: 200, Count: 1},
			{Endpoint: rules, Repository: repo, Installation: "1", Answer: 200, Count: 1},
			{Endpoint: "POST /app/installations/{installation}/access_tokens", Repository: repo, Installation: "1", Answer: 201, Count: 1},
			{Endpoint: "POST /graphql", Repository: repo, Installation: "1", Answer: 200, Count: 2},
		},
		{
			{Endpoint: rules, Repository: repo, Installation: "1", Answer: 304, Count: 1},
			{Endpoint: "POST /graphql", Repository: repo, Installation: "1", Answer: 200, Count: 2},
		},
	}
	for i, want := range want {
		before := fake.requests.Load()
		var retries []time.Duration
		if i == 0 {
			retries = []time.Duration{githubPageRetryWait}
		}
		if err := callPastPageRetries(t, r, func() error { return r.Pass(t.Context()) }, retries...); err != nil {
			t.Fatalf("pass %d: %v", i+1, err)
		}
		lines := strings.Split(strings.TrimSpace(logs.Lines(message)), "\n")
		if len(lines) != i+1 {
			t.Fatalf("pass %d: got %d log entries, want %d: %s", i+1, len(lines), i+1, lines)
		}
		var logged struct {
			Requests  []githubapp.RequestCount `json:"requests"`
			OpenPages int                      `json:"open_pages"`
		}
		if err := json.Unmarshal([]byte(lines[i]), &logged); err != nil {
			t.Fatal(err)
		}
		if logged.OpenPages != 1 {
			t.Errorf("pass %d logged %d open pull request pages, want 1", i+1, logged.OpenPages)
		}
		var total int64
		for _, entry := range logged.Requests {
			total += int64(entry.Count)
		}
		if received := fake.requests.Load() - before; total != received {
			t.Errorf("pass %d logged %d requests, but GitHub received %d", i+1, total, received)
		}
		if !slices.Equal(logged.Requests, want) {
			t.Errorf("pass %d requests:\n got %+v\nwant %+v", i+1, logged.Requests, want)
		}
	}
}

func TestAReconcileDoesNotMoveTheBaseBackOverAPush(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	if _, err := r.pool.Exec(t.Context(), `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ('acme/widgets', 'main', 'base', '{}', now())`); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	fake.beforeQueue = sync.OnceFunc(func() {
		if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"}, `{"kind":"push","repo":"acme/widgets","ref":"refs/heads/main","before":"base","after":"b2"}`); err != nil {
			t.Error(err)
		}
	})
	fake.mu.Unlock()
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	if read, err := ReadWindow(t.Context(), r.pool, "acme/widgets"); err != nil || read.Repository == nil || read.Repository.BaseSHA != "b2" {
		t.Fatalf("the base after a pass that read base and a push to b2 during it = %+v, %v; want b2", read.Repository, err)
	}
}

// A reconcile that read before the intake committed cannot overwrite the newer projection.
func TestWindowReconcilePreservesCheckFacts(t *testing.T) {
	t.Parallel()
	red := windowRecord(3, windowRecordRun{"ci-ok", 900, "failure"})
	for _, row := range []struct {
		name   string
		held   cievents.Head
		record cievents.Head
		stale  bool
		want   string
	}{
		{"an older record that holds no run of the red check", red,
			windowRecord(2, windowRecordRun{"lint", 950, "success"}), true,
			"checks=head-7 failed=[ci-ok] passed=[] running=[] unread=false"},
		{"a record of the same run at an older generation", windowRecord(5, windowRecordRun{"ci-ok", 900, "failure"}),
			windowRecord(4, windowRecordRun{"ci-ok", 900, ""}), true,
			"checks=head-7 failed=[ci-ok] passed=[] running=[] unread=false"},
		{"a later green run of the red check", red,
			windowRecord(6, windowRecordRun{"ci-ok", 900, "failure"}, windowRecordRun{"ci-ok", 901, "success"}), false,
			"checks=head-7 failed=[] passed=[ci-ok] running=[] unread=false"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			ci := &windowTestCI{head: row.record, present: true}
			r, _ := newWindowTestReconcileWithoutRateLedger(t, ci)
			seedWindowRepository(t, ctx, r.pool)
			recordWindowView(t, ctx, r.pool, 7, "head-7", row.held)
			if row.stale {
				ci.during = sync.OnceFunc(func() {
					if err := advanceWindowFixtureEvidence(ctx, r.pool, "head-7"); err != nil {
						t.Error(err)
						return
					}
					view := windowViewOf(row.held)
					var err error
					view.Evidence, err = readWindowEvidence(ctx, r.pool, "acme/widgets", "head-7")
					if err != nil {
						t.Error(err)
						return
					}
					if wrote, err := recordWindowObservation(ctx, r.pool, "acme/widgets", 7, "head-7", view, nil); err != nil || !wrote {
						t.Errorf("replacement projection wrote=%t, err=%v; want it recorded", wrote, err)
					}
				})
			} else if err := advanceWindowFixtureEvidence(ctx, r.pool, "head-7"); err != nil {
				t.Fatal(err)
			}
			if err := r.Pass(t.Context()); err != nil {
				t.Fatalf("Pass: %v", err)
			}
			if got := windowCurrentChecks(t, t.Context(), r.pool); got != row.want {
				t.Fatalf("#7's checks after the pass = %s, want %s", got, row.want)
			}
		})
	}
}

func TestAPrunedMergeGroupDoesNotOpenAgain(t *testing.T) {
	t.Parallel()
	r, _ := newWindowTestReconcile(t, &windowTestCI{present: true})
	group := func(action, head string) string {
		return fmt.Sprintf(`{"kind":"merge_group","action":%q,"repo":"acme/widgets","head_sha":%q,"head_ref":"queue","base_sha":"base"}`, action, head)
	}
	for _, payload := range []string{group("checks_requested", "destroyed"), group("destroyed", "destroyed"), group("checks_requested", "abandoned"), group("checks_requested", "ancient"), group("destroyed", "ancient")} {
		if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"}, payload); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.pool.Exec(t.Context(), `
		update merge_window_merge_groups set received_at = now() - interval '2 hours',
			destroyed_at = case when head_sha = 'ancient' then now() - interval '73 hours' when destroyed_at is not null then now() - interval '2 hours' end`); err != nil {
		t.Fatal(err)
	}
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("Pass: %v", err)
	}
	for _, payload := range []string{group("checks_requested", "destroyed"), group("checks_requested", "abandoned")} {
		if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"}, payload); err != nil {
			t.Fatal(err)
		}
	}
	if read, err := ReadWindow(t.Context(), r.pool, "acme/widgets"); err != nil || len(read.MergeGroups) != 0 {
		t.Fatalf("the open merge groups after late checks_requested of a destroyed and a pruned group = %v, %v; want none", read.MergeGroups, err)
	}
	var ancient int
	if err := r.pool.QueryRow(t.Context(), `select count(*) from merge_window_merge_groups where head_sha = 'ancient'`).Scan(&ancient); err != nil || ancient != 0 {
		t.Fatalf("the group destroyed 73 hours ago has %d rows (%v), want none", ancient, err)
	}
}

func TestTheQueueReadPrunesGroupsPastQueuedEntries(t *testing.T) {
	t.Parallel()
	checksRequested := func(head string) string {
		return fmt.Sprintf(`{"kind":"merge_group","action":"checks_requested","repo":"acme/widgets","head_sha":%q,"head_ref":"queue","base_sha":"base"}`, head)
	}
	entry := func(group any, number int, head, state string, position int) map[string]any {
		pull := any(nil)
		if number != 0 {
			pull = map[string]any{"number": number, "headRefOid": head}
		}
		return map[string]any{"headCommit": group, "pullRequest": pull, "state": state, "position": position}
	}
	for _, row := range []struct {
		name   string
		second any
		want   []string
	}{
		{"a QUEUED entry whose pull request the read names", entry(nil, 8, "head-8", "QUEUED", 2), []string{"group-7", "young"}},
		{"an UNMERGEABLE entry whose pull request the read names", entry(nil, 8, "head-8", "UNMERGEABLE", 2), []string{"group-7", "young"}},
		{"an AWAITING_CHECKS entry with no head commit", entry(nil, 8, "head-8", "AWAITING_CHECKS", 2), []string{"group-7", "stale", "young"}},
		{"an unknown-state entry with no head commit", entry(nil, 8, "head-8", "A_STATE_GITHUB_ADDS_LATER", 2), []string{"group-7", "stale", "young"}},
		{"a QUEUED entry the read could not read", entry(nil, 0, "", "QUEUED", 2), []string{"group-7", "stale", "young"}},
		{"an UNMERGEABLE entry the read could not read", entry(nil, 0, "", "UNMERGEABLE", 2), []string{"group-7", "stale", "young"}},
		{"a null entry", nil, []string{"group-7", "stale", "young"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 8, "main")
			for _, head := range []string{"stale", "group-7", "young"} {
				if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"}, checksRequested(head)); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := r.pool.Exec(t.Context(), `
				update merge_window_merge_groups set received_at = now() - interval '2 hours' where head_sha <> 'young'`); err != nil {
				t.Fatal(err)
			}
			fake.mu.Lock()
			fake.pulls = append(fake.pulls, windowTestPull(8, "main"))
			fake.queue = []any{entry(map[string]any{"oid": "group-7"}, 7, "head-7", "AWAITING_CHECKS", 1), row.second}
			fake.mu.Unlock()
			if err := r.Pass(t.Context()); err != nil {
				t.Fatalf("Pass: %v", err)
			}
			read, err := ReadWindow(t.Context(), r.pool, "acme/widgets")
			if err != nil {
				t.Fatalf("ReadWindow: %v", err)
			}
			if !slices.Equal(read.MergeGroups, row.want) {
				t.Fatalf("the open merge groups after the queue read = %v, want %v", read.MergeGroups, row.want)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestTheReviewPagesOfOnePullRequestAreBounded(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	if _, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"}, `{"kind":"review","action":"submitted","repo":"acme/widgets","number":"7","head_sha":"head-7","author":"bob","review_id":"70","state":"approved","commit_id":"head-7","submitted_at":"2026-01-01T00:00:00Z"}`); err != nil {
		t.Fatal(err)
	}
	pull := windowTestPull(7, "main")
	pull["latestOpinionatedReviews"].(map[string]any)["pageInfo"] = map[string]any{"hasNextPage": true, "endCursor": "page-0"}
	fake.mu.Lock()
	fake.pulls, fake.reviewsPastBound = []map[string]any{pull}, true
	fake.mu.Unlock()
	if err := r.Pass(testwait.Context(t)); err != nil {
		t.Fatalf("Pass over a pull request with review pages past the bound: %v", err)
	}
	if !windowReviewsUnread(t, r, "acme/widgets", 7) {
		t.Fatalf("#7's facts row after review pages past the bound = %q, want its reviews unread", factsRow(t, r, 7))
	}
	if p := windowFactsOf(t, r, 7); p.Facts == nil || !slices.Contains(p.Facts.Unread, mergewindow.UnreadReviews) {
		t.Fatalf("#7 after review pages past the bound = %+v, want its reviews unread", p.Facts)
	}
	var kept int
	if err := r.pool.QueryRow(t.Context(), `select count(*) from pull_request_reviews where number = 7 and reviewer = 'bob'`).Scan(&kept); err != nil || kept != 1 {
		t.Fatalf("bob's review row of #7 after review pages past the bound: %d rows (%v), want it kept", kept, err)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.reviewPages != windowReviewPages-1 {
		t.Fatalf("the pass read %d further pages of #7's reviews, want %d: %d pages in all", fake.reviewPages, windowReviewPages-1, windowReviewPages)
	}
}

func TestARefusedReviewPageRecordsANewSubjectWithItsReviewsUnread(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	if _, err := r.pool.Exec(t.Context(), `delete from pull_request_heads where repo = 'acme/widgets' and number = 7`); err != nil {
		t.Fatal(err)
	}
	pull := windowTestPull(7, "main")
	pull["latestOpinionatedReviews"].(map[string]any)["pageInfo"] = map[string]any{"hasNextPage": true, "endCursor": "page-0"}
	fake.mu.Lock()
	fake.pulls, fake.reviewsRefused = []map[string]any{pull}, true
	fake.rest[7] = map[string]any{"number": 7, "title": "seven", "html_url": "https://github.com/acme/widgets/pull/7", "state": "open", "updated_at": "2026-03-01T00:00:00Z",
		"head": map[string]any{"ref": "branch-7", "sha": "head-7", "repo": map[string]any{"full_name": "acme/widgets"}}, "base": map[string]any{"ref": "main"}}
	fake.mu.Unlock()
	if err := r.Pass(t.Context()); err == nil {
		t.Fatal("the pass whose review page GitHub refused answered no error")
	}
	read, err := ReadWindow(t.Context(), r.pool, "acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(read.PullRequests, func(p WindowPullRequest) bool { return p.Head.Number == 7 })
	if i < 0 || read.PullRequests[i].Head.HeadSHA != "head-7" || read.PullRequests[i].Facts == nil || !slices.Contains(read.PullRequests[i].Facts.Unread, mergewindow.UnreadReviews) {
		t.Fatalf("#7 after a refused review page = %+v, facts %q; want it at head-7 with its reviews unread", read.PullRequests, factsRow(t, r, 7))
	}
}

func TestAnIncompleteReviewReadKeepsEveryListedSubject(t *testing.T) {
	t.Parallel()
	t.Run("deadline", func(t *testing.T) {
		t.Parallel()
		r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
		pull := windowTestPull(7, "main")
		pull["latestOpinionatedReviews"].(map[string]any)["pageInfo"] = map[string]any{"hasNextPage": true, "endCursor": "page-0"}
		passClock := clocktest.New(time.Now())
		ctx, cancel := passClock.WithTimeout(t.Context(), windowPassTimeout)
		defer cancel()
		fake.mu.Lock()
		fake.pulls = []map[string]any{pull}
		fake.holdReviews = func() { passClock.Advance(windowPassTimeout) }
		fake.mu.Unlock()
		if err := r.Pass(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("the pass whose deadline passed during a page of #7's reviews answered %v, want its deadline", err)
		}
		read, err := ReadWindow(t.Context(), r.pool, "acme/widgets")
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(read.PullRequests, func(p WindowPullRequest) bool { return p.Head.Number == 7 })
		if i < 0 || read.PullRequests[i].Facts == nil || !slices.Contains(read.PullRequests[i].Facts.Unread, mergewindow.UnreadReviews) {
			t.Fatalf("#7 after a page of its reviews met the pass's deadline = %+v, facts %q; want it with its reviews unread", read.PullRequests, factsRow(t, r, 7))
		}
	})
	t.Run("a later subject", func(t *testing.T) {
		t.Parallel()
		r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
		seedWindowHead(t, t.Context(), r.pool, "acme/widgets", 8, "main")
		pull := windowTestPull(7, "main")
		pull["latestOpinionatedReviews"].(map[string]any)["pageInfo"] = map[string]any{"hasNextPage": true, "endCursor": "page-0"}
		fake.mu.Lock()
		fake.pulls, fake.reviewsRefused = []map[string]any{pull, windowTestPull(8, "main")}, true
		fake.mu.Unlock()
		if err := r.Pass(t.Context()); err == nil {
			t.Fatal("the pass whose page of #7's reviews GitHub refused answered no error")
		}
		read, err := ReadWindow(t.Context(), r.pool, "acme/widgets")
		if err != nil {
			t.Fatal(err)
		}
		seven := slices.IndexFunc(read.PullRequests, func(p WindowPullRequest) bool { return p.Head.Number == 7 })
		if seven < 0 || read.PullRequests[seven].Facts == nil || !slices.Contains(read.PullRequests[seven].Facts.Unread, mergewindow.UnreadReviews) {
			t.Fatalf("#7 after GitHub refused a page of its reviews = %+v, facts %q; want it with its reviews unread", read.PullRequests, factsRow(t, r, 7))
		}
		eight := slices.IndexFunc(read.PullRequests, func(p WindowPullRequest) bool { return p.Head.Number == 8 })
		if eight < 0 || read.PullRequests[eight].Facts == nil || slices.Contains(read.PullRequests[eight].Facts.Unread, mergewindow.UnreadReviews) {
			t.Fatalf("#8, listed after #7, after a page of #7's reviews failed = %+v, facts %q; want its approval written and its reviews read", read.PullRequests, factsRow(t, r, 8))
		}
	})
}

func windowCapture(t *testing.T, kind string) (map[string]any, json.RawMessage) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "window_"+kind+".json"))
	if err != nil {
		t.Fatalf("read the captured %s answer: %v", kind, err)
	}
	var capture struct {
		Request struct {
			Variables map[string]any `json:"variables"`
		} `json:"request"`
		Response json.RawMessage `json:"response"`
	}
	if err := json.Unmarshal(data, &capture); err != nil {
		t.Fatalf("decode the captured %s answer: %v", kind, err)
	}
	return capture.Request.Variables, capture.Response
}

// If this test fails because it is brittle, delete it.
func TestWindowReconcileReadsGitHubsCapturedAnswers(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	_, queue := windowCapture(t, "queue")
	_, open := windowCapture(t, "open")
	directVariables, direct := windowCapture(t, "direct")
	_, rules := windowCapture(t, "rules")
	_, codeOwners := windowCapture(t, "codeowners")
	var listed struct {
		Data windowOpenRead `json:"data"`
	}
	if err := json.Unmarshal(open, &listed); err != nil || listed.Data.Repository == nil || listed.Data.Repository.PullRequests == nil {
		t.Fatalf("decode the captured open pull request list: %v", err)
	}
	pulls := listed.Data.Repository.PullRequests.Nodes
	var lastPage map[string]any
	if err := json.Unmarshal(open, &lastPage); err != nil {
		t.Fatal(err)
	}
	object := lastPage
	for _, key := range []string{"data", "repository", "pullRequests", "pageInfo"} {
		next, ok := object[key].(map[string]any)
		if !ok {
			t.Fatalf("the captured open pull request list has no %s object", key)
		}
		object = next
	}
	object["hasNextPage"] = false
	var queued struct {
		Data struct {
			Repository struct {
				Queue struct {
					Entries struct {
						Nodes []struct {
							Head struct {
								OID string `json:"oid"`
							} `json:"headCommit"`
							Position int    `json:"position"`
							State    string `json:"state"`
							Pull     struct {
								Number int `json:"number"`
							} `json:"pullRequest"`
						} `json:"nodes"`
					} `json:"entries"`
				} `json:"mergeQueue"`
			} `json:"repository"`
		} `json:"data"`
	}
	if err := json.Unmarshal(queue, &queued); err != nil {
		t.Fatal(err)
	}
	queuedNumbers := map[int]bool{}
	for _, entry := range queued.Data.Repository.Queue.Entries.Nodes {
		queuedNumbers[entry.Pull.Number] = true
	}
	merged := int(directVariables["n0"].(float64))
	var directAnswer struct {
		Data struct {
			Repository map[string]json.RawMessage `json:"repository"`
		} `json:"data"`
	}
	if err := json.Unmarshal(direct, &directAnswer); err != nil || directAnswer.Data.Repository["p0"] == nil {
		t.Fatalf("decode the captured direct read: %v", err)
	}
	var capturedPull map[string]any
	if err := json.Unmarshal(directAnswer.Data.Repository["p0"], &capturedPull); err != nil {
		t.Fatal(err)
	}
	if len(pulls) == 0 || len(queued.Data.Repository.Queue.Entries.Nodes) == 0 {
		t.Fatalf("the captures hold %d listed and %d queued pull requests, want some of each", len(pulls), len(queued.Data.Repository.Queue.Entries.Nodes))
	}
	fake := newFakeGitHub(t)
	fake.handle("POST /graphql", func(w http.ResponseWriter, req *http.Request) {
		var body struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		selection := windowFixtureQuery(t, w, body.Query)
		if selection == nil {
			return
		}
		switch {
		case strings.Contains(body.Query, "mergeQueue"):
			_, _ = w.Write(queue)
		case strings.Contains(body.Query, "pullRequests(states:OPEN"):
			data := selection.projectObject(lastPage["data"].(map[string]any), nil)
			mustEncode(t, w, map[string]any{"data": data})
		case strings.Contains(body.Query, "object(expression:"):
			_, _ = w.Write(codeOwners)
		case strings.Contains(body.Query, "pullRequest(number:$n0)"):
			repository := map[string]any{}
			var errs []any
			for i, n := range windowAliasNumbers(body.Variables) {
				alias := fmt.Sprintf("p%d", i)
				if n == merged {
					repository[alias] = selection.at("repository", alias).projectObject(capturedPull, nil)
					continue
				}
				repository[alias] = nil
				errs = append(errs, map[string]any{"type": "NOT_FOUND", "message": "not captured", "path": []any{"repository", alias}})
			}
			repository["nameWithOwner"] = "cybermonklabs/legion"
			mustEncode(t, w, map[string]any{"data": map[string]any{"repository": repository}, "errors": errs})
		default:
			t.Errorf("a query the captures do not answer: %s %v", body.Query, body.Variables)
			http.Error(w, "not captured", http.StatusInternalServerError)
		}
	})
	const rulesETag = `"captured-rules"`
	ruleResponses := make(chan int, 4)
	fake.handle("GET /repos/cybermonklabs/legion/rules/branches/main", func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("ETag", rulesETag)
		if req.Header.Get("If-None-Match") == rulesETag {
			ruleResponses <- http.StatusNotModified
			w.WriteHeader(http.StatusNotModified)
			return
		}
		ruleResponses <- http.StatusOK
		_, _ = w.Write(rules)
	})
	fake.handle("GET /repos/cybermonklabs/legion/pulls/{number}/files", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		mustEncode(t, w, map[string]any{"message": "Not Found"})
	})
	if _, err := pool.Exec(ctx, `
		insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at)
		values ('cybermonklabs/legion', $1, 'alice', 1, 'APPROVED', 'old', now())`, merged); err != nil {
		t.Fatal(err)
	}
	r := NewWindowReconcile(pool, fake.newTestClient(), &windowTestCI{present: true}, []string{"cybermonklabs/legion"}, nil)
	r.clock = clocktest.New(windowTestStart)
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("Pass over the captured answers: %v", err)
	}
	for _, pull := range pulls {
		if pull.Reviews.PageInfo.HasNextPage {
			t.Fatalf("the captured #%d has a second page of reviews, which this test does not serve", pull.Number)
		}
		opinions := 0
		for _, review := range pull.Reviews.Nodes {
			if review.opinion() {
				opinions++
			}
		}
		var head *string
		var reviews int
		if err := pool.QueryRow(ctx, `
			select (select head_sha from pull_request_window_facts where repo = 'cybermonklabs/legion' and number = $1),
				(select count(*) from pull_request_reviews where repo = 'cybermonklabs/legion' and number = $1)`,
			pull.Number).Scan(&head, &reviews); err != nil {
			t.Fatalf("the facts of the listed #%d: %v", pull.Number, err)
		}
		if !pull.approved() {
			if (head != nil && !queuedNumbers[pull.Number]) || reviews != 0 {
				t.Fatalf("the unapproved listed #%d: head %v, %d reviews, queued %t; want no facts unless queued and no reviews", pull.Number, head, reviews, queuedNumbers[pull.Number])
			}
			continue
		}
		if head == nil || *head != pull.Head || reviews != opinions {
			t.Fatalf("the approved listed #%d is recorded at %v with %d reviews, want %s with %d", pull.Number, head, reviews, pull.Head, opinions)
		}
	}
	for _, entry := range queued.Data.Repository.Queue.Entries.Nodes {
		var isQueued, isGroup bool
		if err := pool.QueryRow(ctx, `
			select coalesce((select queued from pull_request_window_facts where repo = 'cybermonklabs/legion' and number = $1), false),
				exists (select 1 from merge_window_merge_groups where repo = 'cybermonklabs/legion' and head_sha = $2)`,
			entry.Pull.Number, entry.Head.OID).Scan(&isQueued, &isGroup); err != nil || !isQueued || isGroup != (entry.Head.OID != "") {
			t.Fatalf("the queue entry #%d at %q: queued %t, a merge group %t (%v); want queued, and a merge group where it has a head commit", entry.Pull.Number, entry.Head.OID, isQueued, isGroup, err)
		}
	}
	recorded, err := ReadWindow(ctx, pool, "cybermonklabs/legion")
	if err != nil || len(recorded.Queue) != len(queued.Data.Repository.Queue.Entries.Nodes) {
		t.Fatalf("the recorded queue = %+v, %v; want the %d captured entries", recorded.Queue, err, len(queued.Data.Repository.Queue.Entries.Nodes))
	}
	for k, entry := range queued.Data.Repository.Queue.Entries.Nodes {
		if got := recorded.Queue[k]; got.Number != entry.Pull.Number || got.Position != entry.Position || got.State != entry.State || got.Group != entry.Head.OID {
			t.Fatalf("recorded entry %d = %+v, want #%d at position %d, %s, head commit %q", k, got, entry.Pull.Number, entry.Position, entry.State, entry.Head.OID)
		}
	}
	if recorded.Repository == nil || !slices.Equal(recorded.Repository.RequiredChecks, []string{"CodeQL", "ci-ok", "pr-title"}) {
		t.Fatalf("the repository = %+v; want the required CodeQL, ci-ok and pr-title", recorded.Repository)
	}
	var left int
	if err := pool.QueryRow(ctx, `select count(*) from pull_request_reviews where repo = 'cybermonklabs/legion' and number = $1`, merged).Scan(&left); err != nil || left != 0 {
		t.Fatalf("the merged #%d keeps %d reviews (%v), want none", merged, left, err)
	}
	if err := r.Pass(ctx); err != nil {
		t.Fatalf("revalidate unchanged branch rules: %v", err)
	}
	if len(ruleResponses) != 2 {
		t.Fatalf("branch rules got %d responses in two complete passes, want 2", len(ruleResponses))
	}
	if first, second := <-ruleResponses, <-ruleResponses; first != http.StatusOK || second != http.StatusNotModified {
		t.Fatalf("unchanged rules used response codes %d, %d; want 200, 304", first, second)
	}
	reread, err := ReadWindow(ctx, pool, "cybermonklabs/legion")
	if err != nil || reread.Repository == nil || !slices.Equal(reread.Repository.RequiredChecks, []string{"CodeQL", "ci-ok", "pr-title"}) {
		t.Fatalf("after revalidation, repository = %+v, %v; want the same required rules", reread.Repository, err)
	}
	wantRules := mergewindow.BranchRules{Read: true, CheckApps: map[string][]int64{"ci-ok": {15368}, "pr-title": {15368}}, MergeQueue: true}
	if got := mergewindow.BuildSnapshot(WindowSnapshotInput(reread, "cybermonklabs/legion"), time.Now()).Rules; !reflect.DeepEqual(got, wantRules) {
		t.Fatalf("after revalidation, the snapshot's branch rules are %+v; want %+v", got, wantRules)
	}
	var path, content, unread string
	var approvals int
	var owners bool
	if err := pool.QueryRow(ctx, `
		select o.path, o.content, o.unread, w.required_approving_review_count, w.require_code_owner_review
		from merge_window_code_owners o join merge_window_repositories w using (repo) where repo = 'cybermonklabs/legion'`).
		Scan(&path, &content, &unread, &approvals, &owners); err != nil || path != ".github/CODEOWNERS" || !strings.Contains(content, "skills/ @sjawhar") || unread != "" ||
		approvals != 1 || !owners {
		t.Fatalf("after revalidation the code owners recorded are %s %q (unread %q) under %d approvals, code owners %t (%v); want .github/CODEOWNERS read, one approval and a code owner's review",
			path, content, unread, approvals, owners, err)
	}
}

func TestWindowRulesRevalidateOnlyTheCompletePage(t *testing.T) {
	t.Parallel()
	fake := newFakeGitHub(t)
	r := NewWindowReconcile(nil, fake.newTestClient(), nil, []string{"acme/widgets"}, nil)
	repo, err := settingRepo("acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	const rule = `{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"ci-ok"}]}}`
	const tool = `[{"type":"code_scanning","parameters":{"code_scanning_tools":[{"tool":"CodeQL"}]}}]`
	type page struct {
		sent, reply, body string
		status, nextPage  int
	}
	var mu sync.Mutex
	var pages []page
	const rulePath = "GET /repos/acme/widgets/rules/branches/{branch}"
	serveRules := func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if len(pages) == 0 {
			t.Errorf("unexpected rules read: %s", req.URL)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		p := pages[0]
		pages = pages[1:]
		if sent := req.Header.Get("If-None-Match"); sent != p.sent {
			t.Errorf("%s sent validator %q, want %q", req.URL, sent, p.sent)
		}
		w.Header().Set("ETag", p.reply)
		if p.nextPage != 0 {
			githubtest.LinkNextPage(w, req, p.nextPage)
		}
		w.WriteHeader(p.status)
		_, _ = w.Write([]byte(p.body))
	}
	fake.handle(rulePath, serveRules)
	check := func(branch string, want []string, wantError bool, next ...page) {
		t.Helper()
		mu.Lock()
		pages = next
		mu.Unlock()
		got, err := r.readRules(t.Context(), repo, branch)
		if (err != nil) != wantError || !slices.Equal(got.required, want) {
			t.Fatalf("rules on %s = %v, %v; want %v, error %t", branch, got.required, err, want, wantError)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(pages) != 0 {
			t.Fatalf("read did not consume %d rules pages", len(pages))
		}
	}
	check("main", []string{"ci-ok"}, false, page{reply: `"old"`, body: `[` + rule + `]`, status: 200})
	check("main", nil, true, page{sent: `"old"`, body: `{"message":"temporarily unavailable"}`, status: http.StatusServiceUnavailable})
	check("main", nil, false, page{sent: `"old"`, reply: `"removed"`, body: `[]`, status: 200})
	check("trunk", []string{"ci-ok"}, false, page{reply: `"other"`, body: `[` + rule + `]`, status: 200})
	check("trunk", []string{"CodeQL", "ci-ok"}, false,
		page{sent: `"other"`, nextPage: 7, status: 304},
		page{reply: `"grew"`, nextPage: 7, body: `[` + rule + `]`, status: 200},
		page{body: tool, status: 200})
	check("trunk", nil, false, page{body: `[]`, status: 200})
	check("trunk", nil, true, page{status: 304})
	check("trunk", nil, true, page{status: 200, body: `null`})
	full := `[` + strings.Repeat(rule+",", 99) + rule + `]`
	check("trunk", []string{"ci-ok"}, false, page{reply: `"full"`, body: full, status: 200})
	check("trunk", nil, false, page{body: `[]`, status: 200})
	check("trunk", []string{"ci-ok"}, false, page{reply: `"first-installation"`, body: `[` + rule + `]`, status: 200})
	check("trunk", []string{"ci-ok"}, false, page{sent: `"first-installation"`, status: 304})
	other := newFakeGitHub(t)
	other.installID = fake.installID + 1
	other.handle(rulePath, serveRules)
	r.github = other.newTestClient()
	check("trunk", []string{"CodeQL"}, false, page{reply: `"second-installation"`, body: tool, status: 200})
}

func TestMissingDirectAliasMarksThatPullUnread(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	for _, number := range []int{7, 8, 9} {
		seedWindowHead(t, t.Context(), r.pool, "acme/widgets", number, "main")
		if _, err := r.pool.Exec(t.Context(), `
			insert into pull_request_window_facts (repo, number, head_sha, unread)
			values ('acme/widgets', $1, $2, '{}')
			on conflict (repo, number) do update set unread = '{}'`, number, fmt.Sprintf("head-%d", number)); err != nil {
			t.Fatal(err)
		}
	}
	fake.mu.Lock()
	for _, number := range []int{7, 8, 9} {
		fake.direct[number] = windowTestPull(number, "main")
	}
	fake.omitDirect = map[int]bool{8: true}
	fake.mu.Unlock()
	repo, err := settingRepo("acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	var cost windowPassCost
	if err := r.readDirect(t.Context(), repo, []int{7, 8, 9}, &cost); err != nil {
		t.Fatal(err)
	}
	var unread []string
	if err := r.pool.QueryRow(t.Context(), `select unread from pull_request_window_facts where repo = 'acme/widgets' and number = 8`).Scan(&unread); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(unread, []string{"reviews", "state"}) {
		t.Fatalf("missing direct alias left facts readable: unread=%v, want [reviews state]", unread)
	}
	for _, number := range []int{7, 9} {
		if err := r.pool.QueryRow(t.Context(), `select unread from pull_request_window_facts where repo = 'acme/widgets' and number = $1`, number).Scan(&unread); err != nil {
			t.Fatal(err)
		}
		if len(unread) != 0 {
			t.Fatalf("answered pull #%d marked unread: %v", number, unread)
		}
	}
}

func windowTestStartOf(t *testing.T, r *WindowReconcile) time.Time {
	t.Helper()
	now := r.clock.Now()
	s, err := NewAttributor().LoadWindowSnapshot(t.Context(), r.pool, "acme/widgets", now)
	if err != nil {
		t.Fatalf("load the window's snapshot of acme/widgets: %v", err)
	}
	s = mergewindow.RunningHolderLimits{"acme/widgets": time.Hour}.Apply(s, now)
	for _, p := range s.PullRequests {
		if p.Number == 7 && p.Head == "head-7" {
			return p.RequiredCheckStart
		}
	}
	t.Fatalf("#7 at head-7 is not in the window's snapshot: %+v", s.PullRequests)
	return time.Time{}
}

func TestTheFirstReconcileStoresTheFirstRequiredCheckStart(t *testing.T) {
	t.Parallel()
	ci := &windowTestCI{}
	ci.set(holderWindowHead(cirecord.State{Generation: 1, Checks: map[string]cirecord.Check{
		"ci-ok": {Name: "ci-ok", CheckRunID: 1, Status: "queued"}}}), true, nil)
	r, _ := newWindowTestReconcile(t, ci)
	var rows int
	if err := r.pool.QueryRow(t.Context(), `select count(*) from merge_window_repositories`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("the repositories before the first reconcile: %d (%v); want none", rows, err)
	}
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("the first reconcile: %v", err)
	}
	if start := windowTestStartOf(t, r); start.Before(windowTestStart) || start.After(r.clock.Now()) {
		t.Fatalf("the first required-check start of #7 at head-7 is %v; want the first reconcile's read, from %s to %s", start, windowTestStart, r.clock.Now())
	}
}

func TestAnIntakeReadBeforeTheRepositorysFirstRulesIsTheFirstRequiredCheckStart(t *testing.T) {
	t.Parallel()
	state := cirecord.State{Generation: 1, Checks: map[string]cirecord.Check{"ci-ok": {Name: "ci-ok", CheckRunID: 1, Status: "queued"}}}
	ci := &windowTestCI{}
	ci.set(holderWindowHead(state), true, nil)
	r, _ := newWindowTestReconcile(t, ci)
	intakeRead := r.clock.Now().Add(-10 * time.Minute).Truncate(time.Microsecond)
	if _, err := recordLegacyWindowObservation(withWindowReadAt(t.Context(), intakeRead), r.pool, "acme/widgets", 7, "head-7", cirecord.SummaryOf(state), nil); err != nil {
		t.Fatalf("the intake's record of #7's checks settlement: %v", err)
	}
	var rows int
	if err := r.pool.QueryRow(t.Context(), `select count(*) from merge_window_repositories`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("the repositories at the intake's read: %d (%v); want none, so no rules were known", rows, err)
	}
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("the first reconcile: %v", err)
	}
	if start := windowTestStartOf(t, r); !start.Equal(intakeRead) {
		t.Fatalf("the first required-check start of #7 at head-7 is %v; want the intake's read at %s, before the repository's first rules", start, intakeRead)
	}
}

func TestADelayedEarlierReadIsTheFirstRequiredCheckStart(t *testing.T) {
	t.Parallel()
	ci := &windowTestCI{}
	ci.set(holderWindowHead(cirecord.State{Generation: 2, Checks: map[string]cirecord.Check{
		"ci-ok": {Name: "ci-ok", CheckRunID: 2, Status: "completed", Conclusion: "success"}}}), true, nil)
	r, _ := newWindowTestReconcile(t, ci)
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("the reconcile: %v", err)
	}
	intakeRead := r.clock.Now().Add(-10 * time.Minute).Truncate(time.Microsecond)
	older := cirecord.State{Generation: 1, Checks: map[string]cirecord.Check{"ci-ok": {Name: "ci-ok", CheckRunID: 1, Status: "queued"}}}
	if _, err := recordLegacyWindowObservation(withWindowReadAt(t.Context(), intakeRead), r.pool, "acme/widgets", 7, "head-7", cirecord.SummaryOf(older), nil); err != nil {
		t.Fatalf("the intake's record of #7's older checks settlement: %v", err)
	}
	if start := windowTestStartOf(t, r); !start.Equal(intakeRead) {
		t.Fatalf("the first required-check start of #7 at head-7 is %v; want the intake's earlier read at %s, committed after the reconcile's", start, intakeRead)
	}
}

func TestADelayedQueuedAuxiliaryRunStartsTheRequiredCheckClock(t *testing.T) {
	t.Parallel()
	const job, app = "test-x86_64 (1)", "15368"
	completed := cirecord.State{Generation: 2, Checks: map[string]cirecord.Check{
		job: {Name: job, AppID: app, CheckRunID: 1, Status: "completed", Conclusion: "success"},
	}}
	queued := cirecord.State{Generation: 1, Checks: map[string]cirecord.Check{
		job: {Name: job, AppID: app, CheckRunID: 1, Status: "queued"},
	}}
	ci := &windowTestCI{}
	ci.set(holderWindowHead(completed), true, nil)
	r, fake := newWindowTestReconcile(t, ci)
	fake.app.handle("GET /repos/acme/widgets/rules/branches/main", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{map[string]any{
			"type": "required_status_checks", "parameters": map[string]any{"required_status_checks": []any{
				map[string]any{"context": "ci-ok", "integration_id": 15368},
			}},
		}})
	})

	now := r.clock.Now()
	earlier := now.Add(-10 * time.Minute)
	for _, read := range []struct {
		state cirecord.State
		at    time.Time
	}{{completed, now}, {queued, earlier}} {
		if _, err := recordLegacyWindowObservation(withWindowReadAt(t.Context(), read.at), r.pool, "acme/widgets", 7, "head-7", cirecord.SummaryOf(read.state), nil); err != nil {
			t.Fatalf("record the auxiliary job's read at %s: %v", read.at, err)
		}
	}
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("the first reconcile: %v", err)
	}
	if start := windowTestStartOf(t, r); !start.Equal(earlier) {
		t.Fatalf("the first required-check start is %v; want %v, when only the queued auxiliary job showed that ci-ok was running", start, earlier)
	}
}

func holderWindowHead(state cirecord.State) cievents.Head {
	head := cievents.Head{Known: true, Generation: state.Generation}
	for _, run := range state.Checks {
		appID, _ := strconv.ParseInt(run.AppID, 10, 64)
		head.Runs = append(head.Runs, cievidence.CheckRun{ID: int64(run.CheckRunID), Name: run.Name, AppID: appID,
			CheckSuiteID: 1, Status: cievidence.RunStatus(run.Status), Conclusion: cievidence.Conclusion(run.Conclusion)})
	}
	return head
}

func TestWindowReconcileClearsCheckReasonsWithinTheObservation(t *testing.T) {
	t.Parallel()
	for _, reject := range []bool{false, true} {
		name := "outer commit releases the cleanup savepoint"
		if reject {
			name = "cleanup failure keeps the observation"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			ci := &windowTestCI{present: true}
			r, _ := newWindowTestReconcileWithoutRateLedger(t, ci)
			seedWindowRepository(t, ctx, r.pool)
			if err := r.Pass(ctx); err != nil {
				t.Fatal(err)
			}

			sent := new(storetest.SentStatements)
			r.pool = storetest.SentStore(t, &store.Store{Pool: r.pool}, sent, storetest.SentStoreWithMaxConns(1)).Pool
			repo, err := settingRepo("acme/widgets")
			if err != nil {
				t.Fatal(err)
			}
			const number, head = 7, "head-7"
			if err := r.readChecks(ctx, repo, number, head, &windowPassCost{}); err != nil {
				t.Fatal(err)
			}
			// The deferred observation trigger only clears the reason for the observed head.
			key := windowChecksSourceCauseKey("former-head", false)
			if _, err := r.pool.Exec(ctx, `update pull_request_window_facts
				set unread_causes = jsonb_build_object($3::text, 'the check was unread') where repo = $1 and number = $2`,
				repo.full, number, key); err != nil {
				t.Fatal(err)
			}
			if reject {
				if _, err := r.pool.Exec(ctx, `alter table pull_request_window_facts
					add constraint fixture_does_not_clear_checks check (unread_causes <> '{}'::jsonb) not valid`); err != nil {
					t.Fatal(err)
				}
			}

			start := sent.RoundTripCount()
			ci.set(windowRecord(2, windowRecordRun{"ci-ok", 10, "failure"}), true, nil)
			err = r.readChecks(ctx, repo, number, head, &windowPassCost{})
			trips := sent.RoundTripsSince(start)
			if reject {
				if err == nil || !strings.Contains(err.Error(), "fixture_does_not_clear_checks") {
					t.Fatalf("read checks returned %v, want the cleanup constraint error", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}

			var causeKept bool
			var failed []string
			if err := r.pool.QueryRow(ctx, `select f.unread_causes ? $4, c.failed_checks
				from pull_request_window_facts f join pull_request_event_window_checks c using (repo, number)
				where f.repo = $1 and f.number = $2 and c.head_sha = $3`, repo.full, number, head, key).Scan(&causeKept, &failed); err != nil {
				t.Fatal(err)
			}
			if causeKept != reject || !slices.Equal(failed, []string{"ci-ok"}) {
				t.Fatalf("cleanup kept cause=%t and committed failed checks %v, want cause=%t and [ci-ok]", causeKept, failed, reject)
			}
			if blind := sent.Blind(); len(blind) != 0 {
				t.Fatalf("wire observer missed %v", blind)
			}
			var operations []string
			var cleanupFailed bool
			var exchanges []int
			for i, trip := range trips {
				for _, statement := range trip.Statements {
					sql := strings.TrimSpace(statement.SQL)
					var operation string
					switch {
					case strings.HasPrefix(sql, "savepoint "):
						operation = "savepoint"
					case strings.HasPrefix(sql, "update pull_request_window_facts set unread_causes"):
						operation = "cleanup"
						cleanupFailed = statement.Failed && statement.Code == "23514"
					case strings.HasPrefix(sql, "release "):
						operation = "release"
					case strings.HasPrefix(sql, "rollback to savepoint "):
						operation = "rollback to savepoint"
					case sql == "commit" && len(operations) != 0:
						operation = "commit"
					}
					if operation != "" {
						operations = append(operations, operation)
						exchanges = append(exchanges, i)
					}
				}
			}
			want := []string{"savepoint", "cleanup", "commit"}
			if reject {
				want = []string{"savepoint", "cleanup", "rollback to savepoint", "commit"}
			}
			if !slices.Equal(operations, want) {
				t.Fatalf("settlement cleanup completed wire operations %v in exchanges %v, want %v", operations, exchanges, want)
			}
			if cleanupFailed != reject {
				t.Fatalf("cleanup statement failed with check violation=%t, want %t", cleanupFailed, reject)
			}
			t.Logf("settlement cleanup completed wire operations %v in exchanges %v", operations, exchanges)
			if exchanges[0] != exchanges[1] {
				t.Errorf("settlement cleanup SAVEPOINT used exchange %d and cleanup used exchange %d; want one exchange", exchanges[0], exchanges[1])
			}

		})
	}
}

func TestWindowRereadsAPageWhenAStatusReadProvesTheHead(t *testing.T) {
	t.Parallel()
	w := newEventWindowTest(t)
	const repo = "acme/widgets"
	w.status(w.sha, 100, "success", w.at.Add(-time.Minute))
	gapEnd := w.at.Add(161 * time.Second)
	w.gap(101, gapEnd)
	reader := cievents.StoreReader{Queryer: w.pool}
	page := readWindowPage(w.ctx, w.pool, reader, repo, []string{w.sha, repairSHA(812)}, "")[w.sha]
	if page == nil || !strings.Contains(page.view.NotPassed[windowStatusName], "older than a gap of the CI lane") {
		t.Fatalf("the page must start with the older status held: %+v", page)
	}

	// Isolate the time that proves the status. A failed answer may update the
	// older last_message_at field without proving the status.
	w.exec(`update ci_commit_statuses set status_read_at = $3
		where lower(repo) = $1 and head_sha = $2 and context = $4`,
		repo, w.sha, gapEnd.Add(time.Second), windowStatusName)
	_, fresh, err := readWindowRecord(w.ctx, w.pool, reader, repo, w.sha, "")
	if err != nil || fresh.Passed[windowStatusName] != "success" || !slices.Equal(page.view.Evidence, fresh.Evidence) {
		t.Fatalf("individual read after the proof = %+v, error %v, want a passed status with the same stamp %s", fresh, err, page.view.Evidence)
	}

	parsed, err := settingRepo(repo)
	if err != nil {
		t.Fatal(err)
	}
	r := NewWindowReconcile(w.pool, nil, reader, nil, nil)
	if err := r.readChecksWithPage(w.ctx, parsed, 7, w.sha, &windowPassCost{}, page); err != nil {
		t.Fatal(err)
	}
	var passed, held bool
	err = w.pool.QueryRow(w.ctx, `select coalesce(settlement->'passed'->>$4 = 'success', false),
		coalesce(settlement->'not_passed' ? $4, false)
		from pull_request_event_window_checks where repo = $1 and number = $2 and head_sha = $3`,
		repo, 7, w.sha, windowStatusName).Scan(&passed, &held)
	if err != nil || !passed || held {
		t.Fatalf("settled status after the read proof: passed=%t, held=%t, error=%v, want passed and no hold", passed, held, err)
	}
}

func TestWindowPullFactsWritesShareAnExchange(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name            string
		reject, missing bool
	}{
		{name: "one exchange"},
		{name: "last write fails", reject: true},
		{name: "missing fact row", missing: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := t.Context()
			reject := test.reject
			r, _ := newWindowTestReconcileWithoutRateLedger(t, &windowTestCI{present: true})
			seedWindowRepository(t, ctx, r.pool)
			if err := r.Pass(ctx); err != nil {
				t.Fatal(err)
			}
			repo, err := settingRepo("acme/widgets")
			if err != nil {
				t.Fatal(err)
			}
			const number, branch = 7, "wire-control-base"
			const constraint = "window_wire_control_mergeable_base"
			if reject {
				if _, err := r.pool.Exec(ctx, `alter table pull_request_window_facts
					add constraint window_wire_control_mergeable_base
					check (mergeable_base_ref is distinct from 'wire-control-base')`); err != nil {
					t.Fatal(err)
				}
			}
			readStored := func() (string, string, []string) {
				var head, mergeable string
				var reviews []string
				if err := r.pool.QueryRow(ctx, `select f.head_sha, coalesce(f.mergeable_base_ref, ''),
					coalesce((select array_agg(reviewer order by reviewer) from pull_request_reviews
						where repo = f.repo and number = f.number), '{}')
					from pull_request_window_facts f where f.repo = $1 and f.number = $2`, repo.full, number).Scan(&head, &mergeable, &reviews); err != nil {
					t.Fatal(err)
				}
				return head, mergeable, reviews
			}
			oldHead, oldMergeable, oldReviews := readStored()
			if test.missing {
				tag, err := r.pool.Exec(ctx, `delete from pull_request_window_facts where repo = $1 and number = $2`, repo.full, number)
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("remove the pre-existing fact row: deleted %d rows, error=%v", tag.RowsAffected(), err)
				}
			}
			var emptyNotifiers, otherInsertTriggers, generatedKeys int
			if !reject && !test.missing {
				if err := r.pool.QueryRow(ctx, `select
					count(*) filter (where tgname = 'merge_window_notify_insert' and tgnewtable = 'changed'
						and tgfoid = 'public.merge_window_notify()'::regprocedure),
					count(*)
					from pg_trigger
					where tgrelid = 'pull_request_window_facts'::regclass and (tgtype::int & 4) <> 0
						and ((tgtype::int & 2) <> 0 or (tgtype::int & 1) = 0)`).Scan(&emptyNotifiers, &otherInsertTriggers); err != nil {
					t.Fatalf("inspect pull-fact insert triggers: %v", err)
				}
				otherInsertTriggers -= emptyNotifiers
				if err := r.pool.QueryRow(ctx, `select count(*)
					from pg_attribute a left join pg_attrdef d on d.adrelid = a.attrelid and d.adnum = a.attnum
					where a.attrelid = 'pull_request_window_facts'::regclass
						and (a.attidentity in ('a','d') or pg_get_expr(d.adbin, d.adrelid) like '%nextval(%')`).Scan(&generatedKeys); err != nil {
					t.Fatalf("inspect pull-fact insert defaults: %v", err)
				}
			}
			var pull windowGitHubPull
			if err := json.Unmarshal([]byte(`{"number":7,"state":"OPEN","headRefOid":"wire-control-head",
				"headRefName":"test","baseRefName":"wire-control-base","mergeable":"MERGEABLE",
				"latestOpinionatedReviews":{"nodes":[{"databaseId":101,"state":"APPROVED",
				"author":{"login":"new-reviewer"},"commit":{"oid":"wire-control-head"}}]}}`), &pull); err != nil {
				t.Fatal(err)
			}
			if oldHead == pull.Head || oldMergeable == branch || slices.Contains(oldReviews, "new-reviewer") {
				t.Fatalf("fixture already has the new facts: head=%q mergeable=%q reviews=%v", oldHead, oldMergeable, oldReviews)
			}
			sent := new(storetest.SentStatements)
			r.pool = storetest.SentStore(t, &store.Store{Pool: r.pool}, sent, storetest.SentStoreWithMaxConns(1)).Pool
			var started time.Time
			if err := r.pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&started); err != nil {
				t.Fatal(err)
			}
			pull.Reviews.Nodes[0].SubmittedAt = started
			start := sent.RoundTripCount()
			wrote, err := r.writePull(ctx, repo, pull, true, started, nil, false)
			trips := sent.RoundTripsSince(start)
			if reject {
				if wrote || err == nil || !strings.Contains(err.Error(), constraint) {
					t.Fatalf("rejected mergeability write returned wrote=%t, error=%v", wrote, err)
				}
			} else if err != nil || !wrote {
				t.Fatalf("successful pull-fact write returned wrote=%t, error=%v", wrote, err)
			}
			head, mergeable, reviews := readStored()
			if reject {
				if head != oldHead || mergeable != oldMergeable || !slices.Equal(reviews, oldReviews) {
					t.Fatalf("rejected write kept head=%q mergeable=%q reviews=%v, want earlier head=%q mergeable=%q reviews=%v", head, mergeable, reviews, oldHead, oldMergeable, oldReviews)
				}
			} else if head != pull.Head || mergeable != branch || !slices.Equal(reviews, []string{"new-reviewer"}) {
				t.Fatalf("stored pull facts head=%q mergeable=%q reviews=%v", head, mergeable, reviews)
			}
			if blind := sent.Blind(); len(blind) != 0 {
				t.Fatalf("wire observer missed %v", blind)
			}
			var factStatements []string
			var begins, factLocks []int
			var operations []string
			var exchanges []int
			for i, trip := range trips {
				for _, statement := range trip.Statements {
					sql := strings.Join(strings.Fields(statement.SQL), " ")
					if sql == "begin" {
						begins = append(begins, i)
					}
					if strings.HasPrefix(sql, "insert into pull_request_window_facts (repo, number, head_sha)") {
						factStatements = append(factStatements, "insert")
					}
					if strings.Contains(sql, "from pull_request_window_facts where repo = $1 and number = $2 for update") {
						factStatements = append(factStatements, "lock")
						factLocks = append(factLocks, i)
					}
					var operation string
					switch {
					case strings.HasPrefix(sql, "delete from pull_request_reviews "):
						operation = "delete reviews"
					case strings.HasPrefix(sql, "insert into pull_request_reviews "):
						operation = "write review"
					case strings.HasPrefix(sql, "with stamp as materialized ") && strings.Contains(sql, "update pull_request_window_facts "):
						operation = "write facts"
					case strings.HasPrefix(sql, "update pull_request_window_facts set conflicting_head "):
						operation = "write mergeability"
						if statement.Failed != reject || reject && statement.Code != "23514" {
							t.Fatalf("mergeability write failed=%t, code=%q, want failed=%t", statement.Failed, statement.Code, reject)
						}
					}
					if operation != "" {
						operations = append(operations, operation)
						exchanges = append(exchanges, i)
					}
				}
			}
			if !slices.Equal(operations, []string{"delete reviews", "write review", "write facts", "write mergeability"}) {
				t.Fatalf("pull-fact write operations %v in exchanges %v", operations, exchanges)
			}
			if !reject && exchanges[0] != exchanges[len(exchanges)-1] {
				t.Fatalf("pull-fact writes ran in separate exchanges %v after storing the correct facts", exchanges)
			}
			t.Logf("verified pull-fact write order and rollback=%t in exchanges %v", reject, exchanges)
			wantStatements := []string{"lock"}
			if test.missing {
				wantStatements = []string{"lock", "insert", "lock"}
			}
			if !slices.Equal(factStatements, wantStatements) {
				t.Fatalf("pull-fact row missing=%t sent %v, want %v", test.missing, factStatements, wantStatements)
			}
			if !reject && !test.missing {
				if emptyNotifiers != 1 || otherInsertTriggers != 0 || generatedKeys != 0 {
					t.Fatalf("pull-fact insert side effects: empty transition notifiers=%d other insert-side triggers=%d sequence defaults=%d", emptyNotifiers, otherInsertTriggers, generatedKeys)
				}
				t.Logf("verified pull-fact insert catalog empty transition notifiers=%d other insert-side triggers=%d sequence defaults=%d", emptyNotifiers, otherInsertTriggers, generatedKeys)
			}
			t.Logf("verified pull-fact row presence missing=%t statements=%v", test.missing, factStatements)
			if len(begins) != 1 || len(factLocks) == 0 || begins[0] != factLocks[0] {
				t.Errorf("pull facts BEGIN used exchanges %v and its first lock used exchanges %v; want one exchange", begins, factLocks)
			}

		})
	}
}
