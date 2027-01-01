//go:build testhooks

package rest_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/explaintest"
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
	scoped := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/asks/"+firstAsk.ID+"/my-answers?limit=1", nil, "alice")
	if scoped.Code != http.StatusOK {
		t.Fatalf("scoped answer page: status=%d body=%s", scoped.Code, scoped.Body.String())
	}
	one := apitest.DecodeBody[routing.Page[testserver.MyAnswerRowRead]](t, scoped)
	if one.Total != 1 || len(one.Items) != 1 || one.Items[0].AskID != firstAsk.ID || one.Items[0].EventID == 0 || one.Items[0].EventID != answers.Rows[2].EventID {
		t.Fatalf("scoped answer page = %#v, want only Alice's first ask and original event", one)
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

func TestScopedMyAnswersFiltersByRecordedSessionAndTokenID(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	handler, database := rig.Handler, rig.Database
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Mixed answer history", "A spec")
	ask := apitest.CreateAnswerListAsk(t, handler, issue.Key, "Ship?")
	answer := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer",
		map[string]string{"text": "Alice's answer"}, "alice")
	if answer.Code != http.StatusOK {
		t.Fatalf("answer: status=%d body=%s", answer.Code, answer.Body)
	}
	source := testserver.GetMyAnswers(t, handler, "alice", "")
	if source.Total != 1 || len(source.Rows) != 1 || source.Rows[0].EventID == 0 {
		t.Fatalf("unfiltered source has no original answer: %+v", source)
	}
	owner := source.Rows[0].EventID
	const copyAnswer = `
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select issue_key, seq + $2::integer, type,
		       case when $4 then actor || jsonb_build_object('act', $3::jsonb) else actor end,
		       jsonb_set(case when $4 then payload else jsonb_set(payload, '{answer,act}', $3::jsonb) end,
		                 '{answer,at}', to_jsonb(created_at + make_interval(secs => $2::integer))),
		       false, created_at + make_interval(secs => $2::integer)
		from events where id = $1
		returning id`
	var ids []int64
	for index, row := range []struct {
		act       string
		fromActor bool
	}{
		{`{"session":"judge","session_proven":true,"token_id":"proxy-token","token_name":"reader"}`, true},
		{`{"session":"judge","token_id":"proxy-token","token_name":"reader"}`, false},
		{`{"session":"other","session_proven":true,"token_id":"proxy-token","token_name":"reader"}`, true},
		{`{"session":"other","session_proven":true,"token_id":"different-token","token_name":"reader"}`, true},
		{`{"session":"cover","session_proven":true}`, true},
		{`{"session":"judge","session_proven":true,"token_id":"different-token","token_name":"reader"}`, true},
		{`{"session":"judge","session_proven":true}`, true},
		{`{"token_id":"proxy-token","token_name":"reader"}`, true},
	} {
		var id int64
		err := database.Pool.QueryRow(t.Context(), copyAnswer, owner, index+10, row.act, row.fromActor).Scan(&id)
		if err != nil {
			t.Fatalf("insert history fixture %d: %v", index, err)
		}
		ids = append(ids, id)
	}
	caller := testserver.NewBrokerCaller(t)
	const token = "reader-proving-a-different-session"
	credential := apitest.PersonScopedTokenAnswer(caller.Jkt)
	credential.Person = "alice"
	credential.Session = apitest.BrokerTestSession
	rig.Broker.Says(token, credential)

	for _, route := range []struct {
		name string
		path string
	}{
		{"scoped", "/api/v2/asks/" + ask.ID + "/my-answers"},
		{"global", "/api/v2/me/answers"},
	} {
		t.Run(route.name, func(t *testing.T) {
			check := func(query string, response *httptest.ResponseRecorder, total, limit, offset int, want []int64) {
				t.Helper()
				if response.Code != http.StatusOK {
					t.Errorf("%s: status=%d body=%s", query, response.Code, response.Body)
					return
				}
				page := apitest.DecodeBody[routing.Page[testserver.MyAnswerRowRead]](t, response)
				var got []int64
				for _, row := range page.Items {
					got = append(got, row.EventID)
				}
				if page.Total != total || page.Limit != limit || page.Offset != offset || !reflect.DeepEqual(got, want) {
					t.Errorf("%s: got total=%d limit=%d offset=%d IDs=%v, want total=%d limit=%d offset=%d IDs=%v",
						query, page.Total, page.Limit, page.Offset, got, total, limit, offset, want)
				}
			}
			for _, trial := range []struct {
				query  string
				total  int
				limit  int
				offset int
				want   []int64
			}{
				{"?limit=20", 9, 20, 0, []int64{ids[7], ids[6], ids[5], ids[4], ids[3], ids[2], ids[1], ids[0], owner}},
				{"?token_id=proxy-token&limit=20", 4, 20, 0, []int64{ids[7], ids[2], ids[1], ids[0]}},
				{"?token_id=different-token&limit=20", 2, 20, 0, []int64{ids[5], ids[3]}},
				{"?session=judge&limit=20", 4, 20, 0, []int64{ids[6], ids[5], ids[1], ids[0]}},
				{"?session=other&token_id=proxy-token&limit=20", 1, 20, 0, []int64{ids[2]}},
				{"?session=judge&token_id=proxy-token&limit=1", 2, 1, 0, []int64{ids[1]}},
				{"?session=judge&token_id=proxy-token&limit=1&offset=1", 2, 1, 1, []int64{ids[0]}},
				{"?session=cover&token_id=proxy-token&limit=20", 0, 20, 0, nil},
				{"?session=judge&token_id=reader&limit=20", 0, 20, 0, nil},
			} {
				response := apitest.DispatchRequest(t, handler, http.MethodGet, route.path+trial.query, nil, "alice")
				check(trial.query, response, trial.total, trial.limit, trial.offset, trial.want)
			}

			const query = "?session=judge&token_id=proxy-token&limit=20"
			response := rig.Serve(caller.Presenting(t, http.MethodGet, route.path+query, token, nil))
			check("session-bound credential "+query, response, 2, 20, 0, []int64{ids[1], ids[0]})
		})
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
	if moved := facts.ExecItems(t, database.Pool,
		`update comments set author = jsonb_set(author, '{id}', '"Alice"') where id = $1`, reply.ID); moved.RowsAffected() != 1 {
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
		select by_hand.settle($1, 'resolved', null, jsonb_build_object(
		      'kind', 'retracted',
		      'reason', 'removed from the document in version 3',
		      'actor', jsonb_build_object('kind', 'system', 'id', 'document-settlement'),
		      'at', now()
		    ))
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

type answersOverATree struct {
	handler  http.Handler
	database *store.Store
	recorder *storetest.StatementArgsRecorder
	root     string
}

func seedAnswersOverATree(t *testing.T) answersOverATree {
	t.Helper()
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

	return answersOverATree{handler: handler, database: database, recorder: recorder, root: root}
}

const answersOfTheTree, issuesOfTheTree = 60 + 1800, 1000

// requireBoundedRootPages returns how many rows of issues each page reads.
func (f answersOverATree) requireBoundedRootPages(t *testing.T, route, statementHolds string) []float64 {
	t.Helper()
	var reads []float64
	for _, offset := range []int{0, 50} {
		target := fmt.Sprintf("%s?root=%s&limit=10&offset=%d", route, f.root, offset)
		listed := apitest.DispatchRequest(t, f.handler, http.MethodGet, target, nil, "alice")
		page := apitest.DecodeBody[struct {
			Total       int
			Rows, Items []json.RawMessage
		}](t, listed)
		if held := len(page.Rows) + len(page.Items); listed.Code != http.StatusOK || page.Total != 60 || held != 10 {
			t.Fatalf("GET %s: status=%d total=%d rows=%d, want 10 rows of 60", target, listed.Code, page.Total, held)
		}
		sent := f.recorder.Matching("from person_answers mine")
		statement := sent[len(sent)-1]
		if !strings.Contains(statement.SQL, statementHolds) {
			t.Fatalf("GET %s: its statement does not hold %s: %s", target, statementHolds, statement.SQL)
		}
		plan, explained := apitest.AnalyzePlan(t, f.database, statement.SQL, statement.Args...)
		var discarded, read float64
		for _, node := range plan.EveryNode() {
			discarded += node.Loops * node.RemovedByJoin
			if node.RelationName == "issues" {
				read += node.Loops * (node.Rows + node.RemovedByFilter)
			}
		}
		t.Logf("GET %s: its plan discards %.0f compared pairs of rows and reads %.0f rows of issues in %.1f ms", target, discarded, read, plan.TotalTime)
		if discarded > answersOfTheTree+issuesOfTheTree {
			t.Errorf("GET %s: its plan discards %.0f compared pairs of rows, want at most the %d answers and the %d issues:\n%s",
				target, discarded, answersOfTheTree, issuesOfTheTree, explained)
		}
		reads = append(reads, read)
	}
	return reads
}

func TestARootPageOfALongListOfMyAnswersComparesNoItemWithEachIssueOfTheTree(t *testing.T) {
	t.Parallel()
	seedAnswersOverATree(t).requireBoundedRootPages(t, "/api/v1/me/answers", "")
}

func TestARootPageForAReaderWhoMayNotReadEveryProjectComparesNoItemWithEachIssueOfTheTree(t *testing.T) {
	t.Parallel()
	f := seedAnswersOverATree(t)
	apitest.CreateInteractionIssue(t, f.handler, "HIDE", "A hidden issue", "A spec")
	everyProject := f.requireBoundedRootPages(t, "/api/v2/me/answers", "")
	apitest.SeedExec(t, f.database, "a private project", `update projects set visibility = 'private', owner = 'bob' where key = 'HIDE'`)
	for index, read := range f.requireBoundedRootPages(t, "/api/v2/me/answers", "'sees'") {
		if read > everyProject[index]+issuesOfTheTree {
			t.Errorf("page %d reads %.0f rows of issues, and %.0f for a reader of every project: want at most the %d issues more, so none for each answer",
				index+1, read, everyProject[index], issuesOfTheTree)
		}
	}
}

func TestThePageAndCountOfMyAnswersReadTheIndexAloneForAReaderWhoMayNotReadEveryProject(t *testing.T) {
	t.Parallel()
	f := seedAnswersOverATree(t)
	hidden := apitest.CreateInteractionIssue(t, f.handler, "HIDE", "A hidden issue", "A spec").Key
	apitest.SeedExec(t, f.database, "alice's reply in a project that is private afterwards", `
		with asked as (
			insert into asks (issue_key, author, question) values ($1, '{"kind":"session","id":"ses_agent"}', 'Hidden question')
			returning issue_key, id
		)
		insert into comments (issue_key, ask_id, author, body, turn)
		select issue_key, id, '{"kind":"user","id":"alice"}', 'Hidden reply', 'human' from asked`, hidden)
	apitest.SeedExec(t, f.database, "a private project", `update projects set visibility = 'private', owner = 'bob' where key = 'HIDE'`)
	for _, route := range []string{"/api/v1/me/answers", "/api/v2/me/answers"} {
		listed := apitest.DispatchRequest(t, f.handler, http.MethodGet, route+"?limit=10", nil, "alice")
		apitest.RequireTaken(t, "GET "+route, listed, http.StatusOK)
		if total := apitest.DecodeBody[struct{ Total int }](t, listed).Total; total != answersOfTheTree {
			t.Errorf("GET %s: total %d, want the %d answers outside HIDE", route, total, answersOfTheTree)
		}
		sent := f.recorder.Matching("from person_answers mine")
		statement := sent[len(sent)-1]
		plan := explaintest.AnalyzedPlanUnder(t, t.Context(), f.database.Pool, statement.SQL,
			[]string{"set local enable_seqscan = off", "set local enable_bitmapscan = off"}, statement.Args...)
		scans := 0
		for _, node := range explaintest.Nodes(t, plan) {
			if node.Relation != "person_answers" {
				continue
			}
			scans++
			if node.Type != "Index Only Scan" || node.Index != "person_answers_page" {
				t.Errorf("GET %s reads person_answers by %s %s, want person_answers_page alone", route, node.Type, node.Index)
			}
		}
		if scans != 2 {
			t.Errorf("GET %s: %d scans of person_answers, want the count's and the page's: %s", route, scans, plan)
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

type myAnswersV2Read struct {
	Items []displaymodel.MyAnswerItem
	Total int
}

func (f answerFilterFixture) requireV2(t *testing.T, query string, indices ...int) {
	t.Helper()
	response := apitest.DispatchRequest(t, f.handler, http.MethodGet, "/api/v2/me/answers"+query, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("%s: %d %s", query, response.Code, response.Body)
	}
	page := apitest.DecodeBody[myAnswersV2Read](t, response)
	got, want := []string{}, []string{}
	for _, item := range page.Items {
		got = append(got, item.AskID)
	}
	for _, index := range indices {
		want = append(want, f.asks[index].ID)
	}
	if !slices.Equal(got, want) || page.Total != len(want) {
		t.Fatalf("%s: asks %v of %d, want %v and that total", query, got, page.Total, want)
	}
}

func TestMyAnswersUnfilteredUnchanged(t *testing.T) {
	t.Parallel()
	f := newAnswerFilterFixture(t)
	f.require(t, "", 4, 3, 2, 1, 0)
	v1 := apitest.DispatchRequest(t, f.handler, http.MethodGet, "/api/v1/me/answers", nil, "alice")
	v2 := apitest.DispatchRequest(t, f.handler, http.MethodGet, "/api/v2/me/answers", nil, "alice")
	apitest.RequireTaken(t, "read v1 answer history", v1, http.StatusOK)
	apitest.RequireTaken(t, "read v2 answer history", v2, http.StatusOK)
	current := apitest.DecodeBody[struct {
		Rows  []map[string]json.RawMessage `json:"rows"`
		Total int                          `json:"total"`
	}](t, v1)
	page := apitest.DecodeBody[routing.Page[map[string]json.RawMessage]](t, v2)
	for _, item := range page.Items {
		if !bytes.Equal(item["answer_event_id"], item["event_id"]) {
			t.Fatalf("v2 answer receipt aliases differ: %s", v2.Body)
		}
		delete(item, "answer_event_id")
	}
	if !reflect.DeepEqual(current.Rows, page.Items) || current.Total != page.Total {
		t.Fatalf("v2 answer history differs from v1: v1=%s v2=%s", v1.Body, v2.Body)
	}
	filtered := apitest.DispatchRequest(t, f.handler, http.MethodGet, "/api/v1/me/answers?project=TEST", nil, "alice")
	apitest.RequireTaken(t, "read filtered v1 answer history", filtered, http.StatusOK)
	rows := apitest.DecodeBody[displaymodel.MyAnswersResponse](t, filtered).Rows
	if len(rows) != 3 || rows[0].Project != "TEST" || rows[0].Root != f.root {
		t.Fatalf("filtered issue metadata: %s", filtered.Body)
	}
}

func TestMyAnswersV2TakesTheHistoryFilters(t *testing.T) {
	t.Parallel()
	f := newAnswerFilterFixture(t)
	for _, narrowed := range []struct {
		query   string
		indices []int
	}{
		{"", []int{4, 3, 2, 1, 0}},
		{"?project=TEST", []int{2, 1, 0}},
		{"?project=OTHER", []int{4, 3}},
		{"?project=TEST&project=OTHER", []int{4, 3, 2, 1, 0}},
		{"?project=NONE", nil},
		{"?root=" + f.root, []int{2, 1, 0}},
		{"?root=" + f.child, []int{2, 1}},
		{"?root=TEST-999999", nil},
		{"?through_token=true", []int{3, 1}},
		{"?through_token=false", []int{4, 2, 0}},
		{"?token_name=decision-reader", []int{3, 1}},
		{"?token_name=decision", nil},
		{"?token_name=decision-reader&through_token=false", nil},
		{"?from=2026-01-03T12:00:00Z", []int{4, 3, 2}},
		{"?from=2026-01-03T12:00:00.000000001Z", []int{4, 3}},
		{"?to=2026-01-03T12:00:00Z", []int{1, 0}},
		{"?to=2026-01-03T12:00:00.000000001Z", []int{2, 1, 0}},
		{"?from=2026-01-02T12:00:00Z&to=2026-01-03T12:00:00Z", []int{1}},
		{"?from=2026-01-03T12:00:00Z&to=2026-01-03T12:00:00Z", nil},
		{"?project=TEST&root=" + f.child + "&through_token=true&token_name=decision-reader&from=2026-01-01T00:00:00Z&to=2026-02-01T00:00:00Z", []int{1}},
	} {
		f.requireV2(t, narrowed.query, narrowed.indices...)
	}

	for query, held := range map[string]int{"?project=TEST&limit=1&offset=1": 1, "?project=TEST&offset=50": 0} {
		response := apitest.DispatchRequest(t, f.handler, http.MethodGet, "/api/v2/me/answers"+query, nil, "alice")
		page := apitest.DecodeBody[myAnswersV2Read](t, response)
		if page.Total != 3 || len(page.Items) != held || held == 1 && page.Items[0].AskID != f.asks[1].ID {
			t.Errorf("%s: %s, want %d of the 3 answers in TEST", query, response.Body, held)
		}
	}
	for _, query := range []string{
		"?from=yesterday", "?to=tomorrow", "?from=2026-01-03T12:00:00Z&to=2026-01-02T12:00:00Z",
		"?from=2026-01-03T12:00:00Z&from=2026-01-03T12:00:00Z", "?to=2026-01-03T12:00:00Z&to=2026-01-03T12:00:00Z",
		"?through_token=yes", "?project=", "?project=TEST&project=%20", "?root=", "?root=%20", "?token_name=", "?token_name=%20",
	} {
		response := apitest.DispatchRequest(t, f.handler, http.MethodGet, "/api/v2/me/answers"+query, nil, "alice")
		if code := apitest.DecodeBody[apitest.ApiErrorBody](t, response).Code; response.Code != http.StatusBadRequest || code != "INVALID_QUERY" {
			t.Errorf("%s: %d %s, want 400 INVALID_QUERY", query, response.Code, response.Body)
		}
	}
}

func TestMyAnswersV2FindsTheTokenOfExactlyThatName(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Tokens named as a filter's words", "A spec")
	f := answerFilterFixture{handler: handler}
	names := []string{"yes", "no", "true", "false"}
	for _, name := range names {
		token := apitest.MintPersonalToken(t, handler, "alice", name, []string{model.ScopePerson})
		ask := apitest.CreateAnswerListAsk(t, handler, issue.Key, "Answered through "+name)
		if answered := apitest.AnswerAsToken(t, handler, ask.ID, token.Token, "", map[string]any{"text": "An answer"}); answered.Code != http.StatusOK {
			t.Fatalf("answer through the token %s: %d %s", name, answered.Code, answered.Body)
		}
		f.asks = append(f.asks, ask)
	}
	for index, name := range names {
		f.requireV2(t, "?token_name="+name, index)
		f.requireV2(t, "?through_token=true&token_name="+name, index)
	}
	f.requireV2(t, "?token_name=Yes")
	f.require(t, "?through_token=yes", 3, 2, 1, 0)
	f.require(t, "?through_token=no")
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
