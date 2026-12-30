//go:build testhooks

package issues_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/explaintest"
)

type includedStepsRow struct {
	Key       string             `json:"key"`
	Steps     *[]json.RawMessage `json:"steps"`
	StepCount *int               `json:"step_count"`
}

func listedRows(t *testing.T, handler http.Handler, path string) map[string]includedStepsRow {
	t.Helper()
	response := apitest.WantStatus(t, path, apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice"), http.StatusOK)
	var listed struct {
		Items []includedStepsRow `json:"items"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &listed); err != nil {
		t.Fatalf("decode %s: %v (%s)", path, err, response.Body.String())
	}
	rows := map[string]includedStepsRow{}
	for _, row := range listed.Items {
		rows[row.Key] = row
	}
	return rows
}

func rawTexts(raws []json.RawMessage) []string {
	texts := make([]string, len(raws))
	for index, raw := range raws {
		texts[index] = string(raw)
	}
	return texts
}

func runIDs(t *testing.T, what string, raws []json.RawMessage) []string {
	t.Helper()
	ids := make([]string, len(raws))
	for index, raw := range raws {
		var run struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(raw, &run); err != nil {
			t.Fatalf("decode a run of %s: %v (%s)", what, err, raw)
		}
		ids[index] = run.ID
	}
	return ids
}

func wantStepsPollRefused(t *testing.T, handler http.Handler, path string) apitest.ApiErrorBody {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
	refusal := apitest.DecodeBody[apitest.ApiErrorBody](t, response)
	if response.Code != http.StatusBadRequest || refusal.Code != "INVALID_QUERY" {
		t.Errorf("%s answered %d %s, want 400 INVALID_QUERY", path, response.Code, response.Body.String())
	}
	return refusal
}

var namedReadRoute = regexp.MustCompile(`GET (/api/v2/[A-Za-z0-9_{}/-]+)`)

var (
	namedLimitedRead = regexp.MustCompile(`GET (/api/v2/[A-Za-z0-9_{}/-]+\?[A-Za-z0-9_{}=&/-]*\blimit=\d+[A-Za-z0-9_{}=&/-]*)`)
	namedLimit       = regexp.MustCompile(`\blimit=(\d+)\b`)
	namedStepsPage   = regexp.MustCompile(`\boffset=(\d+)&limit=(\d+)\b`)
	statedFirst      = regexp.MustCompile(`the first (\d+)`)
	statedPage       = regexp.MustCompile(`a page of (\d+)`)
	statedHolds      = regexp.MustCompile(`holds (\d+)`)
	statedNumber     = regexp.MustCompile(`\b(\d+)\b`)
	stepsNumbers     = []int{50, 200, 400}
)

func servedDescription(t *testing.T, handler http.Handler, route string) string {
	t.Helper()
	var document struct {
		Paths map[string]struct {
			Get struct {
				Description string `json:"description"`
			} `json:"get"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(testserver.ReadServedOpenAPI(t, handler, "", "").Body.Bytes(), &document); err != nil {
		t.Fatalf("decode the served OpenAPI document: %v", err)
	}
	return document.Paths[route].Get.Description
}

func namedNumbers(t *testing.T, pattern *regexp.Regexp, text string) [][]int {
	t.Helper()
	matches := pattern.FindAllStringSubmatch(text, -1)
	numbers := make([][]int, len(matches))
	for index, match := range matches {
		for _, digits := range match[1:] {
			number, err := strconv.Atoi(digits)
			if err != nil {
				t.Fatalf("%s names %q: %v", pattern, match[0], err)
			}
			numbers[index] = append(numbers[index], number)
		}
	}
	return numbers
}

func TestIssueListIncludeStepsCarriesEachIssuesRuns(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	daemon := apitest.DaemonSessionOf("LEG")
	apitest.CreateTestProject(t, handler, "LEG")
	root := testserver.CreateProjectIssue(t, handler, "LEG", "An issue above the two", "")
	ran := testserver.CreateProjectIssue(t, handler, "LEG", "An issue three runs over two tasks ran on, under a plan that reorders the tasks", "")
	idle := testserver.CreateProjectIssue(t, handler, "LEG", "An issue no step ran on", "")
	for _, key := range []string{ran, idle} {
		path := "/api/v1/issues/" + key
		apitest.WantStatus(t, "put "+key+" under "+root+" on a route", apitest.DispatchRequest(t, handler, http.MethodPatch, path,
			map[string]any{"parent": root, "route": "role:reviewer"}, "alice"), http.StatusOK)
	}
	apitest.PutPlanRecordOK(t, handler, ran, uuid.NewString(), map[string]any{
		"actor": daemon, "generation": 1, "source": "owner", "artifact_id": uuid.NewString(), "version": 2,
		"tasks": []map[string]any{
			{"id": "b", "steps": []string{"reviewer"}, "needs": []string{}},
			{"id": "a", "steps": []string{"implementer"}, "needs": []string{}},
		},
	})
	first := apitest.StartRun(t, handler, "LEG", ran, "a", "implementer", 1, 1, apitest.StepStart)
	reviewed := apitest.StartRun(t, handler, "LEG", ran, "b", "reviewer", 1, 1, apitest.StepStart.Add(2*time.Minute))
	second := apitest.StartRun(t, handler, "LEG", ran, "a", "implementer", 1, 1, apitest.StepStart.Add(time.Minute))

	ownPath := "/api/v2/issues/" + ran + "/steps?limit=200"
	own := apitest.WantStatus(t, ownPath, apitest.DispatchRequest(t, handler, http.MethodGet, ownPath, nil, "alice"), http.StatusOK)
	var runs struct {
		Items []json.RawMessage `json:"items"`
	}
	var ids struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	if err := errors.Join(json.Unmarshal(own.Body.Bytes(), &runs), json.Unmarshal(own.Body.Bytes(), &ids)); err != nil {
		t.Fatalf("decode %s: %v", ownPath, err)
	}
	got := make([]string, len(ids.Items))
	for index, item := range ids.Items {
		got[index] = item.ID
	}
	if want := []string{reviewed, first, second}; !slices.Equal(got, want) {
		t.Fatalf("%s answered the runs %v, want %v: task b's run, which the plan puts first, then task a's two in the order they started", ownPath, got, want)
	}

	keys := "key=" + ran + "&key=" + idle
	reads := []string{
		"/api/v2/projects/LEG/issues",
		"/api/v2/issues?project=LEG",
		"/api/v2/issues?" + keys,
		"/api/v2/issues?ancestor=" + root,
		"/api/v2/projects/LEG/issues?route_status=unknown",
		"/api/v2/issues?" + keys + "&route_status=unknown",
	}
	polls := []string{
		"/api/v2/projects/LEG/issues?changed_after=0",
		"/api/v2/projects/LEG/issues?changed_after=0&route_status=unknown",
	}
	for _, path := range reads {
		included := apitest.WithQuery(path, "include=steps")
		rows := listedRows(t, handler, included)
		for key, want := range map[string][]json.RawMessage{ran: runs.Items, idle: {}} {
			switch row, listed := rows[key]; {
			case !listed:
				t.Errorf("%s does not list %s", included, key)
			case row.Steps == nil:
				t.Errorf("%s lists %s with no steps member", included, key)
			case !slices.Equal(rawTexts(*row.Steps), rawTexts(want)):
				t.Errorf("%s gives %s the steps %s, want %s", included, key, rawTexts(*row.Steps), rawTexts(want))
			case row.StepCount == nil:
				t.Errorf("%s lists %s with no step_count member", included, key)
			case *row.StepCount != len(want):
				t.Errorf("%s gives %s the step_count %d, want %d", included, key, *row.StepCount, len(want))
			}
		}
	}

	for _, path := range polls {
		wantStepsPollRefused(t, handler, apitest.WithQuery(path, "include=steps"))
	}

	for _, path := range slices.Concat(reads, polls) {
		bare := listedRows(t, handler, path)
		if _, listed := bare[ran]; !listed {
			t.Errorf("%s does not list %s", path, ran)
		}
		for key, row := range bare {
			if row.Steps != nil || row.StepCount != nil {
				t.Errorf("%s, without include=steps, gives %s a steps or step_count member", path, key)
			}
		}
	}
}

func TestIssueListIncludeStepsRowAndTheStepsPagesAfterItReadEveryRunOnce(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateTestProject(t, handler, "LEG")
	busy := testserver.CreateProjectIssue(t, handler, "LEG", "An issue past two pages of runs, over three tasks whose first runs start b, c, a", "")
	const ran = 453
	tasks := []string{"b", "c", "a"}
	written := make([]string, ran)
	for index := ran - 1; index >= 0; index-- {
		written[index] = apitest.StartRun(t, handler, "LEG", busy, tasks[index%len(tasks)], "implementer", 1, 1, apitest.StepStart.Add(time.Duration(index)*time.Minute))
	}
	var want []string
	for first := range tasks {
		for index := first; index < ran; index += len(tasks) {
			want = append(want, written[index])
		}
	}

	for _, list := range []struct{ route, path string }{
		{"/api/v2/projects/{key}/issues", "/api/v2/projects/LEG/issues?include=steps"},
		{"/api/v2/issues", "/api/v2/issues?project=LEG&include=steps"},
	} {
		description := servedDescription(t, handler, list.route)
		reads := namedLimitedRead.FindAllStringSubmatchIndex(description, -1)
		pageAt := namedStepsPage.FindAllStringIndex(description, -1)
		if len(reads) != 1 || len(pageAt) == 0 || pageAt[0][0] < reads[0][1] {
			t.Errorf("GET %s names %d reads with a limit and %d offset=&limit= pages, want the one read a row's steps hold the answer of, then its pages", list.route, len(reads), len(pageAt))
			continue
		}
		named := description[reads[0][2]:reads[0][3]]
		end := pageAt[len(pageAt)-1][1]
		if stop := strings.Index(description[end:], "."); stop >= 0 {
			end += stop + 1
		} else {
			end = len(description)
		}
		passage := description[reads[0][0]:end]
		limits, pages := namedNumbers(t, namedLimit, named), namedNumbers(t, namedStepsPage, passage)
		if !slices.EqualFunc(limits, [][]int{{200}}, slices.Equal[[]int]) || !slices.EqualFunc(pages, [][]int{{200, 200}, {400, 200}}, slices.Equal[[]int]) {
			t.Errorf("GET %s names the steps read %s and the pages offset=&limit= %v, want one limit=200 and [[200 200] [400 200]]", list.route, named, pages)
			continue
		}
		route, _, _ := strings.Cut(named, "?")
		switch routes := namedReadRoute.FindAllStringSubmatch(description[reads[0][1]:end], -1); len(routes) {
		case 0:
		case 1:
			route = routes[0][1]
		default:
			t.Errorf("GET %s names %d routes for the pages after the first read, want at most one", list.route, len(routes))
			continue
		}
		stated := true
		for _, phrase := range []struct {
			pattern *regexp.Regexp
			want    int
		}{{statedFirst, 200}, {statedPage, 200}, {statedHolds, 50}} {
			numbers := namedNumbers(t, phrase.pattern, passage)
			if len(numbers) == 0 {
				t.Logf("GET %s states no %q in its include=steps passage, so the test reads no number there", list.route, phrase.pattern.String())
			}
			for _, number := range numbers {
				if number[0] != phrase.want {
					t.Errorf("GET %s states %q as %d in its include=steps passage, want %d", list.route, phrase.pattern.String(), number[0], phrase.want)
					stated = false
				}
			}
		}
		for _, number := range namedNumbers(t, statedNumber, passage) {
			if !slices.Contains(stepsNumbers, number[0]) {
				t.Errorf("GET %s states %d in its include=steps passage, want only numbers the steps route uses, %v", list.route, number[0], stepsNumbers)
				stated = false
			}
		}
		if !stated {
			continue
		}
		row, listed := listedRows(t, handler, list.path)[busy]
		if !listed || row.Steps == nil || row.StepCount == nil {
			t.Errorf("%s gives %s no steps or step_count member (listed: %v)", list.path, busy, listed)
			continue
		}
		if *row.StepCount != ran {
			t.Errorf("%s gives %s the step_count %d, want %d", list.path, busy, *row.StepCount, ran)
			continue
		}
		type readRuns struct {
			path string
			runs []string
		}
		readPage := func(path string) readRuns {
			var page struct {
				Total int               `json:"total"`
				Items []json.RawMessage `json:"items"`
			}
			if err := json.Unmarshal(apitest.WantStatus(t, path, apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice"), http.StatusOK).Body.Bytes(), &page); err != nil {
				t.Fatalf("decode %s: %v", path, err)
			}
			if page.Total != ran {
				t.Errorf("%s answers the total %d, want %d", path, page.Total, ran)
			}
			return readRuns{path, runIDs(t, path, page.Items)}
		}
		pageRoute := strings.ReplaceAll(route, "{key}", busy)
		runs := []readRuns{{list.path, runIDs(t, list.path, *row.Steps)}, readPage(strings.ReplaceAll(named, "{key}", busy))}
		for _, page := range namedStepsPage.FindAllString(passage, -1) {
			runs = append(runs, readPage(pageRoute+"?"+page))
		}
		runs = append(runs, readPage(pageRoute+"?offset="+strconv.Itoa(pages[0][0])))
		for index, span := range [][2]int{{0, 200}, {0, 200}, {200, 400}, {400, ran}, {200, 250}} {
			if read := runs[index]; !slices.Equal(read.runs, want[span[0]:span[1]]) {
				t.Errorf("%s read %d runs, want the %d from %d of the route's order: each task's runs in the order they started, the tasks in the order of their first runs, b, c, a", read.path, len(read.runs), span[1]-span[0], span[0])
			}
		}
	}
}

func TestIssueListIncludeStepsReadsAPagesRunsInAFixedNumberOfStatements(t *testing.T) {
	t.Parallel()
	counter := &testserver.RoundTrips{}
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: counter})
	apitest.CreateListedIssues(t, handler, "LEG", 20)
	var listed struct {
		Items []includedStepsRow `json:"items"`
	}
	order := "/api/v2/projects/LEG/issues?limit=20"
	if err := json.Unmarshal(apitest.WantStatus(t, order, apitest.DispatchRequest(t, handler, http.MethodGet, order, nil, "alice"), http.StatusOK).Body.Bytes(), &listed); err != nil {
		t.Fatalf("decode %s: %v", order, err)
	}
	if len(listed.Items) != 20 {
		t.Fatalf("%s answered %d rows, want 20", order, len(listed.Items))
	}
	ran := map[string]int{}
	for index, row := range listed.Items {
		ran[row.Key] = 1
		if index == 0 || index == len(listed.Items)-1 {
			ran[row.Key] = 201
		}
		for run := range ran[row.Key] {
			apitest.StartRun(t, handler, "LEG", row.Key, "a", "implementer", 1, 1, apitest.StepStart.Add(time.Duration(run)*time.Minute))
		}
	}
	sent := func(path string, rows, past int, included bool) int {
		t.Helper()
		response := apitest.CountedGet(t, handler, path)
		trips, batched := counter.TakeBatched()
		if response.Code != http.StatusOK {
			t.Fatalf("%s answered %d %s, want 200", path, response.Code, response.Body.String())
		}
		var page struct {
			Items []includedStepsRow `json:"items"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
		if len(page.Items) != rows {
			t.Fatalf("%s answered %d rows, want %d", path, len(page.Items), rows)
		}
		held := 0
		for _, row := range page.Items {
			if !included {
				continue
			}
			if written := ran[row.Key]; row.Steps == nil || row.StepCount == nil || len(*row.Steps) != min(written, 200) || *row.StepCount != written {
				t.Fatalf("%s gives %s other steps or another step_count than the first %d of its %d runs", path, row.Key, min(written, 200), written)
			}
			if ran[row.Key] > 200 {
				held++
			}
		}
		if included && held != past {
			t.Fatalf("%s holds %d rows of more than 200 runs, want %d", path, held, past)
		}
		statements := len(batched)
		for _, trip := range trips {
			if !strings.HasPrefix(trip, "batch of ") {
				statements++
			}
		}
		return statements
	}
	for _, list := range []string{"/api/v2/projects/LEG/issues", "/api/v2/issues?project=LEG"} {
		var added []int
		for _, page := range []struct{ rows, offset, past int }{{2, 0, 1}, {20, 0, 2}, {2, 1, 0}, {18, 1, 0}} {
			path := apitest.WithQuery(list, "limit="+strconv.Itoa(page.rows)+"&offset="+strconv.Itoa(page.offset))
			added = append(added, sent(apitest.WithQuery(path, "include=steps"), page.rows, page.past, true)-sent(path, page.rows, 0, false))
		}
		t.Logf("%s with include=steps sends %v statements more than without on the pages of 2 and 20 rows from offset 0, with one and two rows of more than 200 runs, and of 2 and 18 rows from offset 1, with none", list, added)
		if added[0] < 1 || slices.ContainsFunc(added, func(more int) bool { return more != added[0] }) {
			t.Errorf("%s with include=steps sends %v statements more than without on the pages of 2 and 20 rows from offset 0, with one and two rows of more than 200 runs, and of 2 and 18 rows from offset 1, with none; want the same number, at least one", list, added)
		}
	}
}

type returnedRows struct {
	mu   sync.Mutex
	sent []returnedStatement
}

type returnedStatement struct {
	sql     string
	args    []any
	rows    int64
	backend uint32
	before  byte
	after   byte
	err     error
}

type returnedRowsSQL struct{}

func (r *returnedRows) take() []returnedStatement {
	r.mu.Lock()
	defer r.mu.Unlock()
	sent := r.sent
	r.sent = nil
	return sent
}

func (r *returnedRows) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(apitest.CountedRead{}) == nil {
		return ctx
	}
	return context.WithValue(ctx, returnedRowsSQL{}, returnedStatement{
		sql: data.SQL, args: slices.Clone(data.Args), backend: conn.PgConn().PID(), before: conn.PgConn().TxStatus(),
	})
}

func (r *returnedRows) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	statement, counted := ctx.Value(returnedRowsSQL{}).(returnedStatement)
	if !counted {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	statement.rows = data.CommandTag.RowsAffected()
	statement.after, statement.err = conn.PgConn().TxStatus(), data.Err
	r.sent = append(r.sent, statement)
}

func (*returnedRows) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (r *returnedRows) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	ctx = r.TraceQueryStart(ctx, conn, pgx.TraceQueryStartData{SQL: data.SQL, Args: data.Args})
	r.TraceQueryEnd(ctx, conn, pgx.TraceQueryEndData{CommandTag: data.CommandTag, Err: data.Err})
}

func (*returnedRows) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func readsRunNodes(statement returnedStatement) bool {
	return strings.Contains(statement.sql, "workflow_nodes") &&
		(strings.Contains(statement.sql, "kind = '"+workflowstore.KindStep+"'") ||
			strings.Contains(statement.sql, "workflow_step_order") ||
			slices.ContainsFunc(statement.args, func(arg any) bool { return arg == workflowstore.KindStep }))
}

func TestIssueListIncludeStepsTakesFromTheDatabaseOnlyTheRunsItSends(t *testing.T) {
	t.Parallel()
	counter := &returnedRows{}
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: counter})
	apitest.CreateTestProject(t, handler, "LEG")
	const stepLimit = 200
	seedStarted := time.Now()
	ran := map[string]int{}
	for index, runs := range []int{stepLimit + 30, stepLimit + 30, 3, 0} {
		title := []string{"Rework the parser", "Profile the cache", "Fix the login form", "Plan the release"}[index]
		issue := testserver.CreateProjectIssue(t, handler, "LEG", title, "")
		ran[issue] = runs
		if runs == 0 {
			continue
		}
		first := apitest.StartRun(t, handler, "LEG", issue, "a", "implementer", 1, 1, apitest.StepStart)
		sample := apitest.StepEventsOf(t, database, issue)
		if len(sample) != 1 || sample[0].Record.ID != first {
			t.Fatalf("%s: the route's first run %s has no unique recorded event", issue, first)
		}
		ctx := t.Context()
		var appended []model.Event
		apitest.AccessWrite(t, database, "seed the remaining runs of "+issue, func(tx pgx.Tx) error {
			changed := make(map[string][]string, runs-1)
			for run := 1; run < runs; run++ {
				id := uuid.NewString()
				started := apitest.StepStart.Add(time.Duration(run+1) * time.Minute)
				_, set, err := workflowstore.PutStep(ctx, tx, workflowstore.StepWrite{
					ID: id, Issue: issue, Project: new("LEG"), Task: new("a"), Kind: new(workflowstore.StepKindStep),
					Role: new("implementer"), Place: new(1), Generation: new(int64(1)), StartedAt: &started,
				}, sample[0].Actor, time.Now())
				if err != nil {
					return err
				}
				changed[id] = workflowstore.RecordFields(set)
			}
			written, err := workflowstore.IssueSteps(ctx, tx, issue)
			if err != nil {
				return err
			}
			if len(written) != runs {
				return fmt.Errorf("the store read %d runs, want %d", len(written), runs)
			}
			return store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
				for _, run := range written {
					if run.ID == first {
						continue
					}
					event := model.Event{
						Type: model.StepRecordedEventType, Actor: sample[0].Actor,
						Payload: model.StepRecordedEventPayload{StepRecord: run.Record(), Changed: changed[run.ID]},
					}
					if err := deps.Events.QueueAppend(batch, event, func(event model.Event) {
						appended = append(appended, event)
					}); err != nil {
						return err
					}
				}
				return nil
			})
		})
		for _, event := range appended {
			deps.Events.Publish(event)
		}
		recorded := apitest.StepEventsOf(t, database, issue)
		apitest.OwnedByNoIssue(t, issue, recorded)
		if len(recorded) != runs {
			t.Fatalf("%s: recorded %d run events, want %d", issue, len(recorded), runs)
		}
		for index, event := range recorded {
			run := event.Record.StepRecord
			started := apitest.StepStart.Add(time.Duration(index) * time.Minute)
			if run.Issue != issue || run.Attempt != index+1 || run.StartedAt == nil || !run.StartedAt.Equal(started) ||
				run.Task != "a" || run.Step != 1 || run.Generation != 1 || run.Kind != "step" || run.Role != "implementer" ||
				event.Notify != sample[0].Notify || !slices.Equal(event.Record.Changed, sample[0].Record.Changed) {
				t.Fatalf("%s run %d: recorded %+v, want the route's start shape at %s", issue, index+1, event.Record, started)
			}
		}
	}
	t.Logf("seeded runs for the four issues in %s", time.Since(seedStarted))
	sendable := 0
	for _, runs := range ran {
		sendable += min(runs, stepLimit)
	}

	for _, list := range []string{"/api/v2/projects/LEG/issues", "/api/v2/issues?project=LEG"} {
		counter.take()
		if response := apitest.CountedGet(t, handler, list); response.Code != http.StatusOK {
			t.Fatalf("%s answered %d %s, want 200", list, response.Code, response.Body.String())
		}
		plainReads := counter.take()
		if len(plainReads) == 0 {
			t.Fatalf("%s, without include=steps, recorded no database statement", list)
		}
		for _, statement := range plainReads {
			if readsRunNodes(statement) {
				t.Fatalf("%s, without include=steps, read the nodes of runs: %s", list, statement.sql)
			}
		}

		included := apitest.WithQuery(list, "include=steps")
		response := apitest.CountedGet(t, handler, included)
		if response.Code != http.StatusOK {
			t.Fatalf("%s answered %d %s, want 200", included, response.Code, response.Body.String())
		}
		var page struct {
			Items []includedStepsRow `json:"items"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
			t.Fatalf("decode %s: %v", included, err)
		}
		if len(page.Items) != len(ran) {
			t.Fatalf("%s answered %d rows, want %d", included, len(page.Items), len(ran))
		}
		for _, row := range page.Items {
			if written := ran[row.Key]; row.Steps == nil || row.StepCount == nil || len(*row.Steps) != min(written, stepLimit) || *row.StepCount != written {
				t.Errorf("%s gives %s other steps or another step_count than the first %d of its %d runs", included, row.Key, min(written, stepLimit), written)
			}
		}

		var reads []returnedStatement
		for _, statement := range counter.take() {
			if readsRunNodes(statement) {
				reads = append(reads, statement)
			}
		}
		if len(reads) != 1 {
			t.Fatalf("%s sent %d statements that read the nodes of runs, want 1", included, len(reads))
		}
		if reads[0].rows != int64(sendable) {
			t.Errorf("%s took %d runs from the database for the %d it sends, the first %d of each issue's runs: %s", included, reads[0].rows, sendable, stepLimit, reads[0].sql)
		}
		var plan []byte
		statement := reads[0]
		if err := database.Pool.QueryRow(t.Context(),
			"explain (analyze, buffers, timing off, format json) "+statement.sql, statement.args...).Scan(&plan); err != nil {
			t.Fatalf("%s: explain the mounted run query: %v", included, err)
		}
		var visits float64
		for _, node := range explaintest.Nodes(t, explaintest.OnePlan(t, plan)) {
			if node.Relation == "workflow_nodes" {
				visits += node.Loops * (node.Rows + node.RowsRemovedByFilter + node.RowsRemovedByIndexRecheck)
			}
		}
		if visits != float64(sendable) {
			t.Errorf("%s visited %.0f workflow node rows for the %d runs it sends:\n%s", included, visits, sendable, plan)
		}
	}
}

func TestIssueListIncludeStepsSendsTheFirstRunsOfTheStepsRoutesOrderPastThePage(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	daemon := apitest.DaemonSessionOf("LEG")
	apitest.CreateTestProject(t, handler, "LEG")
	busy := testserver.CreateProjectIssue(t, handler, "LEG", "An issue past a page of runs over two planned tasks and two others", "")
	plan := uuid.NewString()
	for version, tasks := range [][]string{{"x", "y"}, {"y", "x"}} {
		planned := make([]map[string]any, len(tasks))
		for index, task := range tasks {
			planned[index] = map[string]any{"id": task, "steps": []string{"implementer"}, "needs": []string{}}
		}
		apitest.PutPlanRecordOK(t, handler, busy, plan, map[string]any{
			"actor": daemon, "generation": 1, "source": "owner", "artifact_id": uuid.NewString(), "version": version + 2, "tasks": planned,
		})
	}
	const stepCap = 200
	const ran = stepCap + 20
	for index := range ran {
		run := map[string]any{
			"actor": daemon, "task": []string{"z", "x", "w", "y"}[index%4], "step": 1 + index%3, "kind": "step", "role": "implementer",
			"generation": 1 + (index/4)%2,
		}
		if index%7 != 0 {
			started := apitest.StepStart.Add(time.Duration((ran-1-index)/3) * time.Second)
			if index%5 == 1 {
				started = started.Add(-500 * time.Nanosecond)
			}
			run["started_at"] = started
		}
		apitest.PutStepOK(t, handler, busy, uuid.NewString(), run)
	}

	own := "/api/v2/issues/" + busy + "/steps?limit=" + strconv.Itoa(stepCap)
	var runs struct {
		Items []json.RawMessage `json:"items"`
		Total int               `json:"total"`
	}
	if err := json.Unmarshal(apitest.WantStatus(t, own, apitest.DispatchRequest(t, handler, http.MethodGet, own, nil, "alice"), http.StatusOK).Body.Bytes(), &runs); err != nil {
		t.Fatalf("decode %s: %v", own, err)
	}
	if len(runs.Items) != stepCap || runs.Total != ran {
		t.Fatalf("%s answered %d runs of %d, want %d of %d", own, len(runs.Items), runs.Total, stepCap, ran)
	}
	for _, list := range []string{"/api/v2/projects/LEG/issues?include=steps", "/api/v2/issues?project=LEG&include=steps"} {
		row, listed := listedRows(t, handler, list)[busy]
		switch {
		case !listed || row.Steps == nil || row.StepCount == nil:
			t.Errorf("%s gives %s no steps or step_count member (listed: %v)", list, busy, listed)
		case *row.StepCount != ran:
			t.Errorf("%s gives %s the step_count %d, want %d", list, busy, *row.StepCount, ran)
		case len(*row.Steps) != stepCap:
			t.Errorf("%s gives %s %d steps, want %d", list, busy, len(*row.Steps), stepCap)
		case !slices.Equal(rawTexts(*row.Steps), rawTexts(runs.Items)):
			t.Errorf("%s gives %s the runs %v, want the runs %v that %s answers: the newest plan's tasks y and x, then z and w in the order of their first runs, each task's runs by generation, then start, a run with no start first, then id", list, busy, runIDs(t, list, *row.Steps), runIDs(t, own, runs.Items), own)
		}
	}
}

func TestIssueListIncludeStepsStopsWithinTheUnplannedTasks(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateTestProject(t, handler, "LEG")
	issue := testserver.CreateProjectIssue(t, handler, "LEG", "An issue crossing the cap in its unplanned tasks", "")
	daemon := apitest.DaemonSessionOf("LEG")
	second := time.Date(0, time.January, 2, 3, 4, 5, 0, time.UTC)
	write := func(task string, start any, state string) string {
		t.Helper()
		id := uuid.NewString()
		record := map[string]any{
			"actor": daemon, "task": task, "step": 1, "kind": "step", "role": "implementer", "generation": 1,
		}
		if state != "missing" {
			record["started_at"] = start
		}
		apitest.PutStepOK(t, handler, issue, id, record)
		return id
	}
	later := write("fractional", second.Add(120*time.Millisecond), "stated")
	earlier := write("fractional", second.Add(100*time.Millisecond), "stated")
	missing := write("missing", nil, "missing")
	null := write("null", nil, "stated")
	undated := []string{missing, null}
	slices.Sort(undated)
	want := append(undated, earlier, later)
	for i := range 202 {
		id := write(fmt.Sprintf("task-%d", i), second.Add(time.Duration(i+1)*time.Second), "stated")
		if i < 196 {
			want = append(want, id)
		}
	}
	for _, path := range []string{"/api/v2/projects/LEG/issues?include=steps", "/api/v2/issues?project=LEG&include=steps"} {
		row := listedRows(t, handler, path)[issue]
		if row.StepCount == nil || *row.StepCount != 206 || row.Steps == nil {
			t.Fatalf("%s has no run list or an incorrect total for %s: %+v", path, issue, row)
		}
		if got := runIDs(t, path, *row.Steps); !slices.Equal(got, want) {
			t.Errorf("%s gives %v runs starting %v and ending %v, want 200 starting %v and ending %s",
				path, len(got), got[:min(len(got), 4)], got[max(0, len(got)-1):], want[:4], want[199])
		}
	}
}

func TestIssueListIncludeStepsKeepsThePlansSnapshot(t *testing.T) {
	t.Parallel()
	probe := &apitest.HoldConversationStatement{Prefix: "\n\t\twith selected as materialized ("}
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: probe})
	apitest.CreateTestProject(t, handler, "LEG")
	issue := testserver.CreateProjectIssue(t, handler, "LEG", "An issue with a newly ordered run", "")
	plan, daemon := uuid.NewString(), apitest.DaemonSessionOf("LEG")
	writePlan := func(version int, first, second string) {
		t.Helper()
		apitest.PutPlanRecordOK(t, handler, issue, plan, map[string]any{
			"actor": daemon, "generation": 1, "source": "owner", "artifact_id": uuid.NewString(), "version": version,
			"tasks": []map[string]any{
				{"id": first, "steps": []string{"implementer"}, "needs": []string{}},
				{"id": second, "steps": []string{"implementer"}, "needs": []string{}},
			},
		})
	}
	writePlan(1, "a", "b")
	old := apitest.StartRun(t, handler, "LEG", issue, "a", "implementer", 1, 1, apitest.StepStart)
	var added string
	write := func() {
		writePlan(2, "b", "a")
		added = apitest.StartRun(t, handler, "LEG", issue, "b", "implementer", 1, 1, apitest.StepStart.Add(time.Minute))
	}
	probe.Before.Store(&write)
	path := "/api/v2/issues?key=" + issue + "&include=steps"
	want := func(row includedStepsRow, ids ...string) {
		t.Helper()
		if row.StepCount == nil || *row.StepCount != len(ids) || row.Steps == nil {
			t.Fatalf("the list must give exactly %d runs of %s, got %+v", len(ids), issue, row)
		}
		if got := runIDs(t, path, *row.Steps); !slices.Equal(ids, got) {
			t.Errorf("runs = %v, want %v", got, ids)
		}
	}
	during := listedRows(t, handler, path)[issue]
	if added == "" {
		t.Fatal("the writer did not run between the plan read and the run read")
	}
	want(during, old)
	want(listedRows(t, handler, path)[issue], added, old)
}

func TestIssueListIncludeStepsPagesAreThePlainPagesWithEachRowsOwnSteps(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	keys := apitest.CreateListedIssues(t, handler, "LEG", 5)
	for index, key := range keys {
		for run := range index + 1 {
			apitest.StartRun(t, handler, "LEG", key, "a", "implementer", 1, 1, apitest.StepStart.Add(time.Duration(run)*time.Minute))
		}
	}
	read := func(path string) (map[string]json.RawMessage, []map[string]json.RawMessage) {
		t.Helper()
		body := apitest.WantStatus(t, path, apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice"), http.StatusOK).Body.Bytes()
		var envelope map[string]json.RawMessage
		var page struct {
			Items []map[string]json.RawMessage `json:"items"`
		}
		if err := errors.Join(json.Unmarshal(body, &envelope), json.Unmarshal(body, &page)); err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
		delete(envelope, "items")
		return envelope, page.Items
	}
	same := func(a, b map[string]json.RawMessage) bool {
		return maps.EqualFunc(a, b, func(x, y json.RawMessage) bool { return bytes.Equal(x, y) })
	}
	for _, list := range []string{"/api/v2/projects/LEG/issues", "/api/v2/issues?project=LEG"} {
		compared := 0
		for offset := 0; offset < len(keys); offset += 2 {
			plain := apitest.WithQuery(list, "limit=2&offset="+strconv.Itoa(offset))
			included := apitest.WithQuery(plain, "include=steps")
			wantEnvelope, wantRows := read(plain)
			gotEnvelope, gotRows := read(included)
			if len(wantRows) == 0 || !same(gotEnvelope, wantEnvelope) || len(gotRows) != len(wantRows) {
				t.Errorf("%s answers %d rows and the envelope %v, want the %d rows and the envelope %v of %s", included, len(gotRows), gotEnvelope, len(wantRows), wantEnvelope, plain)
				continue
			}
			for index, row := range gotRows {
				steps, count := row["steps"], row["step_count"]
				delete(row, "steps")
				delete(row, "step_count")
				if !same(row, wantRows[index]) {
					t.Errorf("%s answers at %d the row %s less steps and step_count, want the row %s of %s there", included, offset+index, row["key"], wantRows[index]["key"], plain)
					continue
				}
				var key string
				if err := json.Unmarshal(row["key"], &key); err != nil {
					t.Fatalf("decode the key of a row of %s: %v", included, err)
				}
				own := "/api/v2/issues/" + key + "/steps?limit=200"
				var runs struct {
					Items []json.RawMessage `json:"items"`
					Total int               `json:"total"`
				}
				if err := json.Unmarshal(apitest.WantStatus(t, own, apitest.DispatchRequest(t, handler, http.MethodGet, own, nil, "alice"), http.StatusOK).Body.Bytes(), &runs); err != nil {
					t.Fatalf("decode %s: %v", own, err)
				}
				var gotSteps []json.RawMessage
				var gotCount int
				if err := errors.Join(json.Unmarshal(steps, &gotSteps), json.Unmarshal(count, &gotCount)); err != nil {
					t.Errorf("%s gives %s the steps %s and the step_count %s: %v", included, key, steps, count, err)
					continue
				}
				compared++
				if len(runs.Items) == 0 || !slices.Equal(rawTexts(gotSteps), rawTexts(runs.Items)) || gotCount != runs.Total {
					t.Errorf("%s gives %s %d runs and the step_count %d, want the %d runs and the total %d %s answers", included, key, len(gotSteps), gotCount, len(runs.Items), runs.Total, own)
				}
			}
		}
		if compared != len(keys) {
			t.Errorf("%s with include=steps, a page of 2 at a time, compares %d rows with their own steps, want all %d", list, compared, len(keys))
		}
	}
}

func TestIssueListIncludeStepsRefusesAChangedAfterPollForTheStepsRoute(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateTestProject(t, handler, "LEG")
	issue := testserver.CreateProjectIssue(t, handler, "LEG", "An issue a step ran on", "")
	run := apitest.StartRun(t, handler, "LEG", issue, "default", "implementer", 1, 1, apitest.StepStart)

	for _, path := range []string{
		"/api/v2/projects/LEG/issues?changed_after=0&include=steps",
		"/api/v2/issues?changed_after=0&include=steps",
	} {
		refusal := wantStepsPollRefused(t, handler, path)
		named := namedReadRoute.FindStringSubmatch(refusal.Error)
		if named == nil {
			t.Errorf("%s answered %q, which names no GET route to read the steps from", path, refusal.Error)
			continue
		}
		remedy := strings.ReplaceAll(named[1], "{key}", issue)
		var steps struct {
			Items []json.RawMessage `json:"items"`
		}
		if err := json.Unmarshal(apitest.WantStatus(t, remedy, apitest.DispatchRequest(t, handler, http.MethodGet, remedy, nil, "alice"), http.StatusOK).Body.Bytes(), &steps); err != nil {
			t.Fatalf("decode %s: %v", remedy, err)
		}
		if ids := runIDs(t, remedy, steps.Items); !slices.Contains(ids, run) {
			t.Errorf("%s, the route %s names, answered the runs %v, want the run %s among them", remedy, path, ids, run)
		}
	}
}

var continuedStepsLists = []string{
	"/api/v2/projects/LEG/issues",
	"/api/v2/issues?project=LEG",
	"/api/v2/projects/LEG/issues?priority=none",
	"/api/v2/issues?project=LEG&route_status=unknown",
}

func createRoutedIssues(t *testing.T, handler http.Handler, project string, count int) []string {
	t.Helper()
	keys := apitest.CreateListedIssues(t, handler, project, count)
	for _, key := range keys {
		apitest.WantStatus(t, "put "+key+" on a route", apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key,
			map[string]any{"route": "role:reviewer"}, "alice"), http.StatusOK)
	}
	return keys
}

func TestEachPageOfAContinuedIssueListCarriesItsIssuesSteps(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	keys := createRoutedIssues(t, handler, "LEG", 5)
	started := 0
	start := func(key string) {
		apitest.StartRun(t, handler, "LEG", key, "a", "implementer", 1, 1, apitest.StepStart.Add(time.Duration(started)*time.Minute))
		started++
	}
	for index, key := range keys {
		for range index {
			start(key)
		}
	}
	ownRuns := func(key string) []string {
		path := "/api/v2/issues/" + key + "/steps?limit=200"
		var own struct {
			Items []json.RawMessage `json:"items"`
		}
		if err := json.Unmarshal(apitest.WantStatus(t, path, apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice"), http.StatusOK).Body.Bytes(), &own); err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
		return rawTexts(own.Items)
	}
	pageRows := func(resp *httptest.ResponseRecorder) []includedStepsRow {
		var page struct {
			Items []includedStepsRow `json:"items"`
		}
		if err := json.Unmarshal(resp.Body.Bytes(), &page); err != nil {
			t.Fatalf("decode a page: %v (%s)", err, resp.Body.String())
		}
		return page.Items
	}
	for _, list := range continuedStepsLists {
		first := apitest.WithQuery(list, "limit=2&continuation=true&include=steps")
		var wants [][]string
		wantPage := func(resp *httptest.ResponseRecorder) {
			for _, row := range pageRows(resp) {
				wants = append(wants, ownRuns(row.Key))
			}
		}
		send := func(t *testing.T, target string) *httptest.ResponseRecorder {
			resp := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
			if resp.Code == http.StatusOK {
				wantPage(resp)
			}
			return resp
		}
		walk := walkContinuedList(t, send, first, func(read []string) {
			for _, key := range keys {
				if !slices.Contains(read, key) {
					start(key)
				}
			}
		})
		if len(walk.responses) != 3 || !slices.Equal(slices.Sorted(slices.Values(walk.keys())), slices.Sorted(slices.Values(keys))) {
			t.Errorf("%s walks %d pages of the issues %v, want 3 pages of each of %v once", first, len(walk.responses), walk.keys(), keys)
			continue
		}
		place := 0
		for _, resp := range walk.responses {
			for _, row := range pageRows(resp) {
				want := wants[place]
				place++
				if row.Steps == nil || row.StepCount == nil {
					t.Errorf("%s gives %s at %d no steps or step_count member", first, row.Key, place)
				} else if !slices.Equal(rawTexts(*row.Steps), want) || *row.StepCount != len(want) {
					t.Errorf("%s gives %s at %d %d runs and the step_count %d, want the %d runs its steps route answers then", first, row.Key, place, len(*row.Steps), *row.StepCount, len(want))
				}
			}
		}

		bare := apitest.WithQuery(list, "limit=2&continuation=true")
		for _, resp := range walkContinuedList(t, signedInAs(handler, "alice"), bare, nil).responses {
			for _, row := range pageRows(resp) {
				if row.Steps != nil || row.StepCount != nil {
					t.Errorf("%s gives %s a steps or step_count member", bare, row.Key)
				}
			}
		}
		withSteps, _ := apitest.NextTargetOf(t, apitest.DispatchRequest(t, handler, http.MethodGet, first, nil, "alice"))
		without, _ := apitest.NextTargetOf(t, apitest.DispatchRequest(t, handler, http.MethodGet, bare, nil, "alice"))
		for _, target := range []string{strings.Replace(withSteps, "include=steps&", "", 1), without + "&include=steps"} {
			requireListRefusal(t, target, apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice"), http.StatusBadRequest, apicode.PageTokenFilters)
		}
	}
}

func TestAContinuedPageWhoseStepsCannotBeReadLinksNoNextPage(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	createRoutedIssues(t, handler, "LEG", 5)
	alice := signedInAs(handler, "alice")
	for _, list := range continuedStepsLists {
		first := apitest.WithQuery(list, "limit=2&continuation=true")
		later, _ := apitest.NextTargetOf(t, alice(t, first))
		firstSteps := first + "&include=steps"
		laterSteps, _ := apitest.NextTargetOf(t, alice(t, firstSteps))
		if _, err := database.Pool.Exec(t.Context(), `alter table workflow_nodes rename to workflow_nodes_away`); err != nil {
			t.Fatal(err)
		}
		for _, target := range []string{first, later} {
			if resp := alice(t, target); resp.Code != http.StatusOK || !hasNextLink(resp) {
				t.Errorf(`control: %s, without include=steps, answers %d %s, want 200 with a rel="next"`, target, resp.Code, resp.Body.String())
			}
		}
		for _, target := range []string{firstSteps, laterSteps} {
			resp := alice(t, target)
			if resp.Code != http.StatusInternalServerError {
				t.Errorf("%s answers %d %s where its steps cannot be read, want 500", target, resp.Code, resp.Body.String())
			}
			requireNoNextLink(t, target, resp)
		}
		if _, err := database.Pool.Exec(t.Context(), `alter table workflow_nodes_away rename to workflow_nodes`); err != nil {
			t.Fatal(err)
		}
	}
}

func TestIssueListIncludeStepsRefusesMalformedRefsBeforeReadingTheList(t *testing.T) {
	t.Parallel()
	roster := &apitest.FakeRoster{}
	roster.Down.Store(true)
	handler, _ := testserver.RouteStatusServer(t, roster)
	for _, suffix := range []string{"claim=takeable", "changed_after=0"} {
		path := "/api/v2/issues?ref=not-a-ref&include=steps&" + suffix
		response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
		if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || code != "INVALID_ISSUE_REF" {
			t.Errorf("%s: got %d %s, want 400 INVALID_ISSUE_REF", path, response.Code, response.Body.String())
		}
	}
	path := "/api/v2/issues?ref=LEG-1&include=steps&claim=takeable"
	response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
	if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != "ENVOY_UNAVAILABLE" {
		t.Errorf("%s: got %d %s, want 503 ENVOY_UNAVAILABLE", path, response.Code, response.Body.String())
	}
}

func TestIssueListIncludeStepsKeepsThePageVisibilitySnapshot(t *testing.T) {
	t.Parallel()
	for _, route := range []struct {
		name     string
		path     string
		filtered bool
	}{
		{name: "global plain", path: "/api/v2/issues?project=VAULT&include=steps"},
		{name: "global filtered", path: "/api/v2/issues?project=VAULT&include=steps", filtered: true},
		{name: "project plain", path: "/api/v2/projects/VAULT/issues?include=steps"},
		{name: "project filtered", path: "/api/v2/projects/VAULT/issues?include=steps", filtered: true},
	} {
		t.Run(route.name, func(t *testing.T) {
			probe := &apitest.HoldConversationStatement{Prefix: "\n\t\tselect t.seq, t.to_id, n.id, n.attributes, n.made_at,"}
			handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: probe})
			apitest.CreateTestProject(t, handler, "VAULT")
			testserver.SeedMember(t, database, deps, "bob", "full", "")
			issue := testserver.CreateProjectIssue(t, handler, "VAULT", "A run saved after a project became private", "")
			early := apitest.StartRun(t, handler, "VAULT", issue, "a", "implementer", 1, 1, apitest.StepStart)
			path := route.path
			if route.filtered {
				path += "&key=" + issue
			}
			var late string
			write := func() {
				testserver.MakeMessageProjectPrivate(t, deps)
				id := uuid.NewString()
				started := apitest.StepStart.Add(time.Minute)
				apitest.AccessWrite(t, database, "write a run after the project became private", func(tx pgx.Tx) error {
					_, _, err := workflowstore.PutStep(t.Context(), tx, workflowstore.StepWrite{
						ID: id, Issue: issue, Task: new("a"), Kind: new(workflowstore.StepKindStep),
						Role: new("implementer"), Place: new(1), Generation: new(int64(1)), StartedAt: &started,
					}, model.Actor{Kind: "session", ID: "legion-daemon:VAULT"}, started)
					return err
				})
				late = id
			}
			probe.Before.Store(&write)
			answer := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "bob")
			if late == "" {
				t.Fatal("the read did not reach the statement that publishes the private run")
			}
			apitest.WantStatus(t, path, answer, http.StatusOK)
			read := apitest.DecodeBody[core.PageForTest[includedStepsRow]](t, answer)
			if len(read.Items) != 1 || read.Items[0].Key != issue {
				t.Fatalf("the in-flight list must keep its visible issue: %s", answer.Body.String())
			}
			row := read.Items[0]
			if row.StepCount == nil || *row.StepCount != 1 || row.Steps == nil ||
				!slices.Equal(runIDs(t, path, *row.Steps), []string{early}) {
				t.Errorf("the in-flight list includes data from after revocation or loses the original run: %s", answer.Body.String())
			}
			owned := listedRows(t, handler, path)[issue]
			if owned.StepCount == nil || *owned.StepCount != 2 || owned.Steps == nil ||
				!slices.Equal(runIDs(t, path, *owned.Steps), []string{early, late}) {
				t.Fatalf("the owner must see both committed runs of %s: %+v", issue, owned)
			}
			global := "/api/v2/issues?project=VAULT&include=steps"
			fresh := apitest.WantStatus(t, global, apitest.DispatchRequest(t, handler, http.MethodGet, global, nil, "bob"), http.StatusOK)
			if result := apitest.DecodeBody[core.PageForTest[includedStepsRow]](t, fresh); len(result.Items) != 0 || result.Total != 0 {
				t.Errorf("a fresh global list exposes the private project: %s", fresh.Body.String())
			}
			private := "/api/v2/projects/VAULT/issues?include=steps"
			refused := apitest.WantStatus(t, private, apitest.DispatchRequest(t, handler, http.MethodGet, private, nil, "bob"), http.StatusNotFound)
			if problem := apitest.DecodeBody[apitest.ApiErrorBody](t, refused); problem.Code != "PROJECT_NOT_FOUND" {
				t.Errorf("a fresh project list gives %q, want PROJECT_NOT_FOUND", problem.Code)
			}
		})
	}
}

func TestAContinuedPageTakesOnlyTheRunsItSendsAndCountsThemAll(t *testing.T) {
	t.Parallel()
	const runs, sent = 203, 200
	counter := &returnedRows{}
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: counter})
	for _, key := range createRoutedIssues(t, handler, "LEG", 2) {
		for run := range runs {
			apitest.StartRun(t, handler, "LEG", key, "a", "implementer", 1, 1, apitest.StepStart.Add(time.Duration(run)*time.Minute))
		}
	}
	for _, list := range continuedStepsLists {
		first := apitest.WithQuery(list, "limit=1&continuation=true&include=steps")
		pages := 0
		walkContinuedList(t, func(t *testing.T, target string) *httptest.ResponseRecorder {
			counter.take()
			resp := apitest.CountedGet(t, handler, target)
			var took []int64
			for _, statement := range counter.take() {
				if readsRunNodes(statement) {
					took = append(took, statement.rows)
				}
			}
			if !slices.Equal(took, []int64{sent}) {
				t.Errorf("%s took %v runs from the database, want one read of %d", target, took, sent)
			}
			for _, row := range apitest.DecodeBody[core.PageForTest[includedStepsRow]](t, resp).Items {
				pages++
				if row.Steps == nil || row.StepCount == nil || len(*row.Steps) != sent || *row.StepCount != runs {
					t.Errorf("%s gives %s other than its first %d runs and the count of its %d", target, row.Key, sent, runs)
				}
			}
			return resp
		}, first, nil)
		if pages != 2 {
			t.Errorf("%s walks %d rows, want 2", first, pages)
		}
	}
}

func writeRunPastTheRoutes(t *testing.T, database *store.Store, issue string, started time.Time) {
	t.Helper()
	apitest.AccessWrite(t, database, "write a run of "+issue, func(tx pgx.Tx) error {
		_, _, err := workflowstore.PutStep(t.Context(), tx, workflowstore.StepWrite{
			ID: uuid.NewString(), Issue: issue, Task: new("a"), Kind: new(workflowstore.StepKindStep),
			Role: new("implementer"), Place: new(1), Generation: new(int64(1)), StartedAt: &started,
		}, model.Actor{Kind: "session", ID: "legion-daemon:" + core.LegionProjectOfForTest(issue)}, started)
		return err
	})
}

type holdReadOfTheTest struct {
	apitest.HoldConversationStatement
}

func (h *holdReadOfTheTest) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(apitest.ReadOfTheTest{}) == nil {
		return ctx
	}
	return h.HoldConversationStatement.TraceQueryStart(ctx, conn, data)
}

func TestAContinuedPageWithStepsReadsAccessAndRunsInItsOwnSnapshot(t *testing.T) {
	t.Parallel()
	const (
		beforeTheSnapshot = "begin isolation level repeatable read"
		beforeTheRuns     = "\n\t\tselect t.seq, t.to_id, n.id, n.attributes, n.made_at,"
	)
	const global, project = "/api/v2/issues", "/api/v2/projects/VAULT/issues"
	for _, tc := range []struct {
		name  string
		list  string
		later bool
		hold  string
		lost  bool
	}{
		{name: "a first page keeps its snapshot", list: global, hold: beforeTheRuns},
		{name: "a project's first page keeps its snapshot", list: project, hold: beforeTheRuns},
		{name: "a routed first page keeps its snapshot", list: global + "?route_status=unknown", hold: beforeTheRuns},
		{name: "a later page keeps its snapshot", list: global, later: true, hold: beforeTheRuns},
		{name: "a project's later page keeps its snapshot", list: project, later: true, hold: beforeTheRuns},
		{name: "a first page reads access anew", list: global, hold: beforeTheSnapshot, lost: true},
		{name: "a routed first page reads access anew", list: global + "?route_status=unknown", hold: beforeTheSnapshot, lost: true},
		{name: "a project's first page reads access anew", list: project, hold: beforeTheSnapshot, lost: true},
		{name: "a later page reads access anew", list: global, later: true, hold: beforeTheSnapshot, lost: true},
		{name: "a project's later page reads access anew", list: project, later: true, hold: beforeTheSnapshot, lost: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			probe := &holdReadOfTheTest{apitest.HoldConversationStatement{Prefix: tc.hold}}
			handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: probe})
			vault, open := createRoutedIssues(t, handler, "VAULT", 4), createRoutedIssues(t, handler, "OPEN", 4)
			testserver.SeedMember(t, database, deps, "bob", "full", "")
			for _, key := range vault {
				apitest.StartRun(t, handler, "VAULT", key, "a", "implementer", 1, 1, apitest.StepStart)
			}
			bob := func(t *testing.T, target string) *httptest.ResponseRecorder {
				request := apitest.NewDispatchRequest(t, http.MethodGet, target, nil, "bob")
				resp := httptest.NewRecorder()
				handler.ServeHTTP(resp, request.WithContext(context.WithValue(request.Context(), apitest.ReadOfTheTest{}, true)))
				return resp
			}
			target := apitest.WithQuery(tc.list, "limit=2&continuation=true&include=steps")
			if tc.later {
				target, _ = apitest.NextTargetOf(t, bob(t, target))
			}
			held := false
			hold := func() {
				held = true
				testserver.MakeMessageProjectPrivate(t, deps)
				for _, key := range vault {
					writeRunPastTheRoutes(t, database, key, apitest.StepStart.Add(time.Minute))
				}
			}
			probe.Before.Store(&hold)
			resp := bob(t, target)
			if !held {
				t.Fatalf("%s sent no statement that starts %q", target, tc.hold)
			}

			switch {
			case tc.lost && tc.list == project:
				requireListRefusal(t, target, resp, http.StatusNotFound, apicode.ProjectNotFound)
				return
			case tc.lost && tc.later:
				requireListRefusal(t, target, resp, http.StatusGone, apicode.PageTokenExpired)
				return
			case tc.lost:
				walk := walkContinuedList(t, func(t *testing.T, next string) *httptest.ResponseRecorder {
					if next == target {
						return resp
					}
					return bob(t, next)
				}, target, nil)
				if !slices.Equal(slices.Sorted(slices.Values(walk.keys())), slices.Sorted(slices.Values(open))) {
					t.Errorf("%s walks %v, want the issues %v of the project bob still reads", target, walk.keys(), open)
				}
				return
			}
			apitest.WantStatus(t, target, resp, http.StatusOK)
			ran := 0
			for _, row := range apitest.DecodeBody[core.PageForTest[includedStepsRow]](t, resp).Items {
				if !slices.Contains(vault, row.Key) {
					continue
				}
				ran++
				if row.Steps == nil || row.StepCount == nil || len(*row.Steps) != 1 || *row.StepCount != 1 {
					t.Errorf("%s gives %s a run written after its snapshot: %s", target, row.Key, resp.Body.String())
				}
			}
			if ran == 0 {
				t.Errorf("%s answers no issue of VAULT, which its reader read until the page's snapshot: %s", target, resp.Body.String())
			}
			if tc.list == project && tc.later {
				return
			}
			next, _ := apitest.NextTargetOf(t, resp)
			if tc.list == project {
				requireListRefusal(t, next, bob(t, next), http.StatusNotFound, apicode.ProjectNotFound)
			} else {
				requireListRefusal(t, next, bob(t, next), http.StatusGone, apicode.PageTokenExpired)
			}
		})
	}
}
