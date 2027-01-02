//go:build testhooks

package issues_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/issuestest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestIssueDetailCarriesOpenAsks(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "Issue",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
	}
	issue := apitest.DecodeBody[model.Issue](t, created)
	ask := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which API?",
		"urgency":  "high",
	}, "alice")
	if ask.Code != http.StatusCreated {
		t.Fatalf("create ask: status=%d body=%s", ask.Code, ask.Body.String())
	}

	detail := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key, nil, "alice")
	if detail.Code != http.StatusOK {
		t.Fatalf("read issue: status=%d body=%s", detail.Code, detail.Body.String())
	}
	body := apitest.DecodeBody[struct {
		OpenAsks []model.Ask `json:"open_asks"`
	}](t, detail)
	if len(body.OpenAsks) != 1 {
		t.Fatalf("open asks = %#v, want one ask", body.OpenAsks)
	}
	if body.OpenAsks[0].Question != "Which API?" || body.OpenAsks[0].State != "open" {
		t.Fatalf("open ask = %#v", body.OpenAsks[0])
	}
}

func TestIssueDetailPreservesHistoricalNullCreator(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "Historical issue",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
	}
	issue := apitest.DecodeBody[model.Issue](t, created)
	if _, err := database.Pool.Exec(
		context.Background(),
		`update issues set created_by = 'null'::jsonb where key = $1`,
		issue.Key,
	); err != nil {
		t.Fatalf("clear issue creator: %v", err)
	}

	detail := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key, nil, "alice")
	if detail.Code != http.StatusOK {
		t.Fatalf("read issue: status=%d body=%s", detail.Code, detail.Body.String())
	}
	var body map[string]json.RawMessage
	if err := json.NewDecoder(detail.Body).Decode(&body); err != nil {
		t.Fatalf("decode issue detail: %v", err)
	}
	createdBy, present := body["created_by"]
	if !present || string(createdBy) != "null" {
		t.Fatalf("historical issue created_by = %s, want explicit null", createdBy)
	}
}

func TestIssueDetailOpenAsksCarryLastReply(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Whose turn", "A spec")
	opened := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which layout?", "actor": apitest.SessionActor(),
	})
	if opened.Code != http.StatusCreated {
		t.Fatalf("create ask: status=%d body=%s", opened.Code, opened.Body.String())
	}
	askID := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, opened).ID
	type openAsk struct {
		ID        string `json:"id"`
		LastReply *struct {
			Author    model.Actor `json:"author"`
			CreatedAt string      `json:"created_at"`
		} `json:"last_reply"`
	}
	readOpenAsk := func() (openAsk, bool) {
		detail := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key, nil, "alice")
		if detail.Code != http.StatusOK {
			t.Fatalf("read issue: status=%d body=%s", detail.Code, detail.Body.String())
		}
		var body struct {
			OpenAsks []json.RawMessage `json:"open_asks"`
		}
		if err := json.NewDecoder(detail.Body).Decode(&body); err != nil {
			t.Fatalf("decode issue detail: %v", err)
		}
		if len(body.OpenAsks) != 1 {
			t.Fatalf("open asks = %s, want one ask", body.OpenAsks)
		}
		var keys map[string]json.RawMessage
		if err := json.Unmarshal(body.OpenAsks[0], &keys); err != nil {
			t.Fatalf("decode open ask keys: %v", err)
		}
		_, present := keys["last_reply"]
		var ask openAsk
		if err := json.Unmarshal(body.OpenAsks[0], &ask); err != nil {
			t.Fatalf("decode open ask: %v", err)
		}
		return ask, present
	}

	fresh, present := readOpenAsk()
	if !present || fresh.ID != askID || fresh.LastReply != nil {
		t.Fatalf("unreplied open ask = %#v (last_reply key present=%t), want the ask with an explicit null last_reply", fresh, present)
	}

	human := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "Which widths matter?", "ask_id": askID,
	}, "alice")
	if human.Code != http.StatusCreated {
		t.Fatalf("human reply: status=%d body=%s", human.Code, human.Body.String())
	}
	clarified, _ := readOpenAsk()
	if clarified.LastReply == nil || clarified.LastReply.Author.Kind != "user" || clarified.LastReply.Author.ID != "alice" || clarified.LastReply.CreatedAt == "" {
		t.Fatalf("open ask after a human reply = %#v, want alice as the newest reply", clarified)
	}

	agent := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "390, 1280 and 1536.", "ask_id": askID, "actor": apitest.SessionActor(),
	})
	if agent.Code != http.StatusCreated {
		t.Fatalf("agent reply: status=%d body=%s", agent.Code, agent.Body.String())
	}
	answered, _ := readOpenAsk()
	if answered.LastReply == nil || answered.LastReply.Author.Kind != "session" || answered.LastReply.Author.ID != "session-0123456789abcdef" {
		t.Fatalf("open ask after the agent's reply = %#v, want the session as the newest reply", answered)
	}
}

func TestCreateExternalIssueIsIdempotentDuringConcurrentCreation(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}

	start := make(chan struct{})
	responses := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		go func() {
			<-start
			responses <- apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
				"external": "owner/repo#777", "project": "TEST",
			}, "alice")
		}()
	}
	close(start)

	statuses := map[int]int{}
	keys := map[string]struct{}{}
	for range 2 {
		response := apitest.AwaitResponse(t, responses)
		statuses[response.Code]++
		issue := apitest.DecodeBody[model.Issue](t, response)
		keys[issue.Key] = struct{}{}
	}
	if statuses[http.StatusCreated] != 1 || statuses[http.StatusOK] != 1 {
		t.Fatalf("concurrent create statuses = %#v, want one 201 and one 200", statuses)
	}
	if len(keys) != 1 {
		t.Fatalf("concurrent create keys = %#v, want one issue key", keys)
	}

	var issueRows, linkRows int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from issues`).Scan(&issueRows); err != nil {
		t.Fatalf("count issues: %v", err)
	}
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from issue_external_links where url = $1
	`, issuekit.ExternalURLForTest("owner/repo", "777")).Scan(&linkRows); err != nil {
		t.Fatalf("count external links: %v", err)
	}
	if issueRows != 1 || linkRows != 1 {
		t.Fatalf("created rows: issues=%d links=%d, want one each", issueRows, linkRows)
	}
}

func TestListIssuesExcludesOpenAsksOnClosedIssues(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "Issue with an ask",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
	}
	issue := apitest.DecodeBody[model.Issue](t, created)
	asked := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]string{
		"question": "Which option?",
	}, "alice")
	if asked.Code != http.StatusCreated {
		t.Fatalf("create ask: status=%d body=%s", asked.Code, asked.Body.String())
	}
	ask := apitest.DecodeBody[model.Ask](t, asked)

	assertOpenAskCount := func(want int) {
		t.Helper()
		listed := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=TEST", nil, "alice")
		if listed.Code != http.StatusOK {
			t.Fatalf("list issues: status=%d body=%s", listed.Code, listed.Body.String())
		}
		issues := apitest.DecodeBody[[]displaymodel.IssueSummary](t, listed)
		if len(issues) != 1 || issues[0].OpenAsks != want {
			t.Fatalf("listed issues = %#v, want one issue with open_asks=%d", issues, want)
		}
	}

	assertOpenAskCount(1)
	if closed := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{
		"status": "done",
	}, "alice"); closed.Code != http.StatusOK {
		t.Fatalf("close issue: status=%d body=%s", closed.Code, closed.Body.String())
	}
	assertOpenAskCount(0)
	testserver.RequireWithdrawn(t, handler, issue.Key, ask.ID, model.Actor{Kind: "user", ID: "alice", Proven: true})
	openOnly := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=TEST&open=true", nil, "alice")
	if openOnly.Code != http.StatusOK || len(apitest.DecodeBody[[]displaymodel.IssueSummary](t, openOnly)) != 0 {
		t.Fatalf("open issue list: status=%d body=%s", openOnly.Code, openOnly.Body.String())
	}
	if reopened := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{
		"status": "todo",
	}, "alice"); reopened.Code != http.StatusOK {
		t.Fatalf("reopen issue: status=%d body=%s", reopened.Code, reopened.Body.String())
	}
	assertOpenAskCount(1)
	if restored := testserver.ReadBlockAsk(t, handler, ask.ID); restored.State != "open" || restored.Resolution != nil {
		t.Fatalf("ask after the reopen = %s %#v, want open", restored.State, restored.Resolution)
	}
}

func TestListIssuesFiltersByUpdatedSince(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	for _, project := range []string{"TEST", "OTHER"} {
		if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{
			"key": project, "name": project + " project",
		}, "alice"); response.Code != http.StatusCreated {
			t.Fatalf("create project %s: status=%d body=%s", project, response.Code, response.Body.String())
		}
	}
	createIssue := func(project string) model.Issue {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": project, "title": project + " issue", "force": true,
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create issue in %s: status=%d body=%s", project, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[model.Issue](t, response)
	}

	before := createIssue("TEST")
	boundary := createIssue("TEST")
	after := createIssue("OTHER")
	updatedAt := map[string]time.Time{
		before.Key:   time.Date(2026, time.September, 10, 11, 59, 59, 0, time.UTC),
		boundary.Key: time.Date(2026, time.September, 10, 12, 0, 0, 0, time.UTC),
		after.Key:    time.Date(2026, time.September, 10, 12, 0, 0, 123457000, time.UTC),
	}
	for key, value := range updatedAt {
		if _, err := database.Pool.Exec(context.Background(), "update issues set updated_at = $2 where key = $1", key, value); err != nil {
			t.Fatalf("set %s updated_at: %v", key, err)
		}
	}

	listed := apitest.DispatchRequest(t, handler, http.MethodGet,
		"/api/v1/issues?project=TEST&updated_since="+url.QueryEscape(updatedAt[boundary.Key].Format(time.RFC3339)), nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("list issues since boundary: status=%d body=%s", listed.Code, listed.Body.String())
	}
	summaries := apitest.DecodeBody[[]displaymodel.IssueSummary](t, listed)
	if len(summaries) != 1 || summaries[0].Key != boundary.Key {
		t.Fatalf("issues at or after boundary = %#v, want only %s", summaries, boundary.Key)
	}

	nanosecondListed := apitest.DispatchRequest(t, handler, http.MethodGet,
		"/api/v1/issues?project=OTHER&updated_since="+url.QueryEscape("2026-09-10T12:00:00.123456789Z"), nil, "alice")
	if nanosecondListed.Code != http.StatusOK {
		t.Fatalf("list issues with nanosecond timestamp: status=%d body=%s", nanosecondListed.Code, nanosecondListed.Body.String())
	}
	nanosecondSummaries := apitest.DecodeBody[[]displaymodel.IssueSummary](t, nanosecondListed)
	if len(nanosecondSummaries) != 1 || nanosecondSummaries[0].Key != after.Key {
		t.Fatalf("issues after nanosecond timestamp = %#v, want only %s", nanosecondSummaries, after.Key)
	}

	invalid := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?updated_since=not-a-timestamp", nil, "alice")
	if invalid.Code != http.StatusBadRequest || !strings.Contains(invalid.Body.String(), `"code":"INVALID_UPDATED_SINCE"`) {
		t.Fatalf("invalid updated_since: status=%d body=%s", invalid.Code, invalid.Body.String())
	}
}

func TestListIssuesFiltersByClosedWindow(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	for _, project := range []string{"TEST", "OTHER"} {
		if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{
			"key": project, "name": project + " project",
		}, "alice"); response.Code != http.StatusCreated {
			t.Fatalf("create project %s: status=%d body=%s", project, response.Code, response.Body.String())
		}
	}
	createIssue := func(project, title string) string {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": project, "title": title, "force": true,
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create %q: status=%d body=%s", title, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[model.Issue](t, response).Key
	}
	beforeWindow := createIssue("TEST", "Closed before the window")
	atStart := createIssue("TEST", "Closed at the window's start")
	atEnd := createIssue("TEST", "Closed at the window's end")
	open := createIssue("TEST", "Open")
	elsewhere := createIssue("OTHER", "Closed inside the window in another project")
	closedAt := map[string]time.Time{
		beforeWindow: time.Date(2026, time.November, 2, 23, 59, 59, 0, time.UTC),
		atStart:      time.Date(2026, time.November, 3, 0, 0, 0, 0, time.UTC),
		atEnd:        time.Date(2026, time.November, 4, 0, 0, 0, 0, time.UTC),
		elsewhere:    time.Date(2026, time.November, 3, 12, 0, 0, 0, time.UTC),
	}
	for key, at := range closedAt {
		if _, err := database.Pool.Exec(context.Background(),
			"update issues set status = 'done', closed_at = $2 where key = $1", key, at); err != nil {
			t.Fatalf("close %s at %s: %v", key, at, err)
		}
	}

	listed := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=TEST", nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("list TEST: status=%d body=%s", listed.Code, listed.Body.String())
	}
	rows := apitest.DecodeBody[[]map[string]any](t, listed)
	if len(rows) != 4 {
		t.Fatalf("TEST lists %d issues, want 4: %v", len(rows), rows)
	}
	for _, row := range rows {
		key, _ := row["key"].(string)
		value, present := row["closed_at"]
		if !present {
			t.Errorf("%s lists no closed_at", key)
			continue
		}
		read := apitest.DecodeBody[map[string]any](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key, nil, "alice"))
		if value != read["closed_at"] {
			t.Errorf("%s lists closed_at %#v, want its read's %#v", key, value, read["closed_at"])
		}
		want, closed := closedAt[key]
		if !closed {
			if value != nil {
				t.Errorf("open %s lists closed_at %#v, want null", key, value)
			}
			continue
		}
		text, _ := value.(string)
		if got, err := time.Parse(time.RFC3339, text); err != nil || !got.Equal(want) {
			t.Errorf("%s lists closed_at %#v, want %s", key, value, want.Format(time.RFC3339))
		}
	}

	since := "closed_since=" + url.QueryEscape("2026-11-03T00:00:00Z")
	before := "closed_before=" + url.QueryEscape("2026-11-04T00:00:00Z")
	for _, filter := range []struct {
		query string
		want  []string
	}{
		{"project=TEST&status=done&" + since + "&" + before, []string{atStart}},
		{since + "&" + before, []string{atStart, elsewhere}},
		{"project=TEST&" + since, []string{atStart, atEnd}},
		{"project=TEST&" + before, []string{beforeWindow, atStart}},
		{"project=TEST&open=true", []string{open}},
		{"project=TEST&open=true&" + since, []string{}},
	} {
		want := slices.Sorted(slices.Values(filter.want))
		if got := slices.Sorted(slices.Values(issuestest.ListedKeys(t, handler, filter.query))); !slices.Equal(got, want) {
			t.Errorf("?%s lists %v, want %v", filter.query, got, want)
		}
		if page, ok := issuestest.ReadPage(t, handler, filter.query+"&limit=1"); ok &&
			(page.Total != len(want) || len(page.Issues) != min(1, len(want)) ||
				(len(page.Issues) == 1 && !slices.Contains(want, page.Issues[0].Key))) {
			t.Errorf("?%s&limit=1 pages %v total %d, want one of %v total %d", filter.query, issuestest.SummaryKeys(page.Issues), page.Total, want, len(want))
		}
	}

	for query, code := range map[string]string{
		"closed_since=yesterday":   "INVALID_CLOSED_SINCE",
		"closed_since=":            "INVALID_CLOSED_SINCE",
		"closed_before=2026-11-04": "INVALID_CLOSED_BEFORE",
		"closed_before=":           "INVALID_CLOSED_BEFORE",
		"closed_since=2026-11-04T00:00:00Z&closed_before=2026-11-03T00:00:00Z": "INVALID_CLOSED_WINDOW",
		"closed_since=2026-11-03T00:00:00Z&closed_before=2026-11-03T00:00:00Z": "INVALID_CLOSED_WINDOW",
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=TEST&"+query, nil, "alice")
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"`+code+`"`) {
			t.Errorf("?%s: status=%d body=%s, want 400 %s", query, response.Code, response.Body.String(), code)
		}
	}
}

func TestListIssuesKeepsASubMicrosecondBoundsMeaning(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	key := apitest.CreateListedIssues(t, handler, "TEST", 1)[0]
	at := time.Date(2026, time.November, 3, 0, 0, 0, 123456000, time.UTC)
	if _, err := database.Pool.Exec(context.Background(),
		"update issues set status = 'done', closed_at = $2, updated_at = $2 where key = $1", key, at); err != nil {
		t.Fatalf("close %s at %s: %v", key, at, err)
	}
	const (
		stored = "2026-11-03T00:00:00.123456Z"
		after  = "2026-11-03T00:00:00.123456001Z"
		later  = "2026-11-03T00:00:00.123456999Z"
		before = "2026-11-03T00:00:00.123455999Z"
	)
	for _, filter := range []struct {
		query string
		want  []string
	}{
		{"closed_since=" + stored, []string{key}},
		{"closed_since=" + after, []string{}},
		{"closed_before=" + stored, []string{}},
		{"closed_before=" + after, []string{key}},
		{"closed_since=" + before + "&closed_before=" + after, []string{key}},
		{"closed_since=" + after + "&closed_before=" + later, []string{}},
		{"updated_since=" + stored, []string{key}},
		{"updated_since=" + after, []string{}},
	} {
		query := "project=TEST&" + strings.ReplaceAll(filter.query, ":", "%3A")
		if got := issuestest.ListedKeys(t, handler, query); !slices.Equal(got, filter.want) {
			t.Errorf("?%s lists %v, want %v", query, got, filter.want)
		}
		if page, ok := issuestest.ReadPage(t, handler, query+"&limit=1"); ok &&
			(!slices.Equal(issuestest.SummaryKeys(page.Issues), filter.want) || page.Total != len(filter.want)) {
			t.Errorf("?%s&limit=1 pages %v total %d, want %v", query, issuestest.SummaryKeys(page.Issues), page.Total, filter.want)
		}
	}
}

func TestListIssuesIncludesEventUpdatedIssuesSinceWatermark(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	createIssue := func(title string) model.Issue {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
			"project": "TEST", "title": title,
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create issue %q: status=%d body=%s", title, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[model.Issue](t, response)
	}

	updatedByEvent := createIssue("Updated by message")
	atWatermark := createIssue("At watermark")
	watermark := testserver.DatabaseNow(t, database.Pool).UTC().Truncate(time.Microsecond).Add(-time.Minute)
	for key, updatedAt := range map[string]time.Time{
		updatedByEvent.Key: watermark.Add(-time.Minute),
		atWatermark.Key:    watermark,
	} {
		if _, err := database.Pool.Exec(context.Background(), "update issues set updated_at = $2 where key = $1", key, updatedAt); err != nil {
			t.Fatalf("set %s updated_at: %v", key, err)
		}
	}
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+updatedByEvent.Key+"/messages", map[string]string{
		"body": "Advance this issue after the watermark.",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create message: status=%d body=%s", response.Code, response.Body.String())
	}

	listed := apitest.DispatchRequest(t, handler, http.MethodGet,
		"/api/v1/issues?project=TEST&updated_since="+url.QueryEscape(watermark.Format(time.RFC3339Nano)), nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("list issues since watermark: status=%d body=%s", listed.Code, listed.Body.String())
	}
	summaries := apitest.DecodeBody[[]displaymodel.IssueSummary](t, listed)
	byKey := make(map[string]displaymodel.IssueSummary, len(summaries))
	for _, summary := range summaries {
		byKey[summary.Key] = summary
	}
	if len(byKey) != 2 || byKey[updatedByEvent.Key].Key == "" || byKey[atWatermark.Key].Key == "" {
		t.Fatalf("issues at or after watermark = %#v, want %s and %s", summaries, updatedByEvent.Key, atWatermark.Key)
	}

	eventsResponse := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+updatedByEvent.Key+"/events", nil, "alice")
	if eventsResponse.Code != http.StatusOK {
		t.Fatalf("read issue events: status=%d body=%s", eventsResponse.Code, eventsResponse.Body.String())
	}
	events := apitest.DecodeBody[[]model.Event](t, eventsResponse)
	var messageEvent *model.Event
	for index := range events {
		if events[index].Type == "message.created" {
			messageEvent = &events[index]
			break
		}
	}
	if messageEvent == nil {
		t.Fatalf("message event not found in %#v", events)
	}
	if got := byKey[updatedByEvent.Key].UpdatedAt; !got.Equal(messageEvent.CreatedAt) {
		t.Fatalf("event-updated issue timestamp = %s, want event timestamp %s", got, messageEvent.CreatedAt)
	}
}

func TestEventDoesNotMoveIssueUpdatedAtBackward(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "Future issue update",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
	}
	issue := apitest.DecodeBody[model.Issue](t, created)
	future := testserver.DatabaseNow(t, database.Pool).UTC().Truncate(time.Microsecond).Add(apitest.PastTheRun)
	if _, err := database.Pool.Exec(context.Background(), "update issues set updated_at = $2 where key = $1", issue.Key, future); err != nil {
		t.Fatalf("set future updated_at: %v", err)
	}
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]string{
		"body": "Do not move this timestamp backward.",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create message: status=%d body=%s", response.Code, response.Body.String())
	}

	listed := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=TEST", nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("list issues: status=%d body=%s", listed.Code, listed.Body.String())
	}
	summaries := apitest.DecodeBody[[]displaymodel.IssueSummary](t, listed)
	if len(summaries) != 1 {
		t.Fatalf("listed issues = %#v, want one summary", summaries)
	}
	if got := summaries[0].UpdatedAt; !got.Equal(future) {
		t.Fatalf("issue timestamp after event = %s, want later timestamp %s", got, future)
	}
}

func TestAPatchThatWaitedNeverMovesUpdatedAtBackward(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	keys := make([]string, 0, 2)
	for _, title := range []string{"Neighbour", "Moved while another write lands"} {
		created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
			"project": "TEST", "title": title,
		}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
		}
		keys = append(keys, apitest.DecodeBody[model.Issue](t, created).Key)
	}
	ctx := context.Background()
	if err := database.Pool.QueryRow(ctx, `select array_agg(key order by hashtext('issue:' || key)) from unnest($1::text[]) as key`, keys).Scan(&keys); err != nil {
		t.Fatalf("order the issues by owner lock: %v", err)
	}
	neighbour, key := keys[0], keys[1]
	apitest.RequireOwnerLockOrder(t, database, neighbour, key)

	gate, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the neighbour's gate: %v", err)
	}
	defer func() { _ = gate.Rollback(ctx) }()
	if err := store.LockOwner(ctx, gate, store.IssueOwner(neighbour)); err != nil {
		t.Fatalf("hold the neighbour's owner lock: %v", err)
	}
	responses := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		responses <- apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{
			"title": "Moved and retitled", "rank": map[string]string{"before": neighbour},
		}, "alice")
	}()
	apitest.WaitForDatabaseLocks(t, gate, 1)

	if response := apitest.DispatchRequest(t, testserver.AnotherProcess(t, database), http.MethodPost, "/api/v1/issues/"+key+"/messages", map[string]string{
		"body": "Lands while the PATCH waits.",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("message during the wait: status=%d body=%s", response.Code, response.Body.String())
	}
	var bumped time.Time
	if err := database.Pool.QueryRow(ctx, `select updated_at from issues where key = $1`, key).Scan(&bumped); err != nil {
		t.Fatalf("read the bumped updated_at: %v", err)
	}
	if err := gate.Commit(ctx); err != nil {
		t.Fatalf("release the neighbour's gate: %v", err)
	}

	patched := apitest.AwaitResponse(t, responses)
	if patched.Code != http.StatusOK {
		t.Fatalf("patch after the wait: status=%d body=%s", patched.Code, patched.Body.String())
	}
	answered := apitest.DecodeBody[model.Issue](t, patched)
	var stored time.Time
	if err := database.Pool.QueryRow(ctx, `select updated_at from issues where key = $1`, key).Scan(&stored); err != nil {
		t.Fatalf("read the stored updated_at: %v", err)
	}
	if stored.Before(bumped) {
		t.Fatalf("the PATCH moved updated_at back from %s, the message's stamp during its wait, to %s", bumped, stored)
	}
	if !answered.UpdatedAt.Equal(stored) {
		t.Fatalf("the PATCH answered updated_at %s, the row holds %s", answered.UpdatedAt, stored)
	}
	read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key, nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("read after the PATCH: status=%d body=%s", read.Code, read.Body.String())
	}
	if got := apitest.DecodeBody[model.Issue](t, read); !got.UpdatedAt.Equal(stored) || got.Title != "Moved and retitled" {
		t.Fatalf("a read after the PATCH = %q at %s, want the PATCH's title at %s", got.Title, got.UpdatedAt, stored)
	}
}

func TestListIssuesReportsLastSequenceAfterEvent(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "Issue",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
	}
	issue := apitest.DecodeBody[model.Issue](t, created)
	if message := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]string{
		"body": "An event advances the sequence.",
	}, "alice"); message.Code != http.StatusCreated {
		t.Fatalf("create message: status=%d body=%s", message.Code, message.Body.String())
	}

	listed := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=TEST", nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("list issues: status=%d body=%s", listed.Code, listed.Body.String())
	}
	summaries := apitest.DecodeBody[[]displaymodel.IssueSummary](t, listed)
	if len(summaries) != 1 {
		t.Fatalf("listed issues = %#v, want one summary", summaries)
	}
	if got, want := summaries[0].LastSeq, issue.LastSeq+1; got != want {
		t.Fatalf("list last_seq = %d, want %d after creating a message", got, want)
	}
}

// If this test fails because it is brittle, delete it.
func TestListIssueAsksOpenQueryUsesAsksOpenIndex(t *testing.T) {
	t.Parallel()
	_, database := testserver.NewTestHandlerWithStore(t)
	ctx := context.Background()

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin explain transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "set local enable_seqscan = off"); err != nil {
		t.Fatalf("disable sequential scans: %v", err)
	}
	if _, err := tx.Exec(ctx, "set local plan_cache_mode = force_generic_plan"); err != nil {
		t.Fatalf("force generic plan mode: %v", err)
	}
	if _, err := tx.Exec(ctx, "prepare list_open_asks (text, text, jsonb) as "+testserver.AskStatement(asks.OfIssue("nonexistent-issue", asks.StateOpen, nil))); err != nil {
		t.Fatalf("prepare open asks query: %v", err)
	}
	for i := range 6 {
		if _, err := tx.Exec(ctx, "execute list_open_asks('nonexistent-issue', 'open', null)"); err != nil {
			t.Fatalf("execute open asks query %d: %v", i, err)
		}
	}

	var planJSON []byte
	if err := tx.QueryRow(ctx, "explain (format json) execute list_open_asks('nonexistent-issue', 'open', null)").Scan(&planJSON); err != nil {
		t.Fatalf("explain execute open asks query: %v", err)
	}
	var plans []struct {
		Plan json.RawMessage `json:"Plan"`
	}
	if err := json.Unmarshal(planJSON, &plans); err != nil {
		t.Fatalf("decode explain output: %v", err)
	}
	if len(plans) != 1 {
		t.Fatalf("explain plans = %#v, want one plan", plans)
	}
	if explaintest.SeqScansRelation(t, plans[0].Plan, "asks") {
		t.Fatalf("open asks generic query plan sequentially scans asks; want an index scan via asks_issue_key:\n%s", planJSON)
	}
}

func TestListIssuesPinnedFilterAndLabels(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{
		"key": "CORE", "name": "Core",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	firstResponse := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "CORE", "title": "First",
	}, "alice")
	if firstResponse.Code != http.StatusCreated {
		t.Fatalf("create first issue: status=%d body=%s", firstResponse.Code, firstResponse.Body.String())
	}
	first := apitest.DecodeBody[model.Issue](t, firstResponse)
	if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+first.Key, map[string][]string{"labels": {"repo:x"}}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("set issue labels: status=%d body=%s", response.Code, response.Body.String())
	}
	secondResponse := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "CORE", "title": "Second",
	}, "alice")
	if secondResponse.Code != http.StatusCreated {
		t.Fatalf("create second issue: status=%d body=%s", secondResponse.Code, secondResponse.Body.String())
	}
	second := apitest.DecodeBody[model.Issue](t, secondResponse)

	listed := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=CORE", nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("list project issues: status=%d body=%s", listed.Code, listed.Body.String())
	}
	var listedIssues []displaymodel.IssueSummary
	if listedIssues = apitest.DecodeBody[[]displaymodel.IssueSummary](t, listed); len(listedIssues) != 2 {
		t.Fatalf("project issues = %#v, want two", listedIssues)
	}
	foundLabels := false
	for _, issue := range listedIssues {
		if issue.Key == first.Key && len(issue.Labels) == 1 && issue.Labels[0] == "repo:x" {
			foundLabels = true
		}
	}
	if !foundLabels {
		t.Fatalf("project issue labels = %#v, want repo:x on %s", listedIssues, first.Key)
	}

	pinned := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/me/issues/"+second.Key+"/state", map[string]bool{"pinned": true}, "alice")
	if pinned.Code != http.StatusOK {
		t.Fatalf("pin second issue: status=%d body=%s", pinned.Code, pinned.Body.String())
	}
	onlyPinned := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?pinned=true", nil, "alice")
	if onlyPinned.Code != http.StatusOK {
		t.Fatalf("list pinned issues: status=%d body=%s", onlyPinned.Code, onlyPinned.Body.String())
	}
	if issues := apitest.DecodeBody[[]displaymodel.IssueSummary](t, onlyPinned); len(issues) != 1 || issues[0].Key != second.Key {
		t.Fatalf("alice pinned issues = %#v, want %s", issues, second.Key)
	}
	if other := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?pinned=true", nil, "bob"); other.Code != http.StatusOK || len(apitest.DecodeBody[[]displaymodel.IssueSummary](t, other)) != 0 {
		t.Fatalf("bob pinned issues: status=%d body=%s", other.Code, other.Body.String())
	}
	if bearer := apitest.AgentRequest(t, handler, http.MethodGet, "/api/v1/issues?pinned=true", nil, "agent-token"); bearer.Code != http.StatusForbidden ||
		!strings.Contains(bearer.Body.String(), `"code":"`+apicode.OAuthScopeRequired.V1Name()+`"`) {
		t.Fatalf("the shared token's pinned issues: status=%d body=%s, want 403 %s", bearer.Code, bearer.Body.String(), apicode.OAuthScopeRequired.V1Name())
	}
}

func TestIssueLabelsCreateNormalizePatchAndFilter(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{
		"key": "CORE", "name": "Core",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	create := func(title string, labels []string) model.Issue {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "CORE", "title": title, "labels": labels,
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create %q: status=%d body=%s", title, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[model.Issue](t, response)
	}
	expectLabels := func(got []string, want ...string) {
		t.Helper()
		if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
			t.Fatalf("labels = %#v, want %#v", got, want)
		}
	}

	first := create("First", []string{"Frontend", "frontend", "api"})
	expectLabels(first.Labels, "Frontend", "api")
	second := create("Second", []string{"frontend", "docs"})
	third := create("Third", []string{"backend", "docs"})
	crossCase := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=CORE&label=frontend&label=api", nil, "alice")
	if crossCase.Code != http.StatusOK {
		t.Fatalf("filter labels case-insensitively: status=%d body=%s", crossCase.Code, crossCase.Body.String())
	}
	if issues := apitest.DecodeBody[[]displaymodel.IssueSummary](t, crossCase); len(issues) != 1 || issues[0].Key != first.Key {
		t.Fatalf("issues matching frontend and api = %#v, want only %s", issues, first.Key)
	}
	duplicateLabel := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=CORE&label=Frontend&label=frontend&label=api", nil, "alice")
	if duplicateLabel.Code != http.StatusOK {
		t.Fatalf("filter duplicate labels case-insensitively: status=%d body=%s", duplicateLabel.Code, duplicateLabel.Body.String())
	}
	if issues := apitest.DecodeBody[[]displaymodel.IssueSummary](t, duplicateLabel); len(issues) != 1 || issues[0].Key != first.Key {
		t.Fatalf("issues matching duplicated frontend and api = %#v, want only %s", issues, first.Key)
	}

	updatedResponse := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+first.Key, map[string]any{
		"labels": []string{" urgent ", "URGENT", "api"},
		"actor":  apitest.SessionActor(),
	})
	if updatedResponse.Code != http.StatusOK {
		t.Fatalf("update labels: status=%d body=%s", updatedResponse.Code, updatedResponse.Body.String())
	}
	updated := apitest.DecodeBody[model.Issue](t, updatedResponse)
	expectLabels(updated.Labels, "urgent", "api")

	addedResponse := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+first.Key, map[string]any{
		"labels_add": []string{" urgent ", "legion"},
		"actor":      apitest.SessionActor(),
	})
	if addedResponse.Code != http.StatusOK {
		t.Fatalf("add labels: status=%d body=%s", addedResponse.Code, addedResponse.Body.String())
	}
	added := apitest.DecodeBody[model.Issue](t, addedResponse)
	expectLabels(added.Labels, "urgent", "api", "legion")

	stale := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+first.Key, map[string]any{
		"status": "todo", "labels_add": []string{"legion"}, "expected_sequence": first.LastSeq, "actor": apitest.SessionActor(),
	})
	if stale.Code != http.StatusConflict || !strings.Contains(stale.Body.String(), `"code":"ISSUE_CHANGED"`) {
		t.Fatalf("stale additive label patch = %d %s, want ISSUE_CHANGED", stale.Code, stale.Body.String())
	}
	probe := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+third.Key, map[string]any{
		"labels_add": []string{"probed"}, "actor": apitest.SessionActor(),
	})
	if probe.Code != http.StatusOK {
		t.Fatalf("labels_add probe: status=%d body=%s", probe.Code, probe.Body.String())
	}
	expectLabels(apitest.DecodeBody[model.Issue](t, probe).Labels, "backend", "docs", "probed")

	eventsResponse := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+first.Key+"/events", nil, "alice")
	if eventsResponse.Code != http.StatusOK {
		t.Fatalf("list label update events: status=%d body=%s", eventsResponse.Code, eventsResponse.Body.String())
	}
	var events []struct {
		Type    string `json:"type"`
		Payload struct {
			Labels []string `json:"labels"`
		} `json:"payload"`
	}
	if err := json.NewDecoder(eventsResponse.Body).Decode(&events); err != nil {
		t.Fatalf("decode label update events: %v", err)
	}
	foundLabelUpdate := false
	for _, event := range events {
		if event.Type == "issue.updated" {
			foundLabelUpdate = true
			expectLabels(event.Payload.Labels, "urgent", "api")
			break
		}
	}
	if !foundLabelUpdate {
		t.Fatal("label update did not append an issue.updated event")
	}

	filtered := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=CORE&label=frontend&label=docs", nil, "alice")
	if filtered.Code != http.StatusOK {
		t.Fatalf("filter labels: status=%d body=%s", filtered.Code, filtered.Body.String())
	}
	issues := apitest.DecodeBody[[]displaymodel.IssueSummary](t, filtered)
	if len(issues) != 1 || issues[0].Key != second.Key {
		t.Fatalf("issues matching frontend and docs = %#v, want only %s (not %s)", issues, second.Key, third.Key)
	}

	umlaut := create("Umlaut", []string{"\u00c4"})
	if listed := issuestest.ListedKeys(t, handler, "project=CORE&label=%C3%A4"); !slices.Equal(listed, []string{umlaut.Key}) {
		t.Fatalf("issues matching \u00e4 = %v, want only %s", listed, umlaut.Key)
	}
	lookAlike := create("Look-alike", []string{"LEG\u0130ON"})
	labelled := create("Labelled", []string{"legion"})
	if listed := issuestest.ListedKeys(t, handler, "project=CORE&label=legion"); !slices.Contains(listed, labelled.Key) || slices.Contains(listed, lookAlike.Key) {
		t.Fatalf("issues matching legion = %v, want %s listed and %s not listed", listed, labelled.Key, lookAlike.Key)
	}

	punctuated := create("Punctuated", []string{`say "hi"`, `back\slash`, "a,b", "{braced}", "Null", "two words"})
	kelvin := create("Kelvin", []string{"\u212aelvin"})
	keys := url.Values{}
	for _, issue := range []model.Issue{first, second, third, umlaut, lookAlike, labelled, punctuated, kelvin} {
		keys.Add("key", issue.Key)
	}
	listedV2 := func(query string) []string {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues?"+query, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("list /api/v2/issues?%s: status=%d body=%s", query, response.Code, response.Body.String())
		}
		var listed []string
		for _, item := range apitest.DecodeV2IssueListPage(t, response).Items {
			listed = append(listed, item.Key)
		}
		slices.Sort(listed)
		return listed
	}
	for _, tc := range []struct {
		labels []string
		want   string
	}{
		{[]string{`SAY "HI"`}, punctuated.Key},
		{[]string{`BACK\SLASH`}, punctuated.Key},
		{[]string{"A,B"}, punctuated.Key},
		{[]string{"{BRACED}"}, punctuated.Key},
		{[]string{"null"}, punctuated.Key},
		{[]string{"TWO WORDS"}, punctuated.Key},
		{[]string{"a,b", "NULL"}, punctuated.Key},
		{[]string{"kelvin"}, kelvin.Key},
		{[]string{"frontend", "docs"}, second.Key},
	} {
		filter := url.Values{"label": tc.labels}.Encode()
		if got := issuestest.ListedKeys(t, handler, "project=CORE&"+filter); !slices.Equal(got, []string{tc.want}) {
			t.Errorf("/api/v1/issues labelled %q lists %v, want %s alone", tc.labels, got, tc.want)
		}
		if got := listedV2("project=CORE&" + filter); !slices.Equal(got, []string{tc.want}) {
			t.Errorf("/api/v2/issues labelled %q lists %v, want %s alone", tc.labels, got, tc.want)
		}
		if got := listedV2(keys.Encode() + "&" + filter); !slices.Equal(got, []string{tc.want}) {
			t.Errorf("/api/v2/issues of the corpus's keys labelled %q lists %v, want %s alone", tc.labels, got, tc.want)
		}
	}
}

func TestIssueCreateIgnoresAMemberItDoesNotDeclare(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{
		"key": "CORE", "name": "Core",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	create := func(body map[string]any) model.Issue {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", body, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create %v: status=%d body=%s", body, response.Code, response.Body.String())
		}
		created := apitest.DecodeBody[model.Issue](t, response)
		read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+created.Key, nil, "alice")
		if read.Code != http.StatusOK {
			t.Fatalf("read %s: status=%d body=%s", created.Key, read.Code, read.Body.String())
		}
		stored := apitest.DecodeBody[model.Issue](t, read)
		stored.Key, stored.Number, stored.Rank, stored.PrimaryArtifactID, stored.LastSeq = "", 0, "", "", 0
		stored.CreatedAt, stored.UpdatedAt = time.Time{}, time.Time{}
		return stored
	}
	body := func() map[string]any {
		return map[string]any{"project": "CORE", "title": "Ship the widgets", "labels": []string{"api"}, "priority": 1, "force": true}
	}
	plain := create(body())
	extended := body()
	extended["deadline"] = "2026-11-01"
	extended["reviewers"] = map[string]any{"required": 2}
	withExtra := create(extended)
	if !reflect.DeepEqual(withExtra, plain) {
		t.Fatalf("issue created with members the route does not declare = %+v, want it stored as without them: %+v", withExtra, plain)
	}
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestAnIgnoredMemberIsLoggedAtDebugWithItsRoute(t *testing.T) {
	handler := testserver.NewTestHandler(t)
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{
		"key": "CORE", "name": "Core",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	logs := &logtest.Buffer{}
	logtest.SetDefault(t, slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))

	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "CORE", "Title": "Ship the widgets", "reviewers": 2, "deadline": "2026-11-01",
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create: status=%d body=%s", response.Code, response.Body.String())
	}
	var found []string
	for line := range strings.Lines(logs.String()) {
		var record struct {
			Level   string   `json:"level"`
			Msg     string   `json:"msg"`
			Route   string   `json:"route"`
			Members []string `json:"members"`
		}
		if json.Unmarshal([]byte(line), &record) != nil || record.Members == nil {
			continue
		}
		if record.Level != "DEBUG" || record.Route != "POST /api/v1/issues" {
			t.Fatalf("ignored members logged as %s", line)
		}
		found = append(found, record.Members...)
	}
	if !reflect.DeepEqual(found, []string{"deadline", "reviewers"}) {
		t.Fatalf("ignored members logged = %v, want [deadline reviewers]; logs:\n%s", found, logs.String())
	}
}

func TestIssueLabelsRejectInvalidInput(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{
		"key": "CORE", "name": "Core",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "CORE", "title": "Labels",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
	}
	issue := apitest.DecodeBody[model.Issue](t, created)

	for _, labels := range [][]string{
		{" "},
		{strings.Repeat("x", 41)},
		strings.Fields(strings.Repeat("label ", 21)),
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string][]string{
			"labels": labels,
		}, "alice")
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"LABELS_INPUT"`) {
			t.Fatalf("reject labels %#v: status=%d body=%s", labels, response.Code, response.Body.String())
		}
	}
}

func TestALabelsAddCountsAHeldLabelBeforeFoldingIt(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{
		"key": "CORE", "name": "Core",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	labels := make([]string, 20)
	for index := range labels {
		labels[index] = fmt.Sprintf("label-%02d", index+1)
	}
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "CORE", "title": "Twenty labels", "labels": labels,
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
	}
	issue := apitest.DecodeBody[model.Issue](t, created)
	if len(issue.Labels) != 20 {
		t.Fatalf("the issue holds %d labels, want 20", len(issue.Labels))
	}
	const want = "labels is 1 over the 20-item limit (21/20)"
	for _, version := range []string{"v1", "v2"} {
		response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/"+version+"/issues/"+issue.Key, map[string]any{
			"labels_add": []string{"LABEL-01"},
		}, "alice")
		if code, text := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || code != "LABELS_INPUT" || text != want {
			t.Errorf("%s: a labels_add of a held label on an issue at twenty labels answered %d %s %q, want 400 LABELS_INPUT %q",
				version, response.Code, code, text, want)
		}
	}
}

func TestIssuePatchExternalLinkTakenByAnotherIssue(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{
		"key": "CORE", "name": "Core",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	create := func(title string) model.Issue {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
			"project": "CORE", "title": title,
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create %q: status=%d body=%s", title, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[model.Issue](t, response)
	}
	first := create("First")
	second := create("Second")
	pullRequest := "https://github.com/owner/repo/pull/7"
	link := func(key string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{
			"external_links": []map[string]string{{"url": pullRequest}},
			"actor":          apitest.SessionActor(),
		})
	}
	if response := link(first.Key); response.Code != http.StatusOK {
		t.Fatalf("link %s: status=%d body=%s", first.Key, response.Code, response.Body.String())
	}
	if response := link(first.Key); response.Code != http.StatusOK {
		t.Fatalf("re-link %s: status=%d body=%s", first.Key, response.Code, response.Body.String())
	}
	taken := link(second.Key)
	if taken.Code != http.StatusConflict {
		t.Fatalf("link taken URL on %s: status=%d body=%s", second.Key, taken.Code, taken.Body.String())
	}
	body := taken.Body.String()
	if !strings.Contains(body, `"code":"EXTERNAL_LINK_TAKEN"`) || !strings.Contains(body, first.Key) || !strings.Contains(body, pullRequest) {
		t.Fatalf("conflict body = %s, want EXTERNAL_LINK_TAKEN naming %s and %s", body, first.Key, pullRequest)
	}
	unchanged := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+second.Key, nil, "alice")
	if unchanged.Code != http.StatusOK {
		t.Fatalf("read %s: status=%d body=%s", second.Key, unchanged.Code, unchanged.Body.String())
	}
	if links := apitest.DecodeBody[model.Issue](t, unchanged).ExternalLinks; len(links) != 0 {
		t.Fatalf("%s external links = %#v, want none after the refused link", second.Key, links)
	}
}

func TestIssuePatchRefusesAnotherIssuesGitHubLinkRegardlessOfCase(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	keys := apitest.CreateListedIssues(t, handler, "CLSH", 2)
	patch := func(key, link string) *httptest.ResponseRecorder {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{
			"external_links": []map[string]string{{"url": link}},
		}, "alice")
		t.Logf("PATCH %s with %s: %d", key, link, response.Code)
		return response
	}
	checkAccepted := func(key, link string) {
		t.Helper()
		if response := patch(key, link); response.Code != http.StatusOK {
			t.Fatalf("PATCH %s: status=%d body=%s, want 200", key, response.Code, response.Body.String())
		}
		links := apitest.ReadIssue(t, handler, key, "alice").ExternalLinks
		if len(links) != 1 || links[0].URL != link {
			t.Fatalf("%s links = %#v, want %s alone", key, links, link)
		}
	}
	checkAccepted(keys[0], "https://github.com/acme/widgets/pull/200")
	checkAccepted(keys[0], "https://github.com/acme/widgets/pull/200")

	const alternate = "https://github.com/Acme/Widgets/pull/200"
	taken := patch(keys[1], alternate)
	resolve := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/resolve?ref=acme%2Fwidgets%23200", nil, "alice")
	t.Logf("GET resolve for acme/widgets#200: %d %s", resolve.Code, resolve.Body.String())
	if taken.Code != http.StatusConflict {
		t.Errorf("PATCH %s: status=%d body=%s, want 409 EXTERNAL_LINK_TAKEN", keys[1], taken.Code, taken.Body.String())
	} else if code, message := testserver.RefusalOf(t, taken); code != "EXTERNAL_LINK_TAKEN" || message != alternate+" is already linked from "+keys[0] {
		t.Errorf("PATCH %s: got %s %q, want EXTERNAL_LINK_TAKEN naming %s and %s", keys[1], code, message, alternate, keys[0])
	}
	if resolve.Code != http.StatusOK {
		t.Errorf("resolve: status=%d body=%s, want 200 with key %s", resolve.Code, resolve.Body.String(), keys[0])
	} else if got := apitest.DecodeBody[struct{ Key string }](t, resolve); got.Key != keys[0] {
		t.Errorf("resolve: got key %q, want %s", got.Key, keys[0])
	}
	if links := apitest.ReadIssue(t, handler, keys[1], "alice").ExternalLinks; len(links) != 0 {
		t.Errorf("%s links = %#v, want none after the refused patch", keys[1], links)
	}
	checkAccepted(keys[1], "https://github.com/Acme/Widgets/pull/201")
	const lowercase = "https://github.com/acme/widgets/pull/201"
	if response := patch(keys[0], lowercase); response.Code != http.StatusConflict {
		t.Errorf("PATCH against a mixed-case stored link: status=%d body=%s, want 409", response.Code, response.Body.String())
	} else if code, message := testserver.RefusalOf(t, response); code != "EXTERNAL_LINK_TAKEN" || message != lowercase+" is already linked from "+keys[1] {
		t.Errorf("PATCH against a mixed-case stored link: got %s %q, want EXTERNAL_LINK_TAKEN naming %s and %s", code, message, lowercase, keys[1])
	}
}

func TestIssuePatchComparesGitHubLinkSuffixesExactly(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	keys := apitest.CreateListedIssues(t, handler, "LINK", 2)
	patch := func(key, link string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{
			"external_links": []map[string]string{{"url": link}},
		}, "alice")
	}
	const original = "http://github.com/Acme/Widgets/issues/200/?label=Bug#IssueComment"
	if response := patch(keys[0], original); response.Code != http.StatusOK {
		t.Fatalf("store issue link: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
	const alternate = "http://github.com/acme/widgets/issues/200/?label=Bug#IssueComment"
	if response := patch(keys[1], alternate); response.Code != http.StatusConflict {
		t.Errorf("store alternate spelling: status=%d body=%s, want 409", response.Code, response.Body.String())
	} else if code, message := testserver.RefusalOf(t, response); code != "EXTERNAL_LINK_TAKEN" || message != alternate+" is already linked from "+keys[0] {
		t.Errorf("store alternate spelling: got %s %q, want EXTERNAL_LINK_TAKEN naming %s and %s", code, message, alternate, keys[0])
	}
	const different = "http://github.com/acme/widgets/issues/200/?label=bug#IssueComment"
	if response := patch(keys[1], different); response.Code != http.StatusOK {
		t.Fatalf("store link with a different query value: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
}

func TestIssuePatchKeepsItsOwnLinkWhenAnotherIssueHoldsAnOlderCaseVariant(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	keys := apitest.CreateListedIssues(t, handler, "CLSH", 2)
	const held = "https://github.com/Acme/Widgets/pull/200"
	const other = "https://github.com/acme/widgets/pull/200"
	if _, err := database.Pool.Exec(t.Context(), `
		insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url'), ($3, $4, 'url')
	`, keys[0], held, keys[1], other); err != nil {
		t.Fatalf("store the two historical links: %v", err)
	}
	response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+keys[0], map[string]any{
		"external_links": []map[string]string{{"url": held}},
	}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("re-PATCH %s: status=%d body=%s, want 200", keys[0], response.Code, response.Body.String())
	}
	for i, want := range []string{held, other} {
		links := apitest.ReadIssue(t, handler, keys[i], "alice").ExternalLinks
		if len(links) != 1 || links[0].URL != want {
			t.Errorf("%s links = %#v, want %s alone", keys[i], links, want)
		}
	}
}

func TestIssuePatchKeepsOtherURLPathsCaseSensitive(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	keys := apitest.CreateListedIssues(t, handler, "PATH", 2)
	for i, links := range [][]map[string]string{
		{{"url": "https://example.com/Guide"}, {"url": "https://github.com/acme/widgets/blob/main/Guide.md"}},
		{{"url": "https://example.com/guide"}, {"url": "https://github.com/acme/widgets/blob/main/guide.md"}},
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+keys[i], map[string]any{"external_links": links}, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("PATCH %s: status=%d body=%s, want 200", keys[i], response.Code, response.Body.String())
		}
	}
}

// the first write (RefuseTakenExternalLinks), and the request's own repeat is refused there, in
func TestIssuePatchExternalLinksNamingAURLTwiceIsRefusedNamingTheIssue(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{
		"key": "CORE", "name": "Core",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{"project": "CORE", "title": "Twice"}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create the issue: status=%d body=%s", created.Code, created.Body.String())
	}
	issue := apitest.DecodeBody[model.Issue](t, created)
	repeated := "https://github.com/owner/repo/pull/8"
	answer := apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{
		"external_links": []map[string]string{
			{"url": "https://github.com/owner/repo/pull/7"}, {"url": repeated}, {"url": repeated},
		},
		"actor": apitest.SessionActor(),
	})
	if answer.Code != http.StatusConflict {
		t.Fatalf("a URL named twice: status=%d body=%s, want 409", answer.Code, answer.Body.String())
	}
	want := repeated + " is already linked from " + issue.Key
	if code, text := testserver.RefusalOf(t, answer); code != "EXTERNAL_LINK_TAKEN" || text != want {
		t.Fatalf("a URL named twice answered %s %q, want EXTERNAL_LINK_TAKEN %q", code, text, want)
	}
	read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key, nil, "alice")
	if links := apitest.DecodeBody[model.Issue](t, read).ExternalLinks; len(links) != 0 {
		t.Fatalf("%s external links = %#v, want none after the refused patch", issue.Key, links)
	}
}

type linkInsertEnd struct {
	armed atomic.Bool
	ended func()
}

type linkInsertKey struct{}

func (l *linkInsertEnd) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if l.armed.Load() && strings.Contains(data.SQL, "insert into graph_tuples") {
		return context.WithValue(ctx, linkInsertKey{}, true)
	}
	return ctx
}

func (l *linkInsertEnd) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if ended, _ := ctx.Value(linkInsertKey{}).(bool); ended && l.armed.CompareAndSwap(true, false) {
		l.ended()
	}
}

// A URL another issue takes while a patch waits on it refuses the patch 409 EXTERNAL_LINK_TAKEN
// naming that URL alone, and the patch writes no link. The refusal names the URL the patch's own
// insert found taken, so it does so even when the issue that took it drops it again before the
// patch answers.
func TestIssuePatchExternalLinkTakenWhileThePatchRunsIsRefused(t *testing.T) {
	t.Parallel()
	const (
		saveOfTheReleaseBefore = `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`
		saveOfThisRelease      = `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ('issue', $1, 'has_address', 'url', $2, now(), '{"kind":"user","id":"alice"}', 0)`
	)
	for _, race := range []struct {
		name, raced, winner string
		dropped             bool
	}{
		{"the release before links a pull request", "https://github.com/owner/repo/pull/9", saveOfTheReleaseBefore, false},
		{"the release before links another address and drops it before the answer", "https://tracker.example/9", saveOfTheReleaseBefore, true},
		{"this release links another address", "https://tracker.example/9", saveOfThisRelease, false},
	} {
		t.Run(race.name, func(t *testing.T) {
			t.Parallel()
			inserts := &linkInsertEnd{}
			handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: inserts})
			if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{
				"key": "CORE", "name": "Core",
			}, "alice"); response.Code != http.StatusCreated {
				t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
			}
			create := func(title string) model.Issue {
				t.Helper()
				response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{"project": "CORE", "title": title}, "alice")
				if response.Code != http.StatusCreated {
					t.Fatalf("create %q: status=%d body=%s", title, response.Code, response.Body.String())
				}
				return apitest.DecodeBody[model.Issue](t, response)
			}
			first := create("First")
			second := create("Second")
			raced := race.raced
			ctx := context.Background()
			other, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the other issue's link: %v", err)
			}
			testcleanup.Add(t, func() { _ = other.Rollback(context.Background()) })
			if _, err := other.Exec(ctx, race.winner, first.Key, raced); err != nil {
				t.Fatalf("link %s to %s uncommitted: %v", raced, first.Key, err)
			}
			if race.dropped {
				inserts.ended = func() {
					if _, err := database.Pool.Exec(context.Background(),
						`delete from issue_external_links where issue_key = $1 and url = $2`, first.Key, raced); err != nil {
						t.Errorf("drop %s from %s: %v", raced, first.Key, err)
					}
				}
				inserts.armed.Store(true)
			}
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				answered <- apitest.SessionRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+second.Key, map[string]any{
					"external_links": []map[string]string{{"url": "https://github.com/owner/repo/pull/10"}, {"url": raced}},
					"actor":          apitest.SessionActor(),
				})
			}()
			apitest.WaitForLockWait(t, database, "%insert into graph_tuples%", answered)
			if err := other.Commit(ctx); err != nil {
				t.Fatalf("commit the other issue's link: %v", err)
			}
			answer := apitest.AwaitResponse(t, answered)
			if answer.Code != http.StatusConflict {
				t.Fatalf("a URL taken while the patch ran: status=%d body=%s, want 409", answer.Code, answer.Body.String())
			}
			want := raced + " is already linked from another issue"
			if code, text := testserver.RefusalOf(t, answer); code != "EXTERNAL_LINK_TAKEN" || text != want {
				t.Fatalf("a URL taken while the patch ran answered %s %q, want EXTERNAL_LINK_TAKEN %q", code, text, want)
			}
			if race.dropped && inserts.armed.Load() {
				t.Fatal("the patch's insert never ended, so the winner never dropped the URL")
			}
			read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+second.Key, nil, "alice")
			if links := apitest.DecodeBody[model.Issue](t, read).ExternalLinks; len(links) != 0 {
				t.Fatalf("%s external links = %#v, want none after the refused patch", second.Key, links)
			}
		})
	}
}

func TestIssuePatchRefusesBothURLFormsOfTheSameGitHubNumber(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	keys := apitest.CreateListedIssues(t, handler, "ALIAS", 2)
	patch := func(key, link string) *httptest.ResponseRecorder {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{
			"external_links": []map[string]string{{"url": link}},
		}, "alice")
		t.Logf("PATCH %s with %s returned %d", key, link, response.Code)
		return response
	}
	for _, pair := range [][2]string{
		{"https://github.com/acme/widgets/issues/200", "https://github.com/Acme/Widgets/pull/200"},
		{"https://github.com/acme/widgets/pull/200", "https://github.com/Acme/Widgets/issues/200"},
	} {
		if response := patch(keys[0], pair[0]); response.Code != http.StatusOK {
			t.Fatalf("seed %s: %d %s", pair[0], response.Code, response.Body.String())
		}
		response := patch(keys[1], pair[1])
		if response.Code != http.StatusConflict {
			t.Errorf("second spelling %s: got %d, want 409", pair[1], response.Code)
		} else if code, message := testserver.RefusalOf(t, response); code != "EXTERNAL_LINK_TAKEN" || !strings.Contains(message, keys[0]) {
			t.Errorf("second spelling %s: got %s %q, want EXTERNAL_LINK_TAKEN naming %s", pair[1], code, message, keys[0])
		}
		for _, different := range []string{
			"https://github.com/acme/widgets/pull/201",
			"https://github.com/acme/gadgets/pull/200",
			"https://github.com/other/widgets/pull/200",
			"https://example.com/acme/widgets/pull/200",
		} {
			if response := patch(keys[1], different); response.Code != http.StatusOK {
				t.Errorf("different link %s: got %d, want 200", different, response.Code)
			}
		}
	}
}

func TestExternalIssueLinkWritersWaitAndReadTheCommittedOwner(t *testing.T) {
	t.Parallel()
	for _, method := range []string{http.MethodPatch, http.MethodPost} {
		t.Run(method, func(t *testing.T) {
			t.Parallel()
			handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
			keys := apitest.CreateListedIssues(t, handler, "RACE", 2)
			other, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			testcleanup.Add(t, func() { _ = other.Rollback(context.Background()) })
			if _, err := other.Exec(t.Context(), `select pg_advisory_xact_lock(hashtextextended('external-link:' || $1, 0))`, "acme/widgets#500"); err != nil {
				t.Fatal(err)
			}
			if _, err := other.Exec(t.Context(), `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`,
				keys[0], "https://github.com/Acme/Widgets/pull/500"); err != nil {
				t.Fatal(err)
			}
			path, body := "/api/v1/issues", map[string]any{"project": "RACE", "external": "acme/widgets#500"}
			if method == http.MethodPatch {
				path += "/" + keys[1]
				body = map[string]any{"external_links": []map[string]string{{"url": "https://github.com/acme/widgets/issues/500"}}}
			}
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- apitest.DispatchRequest(t, handler, method, path, body, "alice") }()
			apitest.WaitForLockWait(t, database, "%pg_advisory_xact_lock%external-link:%", answered)
			if err := other.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			answer := apitest.AwaitResponse(t, answered)
			if method == http.MethodPatch {
				if code, message := testserver.RefusalOf(t, answer); answer.Code != http.StatusConflict || code != "EXTERNAL_LINK_TAKEN" || !strings.Contains(message, keys[0]) {
					t.Fatalf("PATCH after commit: %d %s %q, want 409 EXTERNAL_LINK_TAKEN naming %s", answer.Code, code, message, keys[0])
				}
			} else if answer.Code != http.StatusOK || apitest.DecodeBody[model.Issue](t, answer).Key != keys[0] {
				t.Fatalf("import after commit: %d %s, want 200 with %s", answer.Code, answer.Body.String(), keys[0])
			}
			var owners int
			if err := database.Pool.QueryRow(t.Context(), `select count(distinct issue_key) from issue_external_links
				where lower(url) = any($1)`, []string{"https://github.com/acme/widgets/issues/500", "https://github.com/acme/widgets/pull/500"}).Scan(&owners); err != nil {
				t.Fatal(err)
			}
			if owners != 1 {
				t.Errorf("stored owners = %d, want one", owners)
			}
		})
	}
}

// are read before the patch's first write (RefuseTakenExternalLinks), and the components in its
func TestIssuePatchExternalLinkTakenIsRefusedBeforeAnUnknownComponent(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewComponentTreeServer(t)
	create := func(title string) model.Issue {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{"project": "CORE", "title": title}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create %q: status=%d body=%s", title, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[model.Issue](t, response)
	}
	holder := create("Holder")
	patched := create("Patched")
	held := "https://github.com/owner/repo/pull/11"
	kept := "https://github.com/owner/repo/pull/12"
	if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+holder.Key, map[string]any{
		"external_links": []map[string]string{{"url": held}},
	}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("link %s to %s: status=%d body=%s", held, holder.Key, response.Code, response.Body.String())
	}
	before := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+patched.Key, map[string]any{
		"external_links": []map[string]string{{"url": kept}},
		"components":     map[string]any{"mode": "explicit", "ids": []string{"daemon"}},
	}, "alice")
	if before.Code != http.StatusOK {
		t.Fatalf("give %s its link and component: status=%d body=%s", patched.Key, before.Code, before.Body.String())
	}
	original := apitest.DecodeBody[model.Issue](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+patched.Key, nil, "alice"))

	answer := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+patched.Key, map[string]any{
		"external_links": []map[string]string{{"url": held}},
		"components":     map[string]any{"mode": "explicit", "ids": []string{"nope"}},
	}, "alice")
	want := held + " is already linked from " + holder.Key
	if code, text := testserver.RefusalOf(t, answer); answer.Code != http.StatusConflict || code != "EXTERNAL_LINK_TAKEN" || text != want {
		t.Fatalf("a taken link beside an unknown component answered %d %s %q, want 409 EXTERNAL_LINK_TAKEN %q", answer.Code, code, text, want)
	}
	after := apitest.DecodeBody[model.Issue](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+patched.Key, nil, "alice"))
	if !reflect.DeepEqual(after.ExternalLinks, original.ExternalLinks) || len(after.ExternalLinks) != 1 || after.ExternalLinks[0].URL != kept {
		t.Errorf("%s external links = %#v after the refused patch, want the one it held, %s", patched.Key, after.ExternalLinks, kept)
	}
	if after.Components.Mode != "explicit" || !slices.Equal(after.Components.IDs, []string{"daemon"}) {
		t.Errorf("%s components = %+v after the refused patch, want explicit [daemon]", patched.Key, after.Components)
	}
	if after.LastSeq != original.LastSeq {
		t.Errorf("%s last_seq = %d after the refused patch, want %d", patched.Key, after.LastSeq, original.LastSeq)
	}
}

// write (RefuseTakenExternalLinks): a URL that is no absolute HTTP(S) URL ahead of one another
func TestIssuePatchExternalLinksAreRefusedAtTheFirstBadLinkInRequestOrder(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{
		"key": "CORE", "name": "Core",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	create := func(title string) model.Issue {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{"project": "CORE", "title": title}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create %q: status=%d body=%s", title, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[model.Issue](t, response)
	}
	holder := create("Holder")
	patched := create("Patched")
	held := "https://github.com/owner/repo/pull/13"
	if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+holder.Key, map[string]any{
		"external_links": []map[string]string{{"url": held}},
	}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("link %s to %s: status=%d body=%s", held, holder.Key, response.Code, response.Body.String())
	}
	sequence := apitest.ReadIssue(t, handler, patched.Key, "alice").LastSeq
	for _, row := range []struct {
		name       string
		urls       []string
		status     int
		code, text string
	}{
		{"the invalid link first", []string{"not a url", held}, http.StatusBadRequest, "INVALID_URL", "external link URL must be an absolute HTTP(S) URL"},
		{"the held link first", []string{held, "not a url"}, http.StatusConflict, "EXTERNAL_LINK_TAKEN", held + " is already linked from " + holder.Key},
	} {
		links := make([]map[string]string, len(row.urls))
		for index, address := range row.urls {
			links[index] = map[string]string{"url": address}
		}
		answer := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+patched.Key, map[string]any{"external_links": links}, "alice")
		if code, text := testserver.RefusalOf(t, answer); answer.Code != row.status || code != row.code || text != row.text {
			t.Errorf("%s: answered %d %s %q, want %d %s %q", row.name, answer.Code, code, text, row.status, row.code, row.text)
		}
		if after := apitest.ReadIssue(t, handler, patched.Key, "alice"); len(after.ExternalLinks) != 0 || after.LastSeq != sequence {
			t.Errorf("%s: %s holds links %#v at last_seq %d, want none at %d", row.name, patched.Key, after.ExternalLinks, after.LastSeq, sequence)
		}
		if links := apitest.ReadIssue(t, handler, holder.Key, "alice").ExternalLinks; len(links) != 1 || links[0].URL != held {
			t.Errorf("%s: %s holds links %#v, want %s alone", row.name, holder.Key, links, held)
		}
	}
}

func TestIssuePatchesNamingTheSameNewLinksInOppositeOrdersNeverDeadlock(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{
		"key": "CORE", "name": "Core",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	create := func(title string) model.Issue {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{"project": "CORE", "title": title}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create %q: status=%d body=%s", title, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[model.Issue](t, response)
	}
	keys := []string{create("First").Key, create("Second").Key}
	const rounds, size = 40, 16
	for round := range rounds {
		links := make([]map[string]string, size)
		for index := range links {
			links[index] = map[string]string{"url": fmt.Sprintf("https://github.com/acme/widgets/pull/%d", round*size+index+1)}
		}
		reversed := slices.Clone(links)
		slices.Reverse(reversed)
		requests := []*http.Request{
			apitest.NewDispatchRequest(t, http.MethodPatch, "/api/v1/issues/"+keys[0], map[string]any{"external_links": links}, "alice"),
			apitest.NewDispatchRequest(t, http.MethodPatch, "/api/v1/issues/"+keys[1], map[string]any{"external_links": reversed}, "alice"),
		}
		answers := make([]*httptest.ResponseRecorder, len(requests))
		start := make(chan struct{})
		var patches sync.WaitGroup
		for index, request := range requests {
			answers[index] = httptest.NewRecorder()
			patches.Go(func() {
				<-start
				handler.ServeHTTP(answers[index], request)
			})
		}
		close(start)
		patches.Wait()
		landed := 0
		for index, answer := range answers {
			switch answer.Code {
			case http.StatusOK:
				landed++
			case http.StatusConflict:
				if code, _ := testserver.RefusalOf(t, answer); code != "EXTERNAL_LINK_TAKEN" {
					t.Fatalf("round %d: the patch of %s answered 409 %s, want EXTERNAL_LINK_TAKEN: %s", round, keys[index], code, answer.Body.String())
				}
			default:
				t.Fatalf("round %d: the patch of %s beside one naming the same new links in the opposite order answered %d, want 200 or 409: %s",
					round, keys[index], answer.Code, answer.Body.String())
			}
		}
		if landed != 1 {
			t.Fatalf("round %d: %d of the two patches naming the same new links landed, want 1", round, landed)
		}
	}
}

func TestIssuePatchExternalLinksRemovalOnClosedIssue(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{
		"key": "CORE", "name": "Core",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	create := func(title string) model.Issue {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
			"project": "CORE", "title": title,
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create %q: status=%d body=%s", title, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[model.Issue](t, response)
	}
	issue := create("Moved")
	pullRequest := "https://github.com/owner/repo/pull/7"
	secondLink := "https://github.com/owner/repo/pull/9"
	if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{
		"external_links": []map[string]string{{"url": pullRequest}, {"url": secondLink}},
	}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("link: status=%d body=%s", response.Code, response.Body.String())
	}
	if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{
		"status": "done",
	}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("close: status=%d body=%s", response.Code, response.Body.String())
	}

	newLink := "https://github.com/owner/repo/pull/8"
	if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{
		"external_links": []map[string]string{{"url": pullRequest}, {"url": newLink}},
	}, "alice"); response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), `"code":"ISSUE_CLOSED"`) {
		t.Fatalf("add link on closed issue: status=%d body=%s, want 409 ISSUE_CLOSED", response.Code, response.Body.String())
	}
	if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{
		"external_links": []map[string]string{}, "title": "Renamed",
	}, "alice"); response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), `"code":"ISSUE_CLOSED"`) {
		t.Fatalf("clear beside title on closed issue: status=%d body=%s, want 409 ISSUE_CLOSED", response.Code, response.Body.String())
	}

	partial := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{
		"external_links": []map[string]string{{"url": pullRequest}},
	}, "alice")
	if partial.Code != http.StatusOK {
		t.Fatalf("partial removal on closed issue: status=%d body=%s", partial.Code, partial.Body.String())
	}
	if links := apitest.DecodeBody[model.Issue](t, partial).ExternalLinks; len(links) != 1 || links[0].URL != pullRequest {
		t.Fatalf("external links after partial removal = %#v, want only %s", links, pullRequest)
	}

	cleared := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{
		"external_links": []map[string]string{},
	}, "alice")
	if cleared.Code != http.StatusOK {
		t.Fatalf("clear link on closed issue: status=%d body=%s", cleared.Code, cleared.Body.String())
	}
	if links := apitest.DecodeBody[model.Issue](t, cleared).ExternalLinks; len(links) != 0 {
		t.Fatalf("external links after clear = %#v, want none", links)
	}

	replacement := create("Replacement")
	if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+replacement.Key, map[string]any{
		"external_links": []map[string]string{{"url": pullRequest}, {"url": secondLink}},
	}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("re-link freed URLs: status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestIssuePatchParentSetClearAndEvents(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{
		"key": "CORE", "name": "Core",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	create := func(title string, fields map[string]any) model.Issue {
		t.Helper()
		body := map[string]any{"project": "CORE", "title": title, "force": true}
		for name, value := range fields {
			body[name] = value
		}
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", body, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create %q: status=%d body=%s", title, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[model.Issue](t, response)
	}
	oldParent := create("Old parent", nil)
	newParent := create("New parent", nil)
	child := create("Child", map[string]any{"parent": oldParent.Key})

	moved := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]any{
		"parent": newParent.Key,
	}, "alice")
	if moved.Code != http.StatusOK {
		t.Fatalf("reparent: status=%d body=%s", moved.Code, moved.Body.String())
	}
	if parent := apitest.DecodeBody[core.IssuePatchAnswer](t, moved).Parent; parent == nil || *parent != newParent.Key {
		t.Fatalf("reparented issue parent = %v, want %s", parent, newParent.Key)
	}
	updatedEvents := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+child.Key+"/events", nil, "alice")
	childLog := apitest.DecodeBody[[]core.ScopedEvent](t, updatedEvents)
	last := childLog[len(childLog)-1]
	if payload, ok := last.Payload.(map[string]any); !ok || last.Type != "issue.updated" || payload["parent"] != newParent.Key {
		t.Fatalf("child's newest event = %#v, want issue.updated carrying parent %s", last, newParent.Key)
	}
	childEvents := func(key string) map[string]string {
		t.Helper()
		var found map[string]string
		if err := database.Pool.QueryRow(t.Context(), `
			select coalesce(jsonb_object_agg(type, payload::text), '{}') from events
			where issue_key = $1 and type in ('child.added', 'child.removed')
		`, key).Scan(&found); err != nil {
			t.Fatalf("read the stored child events of %s: %v", key, err)
		}
		return found
	}
	namesChild := fmt.Sprintf(`{"child_key": %q}`, child.Key)
	if events := childEvents(oldParent.Key); events["child.removed"] != namesChild {
		t.Fatalf("old parent events = %#v, want child.removed holding %s", events, namesChild)
	}
	if events := childEvents(newParent.Key); events["child.added"] != namesChild {
		t.Fatalf("new parent events = %#v, want child.added holding %s", events, namesChild)
	}

	cleared := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]any{
		"parent": nil,
	}, "alice")
	if cleared.Code != http.StatusOK {
		t.Fatalf("clear parent: status=%d body=%s", cleared.Code, cleared.Body.String())
	}
	if parent := apitest.DecodeBody[core.IssuePatchAnswer](t, cleared).Parent; parent != nil {
		t.Fatalf("cleared issue parent = %q, want null", *parent)
	}
	if events := childEvents(newParent.Key); events["child.removed"] != namesChild {
		t.Fatalf("new parent events after clear = %#v, want child.removed holding %s", events, namesChild)
	}
}

func TestIssuePatchParentValidation(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	for _, project := range []string{"CORE", "SIDE"} {
		if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{
			"key": project, "name": project,
		}, "alice"); response.Code != http.StatusCreated {
			t.Fatalf("create project %s: status=%d body=%s", project, response.Code, response.Body.String())
		}
	}
	create := func(project, title string, fields map[string]any) model.Issue {
		t.Helper()
		body := map[string]any{"project": project, "title": title, "force": true}
		for name, value := range fields {
			body[name] = value
		}
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", body, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create %q: status=%d body=%s", title, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[model.Issue](t, response)
	}
	patchParent := func(key string, parent any) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{
			"parent": parent,
		}, "alice")
	}
	issueA := create("CORE", "A", nil)
	issueB := create("CORE", "B", map[string]any{"parent": issueA.Key})
	issueC := create("CORE", "C", map[string]any{"parent": issueB.Key})
	foreign := create("SIDE", "Elsewhere", nil)

	expectRefusal := func(name string, response *httptest.ResponseRecorder, status int, fragment string) {
		t.Helper()
		body := response.Body.String()
		if response.Code != status || !strings.Contains(body, `"code":"PARENT_INPUT"`) || !strings.Contains(body, fragment) {
			t.Fatalf("%s: status=%d body=%s, want %d PARENT_INPUT containing %q", name, response.Code, body, status, fragment)
		}
	}
	expectRefusal("self parent", patchParent(issueA.Key, issueA.Key), http.StatusBadRequest, "own parent")
	expectRefusal("unknown parent", patchParent(issueA.Key, "CORE-999"), http.StatusBadRequest, "CORE-999 not found")
	if moved := patchParent(issueA.Key, foreign.Key); moved.Code != http.StatusOK {
		t.Fatalf("foreign project: status=%d body=%s, want 200", moved.Code, moved.Body.String())
	}
	expectRefusal("blank parent", patchParent(issueA.Key, "  "), http.StatusBadRequest, "blank")
	expectRefusal("cycle", patchParent(issueA.Key, issueC.Key), http.StatusConflict, "would create a cycle")

	closed := create("CORE", "Closed", nil)
	if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+closed.Key, map[string]string{
		"status": "done",
	}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("close issue: status=%d body=%s", response.Code, response.Body.String())
	}
	refused := patchParent(closed.Key, issueA.Key)
	if refused.Code != http.StatusConflict || !strings.Contains(refused.Body.String(), `"code":"ISSUE_CLOSED"`) {
		t.Fatalf("reparent closed issue: status=%d body=%s, want 409 ISSUE_CLOSED", refused.Code, refused.Body.String())
	}
}

func TestIssueCreateParentValidation(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	for _, project := range []string{"CORE", "SIDE"} {
		if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{
			"key": project, "name": project,
		}, "alice"); response.Code != http.StatusCreated {
			t.Fatalf("create project %s: status=%d body=%s", project, response.Code, response.Body.String())
		}
	}
	foreignResponse := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "SIDE", "title": "Elsewhere",
	}, "alice")
	if foreignResponse.Code != http.StatusCreated {
		t.Fatalf("create foreign issue: status=%d body=%s", foreignResponse.Code, foreignResponse.Body.String())
	}
	foreign := apitest.DecodeBody[model.Issue](t, foreignResponse)
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "CORE", "title": "Child", "parent": "CORE-999", "force": true,
	}, "alice")
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"PARENT_INPUT"`) {
		t.Fatalf("unknown parent: status=%d body=%s, want 400 PARENT_INPUT", response.Code, response.Body.String())
	}
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "CORE", "title": "Child", "parent": foreign.Key, "force": true,
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("foreign parent: status=%d body=%s, want 201", created.Code, created.Body.String())
	}
	if parent := apitest.DecodeBody[model.Issue](t, created).Parent; parent == nil || *parent != foreign.Key {
		t.Fatalf("foreign parent: the created issue's parent = %v, want %s", parent, foreign.Key)
	}
}

func TestIssueChildrenSubtreeRollup(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{
		"key": "CORE", "name": "Core",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	create := func(title string, fields map[string]any) model.Issue {
		t.Helper()
		body := map[string]any{"project": "CORE", "title": title, "force": true}
		for name, value := range fields {
			body[name] = value
		}
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", body, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create %q: status=%d body=%s", title, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[model.Issue](t, response)
	}
	root := create("Root", nil)
	branch := create("Branch", map[string]any{"parent": root.Key})
	grandchild := create("Grandchild", map[string]any{"parent": branch.Key})
	leaf := create("Leaf", map[string]any{"parent": root.Key})

	pullRequest := "https://github.com/owner/repo/pull/12"
	if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+branch.Key, map[string]any{
		"external_links": []map[string]string{{"url": pullRequest, "kind": "github_pr"}},
	}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("link branch: status=%d body=%s", response.Code, response.Body.String())
	}
	closedResponse := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+grandchild.Key, map[string]string{
		"status": "done",
	}, "alice")
	if closedResponse.Code != http.StatusOK {
		t.Fatalf("close grandchild: status=%d body=%s", closedResponse.Code, closedResponse.Body.String())
	}
	closedGrandchild := apitest.DecodeBody[model.Issue](t, closedResponse)

	detail := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+root.Key, nil, "alice")
	if detail.Code != http.StatusOK {
		t.Fatalf("read root: status=%d body=%s", detail.Code, detail.Body.String())
	}
	children := apitest.DecodeBody[struct {
		Children []model.IssueChild `json:"children"`
	}](t, detail).Children
	if len(children) != 2 {
		t.Fatalf("root children = %#v, want branch and leaf", children)
	}
	rows := map[string]model.IssueChild{}
	for _, child := range children {
		rows[child.Key] = child
	}
	branchRow := rows[branch.Key]
	if branchRow.SubtreeDone != 1 || branchRow.SubtreeTotal != 2 {
		t.Fatalf("branch rollup = %d/%d, want 1/2", branchRow.SubtreeDone, branchRow.SubtreeTotal)
	}
	if !branchRow.ActiveAt.Equal(closedGrandchild.UpdatedAt) {
		t.Fatalf("branch active_at = %s, want the done grandchild's %s", branchRow.ActiveAt, closedGrandchild.UpdatedAt)
	}
	if len(branchRow.ExternalLinks) != 1 || branchRow.ExternalLinks[0].URL != pullRequest {
		t.Fatalf("branch external links = %#v, want %s", branchRow.ExternalLinks, pullRequest)
	}
	leafRow := rows[leaf.Key]
	if leafRow.SubtreeDone != 0 || leafRow.SubtreeTotal != 1 {
		t.Fatalf("leaf rollup = %d/%d, want 0/1", leafRow.SubtreeDone, leafRow.SubtreeTotal)
	}
	if !leafRow.ActiveAt.Equal(leaf.UpdatedAt) {
		t.Fatalf("leaf active_at = %s, want its own %s", leafRow.ActiveAt, leaf.UpdatedAt)
	}
	if len(leafRow.ExternalLinks) != 0 {
		t.Fatalf("leaf external links = %#v, want none", leafRow.ExternalLinks)
	}
}

func TestAParentCreatedAfterAPatchReadItIsRefusedAndLeftUnlinked(t *testing.T) {
	t.Parallel()
	reads := &apitest.StatementHook{Request: "the reparent", SQL: "as named(key, position)"}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Tracer: reads})
	key := testserver.CreateTestIssue(t, handler, "LATE", "Child")
	unborn := apitest.NextIssueKey(t, database, "LATE")
	var created string
	reads.After = func() {
		if created != "" {
			return
		}
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{"project": "LATE", "title": "Late parent"}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create LATE's next issue once the PATCH of %s has read that it is absent: status=%d body=%s", key, response.Code, response.Body.String())
		}
		created = apitest.DecodeBody[model.Issue](t, response).Key
	}
	response := apitest.DispatchRequest(t, reads.On(handler), http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"parent": unborn}, "alice")
	if created != unborn {
		t.Fatalf("the issue created once the PATCH of %s had read its parent is %q, want %s", key, created, unborn)
	}
	apitest.RequireRefused(t, response, http.StatusBadRequest, "PARENT_INPUT")
	var parent *string
	if err := database.Pool.QueryRow(t.Context(), `select parent_key from issues where key = $1`, key).Scan(&parent); err != nil {
		t.Fatalf("read %s's parent: %v", key, err)
	}
	if parent != nil {
		t.Fatalf("%s's parent is %s after its PATCH was refused, want none", key, *parent)
	}
}
