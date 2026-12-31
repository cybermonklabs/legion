//go:build testhooks

package routes_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	wireevents "github.com/sjawhar/envoy/dispatchwire/events"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	apiMoveAccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func TestEventLogPagesEveryEventAcrossOwnersInIDOrder(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "CORE", "Logged issue", "A spec")
	response := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which path?",
		"actor":    apitest.SessionActor(),
	})
	if response.Code != http.StatusCreated {
		t.Fatalf("create ask: status=%d body=%s", response.Code, response.Body.String())
	}
	ask := apitest.DecodeBody[model.Ask](t, response)
	document := testserver.CreateProjectDocument(t, handler, "CORE", "Design notes", "# Design notes\n")

	owners := func(rows []apitest.EventLogRow) (sawProject, sawIssue, sawDocument bool) {
		for _, row := range rows {
			switch {
			case row.Type == "project.created" && row.IssueKey == nil && row.ArtifactID == nil && row.Project == "CORE":
				sawProject = true
			case row.IssueKey != nil && *row.IssueKey == issue.Key:
				sawIssue = true
			case row.Type == "artifact.created" && row.IssueKey == nil && row.ArtifactID != nil && *row.ArtifactID == document.ID:
				sawDocument = true
			}
		}
		return sawProject, sawIssue, sawDocument
	}
	rows, logged := apitest.ReadEventLogBehindHorizon(t, handler, database, "the event log, with the project's, the issue's and the document's events", func(rows []apitest.EventLogRow) bool {
		sawProject, sawIssue, sawDocument := owners(rows)
		return sawProject && sawIssue && sawDocument
	})
	for index, row := range rows {
		if index > 0 && row.ID <= rows[index-1].ID {
			t.Fatalf("event %d has id %d after id %d; want ascending ids", index, row.ID, rows[index-1].ID)
		}
		var fields struct {
			QuestionDocument    json.RawMessage `json:"question_document"`
			AskQuestionDocument json.RawMessage `json:"ask_question_document"`
		}
		if err := json.Unmarshal(logged[row.ID], &fields); err != nil {
			t.Fatalf("decode logged event %d: %v", row.ID, err)
		}
		if len(fields.QuestionDocument) != 0 || len(fields.AskQuestionDocument) != 0 {
			t.Fatalf("global event %d carries reader-specific fields: %s", row.ID, logged[row.ID])
		}
	}

	askDocument, err := json.Marshal(issue.PrimaryArtifactID)
	if err != nil {
		t.Fatalf("encode the spec's id: %v", err)
	}
	sawAsk := false
	for _, owner := range []string{"/api/v1/issues/" + issue.Key + "/events", "/api/v1/artifacts/" + document.ID + "/events"} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, owner, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", owner, response.Code, response.Body.String())
		}
		listed := apitest.DecodeBody[[]json.RawMessage](t, response)
		if len(listed) == 0 {
			t.Fatalf("GET %s listed no events", owner)
		}
		for _, event := range listed {
			var row struct {
				apitest.EventLogRow
				Payload struct {
					ID json.RawMessage `json:"id"`
				} `json:"payload"`
			}
			if err := json.Unmarshal(event, &row); err != nil {
				t.Fatalf("decode %s event %s: %v", owner, event, err)
			}
			got, ok := logged[row.ID]
			if !ok {
				t.Fatalf("event %d is %s on %s and not in the event log", row.ID, event, owner)
			}
			readerOnly := ""
			if row.Type == "ask.opened" && string(row.Payload.ID) == `"`+ask.ID+`"` {
				readerOnly, sawAsk = `,"question_document":`+string(askDocument), true
			}
			if want := strings.TrimSuffix(string(got), "}") + readerOnly + "}"; string(event) != want {
				t.Fatalf("event %d is %s on %s, want %s: the event log's %s with the members its reader alone is answered", row.ID, event, owner, want, got)
			}
		}
	}
	if !sawAsk {
		t.Fatalf("GET /api/v1/issues/%s/events listed no ask.opened event of ask %s", issue.Key, ask.ID)
	}
}

func TestEventLogPagesByAfterWithoutGapOrRepeat(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "CORE", "Paged issue", "A spec")
	for index := range 3 {
		if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
			"body": fmt.Sprintf("comment %d", index),
		}, "alice"); response.Code != http.StatusCreated {
			t.Fatalf("create comment: status=%d body=%s", response.Code, response.Body.String())
		}
	}
	testserver.CreateProjectDocument(t, handler, "CORE", "Paged notes", "# Paged notes\n")

	whole, _ := apitest.ReadEventLogBehindHorizon(t, handler, database, "the event log, at least 5 events to page", func(rows []apitest.EventLogRow) bool {
		return len(rows) >= 5
	})
	var paged []apitest.EventLogRow
	after := int64(0)
	for {
		page, _ := apitest.ReadEventLogPage(t, handler, fmt.Sprintf("?after=%d&limit=2", after))
		paged = append(paged, page...)
		if len(page) < 2 {
			break
		}
		after = page[len(page)-1].ID
	}
	if len(paged) != len(whole) {
		t.Fatalf("paged %d events, one page holds %d", len(paged), len(whole))
	}
	for index := range whole {
		if paged[index].ID != whole[index].ID {
			t.Fatalf("paged event %d has id %d; one page has %d there", index, paged[index].ID, whole[index].ID)
		}
	}

	from := whole[1].ID
	rest, _ := apitest.ReadEventLogPage(t, handler, fmt.Sprintf("?after=%d", from))
	if len(rest) != len(whole)-2 || rest[0].ID != whole[2].ID {
		t.Fatalf("after=%d answered %+v; want the events after it, starting at id %d", from, rest, whole[2].ID)
	}
}

func TestEventLogAnswersAnEventThatCommitsLateOnceAndInOrder(t *testing.T) {
	t.Parallel()
	for _, base := range []string{"/api/v1/events/log", "/api/v2/events"} {
		t.Run(base, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(time.Now())
			handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: fake})
			first := testserver.CreatePlainIssue(t, handler, "TEST")
			second := testserver.CreatePlainIssue(t, handler, "OTHER")
			low, high, commitLow := apitest.AppendOutOfOrder(t, database, deps.Events, first, second)

			apitest.RequireLateEventOnceInOrder(t, fake, handler, low, high, commitLow, func(after int64) string {
				return fmt.Sprintf("%s?after=%d&limit=1", base, after)
			}, func(response *httptest.ResponseRecorder) []int64 {
				var rows []apitest.EventLogRow
				if base == "/api/v2/events" {
					rows = apitest.DecodeBody[core.LogPageForTest[apitest.EventLogRow]](t, response).Items
				} else {
					rows = apitest.DecodeBody[[]apitest.EventLogRow](t, response)
				}
				var ids []int64
				for _, row := range rows {
					ids = append(ids, row.ID)
				}
				return ids
			})
		})
	}
}

func TestEventLogRefusesAnInvalidQuery(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	for _, query := range []string{"?after=-1", "?after=x", "?limit=0", "?limit=1001", "?limit=x"} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/events/log"+query, nil, "alice")
		if response.Code != http.StatusBadRequest {
			t.Fatalf("GET /api/v1/events/log%s: status=%d body=%s; want 400", query, response.Code, response.Body.String())
		}
		if code := apitest.DecodeBody[map[string]any](t, response)["code"]; code != "INVALID_QUERY" {
			t.Fatalf("GET /api/v1/events/log%s: code=%v; want INVALID_QUERY", query, code)
		}
	}
}

func TestEventLogRefusesAnUnauthenticatedCallerAsTheLiveSocketDoes(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	socket := apitest.DispatchRequest(t, handler, http.MethodGet, "/ws/live", nil, "")
	log := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/events/log", nil, "")
	if socket.Code != http.StatusUnauthorized || log.Code != socket.Code || log.Body.String() != socket.Body.String() {
		t.Fatalf("anonymous event log: %d %s; the live socket answers %d %s", log.Code, log.Body.String(), socket.Code, socket.Body.String())
	}
	if response := apitest.SessionRequest(t, handler, http.MethodGet, "/api/v1/events/log", nil); response.Code != http.StatusOK {
		t.Fatalf("bearer event log: status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestGitHubReviewReadbackIsHeldToItsIssue(t *testing.T) {
	t.Parallel()
	rig, readers := newEventLogRig(t, testserver.TestServerOptions{})
	issue := rig.Issue(t, apitest.PrivateTestProject, "Pull request with a private review", nil)
	const text = "Private review body of the verified pull request."
	head := strings.Repeat("a", 40)
	webhookHead := strings.Repeat("c", 40)
	at := time.Now().UTC().Truncate(time.Second)
	fact := wireevents.GitHubReviewSubmitted{Repo: "acme/widgets", Number: 7, RepositoryID: 800, PullID: 900,
		Branch: "legion/" + issue, ReviewID: 701, Author: "octocat", State: "COMMENTED", Body: text,
		ReviewedCommit: head, WebhookHead: webhookHead, WebhookHeadAt: &at, CurrentHead: head, SubmittedAt: at, DeliveryID: "review-701"}
	ctx := t.Context()
	tx, err := rig.Database.Pool.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return store.LockOwner(ctx, tx, store.IssueOwner(issue))
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	actor := model.Actor{Kind: "system", ID: wireevents.GitHubReviewIntakeActor}
	metadata := fact
	metadata.Body = ""
	stored, err := rig.Deps.Events.Append(ctx, tx, model.GitHubReviewSubmitted.New(model.Event{IssueKey: &issue}, actor, metadata))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `insert into github_review_intake (repository_id, pull_id, review_id, repo, number, review, event_id)
		values (800, 900, 701, 'acme/widgets', 7, $1, $2)`, fact, stored.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key,
			attribution_source, attribution_complete, pull_repository_id, pull_request_id, event_at,
			verified_head_repository, verified_repository_head_sha, verified_repository_event_at)
		values ($1, 7, $2, $3, 'main', 'open', $4, 'branch', true, 800, 900, $5, $1, $2, $5)`,
		fact.Repo, head, fact.Branch, issue, at.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("/api/v1/issues/%s/events?ids=%d", issue, stored.ID)
	for _, reader := range readers[1:] {
		response := rig.Serve(reader.request(path))
		authorized := reader.name == "the private project's owner"
		if got := strings.Contains(response.Body.String(), text); got != authorized {
			t.Errorf("%s read review body = %t, want %t (HTTP %d)", reader.name, got, authorized, response.Code)
		}
		if authorized && (response.Code != http.StatusOK || !strings.Contains(response.Body.String(), wireevents.GitHubReviewSubmittedEvent)) {
			t.Fatalf("the issue owner did not read stored review event %d: HTTP %d %s", stored.ID, response.Code, response.Body)
		}
		if authorized && !strings.Contains(response.Body.String(), `"current_head":"`+webhookHead+`"`) {
			t.Errorf("a newer webhook head %s lost to the old head cache: %s", webhookHead, response.Body)
		}
	}
	wrongIssue := rig.Issue(t, apitest.PrivateTestProject, "Another issue in the same project", nil)
	response := rig.Serve(readers[1].request(fmt.Sprintf("/api/v1/issues/%s/events?ids=%d", wrongIssue, stored.ID)))
	if response.Code != http.StatusOK || strings.Contains(response.Body.String(), text) {
		t.Fatalf("the wrong issue returned review %d: HTTP %d %s", stored.ID, response.Code, response.Body)
	}
	for _, path := range []string{"/api/v1/issues/" + issue + "/events", "/api/v1/events/log"} {
		response := rig.Serve(readers[1].request(path))
		if response.Code != http.StatusOK || strings.Contains(response.Body.String(), text) {
			t.Fatalf("timeline %s exposed the review body: HTTP %d %s", path, response.Code, response.Body)
		}
	}
	t.Run("current head advances without a new issue event", func(t *testing.T) {
		moved := strings.Repeat("b", 40)
		if _, err := rig.Database.Pool.Exec(ctx, `
			update pull_request_heads set head_sha = $2, event_at = $3, verified_repository_head_sha = $2,
				verified_repository_event_at = $3 where repo = $1 and number = 7`,
			fact.Repo, moved, at.Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		response := rig.Serve(readers[1].request(path))
		var page []struct {
			Payload wireevents.GitHubReviewSubmitted
		}
		if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil || len(page) != 1 ||
			page[0].Payload.CurrentHead != moved || page[0].Payload.ReviewedCommit != head {
			t.Fatalf("exact review readback after head advanced returned HTTP %d %s, want current head %s and reviewed commit %s",
				response.Code, response.Body, moved, head)
		}
	})
}

type eventLogReader struct {
	name    string
	request func(target string) *http.Request
	ctx     context.Context
	who     model.Actor
}

func newEventLogRig(t *testing.T, serving testserver.TestServerOptions) (*testserver.PrivateProjectRig, []eventLogReader) {
	t.Helper()
	rig := testserver.NewPrivateProjectRig(t, serving)
	rig.MakePrivate(t)
	const outsider = "bob@example.com"
	apitest.SeedPeople(t, rig.Database, outsider)
	person := func(login string) func(string) *http.Request {
		return func(target string) *http.Request {
			return apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, target, nil, "", ""), login)
		}
	}
	readers := []eventLogReader{
		{name: "the server", ctx: core.WithHeldViewer(t.Context(), *model.ServerViewer)},
		{name: "the private project's owner", request: person(apitest.BrokerTestPerson)},
		{name: "a member outside the private project", request: person(outsider)},
		{name: "a token cut to one project", request: func(target string) *http.Request {
			return rig.Caller.Presenting(t, http.MethodGet, target, apitest.ScopedToken, nil)
		}},
	}
	for index := range readers {
		reader := &readers[index]
		if reader.request == nil {
			continue
		}
		request := testserver.WithAdmittedCaller(t, rig.Served, reader.request("/api/v1/events/log"))
		reader.who = rig.Served.RequestReader(request)
		reader.ctx = core.WithRequestViewer(request.Context(), reader.who)
		if _, err := rig.Served.RequestViewer(reader.ctx); err != nil {
			t.Fatalf("resolve what %s sees: %v", reader.name, err)
		}
	}
	return rig, readers
}

func TestEventLogReadsOnlyItsPage(t *testing.T) {
	t.Parallel()
	const newer, hiddenEach = 40_000, 40
	recorder := &storetest.StatementArgsRecorder{}
	rig, readers := newEventLogRig(t, testserver.TestServerOptions{Tracer: recorder})
	private := rig.Issue(t, apitest.PrivateTestProject, "A hidden issue", nil)
	apitest.SeedExec(t, rig.Database, "no work of the triggers for 2,000 issues", `alter table issues disable trigger user`)
	apitest.SeedExec(t, rig.Database, "2,000 issues", `
		insert into issues (key, project_key, number, title, created_by, rank)
		select $1 || '-' || n, $1, n, 'Issue ' || n, '{"kind":"user","id":"alice"}', 'U' || n from generate_series(1001, 3000) n
	`, apitest.BrokerTestProject)
	apitest.SeedExec(t, rig.Database, "no autovacuum of the events", `alter table events set (autovacuum_enabled = false)`)
	seed := func(from, through int) {
		t.Helper()
		apitest.SeedExec(t, rig.Database, fmt.Sprintf("events %d to %d", from, through), `
			insert into events (issue_key, seq, type, actor, payload, notify)
			select case when n % $5 = 1 then $2 else $1 || '-' || (1001 + n % 2000) end, 1000 + n,
				case when n % $5 = 1 then $6 else 'seeded' end, '{"kind":"user","id":"alice"}', '{}', false
			from generate_series($3::int, $4) n
		`, apitest.BrokerTestProject, private, from, through, hiddenEach, model.StepRecordedEventType)
	}
	seed(1, 4_000)
	apitest.SeedExec(t, rig.Database, "statistics", `analyze events, issues, artifacts`)
	after := apitest.EventHead(t, rig.Database)
	seed(4_001, 4_000+newer)
	head := apitest.EventHead(t, rig.Database)
	if head != after+newer {
		t.Fatalf("the log holds %d events after event %d, want %d", head-after, after, newer)
	}

	requireRead := func(what string, most, mostIssues float64, read func() error) {
		t.Helper()
		before := len(recorder.Matching(core.EventFromForTest))
		err := read()
		sent := recorder.Matching(core.EventFromForTest)[before:]
		if err != nil || len(sent) != 1 {
			t.Fatalf("%s sent %d reads of the log, want 1: %v", what, len(sent), err)
		}
		for _, mode := range explaintest.PlanCacheModes {
			plan := explaintest.ExplainBuffered(t, t.Context(), rig.Database.Pool, explaintest.Statement(sent[0]), mode, "json")
			rows := map[string]float64{}
			for _, scan := range explaintest.ScanReads(t, plan) {
				rows[scan.Relation] += scan.RowsRead
			}
			t.Logf("%s under %s reads %.0f rows of events, %.0f of issues and %.0f of artifacts",
				what, mode, rows["events"], rows["issues"], rows["artifacts"])
			if rows["events"] == 0 || rows["events"] > most {
				t.Errorf("%s under %s reads %.0f rows of events, want 1 to %.0f:\n%s", what, mode, rows["events"], most, explaintest.Outline(t, plan))
			}
			if rows["issues"] > mostIssues {
				t.Errorf("%s under %s reads %.0f rows of issues, want at most %.0f:\n%s", what, mode, rows["issues"], mostIssues, explaintest.Outline(t, plan))
			}
		}
	}
	for _, statistics := range []string{"aged", "fresh"} {
		if statistics == "fresh" {
			apitest.SeedExec(t, rig.Database, "fresh statistics", `analyze events, issues, artifacts`)
		}
		for _, page := range []struct {
			name             string
			after            int64
			most, mostIssues float64
		}{
			{"a whole page", after, 2*core.MaxEventReplay + 2*core.MaxEventReplay/hiddenEach, core.MaxEventReplay + 2*core.MaxEventReplay/hiddenEach},
			{"one event", head - 1, 5, 2},
		} {
			what := fmt.Sprintf("%s of %d newer events with %s statistics", page.name, newer, statistics)
			for _, reader := range readers {
				requireRead(reader.name+" at "+what, page.most, page.mostIssues, func() error {
					_, err := api.ServerReadEventsAfterIDForTest(rig.Served, reader.ctx, reader.who, page.after, head, core.MaxEventReplay)
					return err
				})
			}
			requireRead("the relay at "+what, page.most, page.mostIssues, func() error {
				_, err := core.ServerReadEventsAfterIDOnLogForTest(rig.Served.Server, t.Context(), model.Actor{}, page.after, eventMoment(t, rig.Database, page.after), head, core.MaxEventReplay)
				return err
			})
		}
	}
}

func eventMoment(t *testing.T, database *store.Store, id int64) time.Time {
	t.Helper()
	var at time.Time
	if err := database.Pool.QueryRow(t.Context(), `select created_at from events where id = $1`, id).Scan(&at); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("read when event %d was written: %v", id, err)
	}
	return at
}

func TestEventLogAnswersAsOneJoinedStatement(t *testing.T) {
	t.Parallel()
	rig, readers := newEventLogRig(t, testserver.TestServerOptions{})
	private := rig.Issue(t, apitest.PrivateTestProject, "A hidden issue", nil)
	public := rig.Issue(t, apitest.BrokerTestProject, "A seen issue", nil)
	testserver.CreateProjectDocument(t, rig.Handler, apitest.BrokerTestProject, "Seen notes", "# Seen notes\n")
	first := apitest.EventHead(t, rig.Database) + 1
	records := []struct{ owner, named string }{
		{private, ""}, {public, ""}, {"", private}, {"", public}, {"", ""}, {public, private}, {private, public},
	}
	for index, record := range records {
		apitest.SeedExec(t, rig.Database, "a record of each kind and an event after them", `
			insert into events (issue_key, seq, type, actor, payload, notify)
			select nullif($1, ''), 1000 + $3 * 3 + n, kind, '{"kind":"user","id":"alice"}', jsonb_strip_nulls(jsonb_build_object('issue', nullif($2, ''))), false
			from unnest($4::text[]) with ordinality as written(kind, n) order by n
		`, record.owner, record.named, index, []string{model.StepRecordedEventType, model.PlanRecordedEventType, "seeded"})
	}
	const directSession = "ses_event_log_other_person"
	apitest.SeedExec(t, rig.Database, "the direct conversation's session owner",
		`insert into session_owners (session_id, login) values ($1, 'bob@example.com')`, directSession)
	direct := apitest.SeedConversationMessage(t, rig.Database, model.Actor{Kind: "user", ID: "bob@example.com"},
		"A direct conversation with another person's session.", "session:"+directSession)
	apitest.SeedExec(t, rig.Database, "the direct conversation's event", `
		insert into events (seq, type, actor, payload, notify)
		select 1000, 'message.created', author, jsonb_build_object('id', id, 'target', target, 'body', body), false
		from messages where id = $1
	`, direct)
	testserver.CreateProjectDocument(t, rig.Handler, apitest.BrokerTestProject, "Later notes", "# Later notes\n")
	testserver.SettleServed(t, rig.Served)
	head := apitest.EventHead(t, rig.Database)
	cut := apitest.DatabaseCut(t, rig.Database)
	apitest.AwaitDatabasePast(t, rig.Database, cut.Time())
	rig.Issue(t, apitest.BrokerTestProject, "An issue after the cut", nil)
	testserver.SettleServed(t, rig.Served)

	encode := func(events []model.Event, err error) string {
		t.Helper()
		if err != nil {
			t.Fatalf("read the event log: %v", err)
		}
		encoded, err := json.Marshal(events)
		if err != nil {
			t.Fatalf("encode the event log: %v", err)
		}
		return string(encoded)
	}
	joined := func(ctx context.Context, who model.Actor, prefix, condition string, arguments ...any) string {
		t.Helper()
		return encode(rig.Served.ReadEventLog(ctx, who, prefix+core.EventLogSelect+`
			where e.id > $1 and e.id <= $2`+condition+`
			order by e.id asc limit $3
		`, arguments...))
	}
	joinedLog := func(ctx context.Context, who model.Actor, after, through int64, limit int) string {
		t.Helper()
		prefix, visible, arguments, err := apiMoveAccess.EventLogRecordVisibilityForTest(ctx, who, []any{after, through, limit})
		if err != nil {
			t.Fatalf("read what the reader may see: %v", err)
		}
		if prefix != core.NoRecordVisibility {
			joined := `(e.type not in ` + apiMoveAccess.WorkflowRecordTypesSQLForTest + ` or ` + access.ProjectClause(`(case when e.issue_key is null then
				(select project_key from issues where key = e.payload->>'issue')
				else i.project_key end)`, `(select arg from record_visibility)`) + `)`
			replaced := strings.Replace(visible, apiMoveAccess.WorkflowRecordVisibleSQLForTest, joined, 1)
			if replaced == visible {
				t.Fatal("the joined query did not replace workflow record visibility")
			}
			visible = replaced
		}
		return joined(ctx, who, prefix, visible, arguments...)
	}
	pages := func(check func(after, through int64, limit int)) {
		for _, after := range []int64{0, first - 1, first, first + 7, head - 1, head, head + 1} {
			for _, through := range []int64{first, first + 9, head} {
				for _, limit := range []int{1, 4, core.MaxEventReplay} {
					check(after, through, limit)
				}
			}
		}
	}

	seen := map[string]struct{ records, direct int }{
		"the server":                           {14, 1},
		"the private project's owner":          {12, 1},
		"a member outside the private project": {6, 1},
		"a token cut to one project":           {6, 0},
	}
	for _, reader := range readers {
		pages(func(after, through int64, limit int) {
			got := encode(api.ServerReadEventsAfterIDForTest(rig.Served, reader.ctx, reader.who, after, through, limit))
			if want := joinedLog(reader.ctx, reader.who, after, through, limit); got != want {
				t.Errorf("%s after %d through %d limit %d reads %s, want %s", reader.name, after, through, limit, got, want)
			}
		})
		answers := map[string]string{"now": encode(api.ServerReadEventsAfterIDForTest(rig.Served, reader.ctx, reader.who, 0, head, core.MaxEventReplay))}
		if reader.request != nil {
			target := testserver.WithAsOf(t, "/api/v1/events/log?after=0", cut)
			response := rig.Serve(reader.request(target))
			apitest.RequireTaken(t, reader.name+" reads the log at the cut", response, http.StatusOK)
			answers["at the cut"] = strings.TrimSpace(response.Body.String())
			withoutEligibility := strings.NewReplacer(`"eligible":true,`, "", `"unmet_blockers":[],`, "")
			if want := withoutEligibility.Replace(joinedLog(asof.WithCut(reader.ctx, cut), reader.who, 0, head, core.MaxEventReplay)); answers["at the cut"] != want {
				t.Errorf("%s at the cut is answered %s, want %s", reader.name, answers["at the cut"], want)
			}
		}
		for when, answer := range answers {
			held := strings.Count(answer, `"type":"`+model.StepRecordedEventType+`"`) + strings.Count(answer, `"type":"`+model.PlanRecordedEventType+`"`)
			if held != seen[reader.name].records {
				t.Errorf("%s %s reads %d of the %d records in the log, want %d", reader.name, when, held, 2*len(records), seen[reader.name].records)
			}
			if held := strings.Count(answer, `"type":"message.created"`); held != seen[reader.name].direct {
				t.Errorf("%s %s reads %d direct conversation events, want %d", reader.name, when, held, seen[reader.name].direct)
			}
		}
	}
	pages(func(after, through int64, limit int) {
		at := eventMoment(t, rig.Database, after)
		for _, afterAt := range []time.Time{at, at.Add(time.Second)} {
			got := encode(core.ServerReadEventsAfterIDOnLogForTest(rig.Served.Server, t.Context(), model.Actor{}, after, afterAt, through, limit))
			want := joined(t.Context(), model.Actor{}, core.NoRecordVisibility, `
				and ($1 = 0 or exists (select 1 from events c where c.id = $1 and c.created_at = $4))`, after, through, limit, afterAt)
			if got != want {
				t.Errorf("the relay after %d of %s through %d limit %d reads %s, want %s", after, afterAt, through, limit, got, want)
			}
		}
	})
}
