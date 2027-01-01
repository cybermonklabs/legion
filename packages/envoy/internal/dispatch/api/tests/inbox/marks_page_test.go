//go:build testhooks

package inbox_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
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

func readsBesideTheCount(node apitest.AnalyzedNode) []apitest.AnalyzedNode {
	if node.NodeType == "Aggregate" {
		return nil
	}
	nodes := []apitest.AnalyzedNode{node}
	for _, child := range node.Plans {
		nodes = append(nodes, readsBesideTheCount(child)...)
	}
	return nodes
}

func TestAPageOfMarksComesWithoutTheRestOfTheList(t *testing.T) {
	t.Parallel()
	const held, limit, offset = 10_000, 50, 100
	sent := &storetest.SentStatements{}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: storetest.SentStore(t, storetest.Open(t), sent)})
	many := fmt.Sprintf(` from generate_series(1, %d) n`, held)
	seedMarks(t, database,
		`insert into user_issue_state (login, issue_key) select 'alice', 'MARK-' || n`+many,
		`insert into user_document_reads (login, artifact_id, version) select 'alice', md5('document ' || n)::uuid, 1`+many,
		`insert into user_threads (login, thread_id, kind, project_key, read_through) select 'alice', md5('thread ' || n)::uuid, 'ask', 'MARK', now()`+many,
		`insert into user_ask_snooze (login, ask_id, snoozed_until) select 'alice', md5('ask ' || n)::uuid, now()`+many)
	for kind, table := range map[string]string{"issue": "user_issue_state", "document": "user_document_reads", "thread": "user_threads", "ask": "user_ask_snooze"} {
		if err := testdb.ExecSetupMaintenance(t.Context(), database.Pool, `analyze `+table); err != nil {
			t.Fatalf("analyze %s: %v", table, err)
		}
		before, reads := sent.StatementCount(), 0
		if marks, total := marksListed(t, handler, "alice", fmt.Sprintf("kind=%s&limit=%d&offset=%d", kind, limit, offset)); len(marks) != limit || total != held {
			t.Errorf("a page of %d %s marks holds %d and a total of %d, want %d and %d", limit, kind, len(marks), total, limit, held)
		}
		for _, statement := range sent.StatementsSince(before) {
			if !strings.Contains(statement.SQL, table) {
				continue
			}
			reads++
			if statement.Rows > limit {
				t.Errorf("a page of %d %s marks takes %d rows from the database", limit, kind, statement.Rows)
				continue
			}
			plan, raw := apitest.AnalyzePlan(t, database, statement.SQL, "alice", limit, offset)
			for _, node := range readsBesideTheCount(plan) {
				if rows := node.Loops * (node.Rows + node.RemovedByFilter); rows > limit+offset {
					t.Errorf("a page of %d %s marks from %d on reads %.0f rows in %s beside the count: %s", limit, kind, offset, rows, node.Name(), raw)
				}
			}
		}
		if reads == 0 {
			t.Errorf("no statement of the list of %s marks names %s, so nothing was measured", kind, table)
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
			('alice', 'MARK-2', false, 0, '[]', 0), ('alice', 'MARK-1', true, 3, '["event:7"]', 5), ('Alice', 'MARK-3', true, 0, '[]', 0), ('bob', 'MARK-4', true, 0, '[]', 0)`,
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
			('alice', '`+laterAsk+`', '2026-01-07T00:00:00Z'), ('alice', '`+ask+`', '2126-01-07T00:00:00Z'), ('bob', '`+ask+`', now())`)
	issueMarks := []string{
		`{"kind":"issue","id":"MARK-1","pinned":true,"last_read_seq":3,"pinned_items":["event:7"],"seq":5}`,
		`{"kind":"issue","id":"MARK-2","pinned":false,"last_read_seq":0,"pinned_items":[],"seq":0}`,
	}
	agentMarks := []string{
		`{"kind":"agent","id":"ses-a","pinned":true,"unread_replies":0,"pinned_at":"2026-01-02T03:04:06Z"}`,
		`{"kind":"agent","id":"ses-b","pinned":true,"unread_replies":0,"pinned_at":"2026-01-02T03:04:05Z"}`,
	}
	documentMarks := []string{
		`{"kind":"document","id":"` + document + `","read_version":2,"read_at":"2026-01-03T00:00:00Z"}`,
		`{"kind":"document","id":"` + later + `","read_version":9,"read_at":"2026-01-03T00:00:00Z"}`,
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
	whole := slices.Concat(issueMarks, agentMarks, documentMarks, threadMarks, messageMarks, askMarks)
	wantListed := func(query string, want []string, wantTotal int) {
		t.Helper()
		if marks, total := marksListed(t, handler, "Alice", query); !slices.Equal(marks, want) || total != wantTotal {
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
		wantListed("kind="+kind+"&limit=1&offset=1", marks[1:], len(marks))
		wantListed("kind="+kind+"&id=none", nil, 0)
	}
	named := url.Values{"id": {strings.ToUpper(ask), ask, "MARK-2", "ses-b", "none", deleted}}.Encode()
	wantListed(named, []string{issueMarks[1], agentMarks[1], threadMarks[0], askMarks[0]}, 4)
	wantListed(named+"&limit=2&offset=1", []string{agentMarks[1], threadMarks[0]}, 4)
	wantListed(named+"&kind=ask", askMarks[:1], 1)
}

func TestAMarkIsReadAndWrittenByEachFormOfItsTargetsID(t *testing.T) {
	t.Parallel()
	rig := newSeenRig(t)
	stored := map[string]string{"document": `"read_version":1`, "thread": `"read_through":`, "message": `"dismissed":true`, "ask": `"snoozed_until":`}
	for name, target := range rig.markTargets(t) {
		if target.kind == "issue" {
			continue
		}
		path := "/api/v2/me/marks/" + target.kind + "/"
		written := apitest.WantStatus(t, "mark the "+name, rig.send(t, http.MethodPatch, path+strings.ToUpper(target.hidden), target.mark), http.StatusOK).Body.String()
		if !strings.Contains(written, `"id":"`+target.hidden+`"`) || !strings.Contains(written, stored[target.kind]) {
			t.Errorf("the mark of the %s is answered %s, want the stored one on %s", name, written, target.hidden)
		}
		for _, id := range []string{target.hidden, strings.ToUpper(target.hidden), "urn:uuid:" + target.hidden} {
			if read := rig.send(t, http.MethodGet, path+id, nil); read.Code != http.StatusOK || read.Body.String() != written {
				t.Errorf("GET %s%s answers %d %s, want %s", path, id, read.Code, read.Body.String(), written)
			}
		}
	}
}
