package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/testwait"
)

type targetCopy struct {
	handler  http.Handler
	server   *httptest.Server
	database *store.Store
	url      string
}

func writeTargetCopy(t *testing.T) targetCopy {
	t.Helper()
	return openTargetCopy(t, storetest.OpenFilled(t, targetCopyFilled(t)))
}

func targetCopyFilled(t *testing.T) storetest.Filled {
	t.Helper()
	return storetest.Filled{Key: "loadtest-write-target-copy", Fill: func(_ context.Context, database *store.Store) error {
		handler, stop := newStoppableEditTestServer(t, database, 0, docs.DefaultSettle)
		defer stop()
		populateTargetCopy(t, database, handler)
		return nil
	}}
}

var multipliedTargetRecords sync.Map

func multipliedTargetCopy(t *testing.T, multiple int) (targetCopy, copyRecord) {
	t.Helper()
	base := targetCopyFilled(t)
	database := storetest.OpenFilled(t, storetest.Filled{Key: fmt.Sprintf("loadtest-write-target-copy-m%d", multiple), From: &base,
		Fill: func(ctx context.Context, database *store.Store) error {
			rec, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), copyOptions{
				Multiple: multiple, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC(),
			})
			if err != nil {
				return err
			}
			raw, err := json.Marshal(rec)
			if err != nil {
				return err
			}
			multipliedTargetRecords.Store(multiple, raw)
			return nil
		}})
	raw, ok := multipliedTargetRecords.Load(multiple)
	if !ok {
		t.Fatal("the multiplied target template has no copy record")
	}
	var rec copyRecord
	if err := json.Unmarshal(raw.([]byte), &rec); err != nil {
		t.Fatal(err)
	}
	return openTargetCopy(t, database), rec
}

func openTargetCopy(t *testing.T, database *store.Store) targetCopy {
	t.Helper()
	ctx := context.Background()
	c := targetCopy{handler: newEditTestServer(t, database, 0), database: database}
	c.server = httptest.NewServer(c.handler)
	t.Cleanup(c.server.Close)
	c.url = isolatedTestDatabaseURL(t, ctx, database)
	return c
}

func populateTargetCopy(t *testing.T, database *store.Store, handler http.Handler) {
	t.Helper()
	ctx := context.Background()
	writer := map[string]any{"kind": "session", "id": "ses-writer"}
	editTestOK(t, handler, http.MethodPost, "/api/v1/projects", "alice", map[string]any{"key": "ED", "name": "Edits"})
	for _, title := range []string{"Drain the queue", "Size the pool", "Name the lane"} {
		editTestOK(t, handler, http.MethodPost, "/api/v1/issues", "alice", map[string]any{"project": "ED", "title": title, "spec": "# Spec\n\nThe service reads the queue.\n"})
	}
	editTestOK(t, handler, http.MethodPost, "/api/v1/issues/ED-3/claim", "alice", map[string]any{})
	editTestOK(t, handler, http.MethodPost, "/api/v1/issues/ED-1/comments", "alice", map[string]any{"body": "A person's comment."})
	editTestOK(t, handler, http.MethodPost, "/api/v1/issues/ED-1/comments", "", map[string]any{"body": "A session's comment.", "actor": writer})
	options := []map[string]string{{"label": "Yes", "description": "Go on"}, {"label": "No", "description": "Stop"}}
	editTestOK(t, handler, http.MethodPost, "/api/v1/issues/ED-1/asks", "", map[string]any{"question": "Which queue drains first?", "urgency": "low", "options": options, "actor": writer})
	editTestOK(t, handler, http.MethodPost, "/api/v1/issues/ED-1/asks", "", map[string]any{"question": "Which lane runs last?", "urgency": "low", "options": options, "actor": writer})
	editTestOK(t, handler, http.MethodPost, "/api/v1/issues/ED-2/asks", "", map[string]any{"question": "Which pool is larger?", "urgency": "low", "options": options, "actor": writer})
	var answered string
	if err := database.Pool.QueryRow(ctx, `select id::text from asks where issue_key = 'ED-2'`).Scan(&answered); err != nil {
		t.Fatal(err)
	}
	editTestOK(t, handler, http.MethodPost, "/api/v1/asks/"+answered+"/answer", "alice", map[string]any{"expected_edited_at": nil, "selected": []string{"Yes"}})
	editTestOK(t, handler, http.MethodPost, "/api/v1/issues/ED-1/artifacts", "", map[string]any{"name": "plan.md", "content": "# Plan\n\nOne task.\n", "actor": writer})
	var spec string
	if err := database.Pool.QueryRow(ctx, `select id::text from artifacts where issue_key = 'ED-1' and is_primary`).Scan(&spec); err != nil {
		t.Fatal(err)
	}
	editTestOK(t, handler, http.MethodPost, "/api/v1/artifacts/"+spec+"/edits", "alice", map[string]any{"ops": []map[string]any{{"op": "replace", "find": "reads", "with": "drains"}}})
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
}

func (c targetCopy) drawn(t *testing.T, method, route, caller string, statuses map[string]float64) (*mixRun, mixRequest) {
	t.Helper()
	mr, d := c.drawer(t, method, route, caller, statuses)
	req, ok := d.draw(rand.New(rand.NewPCG(3, 9)))
	if !ok {
		t.Fatalf("%s %s drew no target", method, route)
	}
	return mr, req
}

func (c targetCopy) drawer(t *testing.T, method, route, caller string, statuses map[string]float64) (*mixRun, *mixDrawer) {
	t.Helper()
	return c.drawerOf(t, caller, statuses, method+" "+route)
}

func (c targetCopy) drawerOf(t *testing.T, caller string, statuses map[string]float64, mounts ...string) (*mixRun, *mixDrawer) {
	t.Helper()
	var routes []mixRoute
	for _, mount := range mounts {
		routes = append(routes, targetRoute(mount, caller, statuses))
	}
	return c.drawerFor(t, routes...)
}

func targetRoute(mount, caller string, statuses map[string]float64) mixRoute {
	method, route, _ := strings.Cut(mount, " ")
	return mixRoute{Method: method, Route: route, Family: classifyRoute(method, route).Family, Kind: kindWrite, RequestsPerDay: 1000,
		Basis: mixBasisExact, Statuses: statuses, CallerKinds: map[string]float64{caller: 1000}, AnswerBytes: mixBytes{P50: 100, P95: 200}}
}

func (c targetCopy) drawerFor(t *testing.T, routes ...mixRoute) (*mixRun, *mixDrawer) {
	t.Helper()
	return c.drawerOn(t, mixDocument{Schema: mixSchema, Routes: routes}, copyRecord{Multiple: 1, ProjectSpans: []copyProjectSpan{{Project: "ED", Issues: 3}},
		Census: copyCensus{Sizes: copySizes{Copy: copySizeDistributions{IssueBytes: copyDistribution{P50: 100, Max: 1000}}}}})
}

func (c targetCopy) drawerOn(t *testing.T, doc mixDocument, rec copyRecord) (*mixRun, *mixDrawer) {
	t.Helper()
	return c.drawerWith(t, mixReplayOptions{rate: 1, sessions: 1, hour: mixHourDay, rngSeed: 7}, doc, rec)
}

func (c targetCopy) drawerWith(t *testing.T, o mixReplayOptions, doc mixDocument, rec copyRecord) (*mixRun, *mixDrawer) {
	t.Helper()
	ctx := context.Background()
	routes := doc.Routes
	o.served = routesOfTheServer()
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
	if len(s.entries) != len(routes) {
		t.Fatalf("the mix of %d routes plans %d entries (left out: %+v)", len(routes), len(s.entries), s.leftOut)
	}
	s.edits = s.newEditWalks(c.url)
	t.Cleanup(s.edits.close)
	return newMixRun(s, newLogger("test", io.Discard)), newMixDrawer(s, []string{traceSession}, 7159, func() int64 { return 1 })
}

func (c targetCopy) send(t *testing.T, mr *mixRun, req mixRequest) int {
	t.Helper()
	recs := newCollector[reqRec](1)
	mr.send(context.Background(), newAPI(c.server.URL, mixAgentToken, 1), req, true, &requestLoad{recs: recs})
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
		{"a rating", "/api/v1/issues/{key}/steps/{id}/rating", 1, ""},
	} {
		t.Run(w.name, func(t *testing.T) {
			mr, d := c.drawer(t, http.MethodPut, w.route, accesslog.KindSession, landing)
			r := rand.New(rand.NewPCG(5, 7))
			var sent string
			for i := range w.sends {
				req, _ := d.draw(r)
				before := c.value(t, events)
				status := c.send(t, mr, req)
				after := c.value(t, events)
				if status != http.StatusOK || after == before {
					t.Errorf("send %d, PUT %s as %s, was answered %d and moved the events from %s to %s, want 200 and an event", i+1, req.path, cmpWho(req), status, before, after)
				}
				sent = req.path
			}
			if w.control == "" {
				w.control = sent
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

// TestTheReplaysRetroRunsFeedItsRatings: once the copy's retros nobody rated are rated, the replay
// draws no rating of a retro already rated, which would land and append nothing: a rating drawn
// then goes out on no item (an idle draw). A step write that ends a new run of a copied retro,
// answered 2xx, adds that run to the ratings the replay draws, and the next rating lands on it
// and appends an event.
func TestTheReplaysRetroRunsFeedItsRatings(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	writeWorkflowCopy(t, c)
	const steps, rating = "/api/v1/issues/{key}/steps/{id}", "/api/v1/issues/{key}/steps/{id}/rating"
	mr, d := c.drawerOf(t, accesslog.KindSession, landing, http.MethodPut+" "+steps, http.MethodPut+" "+rating)
	r := rand.New(rand.NewPCG(11, 13))
	drawOf := func(route string) mixRequest {
		for range 400 {
			if req, ok := d.draw(r); req.entry.Route == route && ok {
				return req
			}
		}
		t.Fatalf("UNKNOWN: 400 draws drew no %s", route)
		return mixRequest{}
	}
	events := `select count(*)::text from events`
	rate := func() string {
		req := drawOf(rating)
		before := c.value(t, events)
		status := c.send(t, mr, req)
		if after := c.value(t, events); status != http.StatusOK || after == before {
			t.Fatalf("the rating PUT %s was answered %d and moved the events from %s to %s, want 200 and an event", req.path, status, before, after)
		}
		return req.path
	}
	t.Logf("the copy's retro: %s", rate())
	idle := 0
	for range 40 {
		req, ok := d.draw(r)
		if req.entry.Route != rating {
			continue
		}
		if !ok {
			idle++
			continue
		}
		id := strings.Split(req.path, "/")[6]
		if rated := c.value(t, `select (attributes ? 'rating')::text from workflow_nodes where id = $1`, id); rated == "true" {
			t.Fatalf("after the drain the replay drew PUT %s, a rating of a retro already rated", req.path)
		}
	}
	t.Logf("after the drain, %d ratings drawn went out on no item", idle)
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
	t.Logf("the fed run: %s", rate())
}

// TestTheReplaysTargetLoadRefusesAnItemNotOfItsRoutesShape: the replay reads each item's held
// value once, as it loads the copy's pools, into the shape its route's writes read. A plan whose
// generation is no number fails the load, naming the plan's route and the plan, where the replay
// sent before the next run of that plan at generation 1, a number the plan never held. The control
// is the same copy before the plan's generation changed, whose plans load.
func TestTheReplaysTargetLoadRefusesAnItemNotOfItsRoutesShape(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	writeWorkflowCopy(t, c)
	const plans = "PUT /api/v1/issues/{key}/plans/{id}"
	doc := mixDocument{Schema: mixSchema, Routes: []mixRoute{targetRoute(plans, accesslog.KindSession, landing)}}
	rec := copyRecord{Multiple: 1, ProjectSpans: []copyProjectSpan{{Project: "ED", Issues: 3}},
		Census: copyCensus{Sizes: copySizes{Copy: copySizeDistributions{IssueBytes: copyDistribution{P50: 100, Max: 1000}}}}}
	if _, err := prepareAsTheRunDoes(t, c.database, doc, rec); err != nil {
		t.Fatalf("UNKNOWN: the copy's plans load with %v before the plan's generation changes", err)
	}
	if _, err := c.database.Pool.Exec(context.Background(), `update workflow_nodes set attributes = jsonb_set(attributes, '{generation}', '"one"')
		where kind = 'plan' and id = $1`, workflowDefaultPlan); err != nil {
		t.Fatal(err)
	}
	_, err := prepareAsTheRunDoes(t, c.database, doc, rec)
	if err == nil || !strings.Contains(err.Error(), plans) || !strings.Contains(err.Error(), workflowDefaultPlan) {
		t.Errorf(`a copy holding plan %s at generation "one" loaded its plans with %v, want a refusal naming %s and the plan`, workflowDefaultPlan, err, plans)
	}
}

// TestTheReplaysOncePoolsRefillFromTheCopy: once the copy's open questions are answered, the
// replay draws no answer of an answered question: an answer then goes out on no item and asks the
// run to read the pool again. The read finds the question an ask opened since, and the next
// answer lands on it and answers it. The control is the draw before that read, which goes out on
// no item.
func TestTheReplaysOncePoolsRefillFromTheCopy(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	const route = "/api/v1/asks/{id}/answer"
	state := `select state from asks where id = $1::uuid`
	mr, d := c.drawer(t, http.MethodPost, route, mixPersonKind, landing)
	r := rand.New(rand.NewPCG(5, 7))
	answered := 0
	for range 12 {
		req, ok := d.draw(r)
		if !ok {
			continue
		}
		if now := c.value(t, state, pathID(route, req.path)); now != "open" {
			t.Fatalf("the replay drew POST %s, an answer of a question %s", req.path, now)
		}
		if status := c.send(t, mr, req); status/100 != 2 {
			t.Fatalf("POST %s was answered %d", req.path, status)
		}
		answered++
	}
	if answered != 2 {
		t.Fatalf("twelve draws answered %d questions, want the copy's two open ones", answered)
	}
	options := []map[string]string{{"label": "Yes", "description": "Go on"}, {"label": "No", "description": "Stop"}}
	editTestOK(t, c.handler, http.MethodPost, "/api/v1/issues/ED-2/asks", "", map[string]any{"question": "Which drain runs next?", "urgency": "low",
		"options": options, "actor": map[string]any{"kind": "session", "id": "ses-writer"}})
	asked := c.value(t, `select id::text from asks where kind = 'question' and state = 'open'`)
	if req, ok := d.draw(r); ok {
		t.Fatalf("before the pool was read again the replay drew POST %s", req.path)
	}
	mr.refillTargets(context.Background(), c.url)
	req, ok := d.draw(r)
	if !ok || pathID(route, req.path) != asked {
		t.Fatalf("after the pool was read again the replay drew %q (a target %t), want an answer of %s", req.path, ok, asked)
	}
	if status := c.send(t, mr, req); status/100 != 2 || c.value(t, state, asked) == "open" {
		t.Errorf("POST %s was answered %d and left the question %s", req.path, status, c.value(t, state, asked))
	}
}

// TestTheReplaysSharedTokenDaemonWritesNameTheDaemon: the day's plan, step, rating and holder
// writes whose request lines name the shared token were the Legion daemon's, which names its
// issue's daemon session on that token; the server's daemon check reads the credential again and
// leaves the line on the shared token. The replay draws each for a shared-token caller and names
// the daemon of the issue its path names, and each lands and appends an event. The control is the
// body as the replay drew it before, naming no actor: refused 400, appending nothing.
func TestTheReplaysSharedTokenDaemonWritesNameTheDaemon(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	writeWorkflowCopy(t, c)
	events := `select count(*)::text from events`
	for _, route := range []string{"/api/v1/issues/{key}/plans/{id}", "/api/v1/issues/{key}/steps/{id}",
		"/api/v1/issues/{key}/steps/{id}/rating", "/api/v1/issues/{key}/role-holders"} {
		mr, req := c.drawn(t, http.MethodPut, route, accesslog.KindSharedToken, landing)
		key := strings.Split(req.path, "/")[4]
		body := req.body.(map[string]any)
		if actor, _ := body["actor"].(map[string]any); actor["id"] != legionDaemonSessionOf(key) {
			t.Errorf("PUT %s presenting %s names the actor %v, want the daemon of %s", req.path, req.credential, body["actor"], key)
		}
		control := req
		control.body = maps.Clone(body)
		delete(control.body.(map[string]any), "actor")
		before := c.value(t, events)
		code := c.send(t, mr, control)
		if after := c.value(t, events); code != http.StatusBadRequest || after != before {
			t.Errorf("the control PUT %s naming no actor was answered %d and moved the events from %s to %s, want 400 and none", control.path, code, before, after)
		}
		before = c.value(t, events)
		code = c.send(t, mr, req)
		if after := c.value(t, events); code != http.StatusOK || after == before {
			t.Errorf("PUT %s presenting %s was answered %d and moved the events from %s to %s, want 200 and an event", req.path, req.credential, code, before, after)
		}
	}
}

// TestTheReplaysHolderAndGateWritesChangeTheirRecords: production's holder and gate writes publish
// a set that changed. The replay names, for an open issue it draws, the holders it holds with a
// new session in one role, and its spec's gate with the other verdict than the last, so each of
// four writes in a row lands and changes the record: an issue.role_holders_changed event, a
// design_gate_changes row. The control is the empty set the replay sent before, which changes
// nothing once the record holds it.
func TestTheReplaysHolderAndGateWritesChangeTheirRecords(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	held := map[string]string{"architect": "ses-architect", "tester": "ses-tester-1"}
	for _, key := range []string{"ED-1", "ED-2", "ED-3"} {
		editTestOK(t, c.handler, http.MethodPut, "/api/v2/issues/"+key+"/role-holder-session-set", "", map[string]any{"actor": sessionActor(legionDaemonSessionOf(key)), "holders": []map[string]any{
			{"role": "architect", "session": held["architect"]},
			{"role": "tester", "session": held["tester"], "claim": legionclaim.RoleToken("ed", key, "tester"), "works_step": true},
			{"role": "tester", "session": "ses-tester-2"},
		}})
	}
	for _, w := range []struct {
		route, state string
		old          map[string]any
	}{
		{"/api/v1/issues/{key}/role-holders", `select count(*)::text from events where type = 'issue.role_holders_changed' and issue_key = $1`,
			map[string]any{"holders": []any{}}},
		{"/api/v1/issues/{key}/design-gates", `select count(*)::text from design_gate_changes where issue = $1`, map[string]any{"gates": []any{}}},
	} {
		mr, d := c.drawer(t, http.MethodPut, w.route, accesslog.KindSession, landing)
		r := rand.New(rand.NewPCG(5, 7))
		var req mixRequest
		for i := range 4 {
			req, _ = d.draw(r)
			key := strings.Split(req.path, "/")[4]
			before := c.value(t, w.state, key)
			status := c.send(t, mr, req)
			if after := c.value(t, w.state, key); status != http.StatusOK || after == before {
				t.Errorf("write %d, PUT %s %v, was answered %d and left the record at %s, want 200 and a change", i+1, req.path, req.body, status, after)
			}
			holders, named := req.body.(map[string]any)["holders"].([]map[string]any)
			if !named {
				continue
			}
			sent := map[string]string{}
			for _, holder := range holders {
				sent[holder["role"].(string)] = holder["session"].(string)
			}
			replaced := 0
			for role, session := range held {
				if sent[role] != session {
					replaced++
				}
			}
			if replaced > 1 {
				t.Errorf("write %d, PUT %s, names the holders %v, want the %v that the server shows with a new session in one role at most", i+1, req.path, sent, held)
			}
		}
		control := req
		control.body = maps.Clone(w.old)
		control.body.(map[string]any)["actor"] = req.body.(map[string]any)["actor"]
		key := strings.Split(req.path, "/")[4]
		c.send(t, mr, control)
		before := c.value(t, w.state, key)
		status := c.send(t, mr, control)
		if after := c.value(t, w.state, key); after != before {
			t.Errorf("the control PUT %s %v sent again was answered %d and moved the record from %s to %s", control.path, control.body, status, before, after)
		}
		t.Logf("%s: the control sent again was answered %d and changed nothing", w.route, status)
	}
}

const resultCheckDocument = ":::check{#c1 surface=\"api\" run=\"go test ./x\"}\nThe read returns 200.\n:::\n"

func writeResultCopy(t *testing.T, c targetCopy) {
	t.Helper()
	writer := map[string]any{"kind": "session", "id": "ses-writer"}
	editTestOK(t, c.handler, http.MethodPost, "/api/v1/issues/ED-1/artifacts", "", map[string]any{"name": "verification.md", "content": resultCheckDocument, "actor": writer})
	editTestOK(t, c.handler, http.MethodPost, "/api/v1/issues/ED-1/results", "", map[string]any{"check": "c1", "commit": strings.Repeat("ab", 20),
		"verdict": "pass", "negative_control": "Drop the read's route: it answers 404.", "observed": "It answered 200.", "actor": writer})
}

// TestTheReplaysResultsNameACheckOfTheirIssue: a result names a check of a Verification document
// of its issue, at a commit, with the evidence its kind needs (a before_merge pass names its
// negative control): the replay draws a check a session's result recorded on an open issue and
// sends that result's evidence, and the result lands, adds a result of the issue and is counted
// committed once by the commit trigger (db_count 1), not lost; its dry run is answered 200 and
// adds none. The control is the body the replay sent before, naming check "check" at a commit of
// its marker: refused, adding nothing.
func TestTheReplaysResultsNameACheckOfTheirIssue(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	ctx := context.Background()
	if _, err := c.database.Pool.Exec(ctx, commitTriggerSQL); err != nil {
		t.Fatal(err)
	}
	writeResultCopy(t, c)
	results := `select count(*)::text from check_results where issue_key = $1`
	for _, w := range []struct {
		route    string
		status   int
		recorded bool
	}{
		{"/api/v1/issues/{key}/results", http.StatusCreated, true},
		{"/api/v1/issues/{key}/results/dry-run", http.StatusOK, false},
	} {
		mr, req := c.drawn(t, http.MethodPost, w.route, accesslog.KindSession, landing)
		key := strings.Split(req.path, "/")[4]
		control := req
		control.body = map[string]any{"check": "check", "commit": mixHex(markerTag(7159, 2)), "verdict": "pass", "observed": "It answered 200.",
			"actor": req.body.(map[string]any)["actor"]}
		before := c.value(t, results, key)
		code := c.send(t, mr, control)
		if after := c.value(t, results, key); code/100 != 4 || after != before {
			t.Errorf("the control POST %s was answered %d and moved %s's results from %s to %s, want 4xx and none", control.path, code, key, before, after)
		}
		before = c.value(t, results, key)
		status := c.send(t, mr, req)
		if after := c.value(t, results, key); status != w.status || (after != before) != w.recorded {
			t.Errorf("POST %s %v was answered %d and moved %s's results from %s to %s, want %d and a result %t", req.path, req.body, status, key, before, after, w.status, w.recorded)
		}
		if !w.recorded {
			continue
		}
		commits, err := readCommits(ctx, c.url, 7159, mr.markers())
		if err != nil {
			t.Fatal(err)
		}
		eff := mr.effects(7159, commits, mixFrames{})
		if len(eff.Writes) != 1 || eff.Writes[0].DBCount != 1 {
			t.Errorf("the recorded result's effects writes are %+v (commit rows %+v), want one committed once (db_count 1)", eff.Writes, commits)
		}
		wantEffect(t, effectsMeasuresByID(t, eff), measureEffectsLost, measurePass, 0)
	}
}

// TestTheReplaysResultsNameTheirCheckByItsDocument: a check's block id is unique within its
// Verification document, not over the issue and its ancestors, whose documents the server
// resolves a bare id over. With ED-2 a child of ED-1 and each holding a Verification document
// with check c1, the replay's result of ED-2 names the check by its document's reference and
// lands. The control is the bare id the replay sent before, which the server refuses as
// ambiguous.
func TestTheReplaysResultsNameTheirCheckByItsDocument(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	writer := map[string]any{"kind": "session", "id": "ses-writer"}
	editTestOK(t, c.handler, http.MethodPatch, "/api/v1/issues/ED-2", "alice", map[string]any{"parent": "ED-1"})
	for _, key := range []string{"ED-1", "ED-2"} {
		editTestOK(t, c.handler, http.MethodPost, "/api/v1/issues/"+key+"/artifacts", "", map[string]any{"name": "verification.md", "content": resultCheckDocument, "actor": writer})
	}
	editTestOK(t, c.handler, http.MethodPost, "/api/v1/issues/ED-2/results", "", map[string]any{"check": "dispatch://ED-2/artifact/verification-md#b-c1",
		"commit": strings.Repeat("ab", 20), "verdict": "pass", "negative_control": "Drop the read's route: it answers 404.", "observed": "It answered 200.", "actor": writer})
	results := `select count(*)::text from check_results where issue_key = 'ED-2'`
	mr, req := c.drawn(t, http.MethodPost, "/api/v1/issues/{key}/results", accesslog.KindSession, landing)
	control := req
	control.body = maps.Clone(req.body.(map[string]any))
	control.body.(map[string]any)["check"] = "c1"
	before := c.value(t, results)
	code := c.send(t, mr, control)
	if after := c.value(t, results); code/100 != 4 || after != before {
		t.Errorf("the control POST %s naming the bare check c1 was answered %d and moved ED-2's results from %s to %s, want 4xx and none", control.path, code, before, after)
	}
	status := c.send(t, mr, req)
	if after := c.value(t, results); req.path != "/api/v1/issues/ED-2/results" || status != http.StatusCreated || after == before {
		t.Errorf("POST %s naming check %v was answered %d and moved ED-2's results from %s to %s, want 201 and a result", req.path, req.body.(map[string]any)["check"], status, before, after)
	}
}

// TestTheReplaysSecondRunOnOneDatabaseWritesNewRecords: the pre-window phase and the window are
// two loadgen processes on one database, each counting a record's uses from zero. A run's new
// plan, new step run and holder replacement are its own: of two setups with their own nonces on
// one database, each drawing the same record first, the second's write lands and appends an
// event as the first's does. The control is the first setup's write, which appends its event.
func TestTheReplaysSecondRunOnOneDatabaseWritesNewRecords(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	writeWorkflowCopy(t, c)
	events := `select count(*)::text from events`
	for _, w := range []struct {
		route  string
		spread mixKeySpread
	}{
		{"/api/v1/issues/{key}/plans/{id}", spreadOf("id", []string{workflowDefaultPlan})},
		{"/api/v1/issues/{key}/steps/{id}", spreadOf("id", []string{workflowEndedStep})},
		{"/api/v1/issues/{key}/role-holders", spreadOf("key", []string{"ED-1"})},
	} {
		for run, nonce := range []int64{314159265, 271828182} {
			route := targetRoute(http.MethodPut+" "+w.route, accesslog.KindSession, landing)
			route.Keys = []mixKeySpread{w.spread}
			mr, d := c.drawerFor(t, route)
			d.nonce = nonce
			req, ok := d.draw(rand.New(rand.NewPCG(5, 7)))
			if !ok {
				t.Fatalf("setup %d drew no %s", run+1, w.route)
			}
			before := c.value(t, events)
			status := c.send(t, mr, req)
			if after := c.value(t, events); status != http.StatusOK || after == before {
				t.Errorf("setup %d's PUT %s %v was answered %d and moved the events from %s to %s, want 200 and an event", run+1, req.path, req.body, status, before, after)
			}
		}
	}
}

// TestTheReplaysArrivalsWithNoTargetAreOfferedAndNotSent: on a copy at multiple 10, a once-only
// pool runs out once its items are written: the answers of the copy's two open questions in each
// replica. A question an ask opens since has no replica twin of the copy's derived id, so a read
// of the pool again holds none of it. Every arrival of the window after that is offered, sent
// on no item and counted unsent, and the route is unmeasured. The control is the twenty answers
// before, each sent and landing.
func TestTheReplaysArrivalsWithNoTargetAreOfferedAndNotSent(t *testing.T) {
	t.Parallel()
	c, rec := multipliedTargetCopy(t, 10)
	ctx := context.Background()
	route := targetRoute("POST /api/v1/asks/{id}/answer", mixPersonKind, landing)
	route.RequestsPerDay = 40 * 86400
	mr, d := c.drawerOn(t, mixDocument{Schema: mixSchema, Routes: []mixRoute{route}}, rec)
	r := rand.New(rand.NewPCG(5, 7))
	answered := 0
	for range 40 {
		req, ok := d.draw(r)
		if !ok {
			break
		}
		if status := c.send(t, mr, req); status/100 != 2 {
			t.Fatalf("POST %s was answered %d", req.path, status)
		}
		answered++
	}
	if answered != 20 {
		t.Fatalf("the replay answered %d questions before its pool ran out, want the copy's 2 open ones in each of 10 replicas", answered)
	}
	options := []map[string]string{{"label": "Yes", "description": "Go on"}, {"label": "No", "description": "Stop"}}
	editTestOK(t, c.handler, http.MethodPost, "/api/v1/issues/ED-1/asks", "", map[string]any{"question": "Which drain runs next?", "urgency": "low",
		"options": options, "actor": map[string]any{"kind": "session", "id": "ses-writer"}})
	mr.refillTargets(ctx, c.url)
	mr = newMixRun(mr.setup, mr.lg)
	st := &step{cfg: runConfig{rngSeed: 1, duration: time.Second}, lg: newLogger("test", io.Discard), ids: mr.setup.sessionIDs()}
	st.cfg.ep.pg = c.url
	st.mix = newMixRun(mr.setup, st.lg)
	st.mix.ids = st.ids
	st.openWindow(time.Now())
	load, done := st.runMix(ctx, newAPI(c.server.URL, mixAgentToken, 4), &population{requestStream: requestStream})
	testwait.Receive(t, "the run's window to end", done)
	e := st.mix.record(load.recs.snapshot(), nil, nil, mixSocketCounts{}).Entries[0]
	if e.Offered == 0 || e.Sent != 0 || e.Unsent != e.Offered-e.Dropped || !e.Unmeasured {
		t.Errorf("after the pool ran out the window offered %d answers, sent %d, left %d unsent and dropped %d (unmeasured %t), want every arrival offered and unsent",
			e.Offered, e.Sent, e.Unsent, e.Dropped, e.Unmeasured)
	}
}

// TestTheReplaysTargetsAreOnesTheDrawnCredentialWrites: a project that records proven sessions
// takes holders only on a credential that proves its session, and the deployment's shared token,
// like a person who is no member, reads no private project's document, question, result or
// comment. Holder writes on the shared token draw no issue of such a project or of a private one;
// edits, retractions and comment edits on the shared token and a person's answers draw no item of
// a private project, and neither do the answers and retractions drawn as the day's refusals: none
// of forty draws, or of the draws until a once-only pool runs out, names one, and the first three
// that land are answered 2xx. A copy whose only such items are private leaves each of those routes
// with no target, which the plan refuses by name.
func TestTheReplaysTargetsAreOnesTheDrawnCredentialWrites(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	ctx := context.Background()
	for _, p := range []struct{ key, name string }{{"PV", "Proven"}, {"PR", "Private"}} {
		editTestOK(t, c.handler, http.MethodPost, "/api/v1/projects", "alice", map[string]any{"key": p.key, "name": p.name})
		editTestOK(t, c.handler, http.MethodPost, "/api/v1/issues", "alice", map[string]any{"project": p.key, "title": "Hold the line", "spec": "# Spec\n\nThe service reads the queue.\n"})
	}
	editTestOK(t, c.handler, http.MethodPost, "/api/v1/artifacts/"+c.specOf(t, "PR-1")+"/edits", "alice",
		map[string]any{"ops": []map[string]any{{"op": "replace", "find": "reads", "with": "drains"}}})
	writer := map[string]any{"kind": "session", "id": "ses-writer"}
	options := []map[string]string{{"label": "Yes", "description": "Go on"}, {"label": "No", "description": "Stop"}}
	for _, question := range []string{"Which queue is private?", "Which lane is private?"} {
		editTestOK(t, c.handler, http.MethodPost, "/api/v1/issues/PR-1/asks", "", map[string]any{"question": question, "urgency": "low", "options": options, "actor": writer})
	}
	editTestOK(t, c.handler, http.MethodPost, "/api/v1/asks/"+c.value(t, `select min(id::text) from asks where issue_key = 'PR-1'`)+"/answer", "alice",
		map[string]any{"expected_edited_at": nil, "selected": []string{"Yes"}})
	editTestOK(t, c.handler, http.MethodPost, "/api/v1/issues/PR-1/comments", "", map[string]any{"body": "A session's private comment.", "actor": writer})
	for _, session := range []string{"ses-private", "ses-private-retracted"} {
		id := c.value(t, `insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256,
			role, commit_sha, verdict, session, actor) values ('PR-1', 'PR-1', $1::uuid, 'check-1', 1, 'sha', 'tester', repeat('f', 40), 'pass', $2, jsonb_build_object('kind', 'session', 'id', $2::text))
			returning id::text`, c.specOf(t, "PR-1"), session)
		if session != "ses-private-retracted" {
			continue
		}
		if _, err := c.database.Pool.Exec(ctx, `insert into check_result_retractions (result_id, reason, session, actor) values ($1, 'wrong', $2, jsonb_build_object('kind', 'session', 'id', $2::text))`, id, session); err != nil {
			t.Fatal(err)
		}
	}
	for _, stmt := range []string{`update projects set proven_sessions = true where key = 'PV'`, `update projects set visibility = 'private', owner = 'alice' where key = 'PR'`} {
		if _, err := c.database.Pool.Exec(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	rec := copyRecord{Multiple: 1, ProjectSpans: []copyProjectSpan{{Project: "ED", Issues: 3}, {Project: "PV", Issues: 1}, {Project: "PR", Issues: 1}},
		Census: copyCensus{Sizes: copySizes{Copy: copySizeDistributions{IssueBytes: copyDistribution{P50: 100, Max: 1000}}}}}
	private := strings.Split(c.value(t, `select string_agg(id, ',') from (select id::text from artifacts where issue_key = 'PR-1'
		union all select id::text from asks where issue_key = 'PR-1' union all select id::text from comments where issue_key = 'PR-1'
		union all select id::text from check_results where issue_key = 'PR-1') items (id)`), ",")
	names := func(path string) bool {
		return strings.Contains(path, "/PV-") || strings.Contains(path, "/PR-") || slices.ContainsFunc(private, func(id string) bool { return strings.Contains(path, id) })
	}
	const answers, retractions = "POST /api/v1/asks/{id}/answer", "POST /api/v1/results/{id}/retract"
	for _, w := range []struct {
		mount, caller  string
		refusals, once bool
	}{
		{answers, mixPersonKind, true, false},
		{retractions, accesslog.KindSession, true, false},
		{"PUT /api/v1/issues/{key}/role-holders", accesslog.KindSession, false, false},
		{"POST /api/v1/artifacts/{id}/edits", accesslog.KindSession, false, false},
		{answers, mixPersonKind, false, true},
		{retractions, accesslog.KindSession, false, true},
		{"PATCH /api/v1/comments/{id}", accesslog.KindSession, false, false},
	} {
		statuses := landing
		if w.refusals {
			statuses = refused
		}
		mr, d := c.drawerOn(t, mixDocument{Schema: mixSchema, Routes: []mixRoute{targetRoute(w.mount, w.caller, statuses)}}, rec)
		r := rand.New(rand.NewPCG(5, 7))
		for i := range 40 {
			req, ok := d.draw(r)
			if !ok && w.once && i > 0 {
				break
			}
			if !ok {
				t.Fatalf("draw %d of %s found no target", i+1, w.mount)
			}
			if names(req.path) {
				t.Fatalf("draw %d of %s (a refusal: %t) as %s names %s, which the credential cannot write", i+1, w.mount, w.refusals, cmpWho(req), req.path)
			}
			if i >= 3 || w.refusals {
				continue
			}
			if status := c.send(t, mr, req); status/100 != 2 {
				t.Fatalf("draw %d, %s %s, was answered %d", i+1, req.method, req.path, status)
			}
		}
	}
	if _, err := c.database.Pool.Exec(ctx, `update projects set visibility = 'private', owner = 'alice' where key = 'ED'`); err != nil {
		t.Fatal(err)
	}
	mounts := []string{"POST /api/v1/artifacts/{id}/edits", answers, retractions, "PATCH /api/v1/comments/{id}"}
	var routes []mixRoute
	for _, mount := range mounts {
		routes = append(routes, targetRoute(mount, accesslog.KindSession, landing))
	}
	_, err := prepareAsTheRunDoes(t, c.database, mixDocument{Schema: mixSchema, Routes: routes}, rec)
	for _, mount := range mounts {
		if err == nil || !strings.Contains(err.Error(), mount) || !strings.Contains(err.Error(), mixTargetSpecs[mount].what) {
			t.Errorf("a copy whose items of %s are all private planned it with %v, want a refusal naming the route and its target", mount, err)
		}
	}
}

// TestTheReplaysApprovalRequestsAskOfDocumentsNotYetApproved: a request for approval of a document
// a person approved at its newest version is answered 200 and opens no ask, and one of a document
// whose request waits on a person changes nothing; so the replay draws a document nobody approved
// at its newest version and no open request names, once. With two of the copy's three specs
// approved, the first of twelve draws opens an ask of the third, and the rest go out on no item.
// The controls are a request of an approved spec, answered 200 with no ask, and the request the
// replay drew sent again, which opens no ask.
func TestTheReplaysApprovalRequestsAskOfDocumentsNotYetApproved(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	var approved []string
	for _, key := range []string{"ED-1", "ED-2"} {
		doc := c.specOf(t, key)
		editTestOK(t, c.handler, http.MethodPost, "/api/v1/artifacts/"+doc+"/reviews", "bob", map[string]any{"state": "approved"})
		approved = append(approved, doc)
	}
	const route = "/api/v1/artifacts/{id}/approval-requests"
	asks := `select count(*)::text from asks where kind = 'approval' and approval->>'artifact_id' = $1`
	mr, d := c.drawer(t, http.MethodPost, route, accesslog.KindSession, landing)
	r := rand.New(rand.NewPCG(5, 7))
	var sent []mixRequest
	for i := range 12 {
		req, ok := d.draw(r)
		if !ok {
			continue
		}
		id := pathID(route, req.path)
		before := c.value(t, asks, id)
		status := c.send(t, mr, req)
		if after := c.value(t, asks, id); status/100 != 2 || after == before {
			t.Errorf("request %d, POST %s (an approved spec: %t), was answered %d and left %s asks of the document, want 2xx and a new ask", i+1, req.path, slices.Contains(approved, id), status, after)
		}
		sent = append(sent, req)
	}
	if len(sent) != 1 {
		t.Fatalf("twelve draws sent %d requests, want one, of the spec nobody approved", len(sent))
	}
	again := sent[0]
	before := c.value(t, asks, pathID(route, again.path))
	status := c.send(t, mr, again)
	if after := c.value(t, asks, pathID(route, again.path)); after != before {
		t.Errorf("the control POST %s sent again was answered %d and moved its asks from %s to %s, want none", again.path, status, before, after)
	}
	control := again
	control.path = strings.Replace(route, "{id}", approved[0], 1)
	status = c.send(t, mr, control)
	if n := c.value(t, asks, approved[0]); status != http.StatusOK || n != "0" {
		t.Errorf("the control POST %s was answered %d and left %s asks, want 200 and none", control.path, status, n)
	}
}

// TestTheReplaysCommentEditKeepsACredentialThatCarriesItsAuthor: a session's comment edit the day
// made on a personal token goes out on that token, naming the comment's author session in its
// body, and lands: the request the run sends carries the personal token, and the server records
// the edit as the author session of the token's person. The control is the credential the replay
// sent before for every matched session edit, the shared token, which the server also takes but
// records with no person.
func TestTheReplaysCommentEditKeepsACredentialThatCarriesItsAuthor(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	ctx := context.Background()
	personal, err := newMixOpaqueToken("dsp_")
	if err != nil {
		t.Fatal(err)
	}
	owner := c.value(t, `select email from people order by email limit 1`)
	if err := storeMixPersonalToken(ctx, c.database.Pool, owner, personal); err != nil {
		t.Fatal(err)
	}
	presented := make(chan string, 1)
	wire := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case presented <- r.Header.Get("Authorization"):
		default:
		}
		c.handler.ServeHTTP(w, r)
	}))
	t.Cleanup(wire.Close)
	route := targetRoute("PATCH /api/v1/comments/{id}", accesslog.KindSession, landing)
	route.Peers.Credentials = map[string]mixCount{accesslog.KindToken: {Requests: 1000}}
	mr, d := c.drawerFor(t, route)
	mr.setup.credentials = mixCredentials{accesslog.KindToken: &callerCredential{token: personal}}
	req, ok := d.draw(rand.New(rand.NewPCG(3, 9)))
	if !ok {
		t.Fatal("the replay drew no comment to edit")
	}
	actor, _ := req.body.(map[string]any)["actor"].(map[string]any)
	author, _ := actor["id"].(string)
	state := `select body from comments where id = $1::uuid`
	id := pathID("/api/v1/comments/{id}", req.path)
	before := c.value(t, state, id)
	recs := newCollector[reqRec](1)
	mr.send(ctx, newAPI(wire.URL, mixAgentToken, 1), req, true, &requestLoad{recs: recs})
	sent := recs.snapshot()
	if len(sent) != 1 || sent[0].status/100 != 2 || c.value(t, state, id) == before {
		t.Fatalf("PATCH %s as %s was answered %+v and left the comment %q", req.path, author, sent, c.value(t, state, id))
	}
	if got := <-presented; got != "Bearer "+personal {
		t.Errorf("PATCH %s went out with Authorization %.20q, want the personal token its line named", req.path, got)
	}
	recorded := c.value(t, `select actor->>'id' || ' ' || coalesce(actor->>'owner', '') from events where type = 'comment.edited' order by id desc limit 1`)
	if want := author + " " + owner; author == "" || recorded != want {
		t.Errorf("the server recorded the edit as %q, want the author session and the token's person %q", recorded, want)
	}
}

func (c targetCopy) specOf(t *testing.T, key string) string {
	t.Helper()
	return c.value(t, `select id::text from artifacts where issue_key = $1 and is_primary`, key)
}

func (c targetCopy) editSpecs(t *testing.T, keys ...string) {
	t.Helper()
	for _, key := range keys {
		editTestOK(t, c.handler, http.MethodPost, "/api/v1/artifacts/"+c.specOf(t, key)+"/edits", "alice",
			map[string]any{"ops": []map[string]any{{"op": "replace", "find": "reads", "with": "drains"}}})
	}
}

// TestTheReplaysTargetsKeepTheMixsSpread: a write keeps the weight the day gave each item it named
// and spreads the rest of the day's writes over as many items as the day named beside them. With
// ED-1's spec at 30% of the day's edits and two more documents in the day, ED-1's spec takes 30%
// of 3,000 drawn edits and two other documents the rest; with one more document in the day, the
// rest goes to one. A version read keeps its document's weight the same way.
func TestTheReplaysTargetsKeepTheMixsSpread(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	c.editSpecs(t, "ED-2", "ED-3")
	top := c.specOf(t, "ED-1")
	edits := targetRoute("POST /api/v1/artifacts/{id}/edits", accesslog.KindSession, landing)
	versions := readRoute(http.MethodGet, "/api/v1/artifacts/{id}/versions/{number}", 1000)
	for _, w := range []struct {
		route          mixRoute
		weight         float64
		distinct, rest int
	}{
		{edits, 0.3, 3, 2},
		{edits, 0.3, 2, 1},
		{versions, 0.8, 2, 1},
	} {
		w.route.Keys = []mixKeySpread{{Hole: "id", Top: []mixKeyWeight{{Key: top, Weight: w.weight}}, Distinct: w.distinct, RestWeight: 1 - w.weight}}
		_, d := c.drawerFor(t, w.route)
		r := rand.New(rand.NewPCG(5, 7))
		const draws = 3000
		named := map[string]int{}
		for range draws {
			req, _ := d.draw(r)
			named[strings.Split(req.path, "/")[4]]++
		}
		share := float64(named[top]) / draws
		delete(named, top)
		if share < w.weight-0.03 || share > w.weight+0.03 || len(named) != w.rest {
			t.Errorf("%s %s with ED-1's spec at %.0f%% of a day of %d documents drew it in %.3f of %d draws and %d other documents %v, want %d",
				w.route.Method, w.route.Route, 100*w.weight, w.distinct, share, draws, len(named), named, w.rest)
		}
	}
}

// TestTheReplaysDocumentPoolsTakeTheServersLiveDocuments: a document whose deletion a restore
// undid keeps a deletion row with no mark and is live; a deleted document (a marked row) and a
// retired one are not. Of three documents of two versions, the edit pool holds the restored one
// alone.
func TestTheReplaysDocumentPoolsTakeTheServersLiveDocuments(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	c.editSpecs(t, "ED-2", "ED-3")
	retired, restored, deleted := c.specOf(t, "ED-1"), c.specOf(t, "ED-2"), c.specOf(t, "ED-3")
	for _, stmt := range []struct{ sql, id string }{
		{`insert into artifact_retirements (artifact_id) values ($1::uuid)`, retired},
		{`insert into artifact_deletions (artifact_id, delete_count) values ($1::uuid, 1)`, restored},
		{`insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count) values ($1::uuid, now(), '{"kind":"user","id":"alice"}', 1)`, deleted},
	} {
		if _, err := c.database.Pool.Exec(context.Background(), stmt.sql, stmt.id); err != nil {
			t.Fatal(err)
		}
	}
	held := c.value(t, `select coalesce(string_agg(t.id, ','), '') from (`+mixTargetSpecs["POST /api/v1/artifacts/{id}/edits"].held+`) t(id, person, session, extra)`)
	if held != restored {
		t.Errorf("the edit pool holds %q, want the restored document %s alone (retired %s, deleted %s)", held, restored, retired, deleted)
	}
}

func serversClauses(t *testing.T) mixListText {
	t.Helper()
	document := func(alias string) string {
		return liveDocumentSQL(alias) + ` and ` + alias + `.session_id is null and ` + access.DocumentClause(alias, mixSharedTokenViewer) + ` and ` + outsideProbeProjects(alias+".project_key")
	}
	served := strings.NewReplacer(
		mixSharedTokenIssue, access.ProjectClause("i.project_key", mixSharedTokenViewer)+` and `+outsideProbeProjects("i.project_key"),
		mixSharedTokenAsk, access.ItemOwnerClause("k.issue_key", "k.artifact_id", mixSharedTokenViewer)+` and `+outsideProbeItems("k"),
		mixSharedTokenComment, access.ItemOwnerClause("c.issue_key", "c.artifact_id", mixSharedTokenViewer)+` and `+outsideProbeItems("c"),
		mixSharedTokenResult, access.IssueProjectClause("r.issue_key", mixSharedTokenViewer)+` and `+outsideProbeProjects("split_part(r.issue_key, '-', 1)")+
			` and (r.check_issue_key is null or `+access.IssueProjectClause("r.check_issue_key", mixSharedTokenViewer)+`)`,
		mixVisibleDocument("a"), document("a"), mixVisibleDocument("b"), document("b"))
	return func(list string) string {
		text := served.Replace(list)
		if strings.Contains(text, mixReadable) {
			t.Errorf("the list still names the readable projects beside the server's clauses:\n%s", text)
		}
		return text
	}
}

func TestTheReplaysListsHoldTheItemsTheServerShowsTheSharedToken(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	ctx := context.Background()
	for _, key := range []string{"PR", probeProjectA} {
		editTestOK(t, c.handler, http.MethodPost, "/api/v1/projects", "alice", map[string]any{"key": key, "name": "Project " + key})
	}
	c.exec(t, `
		insert into issues (key, project_key, number, title, status, created_by, rank)
			select key, split_part(key, '-', 1), split_part(key, '-', 2)::integer, 'Issue ' || key, 'triage', '{"kind":"user","id":"alice"}'::jsonb, 'm' || (900 + n)
			from unnest(array['ED-9', 'PR-1', 'PROBEA-1']) with ordinality made(key, n);
		insert into artifacts (project_key, session_id, slug, name, kind, created_by)
			select project, session, slug, slug || '.md', 'doc', '{"kind":"user","id":"alice"}'::jsonb
			from (values ('ED', null, 'charter'), ('ED', null, 'binned'), ('ED', null, 'gone'), ('PR', null, 'secret'), ('PROBEA', null, 'probe'),
				(null, 'ses-open', 'open'), (null, 'ses-shut', 'shut')) made(project, session, slug);
		insert into artifact_versions (artifact_id, number, markdown, authors) select id, 1, 'Text.', '[]'::jsonb from artifacts where issue_key is null;
		insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
			select id, now(), '{"kind":"user","id":"alice"}'::jsonb, 1 from artifacts where slug = 'binned';
		insert into comments (issue_key, artifact_id, author, body)
			select null, id, created_by, slug from artifacts where issue_key is null
			union all select key, null, created_by, key from issues where number in (1, 9) and key <> 'ED-1';
		insert into comments (issue_key, author, body, deleted_at) values ('ED-1', '{"kind":"user","id":"alice"}', 'withdrawn', now());
		insert into asks (issue_key, artifact_id, author, question)
			select null, id, created_by, slug from artifacts where issue_key is null
			union all select key, null, created_by, key from issues where number in (1, 9) and key <> 'ED-1';
		insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, session, actor)
			select r.issue, r.holder, a.id, 'check-1', 1, 'sha', 'tester', lpad(r.n::text, 40, '0'), 'pass', 'ses-recorder', '{"kind":"session","id":"ses-recorder"}'::jsonb
			from (values (1, 'ED-2', 'ED-1'), (2, 'ED-2', 'PR-1'), (3, 'PR-1', 'ED-1'), (4, 'PROBEA-1', 'PROBEA-1'), (5, 'ED-2', 'PROBEA-1'), (6, 'ED-9', 'ED-1'), (7, 'ED-1', 'ED-9')) r(n, issue, holder)
			join artifacts a on a.issue_key = 'ED-1' and a.is_primary;
		insert into session_projects_filled default values on conflict do nothing;
		insert into session_projects (session_id, project_key) values ('ses-open', 'ED') on conflict do nothing;
		insert into session_owners (session_id, login) values ('ses-open', 'bob') on conflict do nothing`)
	c.exec(t, `update projects set visibility = 'private', owner = 'alice' where key = 'PR'`)
	if err := pgx.BeginFunc(ctx, c.database.Pool, func(tx pgx.Tx) error {
		for _, statement := range []string{`set local session_replication_role = replica`, `delete from artifacts where slug = 'gone'`, `delete from issues where key = 'ED-9'`} {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, c.url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	session, err := readMixListText(ctx, conn)
	if err != nil {
		t.Fatal(err)
	}
	servers := serversClauses(t)
	read := func(list string, text mixListText) []mixTarget {
		t.Helper()
		rows, err := readMixTargets(ctx, conn, list, "", func(target *mixTarget, extra string) error {
			target.key = extra
			return nil
		}, nil, mixPoolLimit, mixReplicaForm{multiple: 1, listText: text})
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	for _, mount := range sortedKeys(mixTargetSpecs) {
		for what, list := range map[string]string{"targets": mixTargetSpecs[mount].held, "refused targets": mixTargetSpecs[mount].refused} {
			if list == "" {
				continue
			}
			want := read(list, servers)
			for form, text := range map[string]mixListText{"the list session": session, "a session of its own": nil} {
				if got := read(list, text); !reflect.DeepEqual(got, want) {
					t.Errorf("the %s of %s are %+v in %s, and %+v by the server's clauses", what, mount, got, form, want)
				}
			}
		}
	}
	var ids []string
	for _, target := range read(mixTargetSpecs["PATCH /api/v1/comments/{id}"].held, session) {
		ids = append(ids, target.id)
	}
	const shown = "binned, charter, open"
	if got := c.value(t, `select coalesce(string_agg(body, ', ' order by body), '') from comments where id::text = any($1) and body not like 'A %'`, ids); got != shown {
		t.Errorf("beside those the copy held before, the replay edits the comments %q, want %q", got, shown)
	}

	s, err := planMixSetup(mixReplayOptions{rate: 1, sessions: 1, hour: mixHourDay, rngSeed: 7},
		mixDocument{Schema: mixSchema, Routes: []mixRoute{targetRoute("POST /api/v1/issues/{key}/asks", mixPersonKind, map[string]float64{"2xx": 1000})}}, "",
		copyRecord{Multiple: 1, ProjectSpans: []copyProjectSpan{{Project: "ED", Issues: 9}, {Project: "PR", Issues: 1}, {Project: probeProjectA, Issues: 1}}}, "", dryMixPools(16))
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]int{}
	s.listed = func(name string, rows int, _ time.Duration) { listed[name] = rows }
	pools, err := loadMixPools(ctx, c.url, s)
	if err != nil {
		t.Fatal(err)
	}
	open := strings.Split(c.value(t, servers(`select string_agg(i.key, ',' order by md5(i.key)) from public.issues i where i.closed_at is null and `+mixSharedTokenIssue)), ",")
	if want := map[string][]string{"ED": open}; len(open) != 3 || !reflect.DeepEqual(pools.openSources, want) || listed["the open issues"] != len(open) {
		t.Errorf("the open issues are %v of %d rows logged, want the three of %v", pools.openSources, listed["the open issues"], want)
	}
}

func TestTheReplayLogsEachListThatItReads(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	key := mixKeySpread{Hole: "key", Top: []mixKeyWeight{{Key: "ED-1", Weight: 1}}, Distinct: 1}
	s, err := planMixSetup(mixReplayOptions{rate: 1, sessions: 1, hour: mixHourDay, rngSeed: 7},
		mixDocument{Schema: mixSchema, Routes: []mixRoute{
			readRoute(http.MethodGet, "/api/v1/issues/{key}/handoffs/{phase}", 1000, key),
			readRoute(http.MethodGet, "/api/v1/artifacts/{id}/blocks/{block_id}", 1000),
			readRoute(http.MethodGet, "/api/v1/artifacts/{id}/changes", 1000),
			readRoute(http.MethodGet, "/api/v1/deploys", 1000),
			targetRoute("POST /api/v1/deploys", mixPersonKind, map[string]float64{"2xx": 1000}),
		}}, "", copyRecord{Multiple: 1, ProjectSpans: []copyProjectSpan{{Project: "ED", Issues: 9}}}, "", dryMixPools(16))
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]int{}
	s.listed = func(name string, _ int, _ time.Duration) { listed[name]++ }
	if _, err := loadMixPools(t.Context(), c.url, s); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"the handoff phases", "the document blocks", "the documents of two versions", "the deployed repositories", "the deployed programs with live checks"} {
		if listed[name] != 1 {
			t.Errorf("the list of %s is logged %d times, want once: %v", name, listed[name], sortedKeys(listed))
		}
	}
}

func TestReplayDirectPersonalCommentEditsKeepTheirTokenOwner(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	ctx := context.Background()
	var minted struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(editTestOK(t, c.handler, http.MethodPost, "/api/v1/me/agent-tokens", "alice",
		map[string]any{"name": "direct replay", "scopes": []string{"person"}}), &minted); err != nil {
		t.Fatal(err)
	}
	route := targetRoute("PATCH /api/v1/comments/{id}", accesslog.KindToken, landing)
	rec := copyRecord{Multiple: 1, ProjectSpans: []copyProjectSpan{{Project: "ED", Issues: 3}}}
	o := mixReplayOptions{rate: 1, sessions: 1, hour: mixHourDay}
	doc := mixDocument{Schema: mixSchema, Routes: []mixRoute{route}}
	s, err := planMixSetup(o, doc, "", rec, "", dryMixPools(16))
	if err != nil {
		t.Fatal(err)
	}
	s.credentials = mixCredentials{accesslog.KindToken: {token: minted.Token}}
	load := func() *mixDrawer {
		pools, err := loadMixPools(ctx, c.url, s)
		if err != nil {
			t.Fatal(err)
		}
		planned, err := planMixSetup(o, doc, "", rec, "", pools)
		if err != nil {
			t.Fatal(err)
		}
		planned.credentials = s.credentials
		return newMixDrawer(planned, []string{traceSession}, 7159, func() int64 { return 1 })
	}
	d := load()
	req, ok := d.draw(rand.New(rand.NewPCG(3, 9)))
	if !ok || req.caller != accesslog.KindToken || req.credential != accesslog.KindToken || req.who.person != "" {
		t.Fatalf("direct-token edit changed its wire identity: %+v, held %t", req, ok)
	}
	id := pathID(route.Route, req.path)
	if author := c.value(t, `select author->>'id' from comments where id = $1::uuid`, id); author != "alice" {
		t.Fatalf("direct-token edit selected %s's comment, want alice's", author)
	}
	if _, named := req.body.(map[string]any)["actor"]; named {
		t.Fatalf("direct-token edit invented a session actor: %+v", req.body)
	}
	before := c.value(t, `select body from comments where id = $1::uuid`, id)
	presented := make(chan [2]string, 1)
	wire := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		presented <- [2]string{r.Header.Get("Authorization"), r.Header.Get("X-Dispatch-User")}
		c.handler.ServeHTTP(w, r)
	}))
	t.Cleanup(wire.Close)
	c.server = wire
	if code := c.send(t, newMixRun(d.s, newLogger("test", io.Discard)), req); code/100 != 2 {
		t.Fatalf("direct-token edit answered %d", code)
	}
	if headers := <-presented; headers != [2]string{"Bearer " + minted.Token, ""} {
		t.Fatalf("direct-token edit changed its presented identity: bearer present %t, person %q", headers[0] == "Bearer "+minted.Token, headers[1])
	}
	if after := c.value(t, `select body from comments where id = $1::uuid`, id); after == before {
		t.Fatal("direct-token edit changed no comment")
	}
	editTestOK(t, c.handler, http.MethodPost, "/api/v1/issues/ED-1/comments", "bob", map[string]any{"body": "Another person's comment."})
	if _, err := c.database.Pool.Exec(ctx, `update comments set deleted_at = now() where author->>'id' = 'alice'`); err != nil {
		t.Fatal(err)
	}
	if req, ok := load().draw(rand.New(rand.NewPCG(3, 9))); ok || req.credential != accesslog.KindToken {
		t.Fatalf("missing token-owner comment became another author's write: %+v, held %t", req, ok)
	}
}

func TestReplayRefusedGateDoesNotAdvanceItsSuccessTransition(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	if _, err := c.database.Pool.Exec(context.Background(), `update issues set closed_at = now() where key <> 'ED-1'`); err != nil {
		t.Fatal(err)
	}
	route := targetRoute("PUT /api/v1/issues/{key}/design-gates", accesslog.KindSession, landing)
	route.Keys = []mixKeySpread{spreadOf("key", []string{"ED-1"})}
	mr, d := c.drawerFor(t, route)
	r := rand.New(rand.NewPCG(5, 7))
	for i, statuses := range []map[string]float64{landing, refused, landing} {
		d.s.entries[0].source.Statuses = statuses
		req, ok := d.draw(r)
		if !ok || req.path != "/api/v1/issues/ED-1/design-gates" {
			t.Fatalf("draw %d lost the pinned gate: %+v, held %t", i, req, ok)
		}
		before := c.value(t, `select count(*)::text from design_gate_changes where issue = 'ED-1'`)
		code := c.send(t, mr, req)
		after := c.value(t, `select count(*)::text from design_gate_changes where issue = 'ED-1'`)
		if i == 1 {
			if code/100 != 4 || after != before {
				t.Fatalf("refused gate answered %d and changed %s to %s", code, before, after)
			}
		} else if code != http.StatusOK || after == before {
			t.Fatalf("success %d answered %d and changed %s to %s, want a new transition", i, code, before, after)
		}
	}
}

func TestReplayRefusedResultCannotNameALegalStoredCheck(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	writer := sessionActor("ses-writer")
	content := strings.ReplaceAll(resultCheckDocument, "#c1", "#lgm-no-such-check")
	editTestOK(t, c.handler, http.MethodPost, "/api/v1/issues/ED-1/artifacts", "", map[string]any{
		"name": "verification.md", "content": content, "actor": writer,
	})
	editTestOK(t, c.handler, http.MethodPost, "/api/v1/issues/ED-1/results", "", map[string]any{
		"check": "lgm-no-such-check", "commit": strings.Repeat("ab", 20), "verdict": "pass",
		"negative_control": "Drop the route: the read answers 404.", "observed": "The read answered 200.", "actor": writer,
	})
	for _, route := range []string{"/api/v1/issues/{key}/results", "/api/v1/issues/{key}/results/dry-run"} {
		mr, req := c.drawn(t, http.MethodPost, route, accesslog.KindSession, refused)
		before := c.value(t, `select count(*)::text from check_results`)
		if code := c.send(t, mr, req); code/100 != 4 {
			t.Fatalf("intended refusal %s answered %d", req.path, code)
		}
		if after := c.value(t, `select count(*)::text from check_results`); after != before {
			t.Fatalf("intended refusal recorded a result: %s became %s", before, after)
		}
	}
}

func withRole(t *testing.T, dsn, role string) string {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("role", role)
	u.RawQuery = q.Encode()
	return u.String()
}

// Each node names its issue, and each approval request its documents, in a JSON column. The reads
// that follow these names go over the copy's rows a fixed number of times, under row rules too, where
// PostgreSQL compares an index only with a plain value.
func TestTheRowsThatAJSONColumnNamesAreFoundInAFixedNumberOfPasses(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	writeWorkflowCopy(t, c)
	editTestOK(t, c.handler, http.MethodPost, "/api/v1/artifacts/"+c.specOf(t, "ED-1")+"/approval-requests", "", map[string]any{
		"summary": "Approve the spec.", "actor": map[string]any{"kind": "session", "id": "ses-writer"}})
	c.exec(t, `
		insert into issues (key, project_key, number, title, status, created_by, rank)
			select 'ED-' || (1000 + n), 'ED', 1000 + n, 'Bulk issue ' || n, 'triage', '{"kind":"user","id":"alice"}', 'm' || (1000 + n) from generate_series(1, 800) n;
		insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			select made.kind, md5(made.kind || n)::uuid::text, replace(w.supertag, w.kind, made.kind), w.visibility, w.state,
				w.attributes || jsonb_build_object('issue', 'ED-' || (1000 + n), 'task', 'bulk', 'generation', n), w.made_at, w.made_by, w.source_event
			from (values ('plan', '`+workflowDefaultPlan+`'), ('step', '`+workflowEndedStep+`'), ('attestation', '`+workflowDefaultPlan+`')) made(kind, like_id)
			join workflow_nodes w on w.id = made.like_id cross join generate_series(1, 800) n;
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			select 'ED-' || (1 + n % 3), 'ED', 'bulk-' || n, 'bulk-' || n || '.md', 'doc', '{"kind":"user","id":"alice"}' from generate_series(1, 1600) n;
		insert into artifact_versions (artifact_id, number, markdown, authors)
			select a.id, 1, 'Bulk text.', '[]' from artifacts a where a.slug like 'bulk-%';
		insert into asks (issue_key, author, question, options, kind, approval)
			select a.issue_key, k.author, 'Bulk request.', k.options, k.kind, k.approval || jsonb_build_object('artifact_id', a.id,
				'documents', jsonb_build_array(k.approval->'documents'->0 || jsonb_build_object('artifact_id', a.id)))
			from asks k join artifacts a on a.slug like 'bulk-%' and split_part(a.slug, '-', 2)::integer > 800 where k.kind = 'approval';
		analyze issues; analyze workflow_nodes; analyze artifacts; analyze artifact_versions; analyze asks`)
	// The access rule calls functions that the migrations let the server's own role alone call.
	c.exec(t, `grant execute on all functions in schema public to pg_read_all_data`)
	const written = 800 + 3*800 + 1600 + 1600 + 800
	for _, mount := range []string{"PUT /api/v1/issues/{key}/plans/{id}", "PUT /api/v1/issues/{key}/steps/{id}", "PUT /api/v1/issues/{key}/steps/{id}/commit-set",
		"PUT /api/v1/issues/{key}/attestations/{generation}/{task}/{attester}/{place}", "POST /api/v1/artifacts/{id}/approval-requests"} {
		var rows []mixTarget
		c.readsAtMost(t, mount, 30*written, func(conn *pgx.Conn) (err error) {
			rows, err = readMixTargets(context.Background(), conn, mixTargetSpecs[mount].held, "", nil, nil, mixPoolLimit, mixReplicaForm{multiple: 1})
			return err
		})
		if len(rows) < 800 {
			t.Errorf("%s holds %d targets, want each of the 800 written here", mount, len(rows))
		}
		underRowRules := c
		underRowRules.url = withRole(t, c.url, "pg_read_all_data")
		var same []mixTarget
		underRowRules.readsAtMost(t, mount+" for a login under row rules", 30*written, func(conn *pgx.Conn) (err error) {
			same, err = readMixTargets(context.Background(), conn, mixTargetSpecs[mount].held, "", nil, nil, mixPoolLimit, mixReplicaForm{multiple: 1})
			return err
		})
		if len(same) != len(rows) {
			t.Errorf("%s holds %d targets for a login under row rules, and %d for the tables' owner", mount, len(same), len(rows))
		}
	}
	if requested := c.value(t, `select count(*)::text from asks where kind = 'approval' and state = 'open'`); requested != "801" {
		t.Errorf("the copy holds %s open approval requests, want 801", requested)
	}
}

var mixRecordedChecksByResult = `select r.issue_key, '', '', jsonb_agg(jsonb_build_object('check', r.check_block_id, 'issue', a.issue_key, 'document', a.slug,
		'commit', r.commit_sha, 'negative_control', r.negative_control, 'verdict', r.verdict, 'failed', r.failed, 'skipped', r.skipped,
		'excluded', r.excluded) order by r.created_at, r.id)::text
	from public.check_results r join public.artifacts a on a.id = r.check_artifact_id
	where r.session <> '' and ` + mixVerificationDocument + ` and ` + mixLiveDocument + ` and ` + mixSharedTokenResult + `
		and (a.issue_key = r.issue_key or a.issue_key in (with recursive above(key) as (
			select parent_key from public.issues where key = r.issue_key union select i.parent_key from above join public.issues i on i.key = above.key) select key from above))
		and exists (select 1 from public.document_blocks d where d.artifact_id = a.id and d.block_id = r.check_block_id and d.type = 'check')
		and not exists (select 1 from public.issues i where i.key in (r.issue_key, r.check_issue_key) and i.closed_at is not null)
	group by r.issue_key`

func TestTheRecordedChecksAreTheSameJudgedOnceForADocumentAsForEachResult(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	writer := map[string]any{"kind": "session", "id": "ses-writer"}
	editTestOK(t, c.handler, http.MethodPost, "/api/v1/projects", "alice", map[string]any{"key": "PR", "name": "Private"})
	for _, issue := range [][2]string{{"ED", "Hold the line"}, {"ED", "Count every parcel"}, {"PR", "Paint a fence"}} {
		editTestOK(t, c.handler, http.MethodPost, "/api/v1/issues", "alice", map[string]any{"project": issue[0], "title": issue[1], "spec": "# Spec\n\nThe service reads the queue.\n"})
	}
	editTestOK(t, c.handler, http.MethodPatch, "/api/v1/issues/ED-4", "alice", map[string]any{"parent": "ED-1"})
	twoChecks := resultCheckDocument + "\n" + strings.ReplaceAll(resultCheckDocument, "#c1", "#c2")
	for _, key := range []string{"ED-1", "ED-2", "ED-3", "ED-4", "ED-5", "PR-1"} {
		editTestOK(t, c.handler, http.MethodPost, "/api/v1/issues/"+key+"/artifacts", "", map[string]any{"name": "verification.md", "content": twoChecks, "actor": writer})
	}
	editTestOK(t, c.handler, http.MethodPost, "/api/v1/issues/ED-1/artifacts", "", map[string]any{"name": "notes.md", "content": resultCheckDocument, "actor": writer})
	for i, r := range []struct{ issue, checkIssue, owner, name, block, verdict, session string }{
		{"ED-1", "ED-1", "ED-1", "verification.md", "c1", "fail", "ses-a"},
		{"ED-4", "ED-4", "ED-4", "verification.md", "c1", "pass", "ses-a"},
		{"ED-1", "ED-1", "ED-1", "verification.md", "c2", "pass", "ses-a"},
		{"ED-1", "ED-1", "ED-1", "verification.md", "c1", "pass", "ses-b"},
		{"ED-4", "ED-1", "ED-1", "verification.md", "c1", "pass", "ses-a"},
		{"ED-4", "ED-4", "ED-1", "verification.md", "c2", "pass", "ses-b"},
		{"ED-1", "ED-1", "ED-1", "verification.md", "c1", "fail", ""},
		{"ED-1", "ED-1", "ED-1", "verification.md", "gone", "fail", "ses-a"},
		{"ED-1", "ED-1", "ED-1", "notes.md", "c1", "fail", "ses-a"},
		{"ED-1", "ED-5", "ED-1", "verification.md", "c1", "fail", "ses-a"},
		{"ED-1", "PR-1", "ED-1", "verification.md", "c1", "fail", "ses-a"},
		{"ED-1", "ED-2", "ED-2", "verification.md", "c1", "fail", "ses-a"},
		{"ED-3", "ED-3", "ED-3", "verification.md", "c1", "fail", "ses-a"},
		{"ED-5", "ED-5", "ED-5", "verification.md", "c1", "fail", "ses-a"},
		{"PR-1", "PR-1", "PR-1", "verification.md", "c1", "fail", "ses-a"},
	} {
		c.exec(t, `insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, session, actor, created_at)
			values ($1, $2, $3::uuid, $4, 1, 'sha', 'tester', lpad($5, 40, '0'), $6, $7, '{"kind":"session","id":"ses-writer"}', now() + make_interval(secs => $5::integer))`,
			r.issue, r.checkIssue, c.document(t, r.owner, r.name), r.block, fmt.Sprint(i+1), r.verdict, r.session)
	}
	c.exec(t, `insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count) values ($1::uuid, now(), '{"kind":"user","id":"alice"}', 1)`, c.document(t, "ED-3", "verification.md"))
	c.exec(t, `update issues set status = 'done', closed_at = now() where key = 'ED-5'`)
	c.exec(t, `update projects set visibility = 'private', owner = 'alice' where key = 'PR'`)
	rows := func(list string) string {
		return c.value(t, `select coalesce(string_agg(l.key || ' ' || l.checks, E'\n' order by l.key), '') from (`+list+`) l(key, person, session, checks)`)
	}
	got, byResult := rows(mixRecordedChecks), rows(mixRecordedChecksByResult)
	if got != byResult {
		t.Errorf("the list judged once for each document:\n%s\nthe list judged for each result:\n%s", got, byResult)
	}
	named := c.value(t, `select string_agg(l.key || ' ' || (r->>'issue') || '#' || (r->>'check') || ' ' || ltrim(r->>'commit', '0') || ' ' || (r->>'verdict'), ', ' order by l.key, n)
		from (`+mixRecordedChecks+`) l(key, person, session, checks), jsonb_array_elements(l.checks::jsonb) with ordinality e(r, n)`)
	if want := "ED-1 ED-1#c1 1 fail, ED-1 ED-1#c2 3 pass, ED-1 ED-1#c1 4 pass, ED-4 ED-4#c1 2 pass, ED-4 ED-1#c1 5 pass, ED-4 ED-1#c2 6 pass"; named != want {
		t.Errorf("the recorded checks are %s, want %s", named, want)
	}
}
