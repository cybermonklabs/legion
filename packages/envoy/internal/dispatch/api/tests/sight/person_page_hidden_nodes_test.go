//go:build testhooks

package sight_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

// A page that answers 200 with no rows says that the person exists. So each way in which a node can
// be closed to the reader needs a person who holds nothing else.
func TestAPersonPageSaysNothingOfAPersonWhoseEveryNodeIsClosedToTheReader(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	open := apitest.CreateInteractionIssue(t, handler, "OPEN", "An issue of an open project", "# Spec\n\nA passage.\n")
	hidden := apitest.CreateInteractionIssue(t, handler, "HIDE", "An issue of a private project", "# Spec\n\nA passage.\n")
	apitest.SeedExec(t, database, "the readers", `insert into people (email, member_kind) select login, 'full' from unnest(array['alice', 'carol', 'frank', 'grace', 'nora', 'oscar', 'heidi', 'judy', 'kate', 'liam', 'mona', 'paul', 'quinn']) login
		on conflict (email) do update set member_kind = excluded.member_kind`)
	at := `now(), '{"kind":"user","id":"alice"}'::jsonb, 0`
	node := func(kind, id, project, parties string) {
		t.Helper()
		apitest.SeedExec(t, database, "a node of kind "+kind, `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key, parties)
			values ($1, $2, $1, 'project', 'live', `+at+`, nullif($3, ''), nullif($4, '')::text[]) on conflict (kind, id) do nothing`, kind, id, project, parties)
	}
	tie := func(kind, id, relation, toKind, to string) {
		t.Helper()
		apitest.SeedExec(t, database, "a tie "+relation, `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ($1, $2, $3, $4, $5, `+at+`, true)`, kind, id, relation, toKind, to)
	}
	wrote := func(person, kind, id string) {
		t.Helper()
		node("person", person, "", "")
		tie(kind, id, "authored_by", "person", person)
	}
	asks := func(person, issue string) {
		t.Helper()
		id := uuid.NewString()
		apitest.SeedAsk(t, database, issue, id, "Which of the two?")
		wrote(person, "ask", id)
	}

	inPrivate := apitest.CreateThreadComment(t, handler, hidden.Key, map[string]any{"body": "Written in the private project."}, "frank")
	apitest.CreateThreadComment(t, handler, hidden.Key, map[string]any{"body": "Written there too."}, "grace")
	testserver.SeedAuthorOnlyComment(t, database, open.Key, model.Actor{Kind: "user", ID: "grace"}, "A remark grace keeps.")
	node("person", "nora", "", "")
	tie("session", "ses_nora", "alias_of", "person", "nora")
	tie("comment", inPrivate.ID, "delivered_to", "session", "ses_nora")
	apitest.CreateThreadComment(t, handler, hidden.Key, map[string]any{"body": "Written there as well."}, "oscar")
	gone := apitest.CreateThreadComment(t, handler, open.Key, map[string]any{"body": "Written for everyone, and gone."}, "oscar")
	only := apitest.CreateThreadComment(t, handler, open.Key, map[string]any{"body": "All that mona wrote, and gone."}, "mona")
	apitest.SeedExec(t, database, "the comments that are gone", `update graph_nodes set state = 'gone' where kind = 'comment' and id = any($1)`, []string{gone.ID, only.ID})
	asks("heidi", hidden.Key)
	asks("ivan", open.Key)

	result, lens := uuid.NewString(), uuid.NewString()
	apitest.SeedExec(t, database, "a check's result that the private project recorded", `
		insert into check_results (id, issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor)
		values ($1::uuid, $2, $3, $4::uuid, 'check', 1, 'sha', 'tester', repeat('a', 40), 'pass', '{"kind":"user","id":"alice"}')`,
		result, hidden.Key, open.Key, open.PrimaryArtifactID)
	node("lens", lens, "OPEN", "")
	tie("lens", lens, "part_of", "result", result)
	wrote("judy", "lens", lens)

	apitest.SeedExec(t, database, "a session that worked in the private project", `insert into agent_sessions (id, project_key, target_project_keys) values ('ses_closed', 'HIDE', array['HIDE'])`)
	apitest.SeedExec(t, database, "its project", `insert into session_projects (session_id, project_key) values ('ses_closed', 'HIDE')`)
	apitest.SeedExec(t, database, "the filled session pairs", `insert into session_projects_filled default values on conflict do nothing`)
	question, message := uuid.NewString(), uuid.NewString()
	node("interaction", question, "", "{person:kate,session:ses_closed}")
	wrote("kate", "interaction", question)
	apitest.SeedExec(t, database, "a direct message", `insert into messages (id, author, body, target) values ($1::uuid, '{"kind":"user","id":"liam"}', 'Between liam and the session.', 'session:ses_closed')`, message)
	node("message", message, "", "{person:liam,session:ses_closed}")
	wrote("liam", "message", message)

	apitest.SeedExec(t, database, "a session of the open project", `insert into agent_sessions (id, project_key, target_project_keys) values ('ses_open', 'OPEN', array['OPEN'])`)
	apitest.SeedExec(t, database, "its project", `insert into session_projects (session_id, project_key) values ('ses_open', 'OPEN')`)
	byAgent := uuid.NewString()
	apitest.SeedExec(t, database, "a direct message that an agent wrote for its person", `
		with sent as (
			insert into messages (id, author, body, target)
			values ($1::uuid, '{"kind":"user","id":"paul","act":{"session":"ses_closed"}}', 'Written for paul.', 'session:ses_open') returning id, author
		)
		insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, parties)
		select 'message', id::text, 'message', 'project', 'live', now(), author, 0, '{person:paul,session:ses_open}' from sent`, byAgent)
	wrote("paul", "message", byAgent)
	unstored := apitest.CreateThreadComment(t, handler, hidden.Key, map[string]any{"body": "Written there before nodes were stored."}, "quinn")
	facts.LetRowsDiffer(t, database.Pool)
	apitest.SeedExec(t, database, "a comment whose node was never stored", `
		with older as (update comments set node_kind = null, node_address = null where id = $1::uuid)
		delete from graph_nodes where kind = 'comment' and id = $1::text`, unstored.ID)
	unplaced := uuid.NewString()
	node("lens", unplaced, "", "")
	tie("lens", unplaced, "part_of", "issue", open.Key)
	wrote("ruth", "lens", unplaced)

	page := func(person, reader string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/people/"+person+"/nodes", nil, reader)
	}
	nodes := func(person, reader string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/nodes?person="+person, nil, reader)
	}
	list := func(person, reader string) string {
		t.Helper()
		answer := nodes(person, reader)
		return fmt.Sprintf("%d %s", answer.Code, answer.Body.String())
	}
	closed := []struct{ person, holds string }{
		{"frank", "a comment in the private project"},
		{"grace", "a comment there and one kept to its author"},
		{"nora", "nothing written and a comment received from there"},
		{"oscar", "a comment there and one of an open project that is gone"},
		{"heidi", "a node of a kind that no list shows, in the private project"},
		{"judy", "a lens that stands on a check's result of the private project"},
		{"kate", "a question in a conversation closed to the reader"},
		{"liam", "a message in a conversation closed to the reader"},
		{"paul", "a message that an agent of the private project wrote in a conversation whose stored parties the reader may see"},
		{"quinn", "a comment there with no stored row of its node"},
		{"ruth", "a lens whose stored row names no project"},
	}
	for _, held := range closed {
		if answer := page(held.person, "carol"); answer.Code != http.StatusOK {
			t.Errorf("while every project is open carol reads the page of %s, who holds %s, as %d %s, want 200, so a later 404 would prove nothing",
				held.person, held.holds, answer.Code, answer.Body.String())
		}
	}
	if answer := page("mona", "carol"); answer.Code != http.StatusNotFound {
		t.Errorf("while every project is open carol reads the page of mona, whose only comment is gone, as %d %s, want 404", answer.Code, answer.Body.String())
	}
	apitest.SeedExec(t, database, "a private project", `update projects set owner = 'alice', visibility = 'private' where key = 'HIDE'`)

	nobody := page("nobody-at-all", "carol")
	if nobody.Code != http.StatusNotFound {
		t.Fatalf("a login nobody holds answers %d %s, want 404", nobody.Code, nobody.Body.String())
	}
	emptyList := list("nobody-at-all", "carol")
	if !strings.HasPrefix(emptyList, "200 ") {
		t.Fatalf("/api/v2 lists the nodes of a login nobody holds as %s, want an empty 200", emptyList)
	}
	for _, held := range closed {
		answer := page(held.person, "carol")
		if answer.Code != nobody.Code || answer.Body.String() != nobody.Body.String() || answer.Header().Get("Content-Type") != nobody.Header().Get("Content-Type") {
			t.Errorf("carol reads the page of %s, who holds %s, as %d %s, and a login nobody holds as %d %s",
				held.person, held.holds, answer.Code, answer.Body.String(), nobody.Code, nobody.Body.String())
		}
		if got := list(held.person, "carol"); got != emptyList {
			t.Errorf("carol lists the nodes of %s as %s and those of a login nobody holds as %s", held.person, got, emptyList)
		}
		if own := page(held.person, held.person); own.Code != http.StatusOK {
			t.Errorf("%s reads their own page as %d %s, want 200", held.person, own.Code, own.Body.String())
		}
	}

	for _, shown := range []struct {
		person, reader string
		rows           map[string]personPageRow
	}{
		{"frank", "frank", nil},
		{"frank", "alice", map[string]personPageRow{inPrivate.ID: {kind: "comment", visibility: "project"}}},
		{"heidi", "alice", nil},
		{"ivan", "carol", nil},
		{"ruth", "alice", map[string]personPageRow{unplaced: {kind: "lens", visibility: "project"}}},
	} {
		if answer := page(shown.person, shown.reader); answer.Code != http.StatusOK {
			t.Errorf("%s reads the page of %s as %d %s, want 200", shown.reader, shown.person, answer.Code, answer.Body.String())
		}
		requirePage(t, nodes(shown.person, shown.reader), shown.person, shown.rows)
	}
}
