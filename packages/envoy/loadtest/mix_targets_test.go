package main

import (
	"context"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type targetCopy struct {
	handler  http.Handler
	server   *httptest.Server
	database *store.Store
	url      string
}

func writeTargetCopy(t *testing.T) targetCopy {
	t.Helper()
	database := storetest.Open(t)
	ctx := context.Background()
	c := targetCopy{handler: newEditTestServer(t, database, 0), database: database}
	c.server = httptest.NewServer(c.handler)
	t.Cleanup(c.server.Close)
	c.url = isolatedTestDatabaseURL(t, ctx, database)
	writer := map[string]any{"kind": "session", "id": "ses-writer"}
	editTestOK(t, c.handler, http.MethodPost, "/api/v1/projects", "alice", map[string]any{"key": "ED", "name": "Edits"})
	for _, title := range []string{"Drain the queue", "Size the pool", "Name the lane"} {
		editTestOK(t, c.handler, http.MethodPost, "/api/v1/issues", "alice", map[string]any{"project": "ED", "title": title, "spec": "# Spec\n\nThe service reads the queue.\n"})
	}
	editTestOK(t, c.handler, http.MethodPost, "/api/v1/issues/ED-3/claim", "alice", map[string]any{})
	editTestOK(t, c.handler, http.MethodPost, "/api/v1/issues/ED-1/comments", "alice", map[string]any{"body": "A person's comment."})
	editTestOK(t, c.handler, http.MethodPost, "/api/v1/issues/ED-1/comments", "", map[string]any{"body": "A session's comment.", "actor": writer})
	options := []map[string]string{{"label": "Yes", "description": "Go on"}, {"label": "No", "description": "Stop"}}
	editTestOK(t, c.handler, http.MethodPost, "/api/v1/issues/ED-1/asks", "", map[string]any{"question": "Which queue drains first?", "urgency": "low", "options": options, "actor": writer})
	editTestOK(t, c.handler, http.MethodPost, "/api/v1/issues/ED-1/asks", "", map[string]any{"question": "Which lane runs last?", "urgency": "low", "options": options, "actor": writer})
	editTestOK(t, c.handler, http.MethodPost, "/api/v1/issues/ED-2/asks", "", map[string]any{"question": "Which pool is larger?", "urgency": "low", "options": options, "actor": writer})
	var answered string
	if err := database.Pool.QueryRow(ctx, `select id::text from asks where issue_key = 'ED-2'`).Scan(&answered); err != nil {
		t.Fatal(err)
	}
	editTestOK(t, c.handler, http.MethodPost, "/api/v1/asks/"+answered+"/answer", "alice", map[string]any{"expected_edited_at": nil, "selected": []string{"Yes"}})
	editTestOK(t, c.handler, http.MethodPost, "/api/v1/issues/ED-1/artifacts", "", map[string]any{"name": "plan.md", "content": "# Plan\n\nOne task.\n", "actor": writer})
	var spec string
	if err := database.Pool.QueryRow(ctx, `select id::text from artifacts where issue_key = 'ED-1' and is_primary`).Scan(&spec); err != nil {
		t.Fatal(err)
	}
	editTestOK(t, c.handler, http.MethodPost, "/api/v1/artifacts/"+spec+"/edits", "alice", map[string]any{"ops": []map[string]any{{"op": "replace", "find": "reads", "with": "drains"}}})
	for i, session := range []string{"ses-recorder", "ses-recorder-2", "ses-retracted"} {
		var id string
		if err := database.Pool.QueryRow(ctx, `insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256,
			role, commit_sha, verdict, session, actor) values ('ED-1', 'ED-1', $1, 'check-1', 1, 'sha', 'tester', repeat($2, 40), 'pass', $3, jsonb_build_object('kind', 'session', 'id', $3::text))
			returning id::text`, spec, string(rune('a'+i)), session).Scan(&id); err != nil {
			t.Fatalf("write a result: %v", err)
		}
		if session == "ses-retracted" {
			if _, err := database.Pool.Exec(ctx, `insert into check_result_retractions (result_id, reason, session, actor) values ($1, 'wrong', $2, jsonb_build_object('kind', 'session', 'id', $2::text))`, id, session); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := database.Pool.Exec(ctx, `insert into user_threads (login, thread_id, kind, project_key, issue_key, read_through, replied_at)
		select 'alice', c.id, 'comment', 'ED', 'ED-1', now() - interval '1 hour', now() - interval '30 minutes' from comments c
		where c.author->>'id' = 'alice' on conflict (login, thread_id) do update set dismissed_at = null`); err != nil {
		t.Fatal(err)
	}
	return c
}

func (c targetCopy) drawn(t *testing.T, method, route, caller string, statuses map[string]float64) (*mixRun, mixRequest) {
	t.Helper()
	mr, d := c.drawer(t, method, route, caller, statuses)
	return mr, d.draw(rand.New(rand.NewPCG(3, 9)))
}

func (c targetCopy) drawer(t *testing.T, method, route, caller string, statuses map[string]float64) (*mixRun, *mixDrawer) {
	t.Helper()
	return c.drawerOf(t, caller, statuses, method+" "+route)
}

func (c targetCopy) drawerOf(t *testing.T, caller string, statuses map[string]float64, mounts ...string) (*mixRun, *mixDrawer) {
	t.Helper()
	ctx := context.Background()
	doc := mixDocument{Schema: mixSchema}
	for _, mount := range mounts {
		method, route, _ := strings.Cut(mount, " ")
		doc.Routes = append(doc.Routes, mixRoute{Method: method, Route: route, Family: classifyRoute(method, route).Family, Kind: kindWrite, RequestsPerDay: 1000,
			Basis: mixBasisExact, Statuses: statuses, CallerKinds: map[string]float64{caller: 1000}, AnswerBytes: mixBytes{P50: 100, P95: 200}})
	}
	rec := copyRecord{Multiple: 1, ProjectSpans: []copyProjectSpan{{Project: "ED", Issues: 3}},
		Census: copyCensus{Sizes: copySizes{Copy: copySizeDistributions{IssueBytes: copyDistribution{P50: 100, Max: 1000}}}}}
	o := mixReplayOptions{rate: 1, sessions: 1, hour: mixHourDay, rngSeed: 7}
	s, err := planMixSetup(o, doc, "", rec, "", dryMixPools(16))
	if err != nil {
		t.Fatal(err)
	}
	pools, err := loadMixPools(ctx, c.url, s)
	if err != nil {
		t.Fatal(err)
	}
	if s, err = planMixSetup(o, doc, "", rec, "", pools); err != nil {
		t.Fatal(err)
	}
	if len(s.entries) != len(mounts) {
		t.Fatalf("the mix of %v plans %d entries (left out: %+v), want %d", mounts, len(s.entries), s.leftOut, len(mounts))
	}
	s.edits = newMixEditWalks(c.url)
	t.Cleanup(s.edits.close)
	return newMixRun(s, newLogger("test", io.Discard)), newMixDrawer(s, []string{traceSession}, 7159, func() int64 { return 1 })
}

func (c targetCopy) send(t *testing.T, mr *mixRun, req mixRequest) int {
	t.Helper()
	recs := newCollector[reqRec](1)
	mr.send(context.Background(), newAPI(c.server.URL, mixAgentToken, 1), req, true, recs)
	sent := recs.snapshot()
	if len(sent) != 1 {
		t.Fatalf("the replay recorded %d answers, want 1", len(sent))
	}
	return sent[0].status
}

func (c targetCopy) value(t *testing.T, query string, args ...any) string {
	t.Helper()
	var v string
	if err := c.database.Pool.QueryRow(context.Background(), query, args...).Scan(&v); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return v
}

func pathID(route, path string) string {
	parts := strings.Split(strings.SplitN(path, "?", 2)[0], "/")
	for i, segment := range strings.Split(route, "/") {
		if strings.HasPrefix(segment, "{") && i < len(parts) {
			return parts[i]
		}
	}
	return ""
}

var (
	landing = map[string]float64{"2xx": 1000}
	refused = map[string]float64{"4xx": 1000}
)

type targetCase struct {
	name, method, route, caller string
	state                       string
	control                     func(c targetCopy, req mixRequest) mixRequest
}

func (tc targetCase) run(t *testing.T, c targetCopy) {
	mr, req := c.drawn(t, tc.method, tc.route, tc.caller, landing)
	id := pathID(tc.route, req.path)
	before := c.value(t, tc.state, id)
	if status := c.send(t, mr, req); status/100 != 2 {
		t.Fatalf("%s %s as %s was answered %d, want 2xx", req.method, req.path, cmpWho(req), status)
	}
	if after := c.value(t, tc.state, id); after == before {
		t.Errorf("%s %s as %s left %q, want the write to change it", req.method, req.path, cmpWho(req), after)
	}
	var control mixRequest
	if tc.control != nil {
		control = tc.control(c, req)
	} else {
		mr, control = c.drawn(t, tc.method, tc.route, tc.caller, refused)
	}
	controlID := pathID(tc.route, control.path)
	held := c.value(t, tc.state, controlID)
	status := c.send(t, mr, control)
	if now := c.value(t, tc.state, controlID); now != held {
		t.Errorf("the control %s %s as %s was answered %d and changed %q to %q: the control writes", control.method, control.path, cmpWho(control), status, held, now)
	}
	t.Logf("%s: the write as %s answered 2xx and changed its state; the control %s as %s answered %d", tc.name, cmpWho(req), control.path, cmpWho(control), status)
}

func cmpWho(req mixRequest) string {
	if req.who.person != "" {
		return "person " + req.who.person
	}
	return "session (" + req.credential + ")"
}

// TestTheReplaySendsEachWriteAsItsItemsWriter: on a server built at the head and a copy written
// through it, the replay draws a comment edit, a retraction and a thread read through loadMixPools
// and sends each through mixRun.send as the writer its item holds (the comment's author, the
// result's recording session, a person in the thread), and each lands and changes the item. Each
// control is the write as the replay sent it before, from a drawn person or session that is not
// the item's: the comment edit is refused 403, the retraction 4xx, and the thread read writes
// nothing.
func TestTheReplaySendsEachWriteAsItsItemsWriter(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	asOther := func(c targetCopy, req mixRequest) mixRequest {
		req.who = who{person: "person-0"}
		return req
	}
	for _, tc := range []targetCase{
		{name: "a person's comment", method: http.MethodPatch, route: "/api/v1/comments/{id}", caller: mixPersonKind,
			state: `select body from comments where id = $1::uuid`},
		{name: "a session's comment", method: http.MethodPatch, route: "/api/v1/comments/{id}", caller: accesslog.KindSession,
			state: `select body from comments where id = $1::uuid`},
		{name: "a session's result", method: http.MethodPost, route: "/api/v1/results/{id}/retract", caller: accesslog.KindSession,
			state: `select count(*)::text from check_result_retractions where result_id = $1::uuid`},
		{name: "a person's thread", method: http.MethodPut, route: "/api/v1/me/threads/{id}/read", caller: mixPersonKind,
			state: `select coalesce(max(read_through)::text, '') from user_threads where thread_id = $1::uuid`, control: asOther},
	} {
		t.Run(tc.name, func(t *testing.T) { tc.run(t, c) })
	}
}

// TestTheReplayDrawsATargetEachWriteLandsOn: the replay draws, through loadMixPools, the item each
// write can land on (an open question for an answer, an issue no person holds for a claim, a plan
// for a plan review, a document other than a plan for an approval request, a document's newest
// version for a read, a document of two versions for an edit), and each lands and changes it. Each
// control is the share of the day's writes the server refused (the route's 4xx), drawn as the
// replay's refusal: an answered ask, an issue a person holds, a document that is no plan, a plan,
// a version of -1 and an edit that finds nothing, each refused and changing nothing.
func TestTheReplayDrawsATargetEachWriteLandsOn(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	for _, tc := range []targetCase{
		{name: "an answer", method: http.MethodPost, route: "/api/v1/asks/{id}/answer", caller: mixPersonKind,
			state: `select state from asks where id = $1::uuid`},
		{name: "a claim", method: http.MethodPost, route: "/api/v1/issues/{key}/claim", caller: accesslog.KindSession,
			state: `select coalesce(claimed_by::text, '') from issues where key = $1`},
		{name: "a plan review", method: http.MethodPost, route: "/api/v1/artifacts/{id}/plan-reviews", caller: accesslog.KindSession,
			state: `select count(*)::text from artifact_reviews where artifact_id = $1::uuid`},
		{name: "an approval request", method: http.MethodPost, route: "/api/v1/artifacts/{id}/approval-requests", caller: accesslog.KindSession,
			state: `select count(*)::text from asks where kind = 'approval' and approval->>'artifact_id' = $1`},
		{name: "a document read", method: http.MethodPut, route: "/api/v1/me/documents/{id}/read", caller: mixPersonKind,
			state: `select coalesce(max(version)::text, '') from user_document_reads where artifact_id = $1::uuid`},
		{name: "an edit", method: http.MethodPost, route: "/api/v1/artifacts/{id}/edits", caller: accesslog.KindSession,
			state: `select max(number)::text from artifact_versions where artifact_id = $1::uuid`},
	} {
		t.Run(tc.name, func(t *testing.T) { tc.run(t, c) })
	}
}

// TestTheReplayDismissesAThreadOfItsPerson: the replay's dismissal names a thread a person holds in
// the Inbox, with the row's version, and is sent as that person: it lands and dismisses the
// thread. Its control is the body the replay sent before, no thread and no seen replies, which the
// server refuses 400 and which dismisses nothing.
func TestTheReplayDismissesAThreadOfItsPerson(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	mr, req := c.drawn(t, http.MethodPost, "/api/v1/me/inbox/dismiss", mixPersonKind, landing)
	dismissed := `select count(*)::text from user_threads where login = 'alice' and dismissed_at is not null`
	control := req
	control.body = map[string]any{"threads": []any{}, "seen_replies": map[string]any{}}
	control.who = who{person: "alice"}
	if status := c.send(t, mr, control); status != http.StatusBadRequest {
		t.Errorf("the control dismissal of no thread was answered %d, want 400", status)
	}
	if n := c.value(t, dismissed); n != "0" {
		t.Fatalf("the control dismissal dismissed %s threads", n)
	}
	if status := c.send(t, mr, req); status/100 != 2 {
		t.Fatalf("the replay's dismissal as %s was answered %d, want 2xx", cmpWho(req), status)
	}
	if n := c.value(t, dismissed); n != "1" {
		t.Errorf("the replay's dismissal dismissed %s of alice's threads, want 1", n)
	}
}

// TestTheReplaysSessionWritesNameTheirSession: a comment, an ask and a title change the replay
// sends for a session caller on the stack's shared token name that session as their actor
// (mixActor), as the server requires of a bearer caller, and each lands and appends an event; a
// session's message to an agent, a route of the person scope, lands sent as a person. The control
// is each body as the replay drew it before, naming no actor: the server refuses it 400
// ACTOR_KIND and appends nothing.
func TestTheReplaysSessionWritesNameTheirSession(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	for _, w := range []struct{ mount, path, person string }{
		{"POST /api/v1/issues/{key}/comments", "/api/v1/issues/ED-1/comments", ""},
		{"POST /api/v1/issues/{key}/asks", "/api/v1/issues/ED-1/asks", ""},
		{"PATCH /api/v1/issues/{key}", "/api/v1/issues/ED-1", ""},
		{"POST /api/v1/agents/{session_id}/messages", "/api/v1/agents/" + traceSession + "/messages", "alice"},
	} {
		method, route, _ := strings.Cut(w.mount, " ")
		entry := &mixEntry{Name: w.mount, Method: method, Route: route, Kind: kindWrite, source: &mixRoute{AnswerBytes: mixBytes{P50: 100, P95: 200}}}
		session := traceSession
		if w.person != "" {
			session = ""
		}
		body, _ := mixBodyGens[w.mount](&mixSetup{}, entry, rand.New(rand.NewPCG(1, 1)), mixBodyIn{marker: markerTag(7159, 1), session: session})
		events := c.value(t, `select count(*)::text from events`)
		code, answer := editTestCall(t, c.handler, method, w.path, w.person, body)
		after := c.value(t, `select count(*)::text from events`)
		if code/100 != 2 || after == events {
			t.Errorf("%s was answered %d (%.200s) and moved the events from %s to %s, want 2xx and an event", w.mount, code, answer, events, after)
		}
		if w.person != "" {
			continue
		}
		control, _ := mixBodyGens[w.mount](&mixSetup{}, entry, rand.New(rand.NewPCG(2, 1)), mixBodyIn{marker: markerTag(7159, 2)})
		code, answer = editTestCall(t, c.handler, method, w.path, "", control)
		if now := c.value(t, `select count(*)::text from events`); now != after {
			t.Errorf("the control %s naming no actor was answered %d and moved the events from %s to %s", w.mount, code, after, now)
		}
		t.Logf("%s: the control naming no actor was answered %d %.80s", w.mount, code, answer)
	}
}

const (
	workflowDefaultPlan = "6f9619ff-8b86-4d11-b42d-000000000011"
	workflowOwnerPlan   = "6f9619ff-8b86-4d11-b42d-000000000012"
	workflowEndedStep   = "6f9619ff-8b86-4d11-b42d-000000000013"
	workflowRetro       = "6f9619ff-8b86-4d11-b42d-000000000014"
)

func writeWorkflowCopy(t *testing.T, c targetCopy) {
	t.Helper()
	daemon := sessionActor(legionDaemonSessionOf("ED-1"))
	tasks := []map[string]any{{"id": "task", "steps": []string{"planner"}}}
	var plan string
	if err := c.database.Pool.QueryRow(context.Background(), `select id::text from artifacts where issue_key = 'ED-1' and slug = 'plan-md'`).Scan(&plan); err != nil {
		t.Fatal(err)
	}
	editTestOK(t, c.handler, http.MethodPut, "/api/v1/issues/ED-1/plans/"+workflowDefaultPlan, "", map[string]any{"actor": daemon, "generation": 1, "source": "default", "tasks": tasks})
	editTestOK(t, c.handler, http.MethodPut, "/api/v1/issues/ED-1/plans/"+workflowOwnerPlan, "", map[string]any{"actor": daemon, "generation": 1, "source": "owner",
		"artifact_id": plan, "version": 1, "tasks": tasks})
	editTestOK(t, c.handler, http.MethodPut, "/api/v1/issues/ED-1/steps/"+workflowEndedStep, "", map[string]any{"actor": daemon, "task": "task", "step": 1,
		"kind": "step", "role": "planner", "generation": 1, "started_at": "2026-12-01T10:00:00Z", "result": "passed", "ended_at": "2026-12-01T10:30:00Z"})
	editTestOK(t, c.handler, http.MethodPut, "/api/v1/issues/ED-1/steps/"+workflowRetro, "", map[string]any{"actor": daemon, "task": "retro", "step": 0,
		"kind": "retro", "role": "retro", "generation": 1, "started_at": "2026-12-01T11:00:00Z"})
}

// TestTheReplaysWorkflowWritesMoveTheirRecords: the replay draws a plan, a step run and a retro of
// the copy through loadMixPools and sends, as the issue's daemon, the write production's daemon
// sends next: a plan's next version (an owner plan's document version after the one it holds, a
// default plan's next run under a new id), a step's next run started and then ended, and a rating
// of a retro nobody rated. Each lands and appends an event. Each control is the body the replay
// sent before to the record it drew before: the same default plan again, the end of a step the
// record has ended, a rating of a retro already rated, each answered 200 and appending nothing.
func TestTheReplaysWorkflowWritesMoveTheirRecords(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	writeWorkflowCopy(t, c)
	events := `select count(*)::text from events`
	t.Run("refusals", func(t *testing.T) {
		for _, route := range []string{"/api/v1/issues/{key}/plans/{id}", "/api/v1/issues/{key}/steps/{id}", "/api/v1/issues/{key}/steps/{id}/rating"} {
			mr, req := c.drawn(t, http.MethodPut, route, accesslog.KindSession, refused)
			before := c.value(t, events)
			status := c.send(t, mr, req)
			if after := c.value(t, events); status/100 != 4 || after != before {
				t.Errorf("the refused PUT %s was answered %d and moved the events from %s to %s, want 4xx and none", req.path, status, before, after)
			}
			t.Logf("the refused PUT %s %v was answered %d", route, req.body, status)
		}
	})
	for _, w := range []struct {
		name, route string
		sends       int
		control     string
	}{
		{"plans", "/api/v1/issues/{key}/plans/{id}", 10, "/api/v1/issues/ED-1/plans/" + workflowDefaultPlan},
		{"step runs", "/api/v1/issues/{key}/steps/{id}", 4, "/api/v1/issues/ED-1/steps/" + workflowEndedStep},
		{"a rating", "/api/v1/issues/{key}/steps/{id}/rating", 1, "/api/v1/issues/ED-1/steps/" + workflowRetro + "/rating"},
	} {
		t.Run(w.name, func(t *testing.T) {
			mr, d := c.drawer(t, http.MethodPut, w.route, accesslog.KindSession, landing)
			r := rand.New(rand.NewPCG(5, 7))
			for i := range w.sends {
				req := d.draw(r)
				before := c.value(t, events)
				status := c.send(t, mr, req)
				after := c.value(t, events)
				if status != http.StatusOK || after == before {
					t.Errorf("send %d, PUT %s as %s, was answered %d and moved the events from %s to %s, want 200 and an event", i+1, req.path, cmpWho(req), status, before, after)
				}
			}
			if w.name == "plans" {
				owner := c.value(t, `select attributes->>'version' from workflow_nodes where kind = 'plan' and id = $1`, workflowOwnerPlan)
				plans := c.value(t, `select count(*)::text from workflow_nodes where kind = 'plan' and attributes->>'issue' = 'ED-1'`)
				if owner == "1" || plans == "2" {
					t.Errorf("after the sends the owner plan holds version %s and ED-1 holds %s plans, want a later version and a new default plan's run", owner, plans)
				}
				t.Logf("plans: the owner plan holds version %s, ED-1 holds %s plans, the pool's query holds %s", owner, plans,
					c.value(t, `select count(*)::text from (`+mixTargetSpecs["PUT /api/v1/issues/{key}/plans/{id}"].held+`) t`))
			}
			entry := &mixEntry{Name: "PUT " + w.route, Method: http.MethodPut, Route: w.route, Kind: kindWrite, source: &mixRoute{AnswerBytes: mixBytes{P50: 100, P95: 200}}}
			control, _ := mixBodyGens["PUT "+w.route](&mixSetup{}, entry, rand.New(rand.NewPCG(9, 9)), mixBodyIn{marker: markerTag(7159, 9), session: legionDaemonSessionOf("ED-1")})
			before := c.value(t, events)
			code, answer := editTestCall(t, c.handler, http.MethodPut, w.control, "", control)
			if after := c.value(t, events); after != before {
				t.Errorf("the control PUT %s with the old body was answered %d and moved the events from %s to %s", w.control, code, before, after)
			}
			t.Logf("%s: the control PUT %s with the old body was answered %d and appended no event %.80s", w.name, w.control, code, answer)
		})
	}
}

// TestTheReplaysRetroRunsFeedItsRatings: once the copy's retros nobody rated are rated, a rating
// the replay draws lands on a retro already rated and appends nothing; a step write that ends a
// new run of a copied retro, answered 2xx, adds that run to the ratings the replay draws, and
// the next rating lands on it and appends an event.
func TestTheReplaysRetroRunsFeedItsRatings(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	writeWorkflowCopy(t, c)
	const steps, rating = "/api/v1/issues/{key}/steps/{id}", "/api/v1/issues/{key}/steps/{id}/rating"
	mr, d := c.drawerOf(t, accesslog.KindSession, landing, http.MethodPut+" "+steps, http.MethodPut+" "+rating)
	r := rand.New(rand.NewPCG(11, 13))
	drawOf := func(route string) mixRequest {
		for range 400 {
			if req := d.draw(r); req.entry.Route == route {
				return req
			}
		}
		t.Fatalf("UNKNOWN: 400 draws drew no %s", route)
		return mixRequest{}
	}
	events := `select count(*)::text from events`
	rate := func(want bool) string {
		req := drawOf(rating)
		before := c.value(t, events)
		status := c.send(t, mr, req)
		if after := c.value(t, events); status != http.StatusOK || (after != before) != want {
			t.Fatalf("the rating PUT %s was answered %d and moved the events from %s to %s, want 200 and an event %t", req.path, status, before, after, want)
		}
		return req.path
	}
	t.Logf("the copy's retro: %s", rate(true))
	t.Logf("after the drain, on a rated retro: %s", rate(false))
	pool := mr.setup.pools.targets[mixRatingRoute]
	held := len(pool.held)
	for i := 0; len(pool.held) == held; i++ {
		if i == 40 {
			t.Fatalf("40 step writes added no retro run to the ratings the replay draws")
		}
		if req := drawOf(steps); c.send(t, mr, req) != http.StatusOK {
			t.Fatalf("the step write PUT %s was not answered 200", req.path)
		}
	}
	t.Logf("the fed run: %s", rate(true))
}
