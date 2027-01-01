//go:build testhooks

package routes_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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
				_, _, _, err := core.ServerReadEventsAfterIDOnLogForTest(rig.Served.Server, t.Context(), model.Actor{}, page.after, head, core.MaxEventReplay)
				return err
			})
		}
	}
}

func TestEventLogAnswersEachReaderWhatItMaySeeOnEveryPage(t *testing.T) {
	t.Parallel()
	rig, readers := newEventLogRig(t, testserver.TestServerOptions{})
	private := rig.Issue(t, apitest.PrivateTestProject, "A hidden issue", nil)
	public := rig.Issue(t, apitest.BrokerTestProject, "A seen issue", nil)
	testserver.CreateProjectDocument(t, rig.Handler, apitest.BrokerTestProject, "Seen notes", "# Seen notes\n")
	first := apitest.EventHead(t, rig.Database) + 1
	records := []struct{ owner, named string }{
		{private, ""}, {public, ""}, {"", private}, {"", public}, {"", ""}, {public, private}, {private, public},
	}
	recordIDs := make([][]int64, len(records))
	for index, record := range records {
		rows, err := rig.Database.Pool.Query(t.Context(), `
			insert into events (issue_key, seq, type, actor, payload, notify)
			select nullif($1, ''), 1000 + $3 * 3 + n, kind, '{"kind":"user","id":"alice"}', jsonb_strip_nulls(jsonb_build_object('issue', nullif($2, ''))), false
			from unnest($4::text[]) with ordinality as written(kind, n) order by n
			returning id, type
		`, record.owner, record.named, index, []string{model.StepRecordedEventType, model.PlanRecordedEventType, "seeded"})
		if err != nil {
			t.Fatalf("seed the event log: %v", err)
		}
		for rows.Next() {
			var id int64
			var kind string
			if err := rows.Scan(&id, &kind); err != nil {
				rows.Close()
				t.Fatalf("read the seeded event: %v", err)
			}
			if kind != "seeded" {
				recordIDs[index] = append(recordIDs[index], id)
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			t.Fatalf("read the seeded events: %v", err)
		}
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
	rows, err := rig.Database.Pool.Query(t.Context(), `select id from events where id <= $1 order by id`, head)
	if err != nil {
		t.Fatalf("list the events of the log: %v", err)
	}
	logged, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatalf("list the events of the log: %v", err)
	}

	read := func(events []model.Event, err error) []model.Event {
		t.Helper()
		if err != nil {
			t.Fatalf("read the event log: %v", err)
		}
		return events
	}
	encode := func(events []model.Event) string {
		t.Helper()
		encoded, err := json.Marshal(events)
		if err != nil {
			t.Fatalf("encode the event log: %v", err)
		}
		return string(encoded)
	}
	pageOf := func(whole []model.Event, after, through int64, limit int) []model.Event {
		page := []model.Event{}
		for _, event := range whole {
			if event.ID > after && event.ID <= through && len(page) < limit {
				page = append(page, event)
			}
		}
		return page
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
	answered := func(what string, request *http.Request) []string {
		t.Helper()
		response := rig.Serve(request)
		apitest.RequireTaken(t, what, response, http.StatusOK)
		var events []string
		for _, event := range apitest.DecodeBody[[]json.RawMessage](t, response) {
			events = append(events, string(event))
		}
		return events
	}

	seen := map[string]struct {
		records []int
		direct  int
	}{
		"the server":                           {[]int{0, 1, 2, 3, 4, 5, 6}, 1},
		"the private project's owner":          {[]int{0, 1, 2, 3, 5, 6}, 1},
		"a member outside the private project": {[]int{1, 3, 5}, 1},
		"a token cut to one project":           {[]int{1, 3, 5}, 0},
	}
	for _, reader := range readers {
		want := seen[reader.name]
		var wantIDs []int64
		for _, index := range want.records {
			wantIDs = append(wantIDs, recordIDs[index]...)
		}
		slices.Sort(wantIDs)
		whole := read(api.ServerReadEventsAfterIDForTest(rig.Served, reader.ctx, reader.who, 0, head, core.MaxEventReplay))
		if hidden := 2*(len(records)-len(want.records)) + 1 - want.direct; len(whole) != len(logged)-hidden {
			t.Errorf("%s reads %d of the %d events in the log, want every event but the %d it may not see", reader.name, len(whole), len(logged), hidden)
		}
		pages(func(after, through int64, limit int) {
			got := encode(read(api.ServerReadEventsAfterIDForTest(rig.Served, reader.ctx, reader.who, after, through, limit)))
			if page := encode(pageOf(whole, after, through, limit)); got != page {
				t.Errorf("%s after %d through %d limit %d reads %s, want %s", reader.name, after, through, limit, got, page)
			}
		})
		answers := map[string]string{"now": encode(whole)}
		if reader.request != nil {
			var standing []string
			for _, event := range answered(reader.name+" reads the log", reader.request("/api/v1/events/log?after=0")) {
				var row apitest.EventLogRow
				if err := json.Unmarshal([]byte(event), &row); err != nil {
					t.Fatalf("decode event %s: %v", event, err)
				}
				if row.ID <= head {
					standing = append(standing, event)
				}
			}
			past := answered(reader.name+" reads the log at the cut", reader.request(testserver.WithAsOf(t, "/api/v1/events/log?after=0", cut)))
			answers["at the cut"] = "[" + strings.Join(past, ",") + "]"
			if then := "[" + strings.Join(standing, ",") + "]"; answers["at the cut"] != then {
				t.Errorf("%s at the cut is answered %s, want the events it reads now up to the cut, %s", reader.name, answers["at the cut"], then)
			}
		}
		for when, answer := range answers {
			var events []apitest.EventLogRow
			if err := json.Unmarshal([]byte(answer), &events); err != nil {
				t.Fatalf("decode %s %s: %v", reader.name, when, err)
			}
			var gotIDs []int64
			for _, event := range events {
				if event.Type == model.StepRecordedEventType || event.Type == model.PlanRecordedEventType {
					gotIDs = append(gotIDs, event.ID)
				}
			}
			if fmt.Sprint(gotIDs) != fmt.Sprint(wantIDs) {
				t.Errorf("%s %s reads workflow records %v, want seeded visible records %v", reader.name, when, gotIDs, wantIDs)
			}
			if held := strings.Count(answer, `"type":"message.created"`); held != want.direct {
				t.Errorf("%s %s reads %d direct conversation events, want %d", reader.name, when, held, want.direct)
			}
		}
	}

	relayed, _, _, err := core.ServerReadEventsAfterIDOnLogForTest(rig.Served.Server, t.Context(), model.Actor{}, 0, head, core.MaxEventReplay)
	if err != nil {
		t.Fatalf("read the relay's whole log: %v", err)
	}
	ids := make([]int64, len(relayed))
	for index, event := range relayed {
		ids[index] = event.ID
	}
	if fmt.Sprint(ids) != fmt.Sprint(logged) {
		t.Errorf("the relay reads the events %v, want every event in the log, %v", ids, logged)
	}
	pages(func(after, through int64, limit int) {
		page, _, _, err := core.ServerReadEventsAfterIDOnLogForTest(rig.Served.Server, t.Context(), model.Actor{}, after, through, limit)
		if got, want := encode(read(page, err)), encode(pageOf(relayed, after, through, limit)); got != want {
			t.Errorf("the relay after %d through %d limit %d reads %s, want %s", after, through, limit, got, want)
		}
	})
}

func TestTheRelayReadsAheadTheStoredEventsInOneStatement(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "CORE", "An issue with an ask", "A spec")
	for _, ask := range []map[string]any{
		{"question": "Which path?", "actor": apitest.SessionActor()},
		{"question": "Which spec?", "anchor": map[string]string{"artifact": "spec", "quote": "A spec"}, "actor": apitest.SessionActor()},
	} {
		if response := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", ask); response.Code != http.StatusCreated {
			t.Fatalf("create ask: status=%d body=%s", response.Code, response.Body.String())
		}
	}
	comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "Before the edit."}, "alice")
	if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/comments/"+comment.ID, map[string]any{"body": "After the edit."}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("edit comment: status=%d body=%s", response.Code, response.Body.String())
	}
	testserver.CreateProjectDocument(t, handler, "CORE", "Design notes", "# Design notes\n")
	apitest.SeedExec(t, database, "an event with no owner", `
		insert into events (seq, type, actor, payload, notify)
		values (0, 'seeded', '{"kind":"user","id":"alice"}', '{}', false)
	`)
	testserver.SettleServed(t, served)
	head := apitest.EventHead(t, database)
	page, relayed, log, err := core.ServerReadEventsAfterIDOnLogForTest(served.Server, t.Context(), model.Actor{}, 0, head, core.MaxEventReplay)
	if err != nil {
		t.Fatalf("read the relay's page: %v", err)
	}
	encode := func(value any) string {
		t.Helper()
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatalf("encode what a read answered: %v", err)
		}
		return string(encoded)
	}
	fields := func(payload any) map[string]any {
		t.Helper()
		decoded := map[string]any{}
		if err := json.Unmarshal([]byte(encode(payload)), &decoded); err != nil {
			t.Fatalf("decode an event's payload: %v", err)
		}
		return decoded
	}
	types, filled := map[string]bool{}, map[string]bool{}
	for index, event := range page {
		types[event.Type] = true
		var stored []byte
		if err := database.Pool.QueryRow(t.Context(), `select payload from events where id = $1`, event.ID).Scan(&stored); err != nil {
			t.Fatalf("read the stored payload of event %d: %v", event.ID, err)
		}
		page[index].Payload = json.RawMessage(stored)
		written := fields(page[index].Payload)
		for field, value := range fields(event.Payload) {
			if value != nil && written[field] == nil {
				filled[event.Type+" "+field] = true
			}
		}
		if _, anchored := written["anchor"].(map[string]any); anchored && event.Type == "ask.opened" {
			types["an anchored ask"] = true
		}
	}
	for _, kind := range []string{"an anchored ask", "artifact.created", "seeded"} {
		if !types[kind] {
			t.Fatalf("the log holds %d events of types %v, want %s among them", len(page), types, kind)
		}
	}
	if got, want := encode(relayed), encode(page); got != want {
		t.Errorf("beside its page the relay reads %s as stored, want %s", got, want)
	}
	for _, field := range []string{"ask.opened referenced_by_count", "comment.created edited_at"} {
		if !filled[field] {
			t.Fatalf("the ordered page fills in %v, want %s among them: only a page that reads other rows shows that the read ahead reads none", filled, field)
		}
	}

	recorder := &storetest.StatementRecorder{}
	reader := &core.Server{Deps: core.Deps{Store: &store.Store{Pool: storetest.Traced(t, database.Pool, recorder, nil)}}}
	if _, err := reader.Deps.Store.Pool.Exec(t.Context(), `select 1`); err != nil {
		t.Fatalf("connect the traced pool: %v", err)
	}
	for _, row := range []struct {
		name  string
		after int64
		ids   []int64
		limit int
		want  []model.Event
	}{
		{"the whole log", 0, []int64{0}, core.MaxEventReplay, page},
		{"one new event and two ids that committed, of three", page[3].ID, []int64{0, page[0].ID, page[2].ID}, 1, []model.Event{page[0], page[2], page[4]}},
		{"an id with no room for a new event", page[3].ID, []int64{page[1].ID}, 0, []model.Event{page[1]}},
		{"an id that no event has", head, []int64{head + 1}, core.MaxEventReplay, []model.Event{}},
	} {
		before := len(recorder.Statements())
		ahead, aheadLog, err := core.ServerReadEventsAheadForTest(reader, t.Context(), t.Context(), row.after, row.ids, row.limit)
		if err != nil {
			t.Errorf("read %s ahead: %v", row.name, err)
			continue
		}
		if sent := recorder.Statements()[before:]; len(sent) != 1 {
			t.Errorf("the read of %s sent PostgreSQL %d statements, want 1: %q", row.name, len(sent), sent)
		}
		if got, want := encode(ahead), encode(row.want); got != want {
			t.Errorf("%s reads ahead as %s, want the stored %s", row.name, got, want)
		}
		if log == "" || aheadLog != log {
			t.Errorf("%s reads ahead with the log's identity %q, want the ordered page's %q", row.name, aheadLog, log)
		}
	}
}
