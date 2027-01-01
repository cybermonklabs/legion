//go:build testhooks

package conversations_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
)

func seedComments(t *testing.T, database *store.Store, statements ...string) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		for _, statement := range slices.Concat([]string{
			`set local session_replication_role = replica`,
			`alter table comments disable trigger comments_watermark, disable trigger comments_scope_marks`,
		}, statements, []string{
			`alter table comments enable always trigger comments_watermark, enable always trigger comments_scope_marks`,
		}) {
			if _, err := tx.Exec(t.Context(), statement); err != nil {
				return fmt.Errorf("%s: %w", statement, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the comments: %v", err)
	}
}

// The comments of a page that answer or quote one off it read that one too, and nothing else of its thread. A reply
// reads its thread's head, and a quote four rows: itself again, what it quotes (twice) and that one's head.
func TestAPageOfCommentsComesWithoutTheRestOfTheList(t *testing.T) {
	t.Parallel()
	const limit, offset, short, long = 50, 500, 1_000, 10_000
	sent := &storetest.SentStatements{}
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: storetest.SentStore(t, storetest.Open(t), sent)})
	apitest.CreateTestProject(t, handler, "PAGES")
	type list struct {
		path, column, owner string
		size                int
	}
	var seeds []string
	seeded := func(name string, size int, listed list, askID, anchored string) list {
		id := func(n string) string { return `md5('` + name + ` ' || ` + n + `)::uuid` }
		seeds = append(seeds, fmt.Sprintf(`
			insert into comments (id, %s, author, body, reply_to, ask_id, anchor, replies_to_block, replies_to_quote, replies_to_occurrence, created_at)
			select %s, '%s', '{"kind":"user","id":"alice"}', 'Comment ' || n,
			       case when n %% 5 = 0 and n > 20 then %s when n %% 5 = 2 and n > 100 then %s end,
			       case when n %% 5 = 1 and n > 600 then %s end,
			       case when n %% 5 = 3 then %s end,
			       case when n %% 5 = 2 and n > 100 then 'comment/' || %s || '#b1' end,
			       case when n %% 5 = 2 and n > 100 then 'Comment ' || quoted end,
			       case when n %% 5 = 2 and n > 100 then 0 end,
			       timestamptz '2026-01-01' + n * interval '1 minute'
			from (select n, 25 + 5 * (n / 5 %% 15) as quoted from generate_series(1, %d) n) listed`,
			listed.column, id("n"), listed.owner, id("(1 + n % 20)"), id("(1 + quoted % 20)"), askID, anchored, id("quoted"), size),
			fmt.Sprintf(`
			insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, created_at, made_at, changed_revision, changed_at)
			select id, 'b1', 'comment/' || id || '#b1', 0, 'paragraph', encode(sha256(convert_to(body, 'UTF8')), 'hex'), body, created_at, created_at, 1, created_at
			from comments where id in (select %s from generate_series(25, 95, 5) n)`, id("n")))
		listed.size = size
		return listed
	}
	issueList := func(title string, size int) list {
		issue := apitest.CreateIssue(t, handler, map[string]string{"project": "PAGES", "title": title, "spec": "The spec.\n"}, "alice")
		return seeded(title, size, list{path: "/api/v2/issues/" + issue.Key + "/comments?", column: "issue_key", owner: issue.Key},
			"null::uuid", `jsonb_build_object('artifact_id', '`+issue.PrimaryArtifactID+`')`)
	}
	documentList := func(name string, size int) list {
		document := testserver.CreateProjectDocument(t, handler, "PAGES", name+".md", "A document.\n")
		return seeded(name, size, list{path: "/api/v2/artifacts/" + document.ID + "/comments?", column: "artifact_id", owner: document.ID},
			`'`+apitest.RequestApproval(t, handler, document.ID).ID+`'::uuid`, "null::jsonb")
	}
	pairs := [][2]list{{issueList("a-short-issue", short), issueList("a-long-issue", long)}, {documentList("a-short-document", short), documentList("a-long-document", long)}}
	seedComments(t, database, append(seeds, `
		insert into comments (issue_key, author, body) select 'SMALL-' || n, '{"kind":"user","id":"alice"}', 'Beside the lists.'
		from generate_series(1, 200) n, generate_series(1, 10)`)...)
	apitest.VacuumUntilAllVisible(t, database, "comments")

	rowsOf := func(listed list, from int) float64 {
		t.Helper()
		before, rows, pages := sent.StatementCount(), 0.0, 0
		target := fmt.Sprintf("%slimit=%d&offset=%d", listed.path, limit, from)
		page := apitest.DecodeBody[core.PageForTest[struct {
			ReplyTo    *string          `json:"reply_to"`
			ReplyBlock *json.RawMessage `json:"reply_block"`
		}]](t, apitest.WantStatus(t, "GET "+target, apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice"), http.StatusOK))
		if want := min(limit, max(0, listed.size-from)); page.Total != listed.size || len(page.Items) != want {
			t.Fatalf("GET %s holds %d comments and a total of %d, want %d and %d", target, len(page.Items), page.Total, want, listed.size)
		}
		allowed := len(page.Items)
		for _, comment := range page.Items {
			if comment.ReplyBlock != nil {
				allowed += 4
			} else if comment.ReplyTo != nil {
				allowed++
			}
		}
		for _, statement := range sent.StatementsSince(before) {
			if !strings.Contains(statement.SQL, "comments") {
				continue
			}
			plan, raw := apitest.AnalyzeSent(t, database, statement)
			rows += plan.RowsRead("comments")
			if !strings.Contains(statement.SQL, "limit $1 offset $2") {
				continue
			}
			pages++
			if read := plan.RowsRead("comments"); read > limit {
				t.Errorf("GET %s reads %.0f rows for its page of %d: %s", target, read, limit, raw)
			}
			var generic apitest.AnalyzedNode
			if err := json.Unmarshal(explaintest.ExplainBuffered(t, t.Context(), database.Pool, explaintest.Statement{
				SQL: statement.SQL, Args: []any{limit, from, listed.owner},
			}, "force_generic_plan", "json"), &generic); err != nil {
				t.Fatalf("read the generic plan of GET %s: %v", target, err)
			}
			if read := generic.RowsRead("comments"); read > limit {
				t.Errorf("GET %s reads %.0f rows for its page of %d under a plan made for any list: %+v", target, read, limit, generic)
			}
		}
		if pages != 1 {
			t.Errorf("GET %s sends %d statements for its page, want 1", target, pages)
		}
		if rows > float64(allowed) {
			t.Errorf("GET %s reads %.0f rows of comments, want at most the %d of its page and of what it answers or quotes", target, rows, allowed)
		}
		return rows
	}
	for _, pair := range pairs {
		if fewer, more := rowsOf(pair[0], offset), rowsOf(pair[1], offset); fewer != more {
			t.Errorf("the page from %d on reads %.0f rows of comments of %s and %.0f of %s, a list of %d: want the same", offset, fewer, pair[0].path, more, pair[1].path, long)
		}
		rowsOf(pair[1], long-limit/2)
		rowsOf(pair[1], long+limit)
	}
}

func TestEveryPageOfCommentsIsItsCutOfTheWholeList(t *testing.T) {
	t.Parallel()
	_, handler, database, served := testserver.BrowserDocumentServer(t)
	issue := apitest.CreateInteractionIssue(t, handler, "PAGES", "A comment of every kind", "The spec.\n")
	silent := apitest.CreateIssue(t, handler, map[string]string{"project": "PAGES", "title": "No comment", "spec": "The spec.\n"}, "alice")
	notes := apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "notes.md", "The selected notes.\n").Artifact
	document := testserver.CreateProjectDocument(t, handler, "PAGES", "plan.md", "The plan.\n")
	ask := apitest.CreateReferenceAPIAsk(t, handler, issue.Key, "Choose alpha now or alpha later?")
	comment := func(login string, input map[string]any) model.Comment {
		t.Helper()
		return apitest.CreateThreadComment(t, handler, issue.Key, input, login)
	}
	root := comment("alice", map[string]any{"body": "Read these words, @bob."})
	comment("bob", map[string]any{"body": "I have.", "reply_to": root.ID})
	comment("bob", apitest.WithQuote(map[string]any{"body": "All but these.", "reply_to": root.ID}, "reply_to_block", "b1", "words", 0))
	quoting := comment("bob", apitest.WithQuote(map[string]any{"body": "Use the second alpha.", "ask_id": ask.ID}, "reply_to_block", "b1", "alpha", 1))
	deleted := comment("alice", map[string]any{"body": "Never mind."})
	onNotes := comment("alice", map[string]any{"body": "See `#b1` of the notes."})
	comment("bob", map[string]any{"body": "And `#b2`.", "reply_to": onNotes.ID})
	seedComments(t, database,
		`update asks set anchor = jsonb_build_object('artifact_id', '`+notes.ID+`') where id = '`+ask.ID+`'`,
		`update comments set anchor = jsonb_build_object('artifact_id', '`+notes.ID+`', 'quote', 'selected') where id = '`+onNotes.ID+`'`,
		`update comments set deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}' where id = '`+deleted.ID+`'`,
		`update comments set resolved = true, resolved_by = '{"kind":"user","id":"bob"}', resolved_at = now(), edited_at = now() where id = '`+root.ID+`'`,
		`insert into comments (id, issue_key, artifact_id, author, body, anchor, created_at)
			select md5(owner || n)::uuid, case owner when 'issue' then '`+issue.Key+`' end, case owner when 'document' then '`+document.ID+`'::uuid end,
			       '{"kind":"user","id":"alice"}', 'Comment ' || n, case when owner = 'issue' and n % 2 = 0 then jsonb_build_object('artifact_id', '`+notes.ID+`') end,
			       timestamptz '2026-01-01' + n / 3 * interval '1 minute'
			from generate_series(1, 8) n, unnest(array['issue', 'document']) owner`)
	apitest.SetScopedDocumentVisibility(t, database, notes.RefKey, graphstore.VisibilityAuthor)

	type list struct {
		path, filter string
		owner        core.OwnerForTest
		holds        int
	}
	pagesAreCuts := func(reader model.Actor, listed list, reserved bool) {
		t.Helper()
		var whole []json.RawMessage
		if err := json.Unmarshal(wholeCommentList(t, served, reader, listed.owner, listed.filter, false), &whole); err != nil || len(whole) != listed.holds {
			t.Fatalf("with the question reserved %t, the whole list of %s holds %d comments (%v), want %d", reserved, listed.path, len(whole), err, listed.holds)
		}
		for _, limit := range []int{1, 4, 200} {
			for offset := 0; offset <= len(whole)+1; offset += max(1, limit-1) {
				target := fmt.Sprintf("%slimit=%d&offset=%d", listed.path, limit, offset)
				page := apitest.DecodeBody[core.PageForTest[json.RawMessage]](t, apitest.WantStatus(t, "GET "+target,
					apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, reader.ID), http.StatusOK))
				from := min(offset, len(whole))
				if want := whole[from:min(from+limit, len(whole))]; page.Total != len(whole) ||
					!slices.EqualFunc(page.Items, want, func(got, want json.RawMessage) bool { return string(got) == string(want) }) {
					t.Errorf("with the question reserved %t, GET %s as %s answers %s and a total of %d, want %s and %d", reserved, target, reader.ID, page.Items, page.Total, want, len(whole))
				}
			}
		}
	}
	for _, reserved := range []bool{false, true} {
		if reserved {
			apitest.SetScopedNodeVisibility(t, database, graphstore.KindAsk, ask.ID, apitest.PrivateNodeAuthor(), graphstore.VisibilityAuthor)
		}
		for _, reader := range []model.Actor{apitest.PrivateNodeAuthor(), apitest.PrivateNodeReader()} {
			for _, listed := range []list{
				{"/api/v2/issues/" + issue.Key + "/comments?", "", core.IssueOwnerForTest(issue.Key), 15},
				{"/api/v2/issues/" + issue.Key + "/comments?artifact=" + notes.ID + "&", notes.ID, core.IssueOwnerForTest(issue.Key), 5},
				{"/api/v2/issues/" + silent.Key + "/comments?", "", core.IssueOwnerForTest(silent.Key), 0},
				{"/api/v2/artifacts/" + document.ID + "/comments?", "", core.DocumentOwnerForTest(document.ID), 8},
			} {
				pagesAreCuts(reader, listed, reserved)
			}
			whole := wholeCommentList(t, served, reader, core.IssueOwnerForTest(issue.Key), "", false)
			if block := replyBlockDocumentOf(t, whole, quoting.ID, "the whole list"); (block == "no block") != reserved {
				t.Errorf("with the question reserved %t, the comment that quotes it holds for %s a reply_block whose document is %s", reserved, reader.ID, block)
			}
		}
	}
}
