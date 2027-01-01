//go:build testhooks

package rest_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestListMyAnswersReturnsOwnAnswersAndRepliesNewestFirst(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	firstIssue := apitest.CreateInteractionIssue(t, handler, "TEST", "First answer", "A spec")
	secondIssue := apitest.CreateAnswerListIssue(t, handler, "Second answer")
	thirdIssue := apitest.CreateAnswerListIssue(t, handler, "Reply only")
	firstAsk := apitest.CreateAnswerListAsk(t, handler, firstIssue.Key, "First question")
	secondAsk := apitest.CreateAnswerListAsk(t, handler, secondIssue.Key, "Second question")
	thirdAsk := apitest.CreateAnswerListAsk(t, handler, thirdIssue.Key, "Reply question")

	for _, answer := range []struct {
		ask   model.Ask
		login string
		text  string
	}{
		{firstAsk, "alice", "First answer."},
		{secondAsk, "alice", "Second answer."},
		{apitest.CreateAnswerListAsk(t, handler, thirdIssue.Key, "Bob question"), "bob", "Bob answer."},
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+answer.ask.ID+"/answer", map[string]any{
			"text": answer.text,
		}, answer.login)
		if response.Code != http.StatusOK {
			t.Fatalf("answer %q: status=%d body=%s", answer.ask.Question, response.Code, response.Body.String())
		}
	}
	replied := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+thirdIssue.Key+"/comments", map[string]string{
		"ask_id": thirdAsk.ID,
		"body":   "Alice's reply.",
	}, "alice")
	if replied.Code != http.StatusCreated {
		t.Fatalf("write ask reply: status=%d body=%s", replied.Code, replied.Body.String())
	}

	answers := testserver.GetMyAnswers(t, handler, "alice", "")
	if answers.Total != 3 || len(answers.Rows) != 3 || answers.Limit != 50 || answers.Offset != 0 {
		t.Fatalf("answer page = %#v, want three default-page rows", answers)
	}
	if got := []string{answers.Rows[0].Kind, answers.Rows[1].AskID, answers.Rows[2].AskID}; strings.Join(got, ",") != "reply,"+secondAsk.ID+","+firstAsk.ID {
		t.Fatalf("answer order = %v, want reply, second answer, first answer", got)
	}
	if reply := answers.Rows[0].Reply; reply == nil || reply.Body != "Alice's reply." {
		t.Fatalf("reply row = %#v", answers.Rows[0])
	}
	for _, row := range answers.Rows[1:] {
		if row.Kind != "answer" || row.Answer == nil || !row.Current || row.Answer.User != "alice" {
			t.Fatalf("answer row = %#v, want Alice current answer", row)
		}
		if row.Owner.Issue == nil || row.Ref != "/issues/"+row.Owner.Issue.Key+"/asks/"+row.AskID {
			t.Fatalf("answer owner/ref = %#v, want the ask's item route", row)
		}
	}
	for _, row := range answers.Rows {
		if row.Question == "Bob question" {
			t.Fatalf("Bob's answer leaked into Alice's page: %#v", row)
		}
	}

	page := testserver.GetMyAnswers(t, handler, "alice", "?limit=1&offset=1")
	if page.Total != 3 || page.Limit != 1 || page.Offset != 1 || len(page.Rows) != 1 || page.Rows[0].AskID != secondAsk.ID {
		t.Fatalf("answer page at offset one = %#v", page)
	}
	if invalid := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/me/answers?limit=0", nil, "alice"); invalid.Code != http.StatusBadRequest || !strings.Contains(invalid.Body.String(), `"code":"INVALID_QUERY"`) {
		t.Fatalf("invalid answer page: status=%d body=%s", invalid.Code, invalid.Body.String())
	}
	if bearer := apitest.SessionRequest(t, handler, http.MethodGet, "/api/v1/me/answers", nil); bearer.Code != http.StatusForbidden ||
		!strings.Contains(bearer.Body.String(), `"code":"`+apicode.OAuthScopeRequired.V1Name()+`"`) {
		t.Fatalf("the shared token's answer page: status=%d body=%s, want 403 %s", bearer.Code, bearer.Body.String(), apicode.OAuthScopeRequired.V1Name())
	}
	own := apitest.AgentRequest(t, handler, http.MethodGet, "/api/v1/me/answers", nil,
		testserver.PersonalTokenHolding(t, database, model.ScopePerson))
	if own.Code != http.StatusOK {
		t.Fatalf("Alice's own token reading her answer page: status=%d body=%s", own.Code, own.Body.String())
	}
	if read := apitest.DecodeBody[testserver.MyAnswersRead](t, own); read.Total != 3 {
		t.Fatalf("Alice's own token read %d answers, want her three", read.Total)
	}
}

func TestListMyAnswersListsAnAnswerStoredInAnotherCase(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Answers stored in another case", "A spec")
	answeredAsk := apitest.CreateAnswerListAsk(t, handler, issue.Key, "Answered under another case")
	repliedAsk := apitest.CreateAnswerListAsk(t, handler, issue.Key, "Replied to under another case")
	if answered := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+answeredAsk.ID+"/answer",
		map[string]string{"text": "Alice's answer, stored as an earlier build spelled her login."}, "alice"); answered.Code != http.StatusOK {
		t.Fatalf("answer the ask: status=%d body=%s", answered.Code, answered.Body.String())
	}
	replied := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]string{
		"ask_id": repliedAsk.ID,
		"body":   "Alice's reply, stored as an earlier build spelled her login.",
	}, "alice")
	if replied.Code != http.StatusCreated {
		t.Fatalf("write ask reply: status=%d body=%s", replied.Code, replied.Body.String())
	}
	reply := apitest.DecodeBody[model.Comment](t, replied)

	moved, err := database.Pool.Exec(context.Background(),
		`update events set actor = jsonb_set(actor, '{id}', '"Alice"'),
		        payload = jsonb_set(payload, '{answer,user}', '"Alice"')
		 where type = 'ask.answered' and payload->>'id' = $1`, answeredAsk.ID)
	if err != nil {
		t.Fatalf("store the answer under \"Alice\": %v", err)
	}
	if moved.RowsAffected() != 1 {
		t.Fatalf("restated %d ask.answered event(s) of ask %s, want the one the answer appended", moved.RowsAffected(), answeredAsk.ID)
	}
	if moved, err := database.Pool.Exec(context.Background(),
		`update comments set author = jsonb_set(author, '{id}', '"Alice"') where id = $1`, reply.ID); err != nil {
		t.Fatalf("store the reply under \"Alice\": %v", err)
	} else if moved.RowsAffected() != 1 {
		t.Fatalf("restated %d comment(s) with id %s, want the reply", moved.RowsAffected(), reply.ID)
	}

	answers := testserver.GetMyAnswers(t, handler, "alice", "")
	var replies, answersToAsk int
	for _, row := range answers.Rows {
		switch {
		case row.Kind == "reply" && row.Reply != nil && row.Reply.ID == reply.ID:
			replies++
		case row.Kind == "answer" && row.AskID == answeredAsk.ID:
			answersToAsk++
		}
	}
	if replies != 1 {
		t.Errorf("alice's answers = %#v, want her one reply %s, stored under \"Alice\" by an earlier build", answers, reply.ID)
	}
	if answersToAsk != 1 {
		t.Errorf("alice's answers = %#v, want her one answer to ask %s, stored under \"Alice\" by an earlier build", answers, answeredAsk.ID)
	}
	if answers.Total != 2 {
		t.Errorf("alice's answers hold %d row(s) in total, want 2: her one reply and her one answer", answers.Total)
	}
	if len(answers.Rows) != 2 {
		t.Errorf("alice's answers list %d row(s) on the page, want 2: her one reply and her one answer", len(answers.Rows))
	}
}

func TestListMyAnswersIncludesDocumentAnswers(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	if created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key":  "TEST",
		"name": "Test project",
	}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", created.Code, created.Body.String())
	}
	document := testserver.CreateProjectDocument(t, handler, "TEST", "Runbook", "# Runbook\n")
	created := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/asks", map[string]any{
		"question": "Document question",
		"actor":    apitest.SessionActor(),
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create document ask: status=%d body=%s", created.Code, created.Body.String())
	}
	ask := apitest.DecodeBody[model.Ask](t, created)
	if answered := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer", map[string]string{"text": "Document answer."}, "alice"); answered.Code != http.StatusOK {
		t.Fatalf("answer document ask: status=%d body=%s", answered.Code, answered.Body.String())
	}

	answers := testserver.GetMyAnswers(t, handler, "alice", "")
	if len(answers.Rows) != 1 {
		t.Fatalf("document answers = %#v", answers)
	}
	row := answers.Rows[0]
	if row.Owner.Document == nil || row.Owner.Document.Project != "TEST" || row.Owner.Document.Slug != document.Slug || row.Ref != "/projects/TEST/documents/"+document.Slug+"?ask="+ask.ID {
		t.Fatalf("document answer owner/ref = %#v", row)
	}
}

func TestListMyAnswersCollapsesRestoredAnswerEvents(t *testing.T) {
	t.Parallel()
	handler, database := testserver.BlockAskHandler(t)
	issue, askID := apitest.SeedBlockAsk(t, handler, "Restored answer", "decision", apitest.TransportAsk, "Which transport?")
	before := testserver.ReadBlockAsk(t, handler, askID)
	if answered := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", map[string]any{
		"selected":           []string{"REST"},
		"expected_edited_at": before.EditedAt,
	}, "alice"); answered.Code != http.StatusOK {
		t.Fatalf("answer block ask: status=%d body=%s", answered.Code, answered.Body.String())
	}
	if deleted := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops": []map[string]string{{"op": "delete", "block": "decision"}},
	}, "bob"); deleted.Code != http.StatusOK {
		t.Fatalf("delete answered block: status=%d body=%s", deleted.Code, deleted.Body.String())
	}
	apitest.SettleDocument(t, handler, issue.PrimaryArtifactID, issue.Key, "after-delete")
	if _, err := database.Pool.Exec(context.Background(), `
		update asks
		set state = 'resolved', answer = null,
		    resolution = jsonb_build_object(
		      'kind', 'retracted',
		      'reason', 'removed from the document in version 3',
		      'actor', jsonb_build_object('kind', 'system', 'id', 'document-settlement'),
		      'at', now()
		    )
		where id = $1
	`, askID); err != nil {
		t.Fatalf("seed legacy settlement retraction: %v", err)
	}
	if restored := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": apitest.TransportAsk}},
	}, "bob"); restored.Code != http.StatusOK {
		t.Fatalf("restore answered block: status=%d body=%s", restored.Code, restored.Body.String())
	}
	apitest.SettleDocument(t, handler, issue.PrimaryArtifactID, issue.Key, "after-restore")

	var answeredEvents []apitest.AskEvent
	for _, event := range apitest.IssueAskEvents(t, handler, issue.Key) {
		if event.Type == "ask.answered" && event.Payload.ID == askID {
			answeredEvents = append(answeredEvents, event)
		}
	}
	if len(answeredEvents) != 2 {
		t.Fatalf("ask.answered events = %d, want initial answer and restoration", len(answeredEvents))
	}
	if answeredEvents[0].Payload.Restored || !answeredEvents[1].Payload.Restored {
		t.Fatalf("restored flags = %t, %t; want the answer unmarked and the restoration marked", answeredEvents[0].Payload.Restored, answeredEvents[1].Payload.Restored)
	}
	if bob := testserver.GetMyAnswers(t, handler, "bob", ""); len(bob.Rows) != 0 {
		t.Fatalf("restorer got an answer row: %#v", bob.Rows)
	}
	alice := testserver.GetMyAnswers(t, handler, "alice", "")
	if len(alice.Rows) != 1 || alice.Rows[0].AskID != askID || !alice.Rows[0].Current {
		t.Fatalf("restored answer rows = %#v, want Alice's one current answer", alice.Rows)
	}
	var answeredAt time.Time
	if err := database.Pool.QueryRow(t.Context(), `
		select created_at from events where type = 'ask.answered' and payload->>'id' = $1 order by id limit 1`, askID).Scan(&answeredAt); err != nil {
		t.Fatalf("read when alice answered: %v", err)
	}
	if at, err := time.Parse(time.RFC3339Nano, alice.Rows[0].At); err != nil || !at.Equal(answeredAt) {
		t.Errorf("the restored answer is listed at %s, %v, want the time of the answer itself, %s", alice.Rows[0].At, err, answeredAt)
	}
}

func TestListMyAnswersMarksAChangedAnswerAsNoLongerCurrent(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Changed answer page", "A spec")
	ask := apitest.CreateChangeableAsk(t, handler, issue.Key)
	first := apitest.AnswerAskForChange(t, handler, ask.ID, "alice", "Ship", nil)
	if first.Answer == nil {
		t.Fatal("first answer is missing")
	}
	firstAt := apiform.Timestamp(first.Answer.At)
	apitest.AnswerAskForChange(t, handler, ask.ID, "alice", "Hold", &firstAt)

	answers := testserver.GetMyAnswers(t, handler, "alice", "")
	if answers.Total != 2 || len(answers.Rows) != 2 {
		t.Fatalf("changed answer page = %#v, want both answers", answers)
	}
	newest, earlier := answers.Rows[0], answers.Rows[1]
	if newest.Answer == nil || newest.Answer.Selected[0] != "Hold" || !newest.Current {
		t.Fatalf("newest answer row = %#v, want current Hold", newest)
	}
	if earlier.Answer == nil || earlier.Answer.Selected[0] != "Ship" || earlier.Current {
		t.Fatalf("earlier answer row = %#v, want replaced Ship", earlier)
	}
}

func TestUserThreadsLoginReadsALoginAsCanonicalLoginDoes(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	for _, login := range []string{"alice", "Alice ", " ALICE@Example.COM\t", "\n\v\f\ralice\r\n"} {
		var read string
		if err := database.Pool.QueryRow(context.Background(), `select user_threads_login($1)`, login).Scan(&read); err != nil {
			t.Fatalf("user_threads_login(%q): %v", login, err)
		}
		if want := model.CanonicalLogin(login); read != want {
			t.Errorf("user_threads_login(%q) = %q, want %q, the login model.CanonicalLogin reads", login, read, want)
		}
	}
}

type answerFilterFixture struct {
	handler                  http.Handler
	root, child, leaf, other string
	asks                     []model.Ask
}

func newAnswerFilterFixture(t *testing.T) answerFilterFixture {
	t.Helper()
	handler, database := testserver.NewTestHandlerWithStore(t)
	root := apitest.CreateInteractionIssue(t, handler, "TEST", "Filter root", "A spec")
	child := apitest.CreateAnswerListIssue(t, handler, "Filter child")
	leaf := apitest.CreateAnswerListIssue(t, handler, "Filter leaf")
	other := apitest.CreateInteractionIssue(t, handler, "OTHER", "Other project", "A spec")
	for _, link := range [][2]string{{child.Key, root.Key}, {leaf.Key, child.Key}} {
		if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+link[0], map[string]any{"parent": link[1]}, "alice"); response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"parent":"`+link[1]+`"`) {
			t.Fatalf("parent: %d %s", response.Code, response.Body)
		}
	}
	token := apitest.MintPersonalToken(t, handler, "alice", "decision-reader", []string{model.ScopePerson})
	f := answerFilterFixture{handler: handler, root: root.Key, child: child.Key, leaf: leaf.Key, other: other.Key}
	for index, key := range []string{root.Key, child.Key, leaf.Key, other.Key} {
		ask := apitest.CreateAnswerListAsk(t, handler, key, fmt.Sprintf("Filter question %d", index))
		var answered *httptest.ResponseRecorder
		if index == 1 || index == 3 {
			answered = apitest.AnswerAsToken(t, handler, ask.ID, token.Token, "", map[string]any{"text": "Recorded answer"})
		} else {
			answered = apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer", map[string]any{"text": "Recorded answer"}, "alice")
		}
		if answered.Code != http.StatusOK {
			t.Fatalf("answer: %d %s", answered.Code, answered.Body)
		}
		f.asks = append(f.asks, ask)
	}
	document := testserver.CreateProjectDocument(t, handler, "OTHER", "Filter document", "# Filter document\n")
	created := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/asks", map[string]any{"question": "Document filter question", "actor": apitest.SessionActor()})
	if created.Code != http.StatusCreated {
		t.Fatalf("document ask: %d %s", created.Code, created.Body)
	}
	docAsk := apitest.DecodeBody[model.Ask](t, created)
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+docAsk.ID+"/answer", map[string]any{"text": "Document answer"}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("document answer: %d %s", response.Code, response.Body)
	}
	f.asks = append(f.asks, docAsk)
	for index, ask := range f.asks {
		at := time.Date(2026, 1, index+1, 12, 0, 0, 0, time.UTC)
		if _, err := database.Pool.Exec(context.Background(), `update events set created_at=$2 where type='ask.answered' and payload->>'id'=$1`, ask.ID, at); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func (f answerFilterFixture) require(t *testing.T, query string, indices ...int) {
	t.Helper()
	response := apitest.DispatchRequest(t, f.handler, http.MethodGet, "/api/v1/me/answers"+query, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("%s: %d %s", query, response.Code, response.Body)
	}
	page := apitest.DecodeBody[testserver.MyAnswersRead](t, response)
	if len(page.Rows) != len(indices) || page.Total != len(indices) {
		t.Fatalf("%s: rows=%d total=%d want %d: %s", query, len(page.Rows), page.Total, len(indices), response.Body)
	}
	for index, row := range page.Rows {
		if row.AskID != f.asks[indices[index]].ID {
			t.Fatalf("%s row %d = %+v want %s", query, index, row, f.asks[indices[index]].ID)
		}
	}
}

func TestMyAnswersFiltersByProject(t *testing.T) {
	t.Parallel()
	f := newAnswerFilterFixture(t)
	f.require(t, "?project=TEST", 2, 1, 0)
	f.require(t, "?project=OTHER", 4, 3)
	f.require(t, "?project=TEST&project=OTHER", 4, 3, 2, 1, 0)
	f.require(t, "?project=NONE")
	f.require(t, "?project=TEST&root="+f.child+"&through_token=yes", 1)
	page := testserver.GetMyAnswers(t, f.handler, "alice", "?project=TEST&limit=1&offset=1")
	if page.Total != 3 || len(page.Rows) != 1 || page.Rows[0].AskID != f.asks[1].ID {
		t.Fatalf("filter before paging: %+v", page)
	}
}

func TestMyAnswersFiltersByRoot(t *testing.T) {
	t.Parallel()
	f := newAnswerFilterFixture(t)
	f.require(t, "?root="+f.root, 2, 1, 0)
	f.require(t, "?root="+f.child, 2, 1)
	f.require(t, "?root=TEST-999999")
	f.require(t, "?root="+f.child+"&project=OTHER")
	f.require(t, "?root="+f.child+"&through_token=no", 2)
}

func TestARootPageOfALongListOfMyAnswersComparesNoItemWithEachIssueOfTheTree(t *testing.T) {
	t.Parallel()
	recorder := &storetest.StatementArgsRecorder{}
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Tracer: recorder})
	root := apitest.CreateInteractionIssue(t, handler, "TEST", "The root of a large tree", "A spec").Key
	apitest.SeedExec(t, database, "a tree of 400 issues and 600 issues outside it", `
		insert into issues (key, project_key, number, title, parent_key, created_by, rank)
		select 'TEST-' || 10000 + n, 'TEST', 10000 + n, 'Issue ' || n,
		       case when n = 1 then $1 when n < 400 then 'TEST-' || 10000 + n / 2 end,
		       '{"kind":"user","id":"alice"}', 'U' || lpad(n::text, 8, '0') || 'V'
		from generate_series(1, 999) n order by n`, root)
	apitest.SeedExec(t, database, "an ask of each issue that holds a reply", `
		insert into asks (issue_key, author, question)
		select 'TEST-' || 10000 + n, '{"kind":"session","id":"ses_agent"}', 'Question ' || n
		from generate_series(1, 999) n where n <= 60 or n >= 400`)
	apitest.SeedExec(t, database, "alice's 60 replies in the tree and her 1,800 later ones outside it", `
		insert into comments (issue_key, ask_id, author, body, turn, created_at)
		select i.key, a.id, '{"kind":"user","id":"alice"}', 'Reply ' || g, 'human',
		       '2026-01-01'::timestamptz + make_interval(days => case when i.number < 10400 then 0 else g end, secs => i.number)
		from generate_series(1, 3) g cross join asks a join issues i on i.key = a.issue_key
		where i.number >= 10400 or g = 1`)
	apitest.SeedExec(t, database, "statistics", `analyze issues, asks, comments, person_answers`)

	const answers, issues = 60 + 1800, 1000
	for _, offset := range []int{0, 50} {
		target := fmt.Sprintf("/api/v1/me/answers?root=%s&limit=10&offset=%d", root, offset)
		listed := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if page := apitest.DecodeBody[testserver.MyAnswersRead](t, listed); listed.Code != http.StatusOK || page.Total != 60 || len(page.Rows) != 10 {
			t.Fatalf("GET %s: status=%d total=%d rows=%d, want 10 rows of 60", target, listed.Code, page.Total, len(page.Rows))
		}
		sent := recorder.Matching("from person_answers mine")
		statement := sent[len(sent)-1]
		plan, explained := apitest.AnalyzePlan(t, database, statement.SQL, statement.Args...)
		var discarded float64
		for _, node := range plan.EveryNode() {
			discarded += node.Loops * node.RemovedByJoin
		}
		if discarded > answers+issues {
			t.Errorf("GET %s: its plan discards %.0f compared pairs of rows, want at most %d, the %d answers and the %d issues:\n%s", target, discarded, answers+issues, answers, issues, explained)
		}
	}
}

func TestMyAnswersFiltersByThroughToken(t *testing.T) {
	t.Parallel()
	f := newAnswerFilterFixture(t)
	f.require(t, "?through_token=yes", 3, 1)
	f.require(t, "?through_token=no", 4, 2, 0)
	f.require(t, "?through_token=decision-reader", 3, 1)
	f.require(t, "?through_token=absent")
	f.require(t, "?through_token=decision-reader&project=TEST", 1)
}

func TestMyAnswersFiltersByTime(t *testing.T) {
	t.Parallel()
	f := newAnswerFilterFixture(t)
	f.require(t, "?since=2026-01-03T12:00:00Z", 4, 3, 2)
	f.require(t, "?until=2026-01-02T12:00:00Z", 1, 0)
	f.require(t, "?since=2026-01-03T12:00:00.000000001Z", 4, 3)
	f.require(t, "?until=2026-01-03T11:59:59.999999999Z", 1, 0)
	f.require(t, "?since=2026-01-03T12:00:00.000000001Z&until=2026-01-03T12:00:00.000000999Z")
	f.require(t, "?since=2026-01-02T12:00:00Z&until=2026-01-03T12:00:00Z", 2, 1)
	f.require(t, "?since=2027-01-01T00:00:00Z")
	f.require(t, "?project=TEST&root="+f.root+"&through_token=yes&since=2026-01-02T12:00:00Z&until=2026-01-03T12:00:00Z", 1)
	for _, query := range []string{"?since=yesterday", "?until=tomorrow", "?since=2026-01-03T12:00:00Z&until=2026-01-02T12:00:00Z"} {
		response := apitest.DispatchRequest(t, f.handler, http.MethodGet, "/api/v1/me/answers"+query, nil, "alice")
		if response.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d %s", query, response.Code, response.Body)
		}
	}
}

func TestMyAnswersUnfilteredUnchanged(t *testing.T) {
	t.Parallel()
	f := newAnswerFilterFixture(t)
	f.require(t, "", 4, 3, 2, 1, 0)
	v1 := apitest.DispatchRequest(t, f.handler, http.MethodGet, "/api/v1/me/answers", nil, "alice")
	v2 := apitest.DispatchRequest(t, f.handler, http.MethodGet, "/api/v2/me/answers", nil, "alice")
	if v1.Code != http.StatusOK || v2.Code != http.StatusOK {
		t.Fatalf("unfiltered answers: v1=%d %s v2=%d %s", v1.Code, v1.Body, v2.Code, v2.Body)
	}
	var old struct {
		Items []map[string]any `json:"items"`
		Total int              `json:"total"`
	}
	var current struct {
		Rows  []map[string]any `json:"rows"`
		Total int              `json:"total"`
	}
	if err := json.Unmarshal(v1.Body.Bytes(), &current); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(v2.Body.Bytes(), &old); err != nil {
		t.Fatal(err)
	}
	v1Only := []string{"project", "root", "event_id", "through_token", "waiting_on_person"}
	for _, row := range old.Items {
		for _, property := range v1Only {
			if _, exists := row[property]; exists {
				t.Fatalf("frozen v2 answer carries v1-only %s: %s", property, v2.Body)
			}
		}
	}
	for _, row := range current.Rows {
		for _, property := range v1Only {
			delete(row, property)
		}
	}
	if !reflect.DeepEqual(current.Rows, old.Items) || current.Total != old.Total {
		t.Fatalf("v1's existing properties differ from the frozen v2 row: v1=%s v2=%s", v1.Body, v2.Body)
	}
	response := apitest.DispatchRequest(t, f.handler, http.MethodGet, "/api/v1/me/answers?project=TEST", nil, "alice")
	var read struct {
		Rows []struct {
			Project string `json:"project"`
			Root    string `json:"root"`
		} `json:"rows"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &read); err != nil {
		t.Fatal(err)
	}
	if len(read.Rows) != 3 || read.Rows[0].Project != "TEST" || read.Rows[0].Root != f.root {
		t.Fatalf("filtered issue metadata: %s", response.Body)
	}
}

func TestMyAnswersFiltersIncludeReplies(t *testing.T) {
	t.Parallel()
	f := newAnswerFilterFixture(t)
	posted := apitest.DispatchRequest(t, f.handler, http.MethodPost, "/api/v1/issues/"+f.root+"/comments", map[string]any{
		"ask_id": f.asks[0].ID, "body": "A reply in the tree",
	}, "alice")
	if posted.Code != http.StatusCreated {
		t.Fatalf("reply: %d %s", posted.Code, posted.Body)
	}
	reply := apitest.DecodeBody[model.Comment](t, posted)
	outside := apitest.DispatchRequest(t, f.handler, http.MethodPost, "/api/v1/issues/"+f.other+"/comments", map[string]any{
		"ask_id": f.asks[3].ID, "body": "A later reply outside the tree",
	}, "alice")
	if outside.Code != http.StatusCreated {
		t.Fatalf("outside reply: %d %s", outside.Code, outside.Body)
	}
	query := "?project=TEST&root=" + f.root + "&through_token=no&since=" + url.QueryEscape(reply.CreatedAt.Format(time.RFC3339Nano))
	page := testserver.GetMyAnswers(t, f.handler, "alice", query)
	if page.Total != 1 || len(page.Rows) != 1 || page.Rows[0].Kind != "reply" || page.Rows[0].Reply == nil || page.Rows[0].Reply.ID != reply.ID {
		t.Fatalf("reply filters: %+v", page)
	}
}

func TestMyAnswersUsesTheHistoricalOwnerAndAnswerAtTheCut(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	root := apitest.CreateInteractionIssue(t, handler, "TEST", "Original root", "A spec")
	other := apitest.CreateAnswerListIssue(t, handler, "New root")
	issue := apitest.CreateAnswerListIssue(t, handler, "Original title")
	patchIssue := func(body map[string]any) {
		t.Helper()
		apitest.WantStatus(t, "edit the owning issue", apitest.DispatchRequest(t, handler,
			http.MethodPatch, "/api/v1/issues/"+issue.Key, body, "alice"), http.StatusOK)
	}
	patchIssue(map[string]any{"parent": root.Key, "assignee": "alice"})
	ask := apitest.CreateChangeableAsk(t, handler, issue.Key)
	first := apitest.AnswerAskForChange(t, handler, ask.ID, "alice", "Ship", nil)
	if first.Answer == nil {
		t.Fatal("first answer is missing")
	}
	replyAsk := apitest.CreateAnswerListAsk(t, handler, issue.Key, "When should we ship?")
	reply := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"ask_id": replyAsk.ID, "body": "Original reply",
	}, "alice")
	cut := apitest.DatabaseCut(t, database)
	firstAt := apiform.Timestamp(first.Answer.At)
	apitest.AnswerAskForChange(t, handler, ask.ID, "alice", "Hold", &firstAt)
	apitest.EditThreadComment(t, handler, reply.ID, "New reply", "alice")
	apitest.AsOfSessionWrite(t, handler, http.MethodPost, "/api/v1/asks/"+replyAsk.ID+"/resolve",
		map[string]any{"kind": "resolved", "reason": "Settled after the cut."})
	patchIssue(map[string]any{"parent": other.Key, "title": "New title", "assignee": "bob"})

	const route = "/api/v1/me/answers"
	read := func(path string, historical bool) displaymodel.MyAnswersResponse {
		t.Helper()
		response := apitest.WantStatus(t, path, apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice"), http.StatusOK)
		if historical && response.Header().Get("Dispatch-As-Of") != cut.String() {
			t.Fatalf("%s did not acknowledge the cut: %v", path, response.Header())
		}
		return apitest.DecodeBody[displaymodel.MyAnswersResponse](t, response)
	}
	window := read(route+"?until="+url.QueryEscape(cut.String()), false)
	if window.Total != 2 || len(window.Rows) != 2 || window.Rows[0].Reply == nil ||
		window.Rows[0].Reply.Body != "New reply" || window.Rows[0].AskState != "resolved" || window.Rows[1].Current {
		t.Fatalf("the until-only control must expose the later edit and replaced answer: %+v", window)
	}
	filtered := route + "?project=TEST&root=" + root.Key + "&limit=1"
	page := read(testserver.WithAsOf(t, filtered, cut), true)
	if page.Total != 2 || len(page.Rows) != 1 || page.Rows[0].Reply == nil ||
		page.Rows[0].Reply.Body != "Original reply" || page.Rows[0].Reply.EditedAt != nil || page.Rows[0].AskState != "open" {
		t.Fatalf("reply page at the cut = %+v, want the unedited reply and total 2", page)
	}
	page = read(testserver.WithAsOf(t, filtered+"&offset=1", cut), true)
	if page.Total != 2 || page.Limit != 1 || page.Offset != 1 || len(page.Rows) != 1 {
		t.Fatalf("answer page at the cut = %+v, want the older row and total 2", page)
	}
	row := page.Rows[0]
	if row.Answer == nil || !reflect.DeepEqual(row.Answer.Selected, []string{"Ship"}) || row.AskState != "answered" || !row.Current ||
		row.Owner.Issue == nil || row.Owner.Issue.Key != issue.Key || row.Owner.Issue.Title != "Original title" || row.Root != root.Key || row.WaitingOnPerson != "alice" {
		t.Fatalf("historical answer = %+v, want original choice, owner, root, recipient and current state", row)
	}
	page = read(testserver.WithAsOf(t, filtered+"&offset=2", cut), true)
	if page.Total != 2 || len(page.Rows) != 0 {
		t.Fatalf("empty page at the cut = %+v, want the total before pagination", page)
	}
}

func TestMyAnswersNamesOnlyUnrecordedRecipientAndScopesAsAbsent(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	const project = "HIST"
	apitest.CreateDefaultAssigneeProject(t, handler, project, "Historical answers")
	issue := apitest.CreatedIssue(t, "create an unassigned issue", apitest.DispatchRequest(t, handler, http.MethodPost,
		"/api/v1/issues", map[string]any{
			"project": project, "title": "Unassigned work", "spec": "A spec", "unassigned": true,
		}, "alice"))
	scopes := []string{model.ScopePerson, model.ScopeApprove}
	token := apitest.MintPersonalToken(t, handler, "alice", "history-proxy", scopes)
	missing := apitest.CreateAnswerListAsk(t, handler, issue.Key, "Question with no recorded recipient")
	known := apitest.CreateAnswerListAsk(t, handler, issue.Key, "Question with a recorded recipient")
	apitest.HandAskOn(t, handler, known.ID, "bob", "alice")
	const session, text = "session-history-proxy", "Recorded answer"
	for _, ask := range []model.Ask{missing, known} {
		apitest.WantStatus(t, "answer through the proxy", apitest.AnswerAsToken(t, handler, ask.ID, token.Token,
			session, map[string]any{"text": text}), http.StatusOK)
	}
	tag, err := database.Pool.Exec(t.Context(), `update events
		set actor = actor #- '{act,scopes}', payload = payload #- '{answer,act,scopes}'
		where type = 'ask.answered' and payload->>'id' = $1`, missing.ID)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("restore the act's legacy shape: %d rows, %v", tag.RowsAffected(), err)
	}
	cut := apitest.DatabaseCut(t, database)
	apitest.PutDefaultAssignee(t, handler, project, "bob")
	tag, err = database.Pool.Exec(t.Context(), `update events set payload = payload - 'thread_logins'
		where type = 'settings.project_default_assignee.updated' and project_key = $1 and created_at > $2`, project, cut.Time())
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("restore the setting event's legacy shape: %d rows, %v", tag.RowsAffected(), err)
	}
	tag, err = database.Pool.Exec(t.Context(), `update agent_tokens set scopes = array['person'] where id = $1`, token.ID)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("narrow the current token: %d rows, %v", tag.RowsAffected(), err)
	}

	const route = "/api/v1/me/answers?project=" + project
	read := func(path string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.WantStatus(t, path, apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice"), http.StatusOK)
	}
	present := apitest.DecodeBody[displaymodel.MyAnswersResponse](t, read(route))
	if len(present.Rows) != 2 || present.Rows[1].AskID != missing.ID || present.Rows[1].WaitingOnPerson != "bob" ||
		present.Rows[1].ThroughToken == nil || !reflect.DeepEqual(present.Rows[1].ThroughToken.Scopes, []string{model.ScopePerson}) {
		t.Fatalf("the present answer must show the later fallback and token scopes: %+v", present)
	}
	response := read(testserver.WithAsOf(t, route, cut))
	if got := response.Header().Get("Dispatch-As-Of"); got != cut.String() {
		t.Fatalf("answer cut = %q, want %q", got, cut.String())
	}
	const wantAbsent = "/rows/*/through_token/scopes,/rows/*/waiting_on_person"
	if got := response.Header().Get("Dispatch-As-Of-Absent"); got != wantAbsent {
		t.Fatalf("absent fields = %q, want %q: %s", got, wantAbsent, response.Body)
	}
	page := apitest.DecodeBody[displaymodel.MyAnswersResponse](t, response)
	if page.Total != 2 || len(page.Rows) != 2 || page.Rows[0].AskID != known.ID || page.Rows[1].AskID != missing.ID {
		t.Fatalf("historical answers did not retain both rows in order: %s", response.Body)
	}
	if row := page.Rows[0]; row.WaitingOnPerson != "bob" || row.ThroughToken == nil ||
		!reflect.DeepEqual(row.ThroughToken.Scopes, scopes) {
		t.Fatalf("historical answer lost its recorded recipient or scopes: %s", response.Body)
	}
	if row := page.Rows[1]; row.Question != missing.Question || row.Answer == nil || row.Answer.Text == nil ||
		*row.Answer.Text != text || !row.Current || row.EventID == nil || row.ThroughToken == nil ||
		row.ThroughToken.TokenName != "history-proxy" || row.ThroughToken.Session != session {
		t.Fatalf("historical answer lost evidence beside its absent fields: %s", response.Body)
	}
	raw := apitest.DecodeBody[struct {
		Rows []struct {
			Recipient json.RawMessage            `json:"waiting_on_person"`
			Token     map[string]json.RawMessage `json:"through_token"`
		} `json:"rows"`
	}](t, response)
	if legacy := raw.Rows[1]; legacy.Recipient != nil || legacy.Token["scopes"] != nil {
		t.Fatalf("unrecorded recipient and scopes must be absent from the row: %s", response.Body)
	}
}
