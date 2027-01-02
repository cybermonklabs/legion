//go:build testhooks

package routes_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
)

const timelineFactsStatement = "transaction_timestamp() from issues where key"

const everyOtherIssueMember = "blocks,comment_count,open_asks,children,progress,design_gates,reach,referenced_by_count," +
	"legion,blocker_evidence,plan_needs,pull_request,approval_gate,conversation_nodes"

func TestAnIssueReadComputesItsTimelineOnlyWhenAskedAndNothingElseForIt(t *testing.T) {
	t.Parallel()
	trace := &apitest.PoolStatements{}
	tour := testserver.NewRouteTourTracing(t, trace)
	issue := tour.Issue(t)
	tour.IssueDocument(t, issue.Key, "plan.md", fmt.Sprintf(timelinePlan, issue.Key))
	timelineRun(t, tour, issue, "work", "include-worker", apitest.DatabaseClock(t, tour.Database).Add(-time.Hour), map[string]any{})
	sent := func(query string) []string {
		t.Helper()
		request := apitest.NewDispatchRequest(t, http.MethodGet, "/api/v2/issues/"+issue.Key+query, nil, "alice")
		before := trace.Count()
		answer := apitest.WantStatus(t, "GET "+query, tour.Serve(request.WithContext(context.WithValue(request.Context(), apitest.CountedRead{}, true))), http.StatusOK)
		if _, holds := apitest.DecodeBody[map[string]any](t, answer)["timeline"]; holds != strings.Contains(query, "timeline") {
			t.Errorf("GET %s answered a timeline member: %t", query, holds)
		}
		var statements []string
		for _, stmt := range trace.Since(before) {
			if stmt.Marked {
				statements = append(statements, stmt.Sql)
			}
		}
		if len(statements) == 0 {
			t.Fatalf("GET %s: the tracer saw no statement of the read", query)
		}
		return statements
	}
	isFacts := func(sql string) bool { return strings.Contains(sql, timelineFactsStatement) }
	read := sent("?exclude=artifacts&include=timeline")
	facts := slices.IndexFunc(read, isFacts)
	if facts < 0 {
		t.Fatalf("include=timeline sent no statement that reads the timeline's facts: %.300q", read)
	}
	snapshot := facts
	for at := facts - 1; at >= 0; at-- {
		if strings.HasPrefix(read[at], "begin") {
			snapshot = at
			break
		}
	}
	alone, before := sent("?exclude=artifacts"), read[:snapshot]
	if !maps.Equal(setOf(alone), setOf(before)) {
		t.Errorf("before the timeline's snapshot, exclude=artifacts&include=timeline sent %.600q, want exactly what exclude=artifacts alone sends, %.600q", before, alone)
	}
	for _, query := range []string{"", "?exclude=artifacts", "?include=" + everyOtherIssueMember, "?exclude=artifacts&include=" + everyOtherIssueMember} {
		if at := slices.IndexFunc(sent(query), isFacts); at >= 0 {
			t.Errorf("GET %s, which does not ask for the timeline, read the timeline's facts", query)
		}
	}
}

func setOf(statements []string) map[string]bool {
	set := map[string]bool{}
	for _, sql := range statements {
		set[sql] = true
	}
	return set
}

type timelineStall struct {
	clock *clocktest.Fake
	mu    sync.Mutex
	by    time.Duration
	seen  int
}

func (s *timelineStall) start(sql string) {
	if !strings.Contains(sql, timelineFactsStatement) {
		return
	}
	s.mu.Lock()
	s.seen++
	by := s.by
	s.mu.Unlock()
	if by > 0 {
		s.clock.Advance(by)
	}
}

func (s *timelineStall) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.start(data.SQL)
	return ctx
}

func (*timelineStall) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (s *timelineStall) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, queued := range data.Batch.QueuedQueries {
		s.start(queued.SQL)
	}
	return ctx
}

func (*timelineStall) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (*timelineStall) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func TestATimelineReadEndsAtTheOldRoutesBoundAndAPlainReadNeverWaitsForIt(t *testing.T) {
	t.Parallel()
	stall := &timelineStall{clock: clocktest.New(time.Now())}
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: stall})
	issue := testserver.FileIssue(t, handler)
	const bound = 20 * time.Second
	read := func(query string, takes time.Duration) (*httptest.ResponseRecorder, int) {
		t.Helper()
		stall.mu.Lock()
		stall.by, stall.seen = takes, 0
		stall.mu.Unlock()
		response := apitest.ReadOnClock(handler, stall.clock, apitest.NewDispatchRequest(t, http.MethodGet, "/api/v2/issues/"+issue+query, nil, "alice"))
		stall.mu.Lock()
		defer stall.mu.Unlock()
		return response, stall.seen
	}
	const timeline = "?exclude=artifacts&include=timeline"
	whole, seen := read(timeline, bound-time.Millisecond)
	if whole.Code != http.StatusOK || seen != 1 {
		t.Fatalf("GET %s, whose timeline facts end right before the %s bound, answered %d after %d timeline reads: %s", timeline, bound, whole.Code, seen, whole.Body)
	}
	if answer := timelineOf[map[string]any](t, whole); answer["issue_key"] != issue {
		t.Errorf("the timeline names issue %v, want %s", answer["issue_key"], issue)
	}
	cut, seen := read(timeline, bound)
	var refusal struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	_ = json.Unmarshal(cut.Body.Bytes(), &refusal)
	if cut.Code != http.StatusServiceUnavailable || seen != 1 || refusal.Code != apicode.RequestTimeout.Name() ||
		!strings.Contains(refusal.Error, bound.String()) || cut.Header().Get("Retry-After") != "1" {
		t.Errorf("GET %s, whose timeline facts take the whole %s bound, answered %d (Retry-After %q) after %d timeline reads: %s; want 503 %s naming %s",
			timeline, bound, cut.Code, cut.Header().Get("Retry-After"), seen, cut.Body, apicode.RequestTimeout.Name(), bound)
	}
	for _, query := range []string{"", "?exclude=artifacts", "?include=" + everyOtherIssueMember} {
		if plain, seen := read(query, issues.IssueReadReadBound); plain.Code != http.StatusOK || seen != 0 {
			t.Errorf("GET %s, which does not ask for the timeline, answered %d after %d timeline reads: %.300s", query, plain.Code, seen, plain.Body)
		}
	}
}

func TestTheIssueReadStatesEachTimelineBoundAndTheMemberThatMarksIt(t *testing.T) {
	t.Parallel()
	tree, _ := testserver.ReadOpenAPITreeOf(t, core.ApiV2ForTest)
	document, _ := tree.(map[string]any)
	var object func(from any, path ...string) map[string]any
	object = func(from any, path ...string) map[string]any {
		t.Helper()
		at, _ := from.(map[string]any)
		for step := 0; ; step++ {
			if ref, _ := at["$ref"].(string); ref != "" {
				at = object(document, "components", "schemas", strings.TrimPrefix(ref, "#/components/schemas/"))
			}
			if at == nil {
				t.Fatalf("the /api/v2 document holds no object at %q", path[:step])
			}
			if step == len(path) {
				return at
			}
			at, _ = at[path[step]].(map[string]any)
		}
	}
	read := object(document, "paths", "/api/v2/issues/{key}", "get")
	description, _ := read["description"].(string)
	members := object(object(read, "responses", "200", "content", "application/json", "schema"), "properties", "timeline", "properties")
	for _, bound := range []struct{ says, member string }{
		{"The list holds at most 1000 tasks, with omitted_tasks counting additional visible tasks.", "omitted_tasks"},
		{"The child_issues list holds at most 1000 visible descendants", "child_issues"},
		{"omitted_child_issues counts the remaining visible descendants.", "omitted_child_issues"},
		{"carries its runs, its newest 200", "child_issues"},
		{"its omitted_runs counts the rest", "child_issues"},
		{"come only as folded_agent_spans, at most 2000, with omitted_folded_agent_spans counting the older spans left out", "omitted_folded_agent_spans"},
		{"one session's writes on one issue join into one span while each comes less than 2 hours after the one before", "outside_writes"},
		{"The events that one request appends share its time and count as one write", "outside_writes"},
		{"nor from an event that Dispatch adds for a write after it or on another issue", "outside_writes"},
		{"or an event whose actor that log shows this reader as Dispatch", "outside_writes"},
		{"The issue and each started child carry at most 200 spans, the newest, with omitted_outside_writes", "omitted_outside_writes"},
		{"come only as folded_outside_writes, at most 2000, with omitted_folded_outside_writes counting the older ones left out", "omitted_folded_outside_writes"},
		{"share one read budget of 1s: signs_incomplete is true where the estimate history or the first read of the children's runs failed or ran out of it", "signs_incomplete"},
		{"outside_writes, folded_outside_writes, each child's outside_writes and the counts of what their limits left out are null", "omitted_folded_outside_writes"},
		{"only there is a session left out by the form of its title", "outside_writes"},
		{"such a child keeps its first 200 in plan order and signs_incomplete is true", "signs_incomplete"},
		{"with null runs and omitted_runs on every child and null folded_agent_spans", "folded_agent_spans"},
		{"a null span list means the child history could not be read in it", "child_issues"},
		{"the issue's own early signs share one read budget of 1s", "signs_incomplete"},
		{"An optional early sign read that fails or runs out of the budget sets signs_incomplete. The timeline keeps earlier results.", "signs_incomplete"},
		{"A failed count read returns HTTP 500", ""},
		{"up to 200 visible merges from the last 90 days", ""},
		{"under a bound of its own of 20s counted from its start", ""},
	} {
		if !strings.Contains(description, bound.says) {
			t.Errorf("GET /api/v2/issues/{key}'s description does not say %q", bound.says)
		}
		if _, ok := members[bound.member]; bound.member != "" && !ok {
			t.Errorf("the timeline's schema has no member %s, which the bound %q names", bound.member, bound.says)
		}
	}
	for member, says := range map[string]string{
		"outside_writes":                "the form of its title, and the title only where the reader sees the session",
		"omitted_outside_writes":        "null where outside_writes is null",
		"omitted_folded_outside_writes": "null where folded_outside_writes is null",
	} {
		if field, _ := members[member].(map[string]any); !strings.Contains(fmt.Sprint(field["description"]), says) {
			t.Errorf("the description of the timeline's member %s does not say %q", member, says)
		}
	}
}

func TestAnIssueReadWithItsTimelineAnswersAgainWhenOnlyTheTimelineChanged(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	tour.IssueDocument(t, issue.Key, "plan.md", fmt.Sprintf(timelinePlan, issue.Key))
	const repo = "example/tagged-widget"
	apitest.WritePullRequestHeads(t, tour.Database, apitest.PullRequestHead{Repo: repo, Number: 7, State: "open", Issue: issue.Key, Url: "https://github.com/example/tagged-widget/pull/7"})
	timelineRun(t, tour, issue, "work", "tag-worker", apitest.DatabaseClock(t, tour.Database).Add(-time.Hour), map[string]any{"repo": repo, "pull_request": 7})
	first := apitest.WantStatus(t, "read the issue with its timeline", tour.Serve(timelineRequest(t, issue.Key, "alice")), http.StatusOK)
	tag := first.Header().Get("ETag")
	if tag == "" || strings.Contains(first.Body.String(), `"merged"`) {
		t.Fatalf("the first read carries ETag %q and %s, want an ETag and the open pull request", tag, first.Body)
	}
	apitest.SeedExec(t, tour.Database, "merge the pull request, which only the timeline shows",
		`update pull_request_heads set state = 'merged', merged_at = now() where repo = $1 and number = 7`, repo)
	again := timelineRequest(t, issue.Key, "alice")
	again.Header.Set("If-None-Match", tag)
	second := apitest.WantStatus(t, "read the issue with its timeline again, naming the first ETag", tour.Serve(again), http.StatusOK)
	if retag := second.Header().Get("ETag"); retag == "" || retag == tag || !strings.Contains(second.Body.String(), `"merged"`) {
		t.Errorf("after a change that only the timeline shows, the read answered ETag %q (first %q) and %s", retag, tag, second.Body)
	}
}
