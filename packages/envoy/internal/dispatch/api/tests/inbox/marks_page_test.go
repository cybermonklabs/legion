//go:build testhooks

package inbox_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func marksListed(t *testing.T, send func(method, path string, body any) *httptest.ResponseRecorder, query string) (marks []string, total int) {
	t.Helper()
	page := apitest.DecodeBody[core.PageForTest[json.RawMessage]](t, apitest.WantStatus(t, "GET /api/v2/me/marks?"+query,
		send(http.MethodGet, "/api/v2/me/marks?"+query, nil), http.StatusOK))
	for _, mark := range page.Items {
		marks = append(marks, string(mark))
	}
	return marks, page.Total
}

func TestAPageOfMarksComesWithoutTheRestOfTheList(t *testing.T) {
	t.Parallel()
	const held, others, limit, offset = 10_000, 3, 50, 4_000
	sent := &storetest.SentStatements{}
	served := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Store: storetest.SentStore(t, storetest.Open(t), sent)})
	rig := seenRig{handler: served.Handler, database: served.Database, deps: served.Deps, agentOf: served.AgentOf}
	apitest.CreateTestProject(t, rig.handler, countsPublicProject, countsPrivateProject)
	either := func(ofPrivate, ofPublic string) string {
		return fmt.Sprintf(`case when n %% 2 = 0 then '%s' else '%s' end`, ofPrivate, ofPublic)
	}
	project, issue := either(countsPrivateProject, countsPublicProject), either(rig.issue(t, countsPrivateProject), rig.issue(t, countsPublicProject))
	targets := fmt.Sprintf(` from generate_series(1, %d) n`, held)
	marks := fmt.Sprintf(` from (select '%[1]s' as login, n from generate_series(1, %[2]d) n
		union all select 'person ' || p, n from generate_series(1, %[3]d) p, generate_series(1, %[2]d) n) marks`, seenReader, held, others)
	agentsOf := map[string]string{countsPrivateProject: "private agent", countsPublicProject: "public agent"}
	storetest.SeedWithoutTriggers(t, rig.database,
		`alter table artifacts disable trigger artifacts_scope_marks`,
		`alter table asks disable trigger asks_scope_marks`,
		`insert into artifacts (id, slug, name, kind, created_by, project_key, subject_project)
			select md5('document ' || n)::uuid, 'd-' || n, 'd-' || n, 'doc', '{"kind":"user","id":"alice"}', `+project+`, `+project+targets,
		`insert into asks (id, issue_key, author, question, project_key)
			select md5('ask ' || n)::uuid, `+issue+`, '{"kind":"user","id":"alice"}', 'Why?', `+project+targets,
		`insert into comments (id, direct_session_id, author, body)
			select md5('message ' || n)::uuid, `+either(agentsOf[countsPrivateProject], agentsOf[countsPublicProject])+`, '{"kind":"user","id":"alice"}', 'Ready?'`+targets,
		`insert into comments (direct_session_id, author, body, reply_to)
			select direct_session_id, jsonb_build_object('kind', 'session', 'id', direct_session_id), 'Yes.', id from comments where direct_session_id is not null`,
		`insert into session_projects (session_id, project_key) values
			('`+agentsOf[countsPrivateProject]+`', '`+countsPrivateProject+`'), ('`+agentsOf[countsPublicProject]+`', '`+countsPublicProject+`')`,
		`insert into session_projects (session_id, project_key) select 'agent ' || n, `+project+targets,
		`insert into session_owners (session_id, login) select session_id, 'alice' from session_projects`,
		`insert into session_projects_filled default values on conflict do nothing`,
		`insert into user_issue_state (login, issue_key, project_key) select login, `+project+` || '-' || (n + 1000), `+project+marks,
		`insert into user_agents (login, session_id, read_through, cleared_before, pinned_at) select login, 'agent ' || n, now(), now(), now()`+marks,
		`insert into user_threads (login, thread_id, kind, agent_session_id, read_through, dismissed_at) select login, md5('message ' || n)::uuid, 'comment', 'agent ' || n, now(), now()`+marks,
		`insert into user_document_reads (login, artifact_id, version, project_key) select login, md5('document ' || n)::uuid, 1, `+project+marks,
		`insert into user_threads (login, thread_id, kind, project_key, read_through, snoozed_until, subject_project) select login, md5('ask ' || n)::uuid, 'ask', `+project+`, now(), now(), `+project+marks)
	tableOf := map[string]string{
		"issue": "user_issue_state", "agent": "user_agents", "document": "user_document_reads",
		"thread": "user_threads", "message": "user_threads", "ask": "user_threads",
	}
	for _, table := range append(slices.Collect(maps.Values(tableOf)), "artifacts", "asks", "comments", "session_projects", "session_owners") {
		apitest.VacuumUntilAllVisible(t, rig.database, table)
	}
	person := func(method, path string, body any) *httptest.ResponseRecorder { return rig.send(t, method, path, body) }
	require := func(when string, send func(method, path string, body any) *httptest.ResponseRecorder, seen, seenAgents int) {
		t.Helper()
		for kind, table := range tableOf {
			seen := seen
			if kind == "agent" {
				seen = seenAgents
			}
			before, reads := sent.StatementCount(), 0
			if page, total := marksListed(t, send, fmt.Sprintf("kind=%s&limit=%d&offset=%d", kind, limit, offset)); len(page) != limit || total != seen {
				t.Errorf("%s, a page of %d %s marks holds %d and a total of %d, want %d and %d", when, limit, kind, len(page), total, limit, seen)
			}
			for _, statement := range sent.StatementsSince(before) {
				if !strings.Contains(statement.SQL, table) {
					continue
				}
				reads++
				if statement.Rows > limit {
					t.Errorf("%s, a page of %d %s marks takes %d rows from the database", when, limit, kind, statement.Rows)
					continue
				}
				plan, raw := apitest.AnalyzeSent(t, rig.database, statement)
				if rows := plan.RowsRead(table); rows > limit {
					t.Errorf("%s, a page of %d %s marks from %d on reads %.0f rows of %s: %s", when, limit, kind, offset, rows, table, raw)
				}
				for _, node := range plan.EveryNode() {
					if entries := node.Loops * (node.Rows + node.RemovedByFilter); node.RelationName == table && entries > held {
						t.Errorf("%s, a page of %d %s marks passes over %.0f entries in %s, where the person holds %d: %s", when, limit, kind, entries, node.Name(), held, raw)
					}
				}
			}
			if reads != 1 {
				t.Errorf("%s, a page of %s marks sends %d statements that name %s, want 1", when, kind, reads, table)
			}
		}
	}
	require("with no private project", person, held, held)
	rig.makePrivate(t)
	require("for a member of the private project", person, held, held)
	require("for their agent in the public project", rig.agentOf(t, seenReader, countsPublicProject), held/2, held/2)
	rig.revoke(t)
	require("for a person outside the private project", person, held/2, held)

	storetest.LetThreadRowsLackAPart(t, rig.database)
	require("where a row may have no part", person, held/2, held)
}

var goneThroughForEachRow = regexp.MustCompile(`ANY \([^"]*?= \(SubPlan \d+\)`)

// TestNoReadOfAgentMarksGoesThroughAListForEachAgent gives Postgres little memory to hash a list in, so that it plans 10,000 marks
// as it plans ten times as many with its own setting. While a project is private, a person outside it and their agent are each
// answered by a statement of their own, and the read of every agent has another one than the page of marks.
func TestNoReadOfAgentMarksGoesThroughAListForEachAgent(t *testing.T) {
	t.Parallel()
	recorder := &storetest.StatementArgsRecorder{}
	served := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Tracer: recorder})
	rig := seenRig{handler: served.Handler, database: served.Database, deps: served.Deps, agentOf: served.AgentOf}
	apitest.CreateTestProject(t, rig.handler, countsPublicProject, countsPrivateProject)
	storetest.SeedWithoutTriggers(t, rig.database, `insert into user_agents (login, session_id, read_through)
		select '`+seenReader+`', 'agent ' || n, now() from generate_series(1, 10000) n`)
	apitest.VacuumUntilAllVisible(t, rig.database, "user_agents")
	planned := map[string]bool{}
	require := func(who string, send func(method, path string, body any) *httptest.ResponseRecorder) {
		t.Helper()
		for path := range agentStateRoutes {
			before := len(recorder.Matching("user_agent_reply_read"))
			apitest.WantStatus(t, "GET "+path+" by "+who, send(http.MethodGet, path, nil), http.StatusOK)
			statements := recorder.Matching("user_agent_reply_read")[before:]
			if len(statements) != 1 {
				t.Fatalf("GET %s by %s reads the marks of agents by %d statements, want 1", path, who, len(statements))
			}
			planned[statements[0].SQL] = true
			tx, err := rig.database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(t.Context(), `set local work_mem = '64kB'`); err != nil {
				t.Fatal(err)
			}
			var plan []byte
			err = tx.QueryRow(t.Context(), "explain (format json) "+statements[0].SQL, statements[0].Args...).Scan(&plan)
			if err := errors.Join(err, tx.Rollback(t.Context())); err != nil {
				t.Fatal(err)
			}
			if !bytes.Contains(plan, []byte("hashed SubPlan")) {
				t.Errorf("GET %s by %s looks nothing up in a list: %s", path, who, plan)
			}
			if each := goneThroughForEachRow.FindAll(plan, -1); len(each) > 0 {
				t.Errorf("GET %s by %s goes through a whole list for each agent, in %q", path, who, each)
			}
		}
	}
	person := func(method, path string, body any) *httptest.ResponseRecorder { return rig.send(t, method, path, body) }
	require("a person where no project is private", person)
	makeInboxFixtureProjectPrivate(t, rig.database, rig.deps)
	require("a person outside the private project", person)
	require("their agent for the public project", rig.agentOf(t, seenReader, countsPublicProject))
	if want := 3 * len(agentStateRoutes); len(planned) != want {
		t.Errorf("three readers of %d routes are answered by %d statements, want %d: one for each reader and route", len(agentStateRoutes), len(planned), want)
	}
}

func TestPinsAndSnoozesStandWithoutTheirEarlierPlaces(t *testing.T) {
	t.Parallel()
	rig := newSeenRig(t)
	issue := rig.issue(t, countsPublicProject)
	ask := rig.ask(t, "issues/"+issue, "Who lights it?", "alice")
	for _, statement := range []string{
		`drop function user_threads_snooze_states_old, user_ask_snooze_moves_to_threads cascade`,
		`drop table user_ask_snooze`,
		`alter table user_issue_state drop column dismissed cascade`,
	} {
		apitest.SeedExec(t, rig.database, "drop an earlier place of a mark", statement)
	}
	const until = "2126-01-07T00:00:00Z"
	for _, write := range []struct {
		method, path string
		body         map[string]any
		pins, asks   []string
	}{
		{http.MethodPut, "/api/v1/me/issues/" + issue + "/state", map[string]any{"dismissed": []string{"event:7"}}, []string{"event:7"}, nil},
		{http.MethodPatch, "/api/v2/me/marks/issue/" + issue, map[string]any{"pinned": true}, []string{"event:7"}, nil},
		{http.MethodPatch, "/api/v2/me/marks/issue/" + issue, map[string]any{"pinned_items": []string{"event:8"}}, []string{"event:8"}, nil},
		{http.MethodPatch, "/api/v2/me/marks/ask/" + ask, map[string]any{"snoozed_until": until}, []string{"event:8"},
			[]string{`{"kind":"ask","id":"` + ask + `","snoozed_until":"` + until + `"}`}},
		{http.MethodPatch, "/api/v2/me/marks/ask/" + ask, map[string]any{"snoozed_until": nil}, []string{"event:8"}, nil},
	} {
		call := fmt.Sprint(write.method, " ", write.path, " ", write.body)
		apitest.WantStatus(t, call, rig.send(t, write.method, write.path, write.body), http.StatusOK)
		state := apitest.DecodeBody[map[string]model.UserIssueState](t, apitest.WantStatus(t, "GET /api/v1/me/state",
			rig.send(t, http.MethodGet, "/api/v1/me/state", nil), http.StatusOK))
		if pins := state[issue].Dismissed; !slices.Equal(pins, write.pins) {
			t.Errorf("after %s the pins are %q, want %q", call, pins, write.pins)
		}
		asks, _ := marksListed(t, func(method, path string, body any) *httptest.ResponseRecorder { return rig.send(t, method, path, body) }, "kind=ask")
		if !slices.Equal(asks, write.asks) {
			t.Errorf("after %s the snoozes are %q, want %q", call, asks, write.asks)
		}
	}
}

func TestEveryPageOfMarksIsItsCutOfTheWholeList(t *testing.T) {
	t.Parallel()
	const (
		document, later, deleted           = "0000000d-0000-4000-8000-00000000000a", "0000000d-0000-4000-8000-00000000000b", "0000000d-0000-4000-8000-00000000000c"
		ask, laterAsk, snoozedAsk          = "0000000e-0000-4000-8000-00000000000a", "0000000e-0000-4000-8000-00000000000b", "0000000e-0000-4000-8000-00000000000c"
		message, laterMessage, readMessage = "0000000f-0000-4000-8000-00000000000a", "0000000f-0000-4000-8000-00000000000b", "0000000f-0000-4000-8000-00000000000c"
		unreadMessage                      = "0000000f-0000-4000-8000-00000000000d"
	)
	handler, database := testserver.NewTestHandlerWithStore(t)
	storetest.PastTheTriggers(t, database, "seed the marks",
		`insert into user_issue_state (login, issue_key, pinned, last_read_seq, pinned_items, seq) values
			('alice', 'MARK-2', false, 0, '[]', 0), ('alice', 'MARK-1', true, 3, '["event:7"]', 5), ('Alice', 'MARK-3', true, 0, '[]', 0), ('bob', 'MARK-4', true, 0, '[]', 0)`,
		`insert into user_agents (login, session_id, pinned_at) values ('alice', 'ses-b', '2026-01-02T03:04:05Z'), ('alice', 'ses-a', '2026-01-02T03:04:06Z')`,
		`insert into user_document_reads (login, artifact_id, version, read_at)
			select login, id::uuid, version, '2026-01-03T00:00:00Z' from (values
			('alice', '`+later+`', 9), ('alice', '`+document+`', 2), ('alice', '`+deleted+`', 1), ('bob', '`+document+`', 4)) marks (login, id, version)`,
		`insert into artifact_deletions (artifact_id, deleted_at, deleted_by) values ('`+deleted+`', now(), '{"kind":"user","id":"alice"}')`,
		`insert into user_threads (login, thread_id, kind, project_key, read_through, dismissed_at, snoozed_until, version) values
			('alice', '`+laterAsk+`', 'ask', 'MARK', '2026-01-04T00:00:00Z', null, '2026-01-07T00:00:00Z', 1),
			('alice', '`+ask+`', 'ask', 'MARK', '2026-01-04T00:00:00Z', '2026-01-05T00:00:00.5Z', '2126-01-07T00:00:00Z', 4),
			('alice', '`+snoozedAsk+`', 'ask', 'MARK', null, null, '2026-01-08T00:00:00Z', 1),
			('bob', '`+ask+`', 'ask', 'MARK', now(), null, now(), 1)`,
		`insert into user_threads (login, thread_id, kind, agent_session_id, read_through, dismissed_at) values
			('alice', '`+laterMessage+`', 'comment', 'ses-a', '2026-01-01T00:00:00Z', '2026-01-05T00:00:00Z'),
			('alice', '`+message+`', 'comment', 'ses-aa', '2026-01-01T00:00:00Z', '2026-01-06T00:00:00Z'),
			('alice', '`+readMessage+`', 'comment', 'ses-a', '2026-01-01T00:00:00Z', null),
			('bob', '`+message+`', 'comment', 'ses-aa', '2026-01-01T00:00:00Z', now())`)
	storetest.SeedWithoutTriggers(t, database,
		`insert into comments (id, direct_session_id, author, body) select id::uuid, 'ses-aa', '{"kind":"user","id":"alice"}', 'Ready?'
			from unnest('{`+message+`,`+unreadMessage+`}'::text[]) id`,
		`insert into comments (direct_session_id, author, body, reply_to) select 'ses-aa', '{"kind":"session","id":"ses-aa"}', 'Yes.', id from comments`)
	issueMarks := []string{
		`{"kind":"issue","id":"MARK-1","pinned":true,"last_read_seq":3,"pinned_items":["event:7"],"seq":5}`,
		`{"kind":"issue","id":"MARK-2","pinned":false,"last_read_seq":0,"pinned_items":[],"seq":0}`,
	}
	agentMarks := []string{
		`{"kind":"agent","id":"ses-a","pinned":true,"unread_replies":0,"pinned_at":"2026-01-02T03:04:06Z"}`,
		`{"kind":"agent","id":"ses-aa","pinned":false,"unread_replies":1}`,
		`{"kind":"agent","id":"ses-b","pinned":true,"unread_replies":0,"pinned_at":"2026-01-02T03:04:05Z"}`,
	}
	documentMarks := []string{
		`{"kind":"document","id":"` + document + `","read_version":2,"read_at":"2026-01-03T00:00:00Z"}`,
		`{"kind":"document","id":"` + later + `","read_version":9,"read_at":"2026-01-03T00:00:00Z"}`,
	}
	threadMarks := []string{
		`{"kind":"thread","id":"` + ask + `","read_through":"2026-01-04T00:00:00Z","dismissed":true,"dismissed_at":"2026-01-05T00:00:00.5Z","muted":false,"version":4}`,
		`{"kind":"thread","id":"` + laterAsk + `","read_through":"2026-01-04T00:00:00Z","dismissed":false,"muted":false,"version":1}`,
	}
	messageMarks := []string{
		`{"kind":"message","id":"` + message + `","dismissed":true,"dismissed_at":"2026-01-06T00:00:00Z"}`,
		`{"kind":"message","id":"` + laterMessage + `","dismissed":true,"dismissed_at":"2026-01-05T00:00:00Z"}`,
	}
	askMarks := []string{
		`{"kind":"ask","id":"` + ask + `","snoozed_until":"2126-01-07T00:00:00Z"}`,
		`{"kind":"ask","id":"` + laterAsk + `","snoozed_until":"2026-01-07T00:00:00Z"}`,
		`{"kind":"ask","id":"` + snoozedAsk + `","snoozed_until":"2026-01-08T00:00:00Z"}`,
	}
	whole := slices.Concat(issueMarks, agentMarks, documentMarks, threadMarks, messageMarks, askMarks)
	alice := func(method, path string, body any) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, handler, method, path, body, "Alice")
	}
	wantListed := func(query string, want []string, wantTotal int) {
		t.Helper()
		if marks, total := marksListed(t, alice, query); !slices.Equal(marks, want) || total != wantTotal {
			t.Errorf("GET /api/v2/me/marks?%s answers %q and a total of %d, want %q and %d", query, marks, total, want, wantTotal)
		}
	}
	wantListed("", whole, len(whole))
	for _, limit := range []int{1, 2, 3, 200} {
		for offset := range len(whole) + 2 {
			from := min(offset, len(whole))
			wantListed(fmt.Sprintf("limit=%d&offset=%d", limit, offset), whole[from:min(from+limit, len(whole))], len(whole))
		}
	}
	for kind, marks := range map[string][]string{"issue": issueMarks, "agent": agentMarks, "document": documentMarks, "thread": threadMarks, "message": messageMarks, "ask": askMarks} {
		wantListed("kind="+kind, marks, len(marks))
		wantListed("kind="+kind+"&limit=1&offset=1", marks[1:2], len(marks))
		wantListed("kind="+kind+"&id=none", nil, 0)
	}
	named := url.Values{"id": {strings.ToUpper(ask), ask, "MARK-2", "ses-b", strings.ToUpper(laterMessage), "none", deleted}}.Encode()
	wantListed(named, []string{issueMarks[1], agentMarks[2], threadMarks[0], messageMarks[1], askMarks[0]}, 5)
	wantListed(named+"&limit=2&offset=1", []string{agentMarks[2], threadMarks[0]}, 5)
	wantListed(named+"&kind=ask", askMarks[:1], 1)
	for id, code := range map[string]string{"%00": "NUL_CHARACTER", "MARK-1%00": "NUL_CHARACTER", "%ff": "INVALID_UTF8"} {
		for _, query := range []string{"id=" + id, "kind=issue&id=" + id} {
			refused := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/marks?"+query, nil, "Alice")
			if got, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusBadRequest || got != code {
				t.Errorf("GET /api/v2/me/marks?%s: %d %s, want 400 %s", query, refused.Code, refused.Body.String(), code)
			}
		}
	}
}
