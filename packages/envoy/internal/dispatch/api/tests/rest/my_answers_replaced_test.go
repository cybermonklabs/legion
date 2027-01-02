//go:build testhooks

package rest_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownhistory"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func replacedMyAnswers(t *testing.T, served *api.ServerForTest, login, query string) displaymodel.MyAnswersResponse {
	t.Helper()
	r := testserver.WithAdmittedCaller(t, served, apitest.NewDispatchRequest(t, http.MethodGet, "/api/v1/me/answers"+query, nil, login))
	caller, ok := api.ServerActingPersonForTest(served, httptest.NewRecorder(), r)
	if !ok {
		t.Fatalf("%s is no acting person", login)
	}
	limit, offset, err := ownhistory.Page(r)
	if err != nil {
		t.Fatalf("%s: read the page: %v", query, err)
	}
	filters, err := ownhistory.Parse(r)
	if err != nil {
		t.Fatalf("%s: read the filters: %v", query, err)
	}
	args := []any{model.CanonicalLogin(caller.ID), limit, offset, refs.VisibilityArg(caller)}
	where := filters.Where(&args, ownhistory.Columns{
		Project: "coalesce(i.project_key, ar.project_key)", Issue: "coalesce(a.issue_key, ar.issue_key)",
		ActRecorded: "coalesce(m.act, 'null'::jsonb) <> 'null'::jsonb", TokenName: "m.act->>'token_name'", At: "m.at",
	}, refs.IssuesUnder)
	rows, err := api.ServerDepsForTest(served).Store.Pool.Query(r.Context(), `
		with answered as (
		`+askrows.AnswerEvents(`e.created_at as at, 'answer' as kind, e.payload->>'id' as ask_id,
		       e.payload->'answer' as answer, null::uuid as reply_id, null::text as body, e.id as event_id,
		       null::timestamptz as reply_edited_at, null::timestamptz as deleted_at, null::jsonb as deleted_by,
		       coalesce(nullif(e.actor->'act', 'null'::jsonb), e.payload->'answer'->'act') as act`, `events e`,
		`user_threads_login(e.actor->>'id') = $1`)+`
		), mine as (
			select * from answered
			union all
			select c.created_at, 'reply', c.ask_id::text, null, c.id, c.body, null, c.edited_at, c.deleted_at, c.deleted_by, c.author->'act'
			from comments c
			where c.ask_id is not null and c.author->>'kind' = 'user' and user_threads_login(c.author->>'id') = $1
		)
		select count(*) over () as total, m.at, m.kind, m.ask_id, m.answer, m.reply_id, m.body, m.event_id, m.reply_edited_at, m.deleted_at, m.deleted_by, m.act,
		       `+askrows.ItemRoute+` as ref,
		       a.question, a.kind, a.row_state, a.row_answer, a.node_answer, a.edited_at,
		       i.key, i.title, ar.project_key, ar.slug, ar.name, a.person as waiting_on_person,
		       i.project_key, `+refs.TopIssueOf("coalesce(a.issue_key, ar.issue_key)")+`,
		       `+refs.ScopeColumn("ask", "a.id", "$4")+`,
		       case when m.reply_id is not null then `+refs.ScopeColumn("comment", "m.reply_id", "$4")+` end
		from mine m
		join `+askrows.Unchecked(askrows.ID, askrows.IssueKey, askrows.ArtifactID, askrows.Question, askrows.Kind, askrows.EditedAt,
		askrows.RowState, askrows.RowAnswer, askrows.NodeAnswer, askrows.Person)+` a on a.id = m.ask_id::uuid
		left join issues i on i.key = a.issue_key
		left join artifacts ar on ar.id = a.artifact_id
		where true `+where+`
		order by m.at desc, m.event_id desc nulls last, m.reply_id desc nulls last
		limit $2 offset $3
	`, args...)
	if err != nil {
		t.Fatalf("%s: read the replaced statement: %v", query, err)
	}
	response := displaymodel.MyAnswersResponse{Rows: []displaymodel.MyAnswerRow{}, Limit: limit, Offset: offset}
	reader := api.ServerReadDisplayTreesForTest(served, r.Context(), texttrees.Wanted(r))
	tokens := map[int]string{}
	var row displaymodel.MyAnswerRow
	var total int
	var answer, act, deletedBy, askAnswer, nodeAnswer []byte
	var state string
	var replyID, body, issueKey, issueTitle, project, slug, name, person, issueProject, root, scope, replyScope *string
	var replyEditedAt, deletedAt, editedAt *time.Time
	if _, err := pgx.ForEachRow(rows, []any{
		&total, &row.At, &row.Kind, &row.AskID, &answer, &replyID, &body, &row.EventID, &replyEditedAt, &deletedAt, &deletedBy, &act,
		&row.Ref, &row.Question, &row.AskKind, &state, &askAnswer, &nodeAnswer, &editedAt,
		&issueKey, &issueTitle, &project, &slug, &name, &person, &issueProject, &root, &scope, &replyScope,
	}, func() error {
		listed := displaymodel.MyAnswerRow{MyAnswerAsk: row.MyAnswerAsk}
		listed.EditedAt, listed.WaitingOnPerson, listed.Root = apiform.TimestampPtr(editedAt), core.DerefForTest(person), core.DerefForTest(root)
		listed.NamedDocument = model.NamedDocumentOf(model.ScopeNamed(scope))
		if issueKey != nil {
			listed.Owner.Issue, listed.Project = &model.OpenAskIssue{Key: *issueKey, Title: *issueTitle}, core.DerefForTest(issueProject)
		} else {
			listed.Owner.Document = &model.OpenAskDocument{Project: *project, Slug: *slug, Name: *name}
		}
		ask, err := asks.ReadAnswer(row.AskID, state, askAnswer, nodeAnswer)
		if err != nil {
			return err
		}
		listed.AskState = ask.State
		if replyID != nil {
			reply := &displaymodel.MyAnswerReply{ID: *replyID, Body: *body, EditedAt: replyEditedAt, NamedDocument: model.NamedDocumentOf(model.ScopeNamed(replyScope))}
			if reply.DeletedAt, reply.DeletedBy, err = model.DeletedPostMark(deletedAt, deletedBy); err != nil {
				return err
			}
			reader.Body(&reply.BodyTree, reply.Body)
			listed.Reply = reply
			response.Rows = append(response.Rows, listed)
			return nil
		}
		var given *model.AskAnswer
		if err := json.Unmarshal(answer, &given); err != nil {
			return err
		}
		listed.EventID, listed.Answer = row.EventID, texttrees.NewAskAnswer(given, reader)
		listed.Current = given != nil && ask.State == asks.StateAnswered && ask.Answer != nil && ask.Answer.At.Equal(given.At)
		if len(act) != 0 {
			var recorded model.ActorAct
			if err := json.Unmarshal(act, &recorded); err != nil {
				return err
			}
			if recorded.TokenID != "" {
				listed.ThroughToken = &model.MyAnswerToken{Session: recorded.Session, TokenName: recorded.TokenName, Scopes: recorded.Scopes}
				if len(recorded.Scopes) == 0 {
					tokens[len(response.Rows)] = recorded.TokenID
				}
			}
		}
		response.Rows = append(response.Rows, listed)
		return nil
	}); err != nil {
		t.Fatalf("%s: collect the replaced statement's rows: %v", query, err)
	}
	for index, id := range tokens {
		held, err := access.TokenScopes(r.Context(), api.ServerDepsForTest(served).Store.Pool, login, []string{id})
		if err != nil {
			t.Fatalf("%s: read the scopes of token %s: %v", query, id, err)
		}
		response.Rows[index].ThroughToken.Scopes = append([]string{}, held[id]...)
	}
	for index := range response.Rows {
		reader.Text(&response.Rows[index].QuestionTree, response.Rows[index].Question)
	}
	reader.Resolve()
	response.Total = total
	return response
}

func requireReplacedMyAnswers(t *testing.T, handler http.Handler, served *api.ServerForTest, login, filters string) int {
	t.Helper()
	at := func(limit, offset int) string {
		page := fmt.Sprintf("?limit=%d&offset=%d", limit, offset)
		if filters != "" {
			page += "&" + filters
		}
		return page
	}
	total := replacedMyAnswers(t, served, login, at(1, 0)).Total
	for _, page := range [][2]int{{200, 0}, {3, 2}, {50, max(total-1, 0)}, {50, total}, {50, total + 1}} {
		query := at(page[0], page[1])
		want := httptest.NewRecorder()
		replaced := replacedMyAnswers(t, served, login, query)
		core.WriteJSON(want, http.StatusOK, replaced)
		got := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/me/answers"+query, nil, login)
		if got.Code != http.StatusOK || !bytes.Equal(got.Body.Bytes(), want.Body.Bytes()) {
			t.Errorf("%s: GET /api/v1/me/answers%s: status=%d\ngot  %s\nwant %s", login, query, got.Code, got.Body, want.Body)
		}
		if filters != "" {
			continue
		}
		items := make([]map[string]json.RawMessage, len(replaced.Rows))
		for index, row := range replaced.Rows {
			encoded, err := json.Marshal(row)
			if err != nil {
				t.Fatal(err)
			}
			var item map[string]json.RawMessage
			if err := json.Unmarshal(encoded, &item); err != nil {
				t.Fatal(err)
			}
			if row.WaitingOnPerson == "" {
				item["waiting_on_person"] = json.RawMessage("null")
			}
			if row.Kind == "answer" {
				item["agreement"], item["answer_event_id"] = json.RawMessage("null"), item["event_id"]
				if row.ThroughToken == nil {
					item["through_token"] = json.RawMessage("null")
				}
			}
			item["labels"] = json.RawMessage("[]")
			items[index] = item
		}
		want = httptest.NewRecorder()
		core.WriteJSON(want, http.StatusOK, routing.NewPage(items, total, routing.PageQuery{Limit: page[0], Offset: page[1]}))
		got = apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/answers"+query, nil, login)
		if got.Code != http.StatusOK || !apitest.SameJSON(t, got.Body.Bytes(), want.Body.Bytes()) {
			t.Errorf("%s: GET /api/v2/me/answers%s: status=%d\ngot  %s\nwant %s", login, query, got.Code, got.Body, want.Body)
		}
	}
	return total
}

type replacedAnswersSeed struct {
	handler           http.Handler
	served            *api.ServerForTest
	database          *store.Store
	root, child, leaf string
}

func seedReplacedAnswers(t *testing.T) replacedAnswersSeed {
	t.Helper()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	root := apitest.CreateInteractionIssue(t, handler, "TEST", "Root", "A spec")
	child := apitest.CreateAnswerListIssue(t, handler, "Child")
	leaf := apitest.CreateAnswerListIssue(t, handler, "Leaf")
	other := apitest.CreateInteractionIssue(t, handler, "OTHER", "Other project", "A spec")
	for _, link := range [][2]string{{child.Key, root.Key}, {leaf.Key, child.Key}} {
		if linked := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+link[0], map[string]any{"parent": link[1]}, "alice"); linked.Code != http.StatusOK {
			t.Fatalf("put %s under %s: status=%d body=%s", link[0], link[1], linked.Code, linked.Body)
		}
	}
	document := testserver.CreateProjectDocument(t, handler, "OTHER", "Runbook", "# Runbook\n")
	token := apitest.MintPersonalToken(t, handler, "alice", "decision-reader", []string{model.ScopePerson})

	exec := func(what, statement string, args ...any) {
		t.Helper()
		apitest.SeedExec(t, database, what, statement, args...)
	}
	answer := func(askID, login string) {
		t.Helper()
		if answered := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", map[string]any{"text": login + "'s answer"}, login); answered.Code != http.StatusOK {
			t.Fatalf("%s answers %s: status=%d body=%s", login, askID, answered.Code, answered.Body)
		}
	}
	answerThroughToken := func(askID string) {
		t.Helper()
		if answered := apitest.AnswerAsToken(t, handler, askID, token.Token, "", map[string]any{"text": "An agent's answer"}); answered.Code != http.StatusOK {
			t.Fatalf("answer %s through the token: status=%d body=%s", askID, answered.Code, answered.Body)
		}
	}
	reply := func(ask model.Ask, login, body string) model.Comment {
		t.Helper()
		target := "/api/v1/issues/" + other.Key + "/comments"
		if ask.IssueKey != nil {
			target = "/api/v1/issues/" + *ask.IssueKey + "/comments"
		}
		replied := apitest.DispatchRequest(t, handler, http.MethodPost, target, map[string]string{"ask_id": ask.ID, "body": body}, login)
		if replied.Code != http.StatusCreated {
			t.Fatalf("%s replies to %s: status=%d body=%s", login, ask.ID, replied.Code, replied.Body)
		}
		return apitest.DecodeBody[model.Comment](t, replied)
	}
	const copyAnswer = `
		insert into events (id, issue_key, seq, type, actor, payload, notify, created_at)
		select coalesce($2, nextval(pg_get_serial_sequence('events', 'id'))), issue_key, seq + $3, type, coalesce($4::jsonb, actor), payload, false, created_at + interval '1 hour'
		from events where type = 'ask.answered' and payload->>'id' = $1 order by id limit 1`

	onRoot := apitest.CreateAnswerListAsk(t, handler, root.Key, "On the root")
	answer(onRoot.ID, "alice")
	reply(onRoot, "alice", "Alice on the root")
	reply(onRoot, "bob", "Bob on the root")
	exec("alice's answer restored by alice", copyAnswer, onRoot.ID, nil, 100000, nil)
	exec("alice's answer restored by bob", copyAnswer, onRoot.ID, nil, 200000, `{"kind":"user","id":"bob"}`)

	lowerLate := apitest.CreateAnswerListAsk(t, handler, child.Key, "A lower event id written last")
	answer(lowerLate.ID, "alice")
	exec("an earlier event of alice's answer written last", copyAnswer, lowerLate.ID, -5, 100000, nil)

	tokenAsk := apitest.CreateAnswerListAsk(t, handler, child.Key, "Answered through a token")
	answerThroughToken(tokenAsk.ID)
	noToken := apitest.CreateAnswerListAsk(t, handler, leaf.Key, "An act that names no token")
	answerThroughToken(noToken.ID)
	exec("take the token out of the act", `update events set actor = jsonb_set(actor, '{act}', '{"session":"ses_agent"}') where type = 'ask.answered' and payload->>'id' = $1`, noToken.ID)
	oldAct := apitest.CreateAnswerListAsk(t, handler, leaf.Key, "An act that only the answer records")
	answerThroughToken(oldAct.ID)
	exec("keep the act in the answer alone", `update events set payload = jsonb_set(payload, '{answer,act}', actor->'act'), actor = jsonb_set(actor, '{act}', 'null') where type = 'ask.answered' and payload->>'id' = $1`, oldAct.ID)

	mixed := apitest.CreateAnswerListAsk(t, handler, other.Key, "Written under another case")
	answer(mixed.ID, "alice")
	exec("store the answer under Alice", `update events set actor = jsonb_set(actor, '{id}', '"Alice"'), payload = jsonb_set(payload, '{answer,user}', '"Alice"') where type = 'ask.answered' and payload->>'id' = $1`, mixed.ID)
	facts.ExecItems(t, database.Pool, `update comments set author = jsonb_set(author, '{id}', '"Alice"') where id = $1`, reply(mixed, "alice", "Alice under another case").ID)

	changed := apitest.CreateChangeableAsk(t, handler, root.Key)
	first := apitest.AnswerAskForChange(t, handler, changed.ID, "alice", "Ship", nil)
	firstAt := apiform.Timestamp(first.Answer.At)
	apitest.AnswerAskForChange(t, handler, changed.ID, "alice", "Hold", &firstAt)

	onIssueDocument := apitest.CreateAnswerListAsk(t, handler, leaf.Key, "On an issue's document")
	answer(onIssueDocument.ID, "alice")
	reply(onIssueDocument, "alice", "Alice on the issue's document")
	facts.ExecItems(t, database.Pool, `update asks set issue_key = null, artifact_id = $2 where id = $1`, onIssueDocument.ID, leaf.PrimaryArtifactID)
	created := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/asks", map[string]any{"question": "On a project's document", "actor": apitest.SessionActor()})
	if created.Code != http.StatusCreated {
		t.Fatalf("ask on the project's document: status=%d body=%s", created.Code, created.Body)
	}
	onDocument := apitest.DecodeBody[model.Ask](t, created)
	answer(onDocument.ID, "alice")
	exec("alice's reply on the project's document", `insert into comments (artifact_id, ask_id, author, body, turn) values ($1, $2, '{"kind":"user","id":"alice"}', 'Alice on the document', 'human')`, document.ID, onDocument.ID)

	edited := apitest.CreateAnswerListAsk(t, handler, root.Key, "Edited after its answer")
	answer(edited.ID, "bob")
	deleted := reply(edited, "alice", "Alice takes this back")
	exec("edit the ask", `update asks set question = 'Edited since', edited_at = now() where id = $1`, edited.ID)
	if gone := apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v1/comments/"+deleted.ID, nil, "alice"); gone.Code != http.StatusOK {
		t.Fatalf("delete the reply: status=%d body=%s", gone.Code, gone.Body)
	}

	tied := time.Date(2026, 1, 2, 3, 4, 5, 678000, time.UTC)
	facts.ExecItems(t, database.Pool, `update comments set created_at = $1 where ask_id = any($2::uuid[])`, tied, []string{onRoot.ID, mixed.ID})
	exec("give the answers of three asks that time", `update events set created_at = $1 where type = 'ask.answered' and payload->>'id' = any($2::text[])`, tied, []string{onRoot.ID, tokenAsk.ID, onDocument.ID})
	return replacedAnswersSeed{handler: handler, served: served, database: database, root: root.Key, child: child.Key, leaf: leaf.Key}
}

func TestMyAnswersAnswerWhatTheReplacedStatementAnswers(t *testing.T) {
	t.Parallel()
	seed := seedReplacedAnswers(t)
	bounds := "since=" + url.QueryEscape("2026-01-02T03:04:05.000678Z")
	later := "since=" + url.QueryEscape("2026-01-02T03:04:05.000679Z")
	until := "until=" + url.QueryEscape("2026-01-02T03:04:05.000678Z")
	for _, reader := range []struct {
		login   string
		filters string
		total   int
	}{
		{"alice", "", 15},
		{"alice", "project=TEST", 11},
		{"alice", "project=OTHER", 4},
		{"alice", "project=TEST&project=OTHER", 15},
		{"alice", "project=NONE", 0},
		{"alice", "root=" + seed.root, 11},
		{"alice", "root=" + seed.child, 6},
		{"alice", "root=TEST-999999", 0},
		{"alice", "through_token=yes", 3},
		{"alice", "through_token=no", 12},
		{"alice", "through_token=decision-reader", 2},
		{"alice", "through_token=absent", 0},
		{"alice", bounds, 15},
		{"alice", later, 10},
		{"alice", until, 5},
		{"alice", "project=TEST&" + until, 3},
		{"alice", "project=TEST&root=" + seed.child + "&through_token=yes&" + bounds + "&" + until, 1},
		{"bob", "", 2},
		{"bob", "project=TEST", 2},
		{"carol", "", 0},
	} {
		t.Run(reader.login+"?"+reader.filters, func(t *testing.T) {
			if total := requireReplacedMyAnswers(t, seed.handler, seed.served, reader.login, reader.filters); total != reader.total {
				t.Errorf("the replaced statement lists %d rows, want %d", total, reader.total)
			}
		})
	}
}
