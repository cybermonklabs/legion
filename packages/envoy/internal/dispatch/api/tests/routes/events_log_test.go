//go:build testhooks

package routes_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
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
	apitest.SeedExec(t, rig.Database, "every session's projects are recorded", `insert into session_projects_filled default values`)
	direct := apitest.SeedConversationMessage(t, rig.Database, model.Actor{Kind: "user", ID: "bob@example.com"},
		"A direct conversation with another person's session.", "session:"+directSession)
	apitest.SeedMessageParties(t, rig.Database, direct, "person:bob@example.com", "session:"+directSession)
	apitest.SeedExec(t, rig.Database, "the direct conversation's session is of the seen project",
		`insert into session_projects (session_id, project_key) values ($1, $2)`, directSession, apitest.BrokerTestProject)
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
		prefix, visible, arguments, err := api.EventLogRecordVisibilityForTest(ctx, who, []any{after, through, limit})
		if err != nil {
			t.Fatalf("read what the reader may see: %v", err)
		}
		if prefix != core.NoRecordVisibility {
			joined := `(e.type not in ` + api.WorkflowRecordTypesSQLForTest + ` or ` + access.ProjectClause(`(case when e.issue_key is null then
				(select project_key from issues where key = e.payload->>'issue')
				else i.project_key end)`, `(select arg from record_visibility)`) + `)`
			replaced := strings.Replace(visible, api.WorkflowRecordVisibleSQLForTest, joined, 1)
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

// TestEventLogPassesHiddenRunsAsTheRuleAlone pages a log that holds runs of hidden events longer than a read's first window, events
// of each place where an event's project can stand, and events that have no project. At each end of each run a page holds what the
// rule alone leaves of the whole log, in either direction, with the index events_log_project and without it.
func TestEventLogPassesHiddenRunsAsTheRuleAlone(t *testing.T) {
	t.Parallel()
	const long = 600
	recorder := &storetest.StatementArgsRecorder{}
	rig, readers := newEventLogRig(t, testserver.TestServerOptions{Tracer: recorder})
	private := rig.Issue(t, apitest.PrivateTestProject, "A hidden issue", nil)
	public := rig.Issue(t, apitest.BrokerTestProject, "A seen issue", nil)
	document := func(project string) string {
		t.Helper()
		created := rig.AsPerson(t, http.MethodPost, "/api/v1/projects/"+project+"/artifacts", map[string]string{"name": "Notes", "content": "# Notes\n"})
		apitest.RequireTaken(t, "create a document of "+project, created, http.StatusCreated)
		return apitest.DecodeBody[struct {
			Artifact model.Artifact `json:"artifact"`
		}](t, created).Artifact.ID
	}
	type written struct{ issue, document, project, kind, payload string }
	naming := func(field, issue string) string { return fmt.Sprintf(`{%q: %q}`, field, issue) }
	hiddenIssue, seenIssue := written{issue: private}, written{issue: public}
	hiddenDocument, seenDocument := written{document: document(apitest.PrivateTestProject)}, written{document: document(apitest.BrokerTestProject)}
	hiddenProject, seenProject := written{project: apitest.PrivateTestProject}, written{project: apitest.BrokerTestProject}
	everyone := written{kind: model.PriorityUpdatedEventType}
	each := []written{
		hiddenIssue, seenIssue, hiddenDocument, seenDocument, hiddenProject, seenProject, everyone, {},
		{kind: model.StepRecordedEventType, payload: naming("issue", private)},
		{kind: model.StepRecordedEventType, payload: naming("issue", public)},
		{kind: model.PlanRecordedEventType, payload: naming("issue", public)},
		{issue: private, kind: contracts.DispatchChildAdded, payload: naming(contracts.DispatchChildKeyField, public)},
		{issue: public, kind: contracts.DispatchChildAdded, payload: naming(contracts.DispatchChildKeyField, private)},
		{issue: public, kind: contracts.DispatchChildAdded, payload: naming(contracts.DispatchChildKeyField, public)},
		{kind: model.UserAgentStateUpdatedEventType, payload: naming("session_id", "ses_of_no_project")},
		{kind: model.RoleUndeliveredEventType},
	}
	testserver.SettleServed(t, rig.Served)
	edges := []int64{0, apitest.EventHead(t, rig.Database)}
	write := func(events int, cycle ...written) {
		t.Helper()
		var issues, documents, projects, kinds, payloads []string
		for index := range events {
			event := cycle[index%len(cycle)]
			issues, documents, projects = append(issues, event.issue), append(documents, event.document), append(projects, event.project)
			kinds, payloads = append(kinds, cmp.Or(event.kind, "seeded")), append(payloads, cmp.Or(event.payload, "{}"))
		}
		apitest.SeedExec(t, rig.Database, fmt.Sprintf("%d events", events), `
			insert into events (issue_key, artifact_id, project_key, seq, type, actor, payload, notify)
			select nullif(issue, ''), nullif(document, '')::uuid, nullif(project, ''), 1000 + $1 + n, kind, '{"kind":"user","id":"alice"}', payload::jsonb, false
			from unnest($2::text[], $3::text[], $4::text[], $5::text[], $6::text[]) with ordinality as written (issue, document, project, kind, payload, n)
			order by n
		`, edges[len(edges)-1], issues, documents, projects, kinds, payloads)
		edges = append(edges, apitest.EventHead(t, rig.Database))
	}
	write(10, seenIssue)
	write(long, hiddenIssue)
	write(len(each), each...)
	write(long, hiddenIssue, hiddenDocument, hiddenProject)
	write(1, everyone)
	write(long, hiddenIssue)
	write(long/2, each...)
	write(long, hiddenDocument)
	write(1, seenDocument)
	write(long, hiddenIssue)
	head := edges[len(edges)-1]

	ids := func(events []model.Event) []int64 {
		listed := make([]int64, 0, len(events))
		for _, event := range events {
			listed = append(listed, event.ID)
		}
		return listed
	}
	requirePage := func(what string, got, want []int64) {
		t.Helper()
		if !slices.Equal(got, want) {
			t.Errorf("%s reads events %v, want %v", what, got, want)
		}
	}
	ruled := map[string][]int64{}
	for _, reader := range readers {
		prefix, visible, arguments, err := api.EventLogRecordVisibilityForTest(reader.ctx, reader.who, []any{int64(0), head})
		if err != nil {
			t.Fatalf("read what %s may see: %v", reader.name, err)
		}
		events, err := rig.Served.ReadEventLog(reader.ctx, reader.who, prefix+core.EventLogSelect+` where e.id > $1 and e.id <= $2`+visible+` order by e.id`, arguments...)
		if err != nil {
			t.Fatalf("read the whole log as %s: %v", reader.name, err)
		}
		ruled[reader.name] = ids(events)
	}
	if all, left := len(ruled["the server"]), len(ruled["a member outside the private project"]); left == 0 || left > all/4 {
		t.Fatalf("a member outside the private project sees %d of %d events, want some and at most a quarter", left, all)
	}
	between := func(events []int64, after, before int64, limit int, descending bool) []int64 {
		page := slices.DeleteFunc(slices.Clone(events), func(id int64) bool { return id <= after || id >= before })
		if descending {
			slices.Reverse(page)
		}
		return page[:min(limit, len(page))]
	}
	for _, index := range []string{"with the index", "without the index"} {
		if index == "without the index" {
			apitest.SeedExec(t, rig.Database, "no index of the log's projects", `drop index events_log_project`)
		}
		for _, reader := range readers {
			events := ruled[reader.name]
			for _, edge := range edges {
				for _, limit := range []int{1, 200} {
					page, err := api.ServerReadEventsAfterIDForTest(rig.Served, reader.ctx, reader.who, edge, head, limit)
					if err != nil {
						t.Fatalf("read the log as %s: %v", reader.name, err)
					}
					requirePage(fmt.Sprintf("%s %s after %d limit %d", reader.name, index, edge, limit), ids(page), between(events, edge, head+1, limit, false))
				}
				if reader.request == nil {
					continue
				}
				for _, read := range []struct {
					query         string
					after, before int64
					limit         int
					descending    bool
				}{
					{fmt.Sprintf("before=%d&limit=20", edge+1), 0, edge + 1, 20, true},
					{fmt.Sprintf("before=%d&limit=20&offset=5", edge+1), 0, edge + 1, 20, true},
					{fmt.Sprintf("after=%d&before=%d&limit=20", edge, head+1), edge, head + 1, 20, false},
					{fmt.Sprintf("after=%d&before=%d&limit=200&sort=-id", edge, head+1), edge, head + 1, 200, true},
				} {
					response := rig.Serve(reader.request("/api/v2/events?" + read.query))
					apitest.RequireTaken(t, reader.name+" reads the log with "+read.query, response, http.StatusOK)
					var listed []int64
					for _, row := range apitest.DecodeBody[core.LogPageForTest[apitest.EventLogRow]](t, response).Items {
						listed = append(listed, row.ID)
					}
					want := between(events, read.after, read.before, len(events), read.descending)
					if strings.Contains(read.query, "offset=5") {
						want = want[min(5, len(want)):]
					}
					requirePage(fmt.Sprintf("%s %s with %s", reader.name, index, read.query), listed, want[:min(read.limit, len(want))])
				}
			}
		}
	}
	if len(recorder.Matching("events_log_project")) == 0 {
		t.Error("no read went past its first window")
	}
}

// TestEventLogReadsNoRunOfHiddenEvents holds a page that begins at a run of hidden events to a number of rows that does not grow with
// the run: in either direction, under a plan of either kind, and with statistics from before the run and from after it.
func TestEventLogReadsNoRunOfHiddenEvents(t *testing.T) {
	t.Parallel()
	const run, seen, limit, most = 40_000, 2_000, 200, 2_000
	recorder := &storetest.StatementArgsRecorder{}
	rig, readers := newEventLogRig(t, testserver.TestServerOptions{Tracer: recorder})
	private := rig.Issue(t, apitest.PrivateTestProject, "A hidden issue", nil)
	public := rig.Issue(t, apitest.BrokerTestProject, "A seen issue", nil)
	testserver.SettleServed(t, rig.Served)
	apitest.SeedExec(t, rig.Database, "no autovacuum of the events", `alter table events set (autovacuum_enabled = false)`)
	write := func(events int, issue string) int64 {
		t.Helper()
		apitest.SeedExec(t, rig.Database, fmt.Sprintf("%d events of %s", events, issue), `
			insert into events (issue_key, seq, type, actor, payload, notify)
			select $1::text, 1000 + $2 + n, 'seeded', '{"kind":"user","id":"alice"}', '{}', false from generate_series(1, $3::int) n
		`, issue, apitest.EventHead(t, rig.Database), events)
		return apitest.EventHead(t, rig.Database)
	}
	first := write(seen, public)
	apitest.SeedExec(t, rig.Database, "statistics", `analyze events, issues, artifacts`)
	last := write(run, private)
	head := write(seen, public)
	for _, statistics := range []string{"aged", "fresh"} {
		if statistics == "fresh" {
			apitest.SeedExec(t, rig.Database, "fresh statistics", `analyze events, issues, artifacts`)
		}
		for _, reader := range readers {
			if reader.name != "a member outside the private project" && reader.name != "a token cut to one project" {
				continue
			}
			for direction, read := range map[string]func() int{
				"up": func() int {
					events, err := api.ServerReadEventsAfterIDForTest(rig.Served, reader.ctx, reader.who, first, head, limit)
					if err != nil {
						t.Fatalf("read the log as %s: %v", reader.name, err)
					}
					return len(events)
				},
				"down": func() int {
					response := rig.Serve(reader.request(fmt.Sprintf("/api/v2/events?before=%d&limit=%d", last+1, limit)))
					apitest.RequireTaken(t, reader.name+" reads the log down from the run", response, http.StatusOK)
					return len(apitest.DecodeBody[core.LogPageForTest[apitest.EventLogRow]](t, response).Items)
				},
			} {
				what := fmt.Sprintf("%s reading %s over a run of %d hidden events with %s statistics", reader.name, direction, run, statistics)
				before := len(recorder.Matching(core.EventFromForTest))
				if held := read(); held != limit {
					t.Fatalf("%s reads %d events, want %d", what, held, limit)
				}
				for _, mode := range explaintest.PlanCacheModes {
					rows, plans := 0.0, ""
					for _, statement := range recorder.Matching(core.EventFromForTest)[before:] {
						plan := explaintest.ExplainBuffered(t, t.Context(), rig.Database.Pool, explaintest.Statement(statement), mode, "json")
						for _, scan := range explaintest.ScanReads(t, plan) {
							if scan.Relation == "events" {
								rows += scan.RowsRead
							}
						}
						plans += explaintest.Outline(t, plan)
					}
					t.Logf("%s under %s reads %.0f rows of events", what, mode, rows)
					if rows < limit || rows > most {
						t.Errorf("%s under %s reads %.0f rows of events, want %d to %d:\n%s", what, mode, rows, limit, most, plans)
					}
				}
			}
		}
	}
}
