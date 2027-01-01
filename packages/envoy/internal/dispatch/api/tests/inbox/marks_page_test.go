//go:build testhooks

package inbox_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func seedMarks(t *testing.T, database *store.Store, statements ...string) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		for _, statement := range append([]string{`set local session_replication_role = replica`}, statements...) {
			if _, err := tx.Exec(t.Context(), statement); err != nil {
				return fmt.Errorf("%s: %w", statement, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the marks: %v", err)
	}
}

func marksListed(t *testing.T, handler http.Handler, login, query string) (marks []string, total int) {
	t.Helper()
	page := apitest.DecodeBody[core.PageForTest[json.RawMessage]](t, apitest.WantStatus(t, "GET /api/v2/me/marks?"+query,
		apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/marks?"+query, nil, login), http.StatusOK))
	for _, mark := range page.Items {
		marks = append(marks, string(mark))
	}
	return marks, page.Total
}

func rowsOfTableRead(plan apitest.AnalyzedNode, table string) (rows float64) {
	for _, node := range plan.EveryNode() {
		switch {
		case node.RelationName != table:
		case node.NodeType == "Index Only Scan":
			rows += node.HeapFetches
		default:
			rows += node.Loops * (node.Rows + node.RemovedByFilter + node.RemovedByRecheck)
		}
	}
	return rows
}

// TestAPageOfMarksComesWithoutTheRestOfTheList reads a deep page of each kind, which takes one statement and the rows of the
// page alone. Each agreement of the person is read once, since no index of them names the ask that decides who sees it. The
// count and the walk of the pinned issues each read the issue marks of the person, since no index holds which are pinned;
// more people hold issue marks, since PostgreSQL counts a quarter of a table by reading it whole. A kind whose marks never
// hold what has names is not read.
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
	seedMarks(t, rig.database,
		`alter table artifacts disable trigger artifacts_scope_marks`,
		`alter table asks disable trigger asks_scope_marks`,
		`insert into artifacts (id, slug, name, kind, created_by, project_key, subject_project)
			select md5('document ' || n)::uuid, 'd-' || n, 'd-' || n, 'doc', '{"kind":"user","id":"alice"}', `+project+`, `+project+targets,
		`insert into asks (id, issue_key, author, question, project_key)
			select md5('ask ' || n)::uuid, `+issue+`, '{"kind":"user","id":"alice"}', 'Why?', `+project+targets,
		`insert into user_issue_state (login, issue_key, pinned, project_key) select login, `+project+` || '-' || (n + 1000), n % 20 > 1, `+project+marks,
		`insert into user_issue_state (login, issue_key, project_key) select 'reader ' || p, `+project+` || '-' || (n + 1000), `+project+
			fmt.Sprintf(` from generate_series(1, %d) p, generate_series(1, %d) n`, 2*others, held),
		`insert into user_document_reads (login, artifact_id, version, project_key) select login, md5('document ' || n)::uuid, 1, `+project+marks,
		`insert into user_threads (login, thread_id, kind, project_key, read_through, subject_project) select login, md5('ask ' || n)::uuid, 'ask', `+project+`, now(), `+project+marks,
		`insert into user_ask_snooze (login, ask_id, snoozed_until, project_key) select login, md5('ask ' || n)::uuid, now(), `+project+marks,
		`insert into answer_agreements (login, ask_id, answer_event_id, answer_at, project_key) select login, md5('ask ' || n)::uuid, n, now(), `+project+marks)
	tableOf := map[string]string{"issue": "user_issue_state", "issue&has=pinned": "user_issue_state", "artifact": "user_document_reads", "thread": "user_threads", "ask": "user_ask_snooze", "answer": "answer_agreements"}
	for _, table := range append(slices.Sorted(maps.Values(tableOf)), "artifacts", "asks") {
		apitest.VacuumUntilAllVisible(t, rig.database, table)
	}
	require := func(when string, seen int, viewer ...any) {
		t.Helper()
		for kind, table := range tableOf {
			rowsRead, seen := float64(limit), seen
			switch kind {
			case "answer":
				rowsRead = held
			case "issue&has=pinned":
				rowsRead, seen = 2*held+limit, seen*9/10
			}
			before, reads := sent.StatementCount(), 0
			if page, total := marksListed(t, rig.handler, seenReader, fmt.Sprintf("kind=%s&limit=%d&offset=%d", kind, limit, offset)); len(page) != limit || total != seen {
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
				plan, raw := apitest.AnalyzePlan(t, rig.database, statement.SQL, append([]any{seenReader, limit, offset}, viewer...)...)
				if rows := rowsOfTableRead(plan, table); rows > rowsRead {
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
			for _, has := range []string{"pinned", "unread_replies"} {
				if kind == "issue" && has == "pinned" || strings.Contains(kind, "&") {
					continue
				}
				before := sent.StatementCount()
				if page, total := marksListed(t, rig.handler, seenReader, "kind="+kind+"&has="+has); len(page) != 0 || total != 0 {
					t.Errorf("%s, the %s marks under has=%s are %v of %d, want none", when, kind, has, page, total)
				}
				for _, statement := range sent.StatementsSince(before) {
					if strings.Contains(statement.SQL, table) {
						t.Errorf("%s, the %s marks under has=%s are read from %s: %s", when, kind, has, table, statement.SQL)
					}
				}
			}
		}
	}
	seeing := func(projects ...string) any {
		return string(access.VisibilityArgument(model.Viewer{Open: true, Sees: projects, AnyPrivate: true, Person: seenReader}))
	}
	require("with no private project", held)
	rig.makePrivate(t)
	require("for a member of the private project", held, seeing(countsPrivateProject, countsPublicProject))
	rig.revoke(t)
	require("for a person outside the private project", held/2, seeing(countsPublicProject))
}

func TestTheAgentsWithoutWhatHasNamesStayInTheDatabase(t *testing.T) {
	t.Parallel()
	const read, pinned = 300, 3
	sent := &storetest.SentStatements{}
	served := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Store: storetest.SentStore(t, storetest.Open(t), sent)})
	seedMarks(t, served.Database,
		fmt.Sprintf(`insert into user_agent_read (login, session_id, read_through) select '%s', 'ses-' || n, now() from generate_series(1, %d) n`, seenReader, read),
		fmt.Sprintf(`insert into user_agent_pin (login, session_id, pinned_at) select '%s', 'ses-' || n, now() from generate_series(1, %d) n`, seenReader, pinned))
	for has, held := range map[string]int{"": read, "&has=pinned": pinned, "&has=pinned,unread_replies": pinned, "&has=unread_replies": 0} {
		before, reads := sent.StatementCount(), 0
		if page, total := marksListed(t, served.Handler, seenReader, "kind=agent&limit=2"+has); len(page) != min(held, 2) || total != held {
			t.Errorf("under %q a page of 2 agent marks holds %d and a total of %d, want %d and %d", has, len(page), total, min(held, 2), held)
		}
		for _, statement := range sent.StatementsSince(before) {
			if !strings.Contains(statement.SQL, "from user_agent_pin") {
				continue
			}
			if reads++; statement.Rows != held {
				t.Errorf("under %q the agent marks take %d rows from the database, want %d", has, statement.Rows, held)
			}
		}
		if reads != 1 {
			t.Errorf("under %q the agent marks take %d statements, want 1", has, reads)
		}
	}
}

func TestEveryPageOfMarksIsItsCutOfTheWholeList(t *testing.T) {
	t.Parallel()
	const (
		document, later, deleted = "0000000d-0000-4000-8000-00000000000a", "0000000d-0000-4000-8000-00000000000b", "0000000d-0000-4000-8000-00000000000c"
		ask, laterAsk            = "0000000e-0000-4000-8000-00000000000a", "0000000e-0000-4000-8000-00000000000b"
		message                  = "0000000f-0000-4000-8000-00000000000a"
	)
	handler, database := testserver.NewTestHandlerWithStore(t)
	seedMarks(t, database,
		`insert into user_issue_state (login, issue_key, pinned, last_read_seq, dismissed, seq) values
			('alice', 'MARK-2', false, 0, '[]', 0), ('alice', 'MARK-1', true, 3, '["pinned_items:event:7"]', 5), ('Alice', 'MARK-3', true, 0, '[]', 0), ('bob', 'MARK-4', true, 0, '[]', 0)`,
		`insert into user_agent_pin (login, session_id, pinned_at) values ('alice', 'ses-b', '2026-01-02T03:04:05Z'), ('alice', 'ses-a', '2026-01-02T03:04:06Z')`,
		`insert into user_document_reads (login, artifact_id, version, read_at)
			select login, id::uuid, version, '2026-01-03T00:00:00Z' from (values
			('alice', '`+later+`', 9), ('alice', '`+document+`', 2), ('alice', '`+deleted+`', 1), ('bob', '`+document+`', 4)) marks (login, id, version)`,
		`insert into artifact_deletions (artifact_id, deleted_at, deleted_by) values ('`+deleted+`', now(), '{"kind":"user","id":"alice"}')`,
		`insert into user_threads (login, thread_id, kind, project_key, read_through, dismissed_at, version) values
			('alice', '`+laterAsk+`', 'ask', 'MARK', '2026-01-04T00:00:00Z', null, 1), ('alice', '`+ask+`', 'ask', 'MARK', '2026-01-04T00:00:00Z', '2026-01-05T00:00:00.5Z', 4),
			('bob', '`+ask+`', 'ask', 'MARK', now(), null, 1)`,
		`insert into user_agent_thread_dismissed (login, message_id, dismissed_at) values ('alice', '`+message+`', '2026-01-06T00:00:00Z')`,
		`insert into user_ask_snooze (login, ask_id, snoozed_until) values
			('alice', '`+laterAsk+`', '2026-01-07T00:00:00Z'), ('alice', '`+ask+`', '2126-01-07T00:00:00Z'), ('bob', '`+ask+`', now())`,
		`insert into asks (id, issue_key, author, question, state, answer) values
			('`+ask+`', 'MARK-1', '{"kind":"user","id":"alice"}', 'Why?', 'answered', '{"user":"alice","text":"So.","at":"2026-01-08T00:00:00Z"}'),
			('`+laterAsk+`', 'MARK-1', '{"kind":"user","id":"alice"}', 'How?', 'answered', '{"user":"alice","text":"Thus.","at":"2026-01-08T01:00:00Z"}')`,
		`insert into answer_agreements (login, ask_id, answer_event_id, answer_at, agreed_at) values
			('alice', '`+laterAsk+`', 41, '2026-01-08T00:00:00Z', '2026-01-09T00:00:00Z'), ('alice', '`+ask+`', 42, '2026-01-08T00:00:00Z', '2026-01-10T00:00:00Z'),
			('bob', '`+ask+`', 42, '2026-01-08T00:00:00Z', now())`)
	issueMarks := []string{
		`{"kind":"issue","id":"MARK-1","pinned":true,"last_read_seq":3,"pinned_items":[{"kind":"event","id":"7"}],"seq":5}`,
		`{"kind":"issue","id":"MARK-2","pinned":false,"last_read_seq":0,"pinned_items":[],"seq":0}`,
	}
	agentMarks := []string{
		`{"kind":"agent","id":"ses-a","pinned":true,"unread_replies":0,"pinned_at":"2026-01-02T03:04:06Z"}`,
		`{"kind":"agent","id":"ses-b","pinned":true,"unread_replies":0,"pinned_at":"2026-01-02T03:04:05Z"}`,
	}
	documentMarks := []string{
		`{"kind":"artifact","id":"` + document + `","read_version":2,"read_at":"2026-01-03T00:00:00Z"}`,
		`{"kind":"artifact","id":"` + later + `","read_version":9,"read_at":"2026-01-03T00:00:00Z"}`,
	}
	threadMarks := []string{
		`{"kind":"thread","id":"` + ask + `","read_through":"2026-01-04T00:00:00Z","dismissed":true,"dismissed_at":"2026-01-05T00:00:00.5Z","version":4}`,
		`{"kind":"thread","id":"` + laterAsk + `","read_through":"2026-01-04T00:00:00Z","dismissed":false,"version":1}`,
	}
	messageMarks := []string{`{"kind":"message","id":"` + message + `","dismissed":true,"dismissed_at":"2026-01-06T00:00:00Z"}`}
	askMarks := []string{
		`{"kind":"ask","id":"` + ask + `","snoozed_until":"2126-01-07T00:00:00Z"}`,
		`{"kind":"ask","id":"` + laterAsk + `","snoozed_until":"2026-01-07T00:00:00Z"}`,
	}
	answerMarks := []string{
		`{"kind":"answer","id":"42","agreed":true,"agreed_at":"2026-01-10T00:00:00Z","answer_at":"2026-01-08T00:00:00Z","ask_id":"` + ask + `","current":true}`,
		`{"kind":"answer","id":"41","agreed":true,"agreed_at":"2026-01-09T00:00:00Z","answer_at":"2026-01-08T00:00:00Z","ask_id":"` + laterAsk + `","current":false}`,
	}
	unmarkedAgent := `{"kind":"agent","id":"none","pinned":false,"unread_replies":0}`
	whole := slices.Concat(issueMarks, agentMarks, documentMarks, threadMarks, messageMarks, askMarks, answerMarks)
	pinned := slices.Concat(issueMarks[:1], agentMarks)
	named := url.Values{"ids": {strings.Join([]string{strings.ToUpper(ask), ask, "MARK-2", "ses-b", "none", deleted, "41"}, ",")}}.Encode()
	namedMarks := []string{issueMarks[1], agentMarks[1], threadMarks[0], askMarks[0], answerMarks[1]}
	wantListed := func(query string, want []string, wantTotal int) {
		t.Helper()
		if marks, total := marksListed(t, handler, "Alice", query); !slices.Equal(marks, want) || total != wantTotal {
			t.Errorf("GET /api/v2/me/marks?%s answers %q and a total of %d, want %q and %d", query, marks, total, want, wantTotal)
		}
	}
	for query, list := range map[string][]string{
		"": whole, "has=pinned": pinned, "has=pinned,unread_replies": pinned, "has=unread_replies": nil,
		named: namedMarks, named + "&has=pinned": agentMarks[1:], "kind=answer": answerMarks,
		"kind=agent&ids=ses-b,none,ses-a": {agentMarks[1], unmarkedAgent, agentMarks[0]}, "kind=agent&has=pinned&ids=ses-b,none,ses-a": {agentMarks[1], agentMarks[0]},
	} {
		wantListed(query, list, len(list))
		for _, limit := range []int{1, 2, 3, 5, 200} {
			for offset := range len(list) + 2 {
				from := min(offset, len(list))
				wantListed(fmt.Sprintf("%s&limit=%d&offset=%d", query, limit, offset), list[from:min(from+limit, len(list))], len(list))
			}
		}
	}
	pinnedOf := map[string][]string{"issue": issueMarks[:1], "agent": agentMarks}
	unmarkedOf := map[string][]string{"agent": {unmarkedAgent}}
	for kind, marks := range map[string][]string{"issue": issueMarks, "agent": agentMarks, "artifact": documentMarks, "thread": threadMarks, "message": messageMarks, "ask": askMarks, "answer": answerMarks} {
		wantListed("kind="+kind, marks, len(marks))
		wantListed("kind="+kind+"&limit=1&offset=1", marks[1:], len(marks))
		wantListed("kind="+kind+"&has=pinned", pinnedOf[kind], len(pinnedOf[kind]))
		wantListed("kind="+kind+"&ids=none", unmarkedOf[kind], len(unmarkedOf[kind]))
	}
	wantListed(named+"&kind=ask", askMarks[:1], 1)
	for id, code := range map[string]string{"%00": "NUL_CHARACTER", "MARK-1%00": "NUL_CHARACTER", "%ff": "INVALID_UTF8"} {
		for _, query := range []string{"ids=" + id, "kind=issue&ids=" + id} {
			refused := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/marks?"+query, nil, "Alice")
			if got, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusBadRequest || got != code {
				t.Errorf("GET /api/v2/me/marks?%s: %d %s, want 400 %s", query, refused.Code, refused.Body.String(), code)
			}
		}
	}
}
