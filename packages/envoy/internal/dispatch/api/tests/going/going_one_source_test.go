//go:build testhooks

package going_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/goingtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apigoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

func mustExecOneSource(t *testing.T, q interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, statement string, args ...any) {
	t.Helper()
	if _, err := q.Exec(t.Context(), statement, args...); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

// TestTwoPartsOfOneAnswer has two writers of one answer at once. Only the run's node, which each
// writer locks, keeps their parts apart.
func TestTwoPartsOfOneAnswer(t *testing.T) {
	t.Parallel()
	rig := newGoingRig(t)
	ending, stopped := going.End(1, 0), going.Fault(going.AnswerStopped)
	write := func(ctx context.Context, pool interface {
		Begin(context.Context) (pgx.Tx, error)
		QueryRow(context.Context, string, ...any) pgx.Row
	}, run string, event going.Event) error {
		if event.Terminal() {
			_, err := apigoing.EndGoingRunForTest(ctx, pool, run, event)
			return err
		}
		_, err := apigoing.AppendGoingEventForTest(ctx, pool, run, event)
		return err
	}
	for _, both := range []struct {
		name          string
		first, second going.Event
		want          []string
	}{
		{"two parts", going.Text("one"), going.Text("two"), []string{`1 text {"text":"one"}`, `2 text {"text":"two"}`}},
		{"the last part beside a cancellation", ending, stopped, []string{`1 end {"items":0,"words":1}`}},
		{"a cancellation beside the last part", stopped, ending, []string{`1 error {"code":"` + going.AnswerStopped + `"}`}},
	} {
		t.Run(both.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			run := rig.Record(t, "who writes "+both.name+"?")
			first, err := rig.Database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer first.Rollback(ctx)
			if err := write(ctx, first, run.ID, both.first); err != nil {
				t.Fatalf("write the first part: %v", err)
			}

			second, err := rig.Database.Pool.Acquire(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer second.Release()
			done := make(chan error, 1)
			go func() { done <- write(ctx, second, run.ID, both.second) }()
			early, ended := storetest.WaitForQueuedBehind(t, first, second.Conn().PgConn().PID(), done)
			if ended {
				t.Fatalf("the second part did not wait for the first: %v", early)
			}
			if err := first.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the second writer", done); err != nil {
				t.Fatalf("write the second part: %v", err)
			}
			if got := rig.Frames(t, run.ID); !reflect.DeepEqual(got, both.want) {
				t.Errorf("the answer has the parts %q, want %q", got, both.want)
			}
		})
	}
}

func TestTheNodeNamesWhoAsked(t *testing.T) {
	t.Parallel()
	handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	rig := testserver.GoingRig{Server: testserver.DirectServer(deps), Database: database}
	fixture := testserver.SeedProjectAccess(t, true)
	owner := "alice"
	longest := model.Actor{Kind: "session", ID: strings.Repeat("s", graphstore.MaxAddressBytes+1), Owner: &owner}
	for _, asked := range []struct {
		name    string
		rig     testserver.GoingRig
		author  model.Actor
		project string
	}{
		{"a person in a project", rig, apitest.GoingAsker, "TEST"},
		{"a person in no project", rig, apitest.GoingAsker, ""},
		{"a person who names a project they may not see", testserver.GoingRig{Server: fixture.Served, Database: fixture.Database},
			model.Actor{Kind: "user", ID: "bob"}, "VAULT"},
		{"a session whose id no address can hold", rig, longest, ""},
		{"nobody", rig, model.Actor{}, ""},
	} {
		t.Run(asked.name, func(t *testing.T) {
			run, err := api.ServerRecordGoingRequestForTest(asked.rig.Server, t.Context(), asked.author, asked.project, "Who asks this?")
			if err != nil {
				t.Fatalf("ask: %v", err)
			}
			var author, made []byte
			var project, placed string
			if err := asked.rig.Database.Pool.QueryRow(t.Context(), `
				select r.author, node.made_by, r.project, coalesce(node.project_key, '')
				from going_requests r join graph_nodes node on node.kind = 'interaction' and node.id = r.id::text
				where r.id = $1::uuid`, run.ID).Scan(&author, &made, &project, &placed); err != nil {
				t.Fatalf("read who asked: %v", err)
			}
			var stored model.Actor
			if err := json.Unmarshal(author, &stored); err != nil {
				t.Fatal(err)
			}
			if string(author) != string(made) || !reflect.DeepEqual(stored, run.Author) || project != placed {
				t.Errorf("the row has the author %s and the project %q, want the node's %s and %q, and the author the server got", author, project, made, placed)
			}
			if _, err := apigoing.EndGoingRunForTest(t.Context(), asked.rig.Database.Pool, run.ID, going.End(0, 0)); err != nil {
				t.Fatalf("answer: %v", err)
			}
			if frames := asked.rig.Frames(t, run.ID); len(frames) != 1 {
				t.Errorf("the answer has the parts %q, want its ending", frames)
			}
		})
	}
	t.Run("a queued run", func(t *testing.T) {
		run := apitest.StartCommandBarRun(t, handler, " Alice@Example.com ")
		var login, made string
		var at, madeAt time.Time
		if err := database.Pool.QueryRow(t.Context(), `
			select r.author_login, node.made_by ->> 'id', r.created_at, node.made_at
			from going_runs r join graph_nodes node on node.kind = 'interaction' and node.id = r.id::text
			where r.id = $1::uuid`, run).Scan(&login, &made, &at, &madeAt); err != nil {
			t.Fatalf("read who asked the queued run: %v", err)
		}
		if login != "alice@example.com" || login != made || !at.Equal(madeAt) {
			t.Errorf("the row has the login %q and the time %s, want alice@example.com, the node's %q and %s", login, at, made, madeAt)
		}
	})
}

// TestAnAnswerStoresEachItemItNames holds the rule that lets a reader of a saved answer ask
// going_request_sources alone what the answer names.
func TestAnAnswerStoresEachItemItNames(t *testing.T) {
	t.Parallel()
	answerer, _ := newGoingModelAnswerer(t, goingtest.Reply{Final: &goingtest.Final{
		Answer: "The pelicans arrive in spring: [the migration](1), and its spec says so too: [the spec](2).",
	}})
	rig := newGoingRoutesRig(t, answerer)
	testserver.SeedGoingProject(t, rig.Handler, "GOI")
	run := apitest.DecodeBody[apitest.AskedRun](t, apitest.WantStatus(t, "ask",
		rig.Ask(t, "alice", map[string]any{"words": "what is the pelican migration?", "project": "GOI"}), http.StatusCreated))
	parts := rig.AwaitTerminal(t, run.ID)
	var named, unknown int
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		select count(*), count(*) filter (where not exists (
			select from going_request_sources source
			where source.request_id = $1::uuid and source.kind = part.data ->> 'kind' and source.item_id = part.data ->> 'id'))
		from going_request_parts part where part.request_id = $1::uuid::text and part.name = $2`, run.ID, contracts.GoingEventItem).
		Scan(&named, &unknown); err != nil {
		t.Fatal(err)
	}
	if named == 0 || unknown != 0 {
		t.Errorf("the answer names %d items, %d of them not stored as its sources, want some and none; its parts are %q", named, unknown, parts)
	}
}

func TestAHiddenProjectHidesASavedAnswer(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	key := rig.Issue(t, apitest.PrivateTestProject, "The vault plan", map[string]any{"spec": "# Spec\n\nThe vault opens in spring."})
	var document string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select id::text from artifacts where issue_key = $1`, key).Scan(&document); err != nil {
		t.Fatalf("find the issue's document: %v", err)
	}
	const marker = "The vault opens in spring."
	saved := func(login string) string {
		t.Helper()
		run, err := api.ServerRecordGoingRequestForTest(rig.Served, t.Context(), model.Actor{Kind: "user", ID: login}, "", "When does the vault open?")
		if err != nil {
			t.Fatal(err)
		}
		hit := going.Hit{Kind: "document", ID: document, Title: "The vault plan", Href: "/issues/" + key}
		if err := api.ServerRecordGoingSourcesForTest(rig.Served, t.Context(), run.ID, []going.Hit{hit}, nil, nil); err != nil {
			t.Fatal(err)
		}
		for _, event := range []going.Event{going.Text(marker), going.Item(hit), going.End(5, 1)} {
			if _, err := apigoing.AppendGoingEventForTest(t.Context(), rig.Database.Pool, run.ID, event); err != nil {
				t.Fatal(err)
			}
		}
		return run.ID
	}
	read := func(run, login string) string {
		t.Helper()
		return apitest.WantStatus(t, "read the saved answer", apitest.DispatchRequest(t, rig.Handler, http.MethodGet,
			"/api/v2/going-requests/"+run+"/stream", nil, login), http.StatusOK).Body.String()
	}
	outsiders, owners := saved("bob"), saved(apitest.BrokerTestPerson)
	for run, login := range map[string]string{outsiders: "bob", owners: apitest.BrokerTestPerson} {
		if body := read(run, login); !strings.Contains(body, marker) || !strings.Contains(body, document) {
			t.Fatalf("%s reads %q before the project is private, want the answer and the document it names", login, body)
		}
	}
	rig.MakePrivate(t)
	if body := read(outsiders, "bob"); body != withdrawnGoingStream(3) {
		t.Errorf("a person without access reads %q, want the withdrawal alone", body)
	}
	if body := read(owners, apitest.BrokerTestPerson); !strings.Contains(body, marker) {
		t.Errorf("a person with access reads %q, want the answer", body)
	}
}

// TestAShortAnswerReadsNoOldColumn puts wrong values into each column that a short answer and its
// parts have on the tables of the release before, and expects the same answers of the API and the
// same work of the background pass. Its control is the pass: a read of the old times finds neither run.
func TestAShortAnswerReadsNoOldColumn(t *testing.T) {
	t.Parallel()
	rig := newGoingRoutesRig(t, nil)
	pool := rig.Database.Pool
	issue := apitest.CreateInteractionIssue(t, rig.Handler, "OLD", "Where the answer reads", "The issue a live answer writes to.")
	record := func(words string, parts ...going.Event) string {
		t.Helper()
		run, err := api.ServerRecordGoingRequestForTest(rig.Server, t.Context(), apitest.GoingAsker, "OLD", words)
		if err != nil {
			t.Fatal(err)
		}
		for _, part := range parts {
			if _, err := apigoing.AppendGoingEventForTest(t.Context(), pool, run.ID, part); err != nil {
				t.Fatal(err)
			}
		}
		return run.ID
	}
	ended := record("Which answer is kept?", going.Text("This one."), going.End(2, 0))
	pastTheHour := record("Which answer goes?", going.End(0, 0))
	overdue := record("Which answer never came?", going.Text("Half an "))
	live := record("Which answer still comes?", going.Text("Wait. "))
	reads := func() map[string]string {
		t.Helper()
		answers := map[string]string{}
		for name, request := range map[string]*struct{ path, login, last string }{
			"the stream":                    {"/api/v2/going-requests/" + ended + "/stream", "alice", ""},
			"the stream after its part 1":   {"/api/v2/going-requests/" + ended + "/stream", "alice", "1"},
			"the stream for another person": {"/api/v2/going-requests/" + ended + "/stream", "bob", ""},
			"the node, version 1":           {"/api/v1/references?" + url.Values{"from": {"dispatch://interaction/" + ended}}.Encode(), "alice", ""},
			"the node, version 2":           {"/api/v2/references?" + url.Values{"from": {"dispatch://interaction/" + ended}}.Encode(), "alice", ""},
			"the edges of the person":       {"/api/v2/references?" + url.Values{"to": {"dispatch://person/alice"}}.Encode(), "alice", ""},
		} {
			sent := apitest.NewDispatchRequest(t, http.MethodGet, request.path, nil, request.login)
			if request.last != "" {
				sent.Header.Set("Last-Event-ID", request.last)
			}
			response := httptest.NewRecorder()
			rig.Handler.ServeHTTP(response, sent)
			answers[name] = http.StatusText(response.Code) + " " + response.Body.String()
		}
		return answers
	}
	before := reads()
	if stream := before["the stream"]; !strings.Contains(stream, "This one.") {
		t.Fatalf("the saved answer reads %q before the change", stream)
	}

	for _, statement := range []string{
		`alter table going_requests disable trigger user`,
		`alter table going_events disable trigger user`,
		`alter table graph_nodes disable trigger interaction_guard_update`,
		`update graph_nodes set made_at = now() - interval '61 minutes' where kind = 'interaction' and id = '` + pastTheHour + `'`,
		`update graph_nodes set attributes = jsonb_set(attributes, '{ends_at}', to_jsonb(now() - interval '1 minute')) where kind = 'interaction' and id = '` + overdue + `'`,
		`update going_requests set author = '{"kind":"user","id":"mallory"}', project = 'WRONG', words = 'wrong', card_person = 'mallory',
			created_at = now() + interval '1 day', ends_at = case when id = '` + live + `' then now() - interval '1 day' else now() + interval '1 day' end`,
		`insert into going_events (request_id, sequence, name, data, created_at) select id, 101, 'end', '{"wrong":true}', 'epoch' from going_requests`,
	} {
		mustExecOneSource(t, pool, statement)
	}
	for name, answer := range reads() {
		if answer != before[name] {
			t.Errorf("%s answers\n%s\nwith wrong values in the old columns, want\n%s", name, answer, before[name])
		}
	}
	apitest.WantStatus(t, "write for the live answer", apitest.RequestForRun(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
		map[string]any{"body": "Written for a live answer."}, "alice", live), http.StatusCreated)

	if err := apigoing.SweepGoingRequestsForTest(t.Context(), pool, nil); err != nil {
		t.Fatalf("run the background pass: %v", err)
	}
	var kept bool
	if err := pool.QueryRow(t.Context(), `select exists (select from going_requests where id = $1::uuid)`, pastTheHour).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	if kept {
		t.Error("the background pass keeps the answer whose node is older than an hour")
	}
	stored := testserver.GoingRig{Server: rig.Server, Database: rig.Database}
	for run, want := range map[string][]string{
		overdue: {`1 text {"text":"Half an "}`, `2 error {"code":"` + contracts.GoingErrorAnswerDidNotArrive + `"}`},
		live:    {`1 text {"text":"Wait. "}`},
	} {
		if got := stored.Frames(t, run); !reflect.DeepEqual(got, want) {
			t.Errorf("after the background pass the answer has the parts %q, want %q", got, want)
		}
	}
	apitest.WantStatus(t, "cancel the live answer", apitest.DispatchRequest(t, rig.Handler, http.MethodPut,
		"/api/v2/going-requests/"+live+"/cancellation", map[string]string{"reason": "stopped"}, "alice"), http.StatusOK)
	if got, want := stored.Frames(t, live), []string{`1 text {"text":"Wait. "}`, `2 error {"code":"` + going.AnswerStopped + `"}`}; !reflect.DeepEqual(got, want) {
		t.Errorf("the cancelled answer has the parts %q, want %q", got, want)
	}
}

// TestAShortAnswerIsReadByItsKey asks for one answer among older and newer ones of another person, agent runs and answers
// that are gone. The planner's statistics know none of them, and graph_nodes_interaction_live has kept the pages of many
// answers that were removed. A statement that looks for one answer among many then reads each of them.
func TestAShortAnswerIsReadByItsKey(t *testing.T) {
	t.Parallel()
	sent := &storetest.StatementArgsRecorder{}
	handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Answerer: &fakeAnswerer{frames: []going.Event{going.Text("This one."), going.End(2, 0)}}, Tracer: sent, Clock: clocktest.Held()})
	rig := testserver.GoingRoutesRig{Handler: handler, Server: testserver.DirectServer(deps), Database: database}
	pool := database.Pool
	issue := apitest.CreateInteractionIssue(t, handler, "KEY", "One", "")
	nodes := func(kind, state, attributes, from string, count int) {
		t.Helper()
		if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
			mustExecOneSource(t, tx, `set local session_replication_role = replica`)
			mustExecOneSource(t, tx, `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, attributes)
				select $1, gen_random_uuid()::text, $1, 'author', $2, now() + $4::text::interval, '{"kind":"user","id":"bob"}', 0, $3::jsonb from generate_series(1, $5)`,
				kind, state, attributes, from, count)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	const answer, before, after = `{"source":"going_requests","words":"why","ends_at":"2126-12-01T10:01:00Z"}`, "-1 minute", "1 minute"
	nodes(graphstore.KindComment, graphstore.StateLive, `{}`, before, 5000)
	nodes(graphstore.KindInteraction, graphstore.StateLive, answer, before, 5000)
	if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		mustExecOneSource(t, tx, `set local session_replication_role = replica`)
		mustExecOneSource(t, tx, `delete from graph_nodes where kind = $1 and id not in (select id from graph_nodes where kind = $1 limit 5)`, graphstore.KindInteraction)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := testdb.ExecSetupMaintenance(t.Context(), pool, `vacuum (analyze) graph_nodes`); err != nil {
		t.Fatal(err)
	}
	nodes(graphstore.KindInteraction, graphstore.StateLive, answer, before, 200)
	nodes(graphstore.KindInteraction, graphstore.StateLive, `{"source":"going_runs"}`, before, 500)
	nodes(graphstore.KindInteraction, graphstore.StateGone, answer, before, 500)

	asked := rig.Ask(t, "alice", map[string]any{"words": "Which answer is it?"})
	apitest.WantStatus(t, "ask", asked, http.StatusCreated)
	run := apitest.DecodeBody[apitest.AskedRun](t, asked).ID
	rig.AwaitTerminal(t, run)
	if stream := rig.Stream(t, run, "alice", ""); !strings.Contains(stream.Body.String(), "This one.") {
		t.Fatalf("the stream answers %d %s", stream.Code, stream.Body)
	}
	apitest.WantStatus(t, "write for the answer", apitest.RequestForRun(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
		map[string]any{"body": "Written for the answer."}, "alice", run), http.StatusCreated)
	nodes(graphstore.KindInteraction, graphstore.StateLive, answer, after, 3)
	if err := apiMoveGoing.SweepGoingRequestsForTest(t.Context(), pool, nil); err != nil {
		t.Fatal(err)
	}

	most := map[string]float64{
		"the list of the overdue answers":       5 + 200 + 1 + 3,
		"the list of the answers past the hour": 0,
		"the check for a newer answer":          1 + 3,
	}
	for name, statements := range map[string][]storetest.RecordedStatement{
		"the list of the overdue answers":           sent.Matching("order by r.ends_at, r.id"),
		"the list of the answers past the hour":     sent.Matching("order by r.created_at, r.id"),
		"the read of the answer":                    sent.Matching("created_at, ends_at", "reading.viewer"),
		"the state of its stream":                   {{SQL: apigoing.GoingRunStateOfForTest, Args: []any{run, nil}}},
		"the check for a newer answer":              sent.Matching("newer.created_at >="),
		"the read of the answer that a write names": sent.Matching("select author, now() < ends_at"),
	} {
		if len(statements) == 0 {
			t.Errorf("%s was not sent", name)
			continue
		}
		plan := explaintest.AnalyzedPlanUnder(t, t.Context(), pool, statements[0].SQL, nil, statements[0].Args...)
		limit, listed := most[name]
		if !listed {
			limit = 1
		}
		for _, scan := range explaintest.ScanReads(t, plan) {
			if scan.Relation == "graph_nodes" && scan.RowsRead > limit {
				t.Errorf("%s: %s, want %.0f", name, scan, limit)
			}
		}
	}
}

// TestAShortAnswerWritesNoCopy holds the rule that the graph alone has the facts of a short answer:
// its row has what the row's own table asks for, and no part has a row.
func TestAShortAnswerWritesNoCopy(t *testing.T) {
	t.Parallel()
	w := newGoingWorld(t, testserver.TestServerOptions{Answerer: pausingAnswerer{goOn: make(chan struct{})}})
	for _, asked := range []struct {
		asker goingCaller
		holds []string
	}{
		{w.member, []string{"author", "cancelled_at", "id", "project"}},
		{w.hidden, []string{"asked_by", "author", "cancelled_at", "id", "project"}},
	} {
		t.Run(asked.asker.name, func(t *testing.T) {
			taken := asked.asker.send(t, w.rig.Handler, http.MethodPost, goingQuestions,
				map[string]any{"words": "What is due?", "project": apitest.PrivateTestProject})
			apitest.RequireTaken(t, "ask", taken, http.StatusCreated)
			run := apitest.DecodeBody[apitest.AskedRun](t, taken).ID
			parts := func() int {
				return w.count(t, `select count(*) from going_request_parts where request_id = $1`, run)
			}
			testwait.Until(t, "the answer's first part", func() (int, bool) { stored := parts(); return stored, stored == 1 })
			apitest.RequireTaken(t, "cancel", asked.asker.send(t, w.rig.Handler, http.MethodPut, questionPath(run)+"/cancellation",
				map[string]string{"reason": "stopped"}), http.StatusOK)
			if stored := parts(); stored != 2 {
				t.Fatalf("the cancelled answer has %d parts, want its words and its ending", stored)
			}

			var holds []string
			if err := w.rig.Database.Pool.QueryRow(t.Context(), `
				select array(select field.key from jsonb_each(to_jsonb(r)) field
					where field.value <> 'null' and field.key !~ '^(target|copied|writer)_|^(project_key|owner|parties|recipient_project)$'
					order by field.key)
				from going_requests r where r.id = $1::uuid`, run).Scan(&holds); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(holds, asked.holds) {
				t.Errorf("the row of the answer holds %q, want %q", holds, asked.holds)
			}
			if rows := w.count(t, `select count(*) from going_events where request_id = $1::uuid`, run); rows != 0 {
				t.Errorf("%d parts of the answer have a row, want none", rows)
			}
		})
	}
}
