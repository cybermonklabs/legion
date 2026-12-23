package delivery

import (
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

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// windowTestCI is a fake of the listener's CI record: every head answers the same, state where a
// test gives one, and otherwise windowGreenRecord, so a head the window reads from the record
// alone has each check its repository requires passed there. during, when set, runs as each read
// arrives, before the fake answers it.
type windowTestCI struct {
	mu      sync.Mutex
	state   cistore.State
	present bool
	err     error
	during  func()
}

func (c *windowTestCI) Head(context.Context, string, string, string, string) (cistore.State, bool, error) {
	c.mu.Lock()
	during := c.during
	c.mu.Unlock()
	if during != nil {
		during()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.state.Checks == nil {
		return windowGreenRecord, c.present, c.err
	}
	return c.state, c.present, c.err
}

func (c *windowTestCI) set(state cistore.State, present bool, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.state, c.present, c.err = state, present, err
}

// windowGreenRecord is a CI record in which each check the window's repository requires passed:
// ci-ok, which seedWindowRepository and windowTestGitHub's rules require, run 1, and CodeQL, the
// code scanning tool those rules require too, run 2, at generation 1.
var windowGreenRecord = cistore.State{Generation: 1, Checks: map[string]cistore.Check{
	"CodeQL": {Name: "CodeQL", CheckRunID: 2, Status: "completed", Conclusion: "success"},
	"ci-ok":  {Name: "ci-ok", CheckRunID: 1, Status: "completed", Conclusion: "success"}}}

// recordGreenSettlement records the settlement of acme/widgets#number at head that
// windowGreenRecord renders (cistore.SummaryOf), so each required check passed there and a later
// read of that record is the same observation again.
func recordGreenSettlement(t *testing.T, ctx context.Context, pool *store.Pool, number int, head string) {
	t.Helper()
	s := cistore.SummaryOf(windowGreenRecord)
	s.Repo, s.Number, s.SHA = "acme/widgets", strconv.Itoa(number), head
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := RecordWindowEnvelope(ctx, pool, []string{"acme/widgets"}, string(raw)); err != nil {
		t.Fatalf("record the settlement %s: %v", raw, err)
	}
}

// windowTestGitHub is a fake of the reads the window reconcile makes of GitHub: the merge queue,
// the open pull request list, which answers pulls, and the direct read, which answers direct by number,
// null with no error for a number direct holds as nil, and null with a NOT_FOUND error for a number
// it lacks, as GitHub answers a pull request it refuses, or refuses as a whole while directRefused.
// The queue, list and direct reads answer the repository's nameWithOwner as spelling, the
// setting's spelling where it is empty. A REST read of a pull request, which only the repair of a
// missing head row makes, answers rest by number and 404 for a number it lacks. It fails the test
// on a query that asks for a check rollup, and on a read of reviews that does not ask for the
// writers' alone.
//
// It answers reviews as GitHub does (windowWritersOnly): a read of reviews with writersOnly:true
// leaves out every review of an account in readers, which cannot write to the repository. A
// further page of a pull request's reviews answers nextReviews by number, as the last page.
// beforeQuery, when set, is called as the fake begins to answer each GraphQL query, outside its
// lock: the place a row's query takes its time on the reconcile's clock (windowPace.query).
type windowTestGitHub struct {
	mu            sync.Mutex
	requests      atomic.Int64
	reply         func(http.ResponseWriter, string, string) bool // path and GraphQL query, if any
	rulesETag     string
	restRetry     bool             // answer 502 once per pull request, then serve its payload
	pulls         []map[string]any // The repository's open pull requests, in list order.
	direct        map[int]map[string]any
	rest          map[int]map[string]any
	readers       map[string]bool
	nextReviews   map[int][]any
	spelling      string
	failListOf    string // A repository whose open pull request list GitHub refuses as a whole.
	stackRefused  bool   // The list refuses its first node's stack fields.
	directRefused bool   // GitHub refuses every direct read as a whole
	// refuseDirectReads is how many direct reads GitHub refuses as a whole, as directRefused does,
	// before it answers the rest.
	refuseDirectReads int
	// approvalCheckRefused refuses the approval check fields of the list's first node.
	approvalCheckRefused bool
	// refuseInternal has the refusal of a page of reviews (reviewsRefused), of a stack
	// (stackRefused), of an approval check (approvalCheckRefused) and of a pull request
	// (nodeRefused) answer INTERNAL, with internal's message, in place of FORBIDDEN.
	refuseInternal bool
	// nodeRefused is, by number, the field of that pull request GitHub refuses (refusal), in its
	// node of the list and in its alias of a direct read, or "." for the pull request itself. GitHub
	// nulls the nearest field its schema lets be null: a field held non-null, such as mergeable,
	// nulls the pull request, and latestOpinionatedReviews nulls itself alone.
	nodeRefused map[int]string
	omitDirect  map[int]bool // omit the alias entirely, without a GraphQL error
	beforeQuery func()
	beforeQueue func()
	// beforeList, when set, is called as each page of the open pull request list arrives, outside
	// the fake's lock, after the read took its start on the database's clock: an event it records
	// fences that page's writes off.
	beforeList func()
	// beforeQueueOf, when set, is called with the repository's name as each read of its merge queue
	// arrives, after beforeQueue and outside the fake's lock.
	beforeQueueOf       func(repo string)
	beforeDirect        func() // called before the fake answers a direct read, outside its lock
	beforeDirectContext func(context.Context)
	// beforeDirectOf, when set, is called with the repository's name as each direct read of it
	// arrives, outside the fake's lock.
	beforeDirectOf func(repo string)
	beforeREST     func() // called before the fake answers a head read, outside its lock
	queue          []any  // the merge queue's entries; none when nil
	directReads    int
	queueReads     int  // reads of the merge queue
	queueRefused   bool // GitHub refuses every read of the merge queue
	// queueRateLimited answers every read of the merge queue with GitHub's spent GraphQL budget.
	queueRateLimited bool
	// restRateLimited answers every REST read of a pull request with GitHub's spent REST budget.
	restRateLimited bool
	// limitedInstallation, when set, is the installation (installationIDFromToken) whose every
	// query GitHub answers with its spent GraphQL budget, or, with limitRules, whose every read of
	// a branch's rules it answers with its spent REST budget.
	limitedInstallation int64
	limitRules          bool
	// restRefused answers every REST read of a pull request with GitHub's 500.
	restRefused bool
	// restForbidden answers every REST read of a pull request with GitHub's 403 for a resource the
	// installation may not read, which is no rate limit.
	restForbidden bool
	// restRead counts the REST reads of each pull request, by "owner/repo#number".
	restRead map[string]int
	// app is the fake App behind the reconcile's client, whose installation lookup a test can
	// answer 404 (fakeGitHub.answerInstallation).
	app *fakeGitHub
	// reviewsPastBound answers each further page of a pull request's reviews with one more page,
	// up to the first page past windowReviewPages pages in all, which it answers as the last.
	reviewsPastBound bool
	// reviewsRefused answers every further page of a pull request's reviews with GitHub's refusal.
	reviewsRefused bool
	// reviewsGone answers every further page of a pull request's reviews with no pull request.
	reviewsGone bool
	reviewPages int
	// holdReviews, when set, is called as a further page of a pull request's reviews arrives, outside
	// the fake's lock, and the page then answers nothing until its request ends.
	holdReviews func()
	// requestID, when set, is the request id each INTERNAL refusal asks to be quoted, as GitHub's
	// does.
	requestID string
	// initialReads counts each pull request's first reads of a pass by number: each node of a page
	// of the list that the window reads from the list (windowListRead), and each number a query of
	// aliased pull requests asks for (a direct read, or a read of stale mergeability), answered or
	// refused. A further page of reviews and a REST read of a head row count as none.
	initialReads map[int]int
}

// internal is the message of the fake's INTERNAL refusal of a query. The caller holds mu.
func (g *windowTestGitHub) internal() string {
	if g.requestID == "" {
		return "Something went wrong while executing your query."
	}
	return "Something went wrong while executing your query. Please include `" + g.requestID + "` when reporting this issue."
}

// refusal is the fake's refusal of a part of a read at path, FORBIDDEN unless refuseInternal. The
// caller holds mu.
func (g *windowTestGitHub) refusal(path ...any) map[string]any {
	if g.refuseInternal {
		return map[string]any{"type": "INTERNAL", "message": g.internal(), "path": path}
	}
	return map[string]any{"type": "FORBIDDEN", "message": "Resource not accessible by integration", "path": path}
}

// refuseNode answers pull, a node of a read at path, as GitHub answers it where it refuses field
// of it (nodeRefused): null where field is "." or one the schema holds non-null, else pull with
// field null, and the error (refusal). The caller holds mu.
func (g *windowTestGitHub) refuseNode(pull map[string]any, field string, path ...any) (any, map[string]any) {
	if field != "." {
		path = append(path, field)
	}
	refusal := g.refusal(path...)
	if field != "latestOpinionatedReviews" {
		return nil, refusal
	}
	refused := maps.Clone(pull)
	refused[field] = nil
	return refused, refusal
}

// restReadCount sums the requests recorded by the fake. The caller holds mu.
func (g *windowTestGitHub) restReadCount() int {
	total := 0
	for _, reads := range g.restRead {
		total += reads
	}
	return total
}

// nameWithOwner is the repository's name as the fake spells it, for a query of variables.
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

// windowTestStart is where a window reconcile's fake clock stands as a row begins
// (newWindowTestReconcile, startWindowRun, windowPace): a minute into one of the reconcile's
// periods, which duty.Exclusive aligns to WindowReconcileInterval from the Unix epoch, so Run's
// first due, that moment, falls in the period a row's sibling serves at it.
var windowTestStart = time.Date(2026, 9, 3, 12, 1, 0, 0, time.UTC)

// windowTestSecondDue is Run's second due on the fake clock (startWindowRun): a period after its
// first, windowTestStart.
var windowTestSecondDue = windowTestStart.Add(WindowReconcileInterval)

// newWindowTestReconcile is a reconcile of repos (acme/widgets when none is named) against a
// fake GitHub whose list answers #7, approved at its head, whose head row is seeded as the
// pull request's events would have written it. It paces nothing: its clock is a fake that stands
// at windowTestStart and that no query moves, so each query takes no time and is followed by a
// wait of zero, and no deadline of a pass or a refresh passes until the row moves the fake. Its
// GitHub client is built through newAppClient, on a spec that counts each request the fake answers
// (windowTestGitHub.requests), with the window's rate limits and each call's end at the test's
// give-up (githubtest.RequestDeadlineAtTheGiveUp), the deadline newHoldingClient adds: a row's
// fake may hold a call while the row takes its next step (beforeQuery, beforeQueue, beforeDirect,
// beforeREST), which on a loaded machine can come more than 20 s after the hold, and at the
// client's own bound (githubapp.RequestTimeout) the held call would end by itself, which the
// reconcile takes for GitHub's own failure.
func newWindowTestReconcile(t *testing.T, ci CIRecords, repos ...string) (*WindowReconcile, *windowTestGitHub) {
	t.Helper()
	if len(repos) == 0 {
		repos = []string{"acme/widgets"}
	}
	pool, ctx := deliveryTestPool(t)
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
		if strings.Contains(body.Query, "statusCheckRollup") {
			t.Error("the window reconcile asked GitHub for a check rollup")
		}
		if reads, writers := strings.Count(body.Query, "latestOpinionatedReviews("), strings.Count(body.Query, "writersOnly:true"); reads != writers {
			t.Errorf("the window reconcile read reviews %d times and asked for the writers' alone %d times: %s", reads, writers, body.Query)
		}
		state.mu.Lock()
		beforeQuery, beforeQueue, beforeQueueOf, beforeDirect, beforeDirectContext, beforeDirectOf, holdReviews := state.beforeQuery, state.beforeQueue, state.beforeQueueOf, state.beforeDirect, state.beforeDirectContext, state.beforeDirectOf, state.holdReviews
		beforeList := state.beforeList
		queueOf := state.nameWithOwner(body.Variables)
		state.mu.Unlock()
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
			beforeQueueOf(queueOf)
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
		data := map[string]any{"rateLimit": map[string]any{"cost": 1, "remaining": 4999}}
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
			data["repository"] = map[string]any{"nameWithOwner": state.nameWithOwner(body.Variables),
				"defaultBranchRef": map[string]any{"name": "main", "target": map[string]any{"oid": "base"}},
				"mergeQueue":       map[string]any{"entries": map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": append([]any{}, state.queue...)}}}
		case strings.Contains(body.Query, "pullRequest(number:$number)") && state.reviewsRefused:
			state.reviewPages++
			mustEncode(t, w, map[string]any{"data": nil, "errors": []any{state.refusal()}})
			return
		case strings.Contains(body.Query, "pullRequest(number:$number)") && state.reviewsGone:
			state.reviewPages++
			data["repository"] = map[string]any{"pullRequest": nil}
		case strings.Contains(body.Query, "pullRequest(number:$number)") && state.reviewsPastBound:
			state.reviewPages++
			data["repository"] = map[string]any{"pullRequest": map[string]any{"latestOpinionatedReviews": map[string]any{
				"pageInfo": map[string]any{"hasNextPage": state.reviewPages < windowReviewPages, "endCursor": fmt.Sprintf("page-%d", state.reviewPages)}, "nodes": []any{}}}}
		case strings.Contains(body.Query, "pullRequest(number:$number)"):
			state.reviewPages++
			number, _ := body.Variables["number"].(float64)
			data["repository"] = map[string]any{"pullRequest": map[string]any{"latestOpinionatedReviews": map[string]any{
				"pageInfo": map[string]any{"hasNextPage": false}, "nodes": windowWritersOnly(body.Query, state.nextReviews[int(number)], state.readers)}}}
		case strings.Contains(body.Query, "pullRequests(states:OPEN"):
			if !strings.Contains(body.Query, "stack{") {
				t.Error("the list does not ask for the pull request's stack")
			}
			if fmt.Sprintf("%v/%v", body.Variables["owner"], body.Variables["name"]) == state.failListOf {
				mustEncode(t, w, map[string]any{"data": nil, "errors": []any{map[string]any{"type": "INTERNAL", "message": state.internal()}}})
				return
			}
			cursor, _ := body.Variables["cursor"].(string)
			start, _ := strconv.Atoi(cursor)
			end := min(start+100, len(state.pulls))
			nodes := make([]any, end-start)
			for i, pull := range state.pulls[start:end] {
				node := windowWritersPull(body.Query, pull, state.readers)
				if number, _ := pull["number"].(int); state.nodeRefused[number] != "" {
					refused, refusal := state.refuseNode(node, state.nodeRefused[number], "repository", "pullRequests", "nodes", i)
					if refused != nil {
						// The window reads the number of a node GitHub answers, its reviews refused.
						state.initialReads[number]++
					}
					nodes[i], errs = refused, append(errs, refusal)
					continue
				}
				if number, read := windowListRead(node); read {
					state.initialReads[number]++
				}
				nodes[i] = node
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
			data["repository"] = map[string]any{"nameWithOwner": state.nameWithOwner(body.Variables),
				"pullRequests": map[string]any{"pageInfo": map[string]any{"hasNextPage": end < len(state.pulls), "endCursor": strconv.Itoa(end)}, "nodes": nodes}}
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
			repository := map[string]any{"nameWithOwner": state.nameWithOwner(body.Variables)}
			for i, n := range windowAliasNumbers(body.Variables) {
				state.initialReads[n]++
				alias := fmt.Sprintf("p%d", i)
				if state.omitDirect[n] {
					continue
				}
				if field := state.nodeRefused[n]; field != "" {
					pull := state.direct[n]
					if pull == nil {
						pull = windowTestPull(n, "main")
					}
					refused, refusal := state.refuseNode(windowWritersPull(body.Query, pull, state.readers), field, "repository", alias)
					repository[alias], errs = refused, append(errs, refusal)
					continue
				}
				if pull, found := state.direct[n]; found {
					repository[alias] = windowWritersPull(body.Query, pull, state.readers)
					continue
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
	fake.handle("GET /repos/{owner}/{repo}/rules/branches/main", func(w http.ResponseWriter, req *http.Request) {
		state.mu.Lock()
		etag := state.rulesETag
		limited := state.limitRules && state.limitedInstallation != 0 && installationIDFromToken(req) == state.limitedInstallation
		state.mu.Unlock()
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
		mustEncode(t, w, []any{
			map[string]any{"type": "required_status_checks", "parameters": map[string]any{"required_status_checks": []any{map[string]any{"context": "ci-ok"}}}},
			map[string]any{"type": "code_scanning", "parameters": map[string]any{"code_scanning_tools": []any{map[string]any{"tool": "CodeQL"}}}},
		})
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
	fake.handle("GET /repos/{owner}/{repo}/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{})
	})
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
	}, githubapp.WithLimits(ratelimit.New(pool)), githubapp.WithRequestDeadline(githubtest.RequestDeadlineAtTheGiveUp(t)))
	r := NewWindowReconcile(pool, client, ci, repos, nil)
	r.clock = clocktest.New(windowTestStart)
	return r, state
}

// callPastPageRetries moves the fake clock only after call arms each listed wait.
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

// seedWindowHead writes an open pull request's head row, head-<n> on branch-<n>, as its events
// would have, so the reconcile finds it open and writes it none (headRow).
func seedWindowHead(t *testing.T, ctx context.Context, pool *store.Pool, repo string, number int, base string) {
	t.Helper()
	head := PullRequestHead{Repo: repo, Number: number, HeadSHA: fmt.Sprintf("head-%d", number), HeadRef: fmt.Sprintf("branch-%d", number), BaseRef: base, State: "open"}
	if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
		t.Fatalf("seed the head row of %s#%d: %v", repo, number, err)
	}
}

// windowFactsOf is #n as ReadWindow answers it.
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

// factsRow is #n's facts row of acme/widgets, as windowRows renders one, or "" with none.
func factsRow(t *testing.T, r *WindowReconcile, n int) string {
	t.Helper()
	var row string
	err := r.pool.QueryRow(t.Context(), `
		select 'head=' || f.head_sha || ' queued=' || f.queued::text
			|| ' failed=[' || coalesce(array_to_string(c.failed_checks, ' '), '') || '] checks=' || coalesce(c.head_sha, '')
			|| ' unread=[' || array_to_string(
				case when coalesce(c.unread, true) then array_prepend('checks', f.unread) else f.unread end, ' ') || ']'
		from pull_request_window_facts f
		left join pull_request_window_checks c on (c.repo, c.number, c.head_sha) = (f.repo, f.number, f.head_sha)
		where f.repo = 'acme/widgets' and f.number = $1`, n).Scan(&row)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("read the facts of #%d: %v", n, err)
	}
	return row
}

// An approval whose review event never arrived is found by the next pass: the list answers #7
// approved at its head, the pass records the review, and the write notifies the window's channel.
// The pass also records the repository's required checks, the code-scanning tool among them.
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

// A head's failed checks come from the listener's CI record, never from GitHub: a record of 150
// runs whose ci-ok failed writes ci-ok at the head, and Ready finds #7 not ready with nothing
// unread. A failed read, an absent record and a record that expired after an earlier pass each
// write no checks fact, keep the fields as they were and mark checks unread, so Ready has
// something unread to name. A later record clears the entry and gives the real list.
func TestWindowReconcileReadsFailedChecksFromTheCIRecord(t *testing.T) {
	t.Parallel()
	failing := cistore.State{Generation: 1, Checks: map[string]cistore.Check{"ci-ok": {CheckRunID: 1, Status: "completed", Conclusion: "failure"}}}
	for i := range 149 {
		failing.Checks[fmt.Sprintf("check-%d", i)] = cistore.Check{Status: "completed", Conclusion: "success"}
	}
	for _, mode := range []string{"present", "failed read", "absent", "expired"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			ci := &windowTestCI{state: failing, present: true}
			r, _ := newWindowTestReconcile(t, ci)
			want := "head=head-7 queued=false failed=[ci-ok] checks=head-7 unread=[]"
			switch mode {
			case "failed read":
				ci.set(cistore.State{}, false, errors.New("the CI record could not be read"))
				want = "head=head-7 queued=false failed=[] checks= unread=[checks]"
			case "absent":
				ci.set(cistore.State{}, false, nil)
				want = "head=head-7 queued=false failed=[] checks= unread=[checks]"
			case "expired":
				if err := r.Pass(t.Context()); err != nil {
					t.Fatalf("the pass before the record expired: %v", err)
				}
				ci.set(cistore.State{}, false, nil)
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
			ci.set(cistore.State{Generation: 2, Checks: map[string]cistore.Check{"ci-ok": {CheckRunID: 2, Status: "completed", Conclusion: "success"}}}, true, nil)
			if err := r.Pass(t.Context()); err != nil {
				t.Fatalf("the pass after the record came: %v", err)
			}
			if got, want := factsRow(t, r, 7), "head=head-7 queued=false failed=[] checks=head-7 unread=[]"; got != want {
				t.Fatalf("#7's facts after the record came = %s, want %s", got, want)
			}
		})
	}
}

// windowAliasNumbers is the pull request numbers a direct read asks for, in alias order: the
// variables n0, n1, ... of the query's aliases p0, p1, ... (readDirect).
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

// windowListRead is the number of node, a pull request of a page of the list the fake answered,
// and whether the window reads it from the list (readOpen): one that holds an approval or a further
// page of its reviews.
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

// A stacked pull request whose events never said so: #9's base is #8's branch, and the list
// answers #9's stack, 3 of trunk main, in the GraphQL fields themselves. The pass records it at
// #9's head and base, and ReadWindow answers #9 and, through its chain, #8. No pass reads a pull
// request over REST, though the head rows of #7, #8 and #9 are unread: no link asked for their
// read, and the delivery reconcile reads them. A stack field GitHub refuses marks #9's stack
// unread rather than no stack.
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

// A read that fails as a whole marks nothing unread: the facts the events wrote stand,
// and the repository's read_at stays at its last complete read, from which the evaluator says
// how long GitHub has not been read. One repository's failure does not stop the pass reading the
// next.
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

// onInstallationTwo puts acme/other on installation 2 of the fake App, apart from acme/widgets'
// installation 1, with #7 open there as on acme/widgets and a read of its issue link that found
// none, so its rank is read.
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

// requireOnlyLimit fails the test unless the shared ledger holds a limit in force under scope and
// none under the other scopes of the App and its two installations.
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

// A rate limit met while a complete pass reads one repository ends that repository's read alone.
// GitHub budgets each installation of the App apart, GraphQL points as well as REST calls, so
// acme/other, on installation 2, is read whole while acme/widgets' installation 1 is limited: its
// queue, rules, approvals and pull requests, and its last complete read, from which the evaluator
// judges it as read. acme/widgets keeps no complete read, and the pass's error names it alone, as
// a rate limit. The limit is held under installation 1's scope alone, for a GraphQL limit
// installation 1's GraphQL scope. Negative control: a pass that breaks off at the rate limit reads
// nothing of acme/other, and the row fails.
func TestWindowReconcilePassReadsAnotherInstallationPastARateLimit(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// rules is whether installation 1's rules read meets the limit, a REST one, rather than
		// its first query, the queue read, a GraphQL one.
		rules bool
		scope string
	}{
		{"a GraphQL limit at the queue read", false, "graphql:installation:1"},
		{"a REST limit at the rules read", true, githubapp.InstallationScope(1)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true}, "acme/widgets", "acme/other")
			onInstallationTwo(t, r, fake)
			fake.mu.Lock()
			fake.limitedInstallation, fake.limitRules = 1, row.rules
			fake.mu.Unlock()

			err := r.Pass(t.Context())
			if _, limited := githubapp.AsRateLimit(err); !limited || !strings.Contains(err.Error(), "merge window acme/widgets: ") || strings.Contains(err.Error(), "acme/other") {
				t.Fatalf("the pass = %v, want a rate limit naming acme/widgets alone", err)
			}
			var read []string
			if err := r.pool.QueryRow(t.Context(), `select coalesce(array_agg(repo order by repo), '{}') from merge_window_repositories`).Scan(&read); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(read, []string{"acme/other"}) {
				t.Fatalf("the repositories with a complete read = %v, want acme/other alone", read)
			}
			other, err := ReadWindow(t.Context(), r.pool, "acme/other")
			if err != nil {
				t.Fatal(err)
			}
			if other.Repository == nil || other.Repository.DefaultBranch != "main" || other.Repository.BaseSHA != "base" || !slices.Equal(other.Repository.RequiredChecks, []string{"CodeQL", "ci-ok"}) {
				t.Fatalf("acme/other's queue and rules read = %+v, want main at base requiring CodeQL and ci-ok", other.Repository)
			}
			if len(other.PullRequests) != 1 || len(other.PullRequests[0].Reviews) != 1 || other.PullRequests[0].Reviews[0].Reviewer != "alice" || other.PullRequests[0].Facts == nil {
				t.Fatalf("acme/other's pull requests = %+v, want #7 with its facts and alice's approval, which ReadWindow answers once a writers-only read returned it", other.PullRequests)
			}
			snapshot := func(repo string) mergewindow.Snapshot {
				t.Helper()
				s, err := r.attributor.LoadWindowSnapshot(t.Context(), r.pool, repo, time.Now())
				if err != nil {
					t.Fatalf("load %s's snapshot: %v", repo, err)
				}
				return s
			}
			if s := snapshot("acme/widgets"); s.Unread != "GitHub not read yet" {
				t.Errorf("acme/widgets' snapshot reads GitHub as %q, want it not read yet", s.Unread)
			}
			s := snapshot("acme/other")
			if verdicts := mergewindow.Evaluate(s, nil).Heads; s.Unread != "" || len(verdicts) != 1 || verdicts[0].Head != "head-7" || verdicts[0].PullRequests[0].Kind != mergewindow.Free {
				t.Fatalf("acme/other's snapshot reads GitHub as %q, its verdicts %+v; want it read and #7 judged free from that read", s.Unread, verdicts)
			}
			requireOnlyLimit(t, r, row.scope)
		})
	}
}

// A rate limit met while a refresh reads one repository ends that repository's part of the
// refresh alone: acme/other, on installation 2, has the approval its review event recorded read
// writers-only, so it counts, while acme/widgets' approval, whose read installation 1's GraphQL
// limit stopped, reads as unknown. The refresh's error names acme/widgets alone. Negative control:
// a refresh that breaks off at the rate limit leaves acme/other's approval unread, and the test
// fails.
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

// A direct read GitHub answers null for one pull request marks that pull request's state and
// reviews unread, reads the others of the query, and completes the pass. The retained
// approvals are #20, which GitHub refuses, and #21, which it answers open and approved.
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

// A retained approval of a pull request that closed is read once: the direct read finds it closed,
// which removes its reviews and its queue place, so the next pass does not read it again.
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

// Each writer of pull_request_reviews keys a reviewer by one spelling, GraphQL's: GitHub's webhooks
// and REST name an App's account `name[bot]`, and GraphQL's Bot.login names it `name`. A row for
// each writer, each with a bot and a person: the intake's review envelope, and the reconcile's
// list. The rows are read from the table, since an approval the intake recorded counts for
// nothing until a writers-only read answers it, and ReadWindow answers none such.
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

// A stack GitHub answers without its number or trunk is no answer about the stack: that pull
// request's stack is marked unread, nothing is written as its stack, and the pass reads the rest.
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

// An open pull request the read returns and no event wrote a head row for gets one, as the
// delivery reconcile writes it, so the window reads it: without the row it would be no subject
// and hold nothing.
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
		// The first pass reads #11's head over REST, which GitHub answers 502 once (restRetry), so
		// the read asks again githubPageRetryWait later on the reconcile's clock.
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

// The reconcile's own write of the base never undoes a push event that moved it during the
// pass: a pass that began at b1 and read b1 from GitHub keeps the b2 a push wrote meanwhile.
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

// The reconcile's read of a head's CI record and the head's settlements reduce into one checks
// fact by the same order (packages/contracts/README.md): the listener's record can be a partial
// view of the head (recreated after its TTL, or read before a webhook reached it), so a record
// that leaves out a check the settlements found failed keeps that failure, a record older than a
// settlement of the same runs changes nothing, and a newer run of the check clears it.
func TestWindowReconcilePreservesCheckFacts(t *testing.T) {
	t.Parallel()
	red := windowSettlement("head-7", 3, []windowSettledRun{{"ci-ok", 900, "failure"}})
	for _, row := range []struct {
		name       string
		settlement cistore.Summary
		record     cistore.State
		want       string
	}{
		{"a readable record that leaves out the red check", red,
			cistore.State{Generation: 4, Checks: map[string]cistore.Check{"lint": {Name: "lint", CheckRunID: 950, Status: "completed", Conclusion: "success"}}},
			"checks=head-7 failed=[ci-ok] passed=[lint] running=[] unread=false"},
		{"a record of the same run at an older generation", windowSettlement("head-7", 5, []windowSettledRun{{"ci-ok", 900, "failure"}}),
			cistore.State{Generation: 4, Checks: map[string]cistore.Check{"ci-ok": {Name: "ci-ok", CheckRunID: 900, Status: "in_progress"}}},
			"checks=head-7 failed=[ci-ok] passed=[] running=[] unread=false"},
		{"a later green run of the red check", red,
			cistore.State{Generation: 6, Checks: map[string]cistore.Check{"ci-ok": {Name: "ci-ok", CheckRunID: 901, Status: "completed", Conclusion: "success"}}},
			"checks=head-7 failed=[] passed=[ci-ok] running=[] unread=false"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, _ := newWindowTestReconcile(t, &windowTestCI{state: row.record, present: true})
			recordWindowSettlement(t, t.Context(), r.pool, row.settlement)
			if err := r.Pass(t.Context()); err != nil {
				t.Fatalf("Pass: %v", err)
			}
			if got := windowCurrentChecks(t, t.Context(), r.pool); got != row.want {
				t.Fatalf("#7's checks after the pass = %s, want %s", got, row.want)
			}
		})
	}
}

// A merge group GitHub destroyed, and one no queue entry heads for an hour, stays closed for as
// long as Dispatch's webhook redelivery can bring its checks_requested back (72 hours): a late
// checks_requested opens neither again. A group destroyed longer ago than that is deleted.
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

// Every row keeps group-7, the built entry's live group older than an hour, and young, recorded
// within the hour, open.
//
// Five negative controls must fail: blocking pruning for every headless entry fails both
// positive rows. Exempting only QUEUED fails the UNMERGEABLE positive row. Exempting every state
// except AWAITING_CHECKS, MERGEABLE and LOCKED, while retaining the pull-request gate, fails the
// unknown-state row. Exempting UNMERGEABLE with an unread pull request fails the unread-UNMERGEABLE
// row. Removing the SQL head exclusion destroys group-7 and fails the positive rows.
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
		second any // the queue's second entry, behind #7's built one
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

// A pull request whose opinionated reviews run past windowReviewPages pages is not read to their
// end: its reviews are marked unread after that many pages, the review row #7's event wrote stays,
// and the pass reads the rest of the repository. The fake answers the first page past the bound as
// #7's last (reviewsPastBound), so a read that went past the bound ends there and writes #7's
// reviews as read, which fails the row at once. The pass runs on the shared wait's context: its
// queries move no time on the reconcile's fake clock, so its own deadline ends no read.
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
	// Bob's approval came by an event and no writers-only read has returned it, so ReadWindow answers
	// #7's reviews unread even without the pass's mark; the facts row holds that mark.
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

// A further page of a pull request's reviews that GitHub refuses fails the pass, and the pull
// request is still recorded with its reviews unread. #7, which no event has reached, gets its head
// row from the read of the pull request (headRow) and its facts from the list, so it is a subject
// of the window, judged unknown, rather than absent from it.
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

// A read of a listed pull request's reviews that stops before their end keeps every subject the
// list named. A further page of #7's reviews that the pass's deadline cuts short, a deadline the
// test passes while GitHub holds the page, still records #7 with its reviews unread, since that
// write has a bound of its own. A further page of #7's reviews that GitHub refuses records #7 with
// its reviews unread, and the list goes on to #8 after it, approved at its head with its reviews
// complete, whose approval is written; the pass still fails. Negative controls: a write of #7 on
// the read's own context leaves #7 absent after the deadline, and a list that returns at #7's
// failure leaves #8 unread and absent.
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

// windowCapture is one of testdata/window_*.json, an answer of GitHub's captured from
// cybermonklabs/legion, by TestWindowReconcileLive or, for the queue (window_queue.json), by hand
// through `gh api graphql --input -`: the request's variables, and GitHub's response.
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

// The reconcile reads GitHub's own answers as they were captured from cybermonklabs/legion
// (testdata/window_*.json), the queue and the CODEOWNERS file by hand through `gh api graphql
// --input -` and the rest by TestWindowReconcileLive: its merge queue, the first page of its open
// pull request list served as the last page, a direct read of a merged pull request, its branch
// rules, and its CODEOWNERS file at the queue's base. Each listed pull request with an approval at
// any commit is recorded at its head with each of its opinionated reviews; one with none gets no
// facts row unless queued. Each queue entry is queued, its head commit, where GitHub builds it a
// merge group, a merge group, and the queue is recorded whole, each entry with its place and its
// state; the rules give ci-ok, pr-title and the CodeQL tool, and one approval with a code owner's
// review, which the CODEOWNERS file read at the base supplies; and the merged pull request leaves
// the retained set.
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
	// The capture is the list's first page, which GitHub said has more. The page served is the
	// capture with only hasNextPage false, so the reconcile reads it as the last page.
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
		switch {
		case strings.Contains(body.Query, "mergeQueue"):
			_, _ = w.Write(queue)
		case strings.Contains(body.Query, "pullRequests(states:OPEN"):
			// Project only the fields the query requests from the captured answer.
			data := maps.Clone(lastPage["data"].(map[string]any))
			repository := maps.Clone(data["repository"].(map[string]any))
			list := maps.Clone(repository["pullRequests"].(map[string]any))
			source := list["nodes"].([]any)
			nodes := make([]any, len(source))
			for i, node := range source {
				nodes[i] = windowWritersPull(body.Query, node.(map[string]any), nil)
			}
			list["nodes"], repository["pullRequests"], data["repository"] = nodes, list, repository
			mustEncode(t, w, map[string]any{"data": data})
		case strings.Contains(body.Query, "object(expression:"):
			_, _ = w.Write(codeOwners)
		case strings.Contains(body.Query, "pullRequest(number:$n0)"):
			// The captured merged pull request where the batch asks for it; a queued pull request
			// beyond the captured list page, which no capture answers, null as a refusal.
			repository := map[string]any{}
			var errs []any
			for i, n := range windowAliasNumbers(body.Variables) {
				alias := fmt.Sprintf("p%d", i)
				if n == merged {
					repository[alias] = directAnswer.Data.Repository["p0"]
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
	// No capture answers a pull request's files: each read of them is GitHub's 404, which leaves
	// that pull request's code owners unread.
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
	// It paces nothing, as newWindowTestReconcile's reconcile does: no query moves its clock.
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
	// The captured rules take ci-ok and pr-title from GitHub Actions alone and hold a merge_queue
	// rule; the 304 keeps both, and the snapshot carries them.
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

// windowTestStartOf is #7's first required-check start at head-7 as a pass judges it: the window's
// snapshot of acme/widgets loaded at r's now, with a running-holder limit applied
// (mergewindow.RunningHolderLimits.Apply), zero where none is.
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

// A repository's first reconcile records its read in merge_window_repositories only once every
// step of it has succeeded, after it has read the checks of its pull requests: no row holds the
// rules it read while it reads them. Its read of #7's checks, ci-ok queued there, is the head's
// first required-check start, at the read's own time, once a pass judges it by the rules (spec
// R12, "The limit"). The repository has no row before the pass.
func TestTheFirstReconcileStoresTheFirstRequiredCheckStart(t *testing.T) {
	t.Parallel()
	ci := &windowTestCI{}
	ci.set(cistore.State{Generation: 1, Checks: map[string]cistore.Check{
		"ci-ok": {Name: "ci-ok", CheckRunID: 1, Status: "queued"}}}, true, nil)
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

// The intake can read a head's checks before the repository has its first rules row: the deep
// review's case of #12545, a checks settlement with ci-ok queued at head-7 recorded ten minutes
// before the repository's first reconcile. That read is the head's first required-check start,
// not the reconcile's later read of the same run (spec R12, "The limit": the first time Dispatch
// reads, at that head, a run of a required check).
func TestAnIntakeReadBeforeTheRepositorysFirstRulesIsTheFirstRequiredCheckStart(t *testing.T) {
	t.Parallel()
	state := cistore.State{Generation: 1, Checks: map[string]cistore.Check{"ci-ok": {Name: "ci-ok", CheckRunID: 1, Status: "queued"}}}
	ci := &windowTestCI{}
	ci.set(state, true, nil)
	r, _ := newWindowTestReconcile(t, ci)
	intakeRead := r.clock.Now().Add(-10 * time.Minute).Truncate(time.Microsecond)
	if _, err := recordWindowObservation(t.Context(), r.pool, "acme/widgets", 7, "head-7", cistore.SummaryOf(state), intakeRead, nil); err != nil {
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

// The deep review's case (2) of #12545: an intake read at T whose transaction commits only after
// the reconcile's read at T+10m committed keeps its own moment, so the head's first required-check
// start is T. The intake's observation holds the older run of ci-ok, queued, which the reduction
// drops for the reconcile's newer completed one, so its moment is taken from the observation as it
// was read, not from the reduced view.
func TestADelayedEarlierReadIsTheFirstRequiredCheckStart(t *testing.T) {
	t.Parallel()
	ci := &windowTestCI{}
	ci.set(cistore.State{Generation: 2, Checks: map[string]cistore.Check{
		"ci-ok": {Name: "ci-ok", CheckRunID: 2, Status: "completed", Conclusion: "success"}}}, true, nil)
	r, _ := newWindowTestReconcile(t, ci)
	if err := r.Pass(t.Context()); err != nil {
		t.Fatalf("the reconcile: %v", err)
	}
	intakeRead := r.clock.Now().Add(-10 * time.Minute).Truncate(time.Microsecond)
	older := cistore.State{Generation: 1, Checks: map[string]cistore.Check{"ci-ok": {Name: "ci-ok", CheckRunID: 1, Status: "queued"}}}
	if _, err := recordWindowObservation(t.Context(), r.pool, "acme/widgets", 7, "head-7", cistore.SummaryOf(older), intakeRead, nil); err != nil {
		t.Fatalf("the intake's record of #7's older checks settlement: %v", err)
	}
	if start := windowTestStartOf(t, r); !start.Equal(intakeRead) {
		t.Fatalf("the first required-check start of #7 at head-7 is %v; want the intake's earlier read at %s, committed after the reconcile's", start, intakeRead)
	}
}

func TestADelayedQueuedAuxiliaryRunStartsTheRequiredCheckClock(t *testing.T) {
	t.Parallel()
	const job, app = "test-x86_64 (1)", "15368"
	completed := cistore.State{Generation: 2, Checks: map[string]cistore.Check{
		job: {Name: job, AppID: app, CheckRunID: 1, Status: "completed", Conclusion: "success"},
	}}
	queued := cistore.State{Generation: 1, Checks: map[string]cistore.Check{
		job: {Name: job, AppID: app, CheckRunID: 1, Status: "queued"},
	}}
	ci := &windowTestCI{}
	ci.set(completed, true, nil)
	r, fake := newWindowTestReconcile(t, ci)
	fake.app.handle("GET /repos/acme/widgets/rules/branches/main", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{map[string]any{
			"type": "required_status_checks", "parameters": map[string]any{"required_status_checks": []any{
				map[string]any{"context": "ci-ok", "integration_id": 15368},
			}},
		}})
	})

	// Both reads commit before the first rules read, so only the journal can supply the
	// start. The later read commits first and leaves the completed job in the reduced view.
	now := r.clock.Now()
	earlier := now.Add(-10 * time.Minute)
	for _, read := range []struct {
		state cistore.State
		at    time.Time
	}{{completed, now}, {queued, earlier}} {
		if _, err := recordWindowObservation(t.Context(), r.pool, "acme/widgets", 7, "head-7", cistore.SummaryOf(read.state), read.at, nil); err != nil {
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
