//go:build testhooks

package asks_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modelpace"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	askingSession  = "session-that-asks"
	anotherSession = "session-beside-it"
	madeUpCode     = "hunter2hunter2"
	askedAgain     = "May I push the rebased branch?"
	settlesFirst   = `The earlier answer covers it. {"answered": true, "by": [1]}`
	settlesNone    = `{"answered": false, "by": []}`
)

type comparisonWorld struct {
	*testing.T
	handler       http.Handler
	database      *store.Store
	deps          core.Deps
	embedder      *apitest.FakeEmbedder
	stand         *modeltest.Model
	logged        *apitest.LogBuffer
	earlier, next string
}

func newComparisonWorld(t *testing.T, reply modeltest.Reply, change ...func(*testserver.TestServerOptions)) *comparisonWorld {
	t.Helper()
	w := &comparisonWorld{T: t, embedder: &apitest.FakeEmbedder{}, logged: &apitest.LogBuffer{},
		stand: modeltest.New(t, modeltest.Rule{Contains: "NEW QUESTION (asked ", Reply: reply})}
	options := testserver.TestServerOptions{
		AskCompare: &core.AskCompare{Model: apitest.StandInModel(w.stand.URL)}, BuildCommit: "abc123",
		Logger: slog.New(slog.NewTextHandler(w.logged, nil)),
	}
	options.Embedder = w.embedder
	for _, set := range change {
		set(&options)
	}
	w.handler, w.database, w.deps = testserver.NewTestServer(t, options)
	apitest.CreateSuggestionProject(t, w.handler, "DEMO")
	w.earlier = apitest.CreateSearchIssue(t, w.handler, "DEMO", "Rebase the branch", "How the branch is rebased.")
	w.next = apitest.CreateSearchIssue(t, w.handler, "DEMO", "Ship the branch", "How the branch is shipped.")
	return w
}

func withTestHooks(options *testserver.TestServerOptions) { options.TestHooks = true }

func (w *comparisonWorld) answered(issue, question, words string) string {
	w.Helper()
	ask := apitest.CreateSearchAsk(w.T, w.handler, issue, question, "Yes, always", "No")
	apitest.AnswerSearchAsk(w.T, w.handler, ask, map[string]any{"selected": []string{"Yes, always"}, "text": words})
	apitest.WindowOwedItems(w.T, w.database)
	apitest.ProcessAllPending(w.T, w.database, w.embedder)
	return ask
}

func (w *comparisonWorld) body(more map[string]any) map[string]any {
	body := map[string]any{
		"question": askedAgain, "options": []map[string]string{{"label": "Yes", "description": "Push it now."}, {"label": "No"}},
		"actor": map[string]any{"kind": "session", "id": askingSession},
	}
	maps.Copy(body, more)
	return body
}

func (w *comparisonWorld) send(method, target string, body map[string]any) *httptest.ResponseRecorder {
	w.Helper()
	return apitest.AgentRequest(w.T, w.handler, method, target, body, "agent-token")
}

func (w *comparisonWorld) keyed(token, target, key string, body map[string]any, invocation ...string) *httptest.ResponseRecorder {
	w.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		w.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, target, strings.NewReader(string(data)))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Idempotency-Key", key)
	for _, id := range invocation {
		request.Header.Set(contracts.DispatchInvocationIDHeader, id)
		request.Header.Set(contracts.DispatchInvocationDigestHeader, strings.Repeat("a", 64))
	}
	response := httptest.NewRecorder()
	w.handler.ServeHTTP(response, request)
	return response
}

func (w *comparisonWorld) tokenInDemo(person string, also ...string) string {
	w.Helper()
	return w.mintedInDemo(person, also...).Token
}

func (w *comparisonWorld) mintedInDemo(person string, also ...string) apitest.AgentTokenResponse {
	w.Helper()
	minted := apitest.DispatchRequest(w.T, w.handler, http.MethodPost, "/api/v1/me/agent-tokens",
		map[string]any{"name": "helper", "projects": append([]string{"DEMO"}, also...)}, person)
	if minted.Code != http.StatusCreated {
		w.Fatalf("mint %s's token: %d %s", person, minted.Code, minted.Body.String())
	}
	return apitest.DecodeBody[apitest.AgentTokenResponse](w.T, minted)
}

type comparisonVerdict struct {
	ID        string           `json:"id"`
	Outcome   string           `json:"outcome"`
	Reason    string           `json:"reason"`
	WouldGoTo string           `json:"would_go_to"`
	Matches   []map[string]any `json:"matches"`
}

func (w *comparisonWorld) tryOn(owner, id string, more map[string]any) *httptest.ResponseRecorder {
	w.Helper()
	return w.tryAt(addressOfItsPlace(owner), id, more)
}

func (w *comparisonWorld) tryAt(at askAddress, id string, more map[string]any) *httptest.ResponseRecorder {
	w.Helper()
	body := w.bodyAt(at, more)
	body["comparison"] = id
	return w.send(http.MethodPost, at.target+"?dry_run=true", body)
}

func (w *comparisonWorld) bodyAt(at askAddress, more map[string]any) map[string]any {
	body := w.body(at.place)
	maps.Copy(body, more)
	return body
}

type askAddress struct {
	target string
	place  map[string]any
}

const theOneAddress = "/api/v2/asks"

func addressOfItsPlace(owner string) askAddress {
	return askAddress{target: "/api/v2/" + owner + "/asks"}
}

func theOneAddressFor(owner string) askAddress {
	kind, id, _ := strings.Cut(owner, "/")
	return askAddress{target: theOneAddress, place: map[string]any{strings.TrimSuffix(kind, "s"): id}}
}

func bothAddresses(owner string) map[string]askAddress {
	return map[string]askAddress{"at the address of its place": addressOfItsPlace(owner), "at the one address": theOneAddressFor(owner)}
}

func (w *comparisonWorld) verdict(response *httptest.ResponseRecorder, id string) comparisonVerdict {
	w.Helper()
	if response.Code != http.StatusOK {
		w.Fatalf("the dry run answers %d %s, want 200", response.Code, response.Body.String())
	}
	verdict := apitest.DecodeBody[comparisonVerdict](w.T, response)
	if verdict.ID != id {
		w.Fatalf("the dry run answers %+v, want the id %s", verdict, id)
	}
	return verdict
}

func (w *comparisonWorld) try(more map[string]any) comparisonVerdict {
	w.Helper()
	id := uuid.NewString()
	return w.verdict(w.tryOn("issues/"+w.next, id, more), id)
}

type createdAsk struct {
	ID         string         `json:"id"`
	Comparison map[string]any `json:"comparison"`
}

func (w *comparisonWorld) createAt(target string, more map[string]any) createdAsk {
	w.Helper()
	response := w.send(http.MethodPost, target, w.body(more))
	if response.Code != http.StatusCreated {
		w.Fatalf("create the question with %v: %d %s, want 201", more, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[createdAsk](w.T, response)
}

func (w *comparisonWorld) create(more map[string]any) createdAsk {
	w.Helper()
	return w.createAt("/api/v2/issues/"+w.next+"/asks", more)
}

type comparisonRow struct {
	outcome, reason, ask, refusal string
	unknown                       bool
	named                         []string
}

func (w *comparisonWorld) row(id string) comparisonRow {
	w.Helper()
	var row comparisonRow
	if err := w.database.Pool.QueryRow(w.Context(), `
		select outcome, coalesce(reason, ''), coalesce(detail ->> 'ask', ''), coalesce(detail ->> 'refusal', ''), detail ? 'refusal_unknown',
			array(select jsonb_array_elements_text(detail -> 'named'))
		from near_copy_checks where id = $1 and kind = 'ask'`, id).Scan(&row.outcome, &row.reason, &row.ask, &row.refusal, &row.unknown, &row.named); err != nil {
		w.Fatalf("read the row of the comparison %s: %v", id, err)
	}
	return row
}

func (w *comparisonWorld) count(from string, args ...any) int {
	w.Helper()
	var count int
	if err := w.database.Pool.QueryRow(w.Context(), `select count(*) from `+from, args...).Scan(&count); err != nil {
		w.Fatalf("count %s: %v", from, err)
	}
	return count
}

func (w *comparisonWorld) wantTied(created createdAsk, id string, want map[string]any) {
	w.Helper()
	want = maps.Clone(want)
	want["id"] = id
	if fmt.Sprint(created.Comparison) != fmt.Sprint(want) {
		w.Errorf("the create says %v of the comparison, want %v", created.Comparison, want)
	}
	if row := w.row(id); row.ask != created.ID || row.outcome != want["outcome"] {
		w.Errorf("the row is %+v, want the outcome %v and the question %s", row, want["outcome"], created.ID)
	}
}

func TestAskComparisonRefusesARepeatAndOpensNothing(t *testing.T) {
	t.Parallel()
	w := newComparisonWorld(t, modeltest.Reply{Text: settlesFirst})
	earlier := w.answered(w.earlier, "May I push the branch with password: "+madeUpCode+"?", "Push it, the password: "+madeUpCode+" still holds.")
	asked, events := w.count("asks"), w.count("events")

	read := w.try(map[string]any{"question": "May I push the rebased branch with password: " + madeUpCode + "?"})
	id := read.ID
	if read.Outcome != "refused" || len(read.Matches) != 1 {
		t.Fatalf("the verdict is %+v, want a refusal with one match", read)
	}
	match := read.Matches[0]
	if match["ask"] != earlier || match["issue_key"] != w.earlier || match["href"] != "dispatch://"+w.earlier+"/ask/"+earlier ||
		fmt.Sprint(match["chosen"]) != "[Yes, always]" || match["written"] == nil {
		t.Errorf("the match is %v, want the question %s of %s with its answer", match, earlier, w.earlier)
	}
	if by, _ := match["answered_by"].(map[string]any); by["user"] != "alice" || by["act"] != nil {
		t.Errorf("answered_by is %v, want alice alone", match["answered_by"])
	}
	if shown, _ := json.Marshal(read); strings.Contains(string(shown), madeUpCode) {
		t.Errorf("the answer shows the code: %s", shown)
	}
	requests := w.stand.Requests()
	if len(requests) != 1 {
		t.Fatalf("the model got %d requests, want 1", len(requests))
	}
	for _, held := range []string{"May I push the rebased branch with", "May I push the branch with", "Chose: Yes, always", "Wrote: Push it, the"} {
		if !strings.Contains(requests[0].Text, held) {
			t.Errorf("the model's request lacks %q", held)
		}
	}
	if strings.Contains(string(requests[0].Body), madeUpCode) {
		t.Error("the model's request holds the code")
	}
	if nowAsked, nowEvents := w.count("asks"), w.count("events"); nowAsked != asked || nowEvents != events {
		t.Errorf("after the refusal there are %d questions and %d events, want the %d and %d from before", nowAsked, nowEvents, asked, events)
	}
	if row := w.row(id); row.outcome != "refused" || row.ask != "" || !slices.Equal(row.named, []string{earlier}) {
		t.Errorf("the row is %+v, want refused, by %s and with no question", row, earlier)
	}
	var readBefore string
	if err := w.database.Pool.QueryRow(t.Context(), `select (to_jsonb(c) - 'detail')::text from near_copy_checks c where id = $1`, id).Scan(&readBefore); err != nil {
		t.Fatal(err)
	}
	for _, words := range []string{"push", "Yes", "Push it now", "still holds"} {
		if strings.Contains(readBefore, words) {
			t.Errorf("a column that the release before answers holds %q: %s", words, readBefore)
		}
	}
	runs := testwait.Until(t, "the model's run is logged", func() ([]map[string]string, bool) {
		runs := apitest.RunRecords(t, w.logged, "ask-compare")
		return runs, len(runs) > 0
	})
	if runs[0]["run"] != id || runs[0]["outcome"] != "compared" || runs[0]["build"] != "abc123" || runs[0]["input_tokens"] == "0" {
		t.Errorf("the model's run is logged as %v, want run %s, compared, with its tokens", runs[0], id)
	}
	if strings.Contains(w.logged.String(), madeUpCode) {
		t.Error("the log holds the code")
	}
}

func TestAskComparisonOfAProjectDocument(t *testing.T) {
	t.Parallel()
	w := newComparisonWorld(t, modeltest.Reply{Text: settlesNone})
	w.answered(w.earlier, "May I push the branch?", "Push it.")
	document := testserver.CreateProjectDocument(t, w.handler, "DEMO", "Handbook", "# Handbook\n\nHow the tools are kept.\n")
	id := uuid.NewString()
	if verdict := w.verdict(w.tryOn("artifacts/"+document.ID, id, nil), id); verdict.Outcome != "passed" {
		t.Fatalf("the verdict is %+v, want passed", verdict)
	}
	if text := w.stand.Requests()[0].Text; !strings.Contains(text, " on a project document)") {
		t.Errorf("the model reads no place of the new question: %s", text)
	}
	for _, version := range []string{"v1", "v2"} {
		w.createAt("/api/"+version+"/artifacts/"+document.ID+"/asks", nil)
	}
	w.wantTied(w.createAt("/api/v2/artifacts/"+document.ID+"/asks", map[string]any{"comparison": id}), id, map[string]any{"outcome": "passed"})

	one, again := theOneAddressFor("artifacts/"+document.ID), uuid.NewString()
	if verdict := w.verdict(w.tryAt(one, again, nil), again); verdict.Outcome != "passed" {
		t.Fatalf("the verdict at the one address is %+v, want passed", verdict)
	}
	if text := w.stand.Requests()[1].Text; !strings.Contains(text, " on a project document)") {
		t.Errorf("the model reads no place of the question at the one address: %s", text)
	}
	w.wantTied(w.createAt(one.target, w.bodyAt(one, map[string]any{"comparison": again})), again, map[string]any{"outcome": "passed"})
}

func TestAskComparisonTiesACreateOfEachVersion(t *testing.T) {
	t.Parallel()
	w := newComparisonWorld(t, modeltest.Reply{Text: settlesNone})
	w.answered(w.earlier, "May I push the branch?", "Push it.")
	for _, version := range []string{"v1", "v2"} {
		verdict := w.try(nil)
		id := verdict.ID
		if verdict.Outcome != "passed" {
			t.Fatalf("the verdict is %+v, want passed", verdict)
		}
		w.wantTied(w.createAt("/api/"+version+"/issues/"+w.next+"/asks", map[string]any{"comparison": id}), id, map[string]any{"outcome": "passed"})
		if line := "outcome=passed"; strings.Count(w.logged.String(), "id="+id+" "+line) != 1 {
			t.Errorf("the log of %s holds %q not once:\n%s", id, line, w.logged.String())
		}
	}
}

func TestAskComparisonOfAnAgentsAnswerRefusesNothing(t *testing.T) {
	t.Parallel()
	w := newComparisonWorld(t, modeltest.Reply{Text: settlesFirst})
	ask := apitest.CreateSearchAsk(t, w.handler, w.earlier, "May I push the branch?", "Yes, always", "No")
	token := apitest.MintPersonalToken(t, w.handler, "alice", "helper", nil).Token
	if answered := apitest.AnswerAsToken(t, w.handler, ask, token, anotherSession, map[string]any{"selected": []string{"Yes, always"}}); answered.Code != http.StatusOK {
		t.Fatalf("answer through a token: %d %s", answered.Code, answered.Body.String())
	}
	apitest.WindowOwedItems(t, w.database)
	apitest.ProcessAllPending(t, w.database, w.embedder)

	verdict := w.try(nil)
	id := verdict.ID
	if verdict.Outcome != "passed" {
		t.Fatalf("the verdict is %+v, want passed: an agent gave the answer", verdict)
	}
	w.wantTied(w.create(map[string]any{"comparison": id}), id, map[string]any{"outcome": "passed"})
}

func TestAskComparisonNamesNothingHiddenFromTheAsker(t *testing.T) {
	t.Parallel()
	w := newComparisonWorld(t, modeltest.Reply{Text: settlesFirst})
	apitest.CreateSuggestionProject(t, w.handler, "ELDER")
	parent := apitest.CreateSearchIssue(t, w.handler, "ELDER", "Release the tool", "How the tool is released.")
	apitest.SeedExec(t, w.database, "the parent in another project", `update issues set parent_key = $2 where key = $1`, w.next, parent)
	w.answered(parent, "May I push the hidden branch?", "Push it.")
	const member = "robin@example.com"
	testserver.SeedMember(t, w.database, w.deps, member, "restricted", "DEMO")
	token := w.tokenInDemo(member)

	for name, at := range bothAddresses("issues/" + w.next) {
		id := uuid.NewString()
		tried := apitest.AgentRequest(t, w.handler, http.MethodPost, at.target+"?dry_run=true", w.bodyAt(at, map[string]any{"comparison": id}), token)
		if verdict := w.verdict(tried, id); verdict.Outcome != "passed" {
			t.Errorf("%s the restricted member's verdict is %+v, want passed", name, verdict)
		}
	}
	if requests := w.stand.Requests(); len(requests) != 0 {
		t.Errorf("the model got the hidden question: %s", requests[0].Text)
	}
	if verdict := w.try(nil); verdict.Outcome != "refused" {
		t.Errorf("the verdict of a caller who reads both projects is %+v, want a refusal", verdict)
	}
}

func TestAskComparisonNamesNothingThatTheAskerLostWhileTheModelRead(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, loses string
		onDocument  bool
		refusal     string
	}{
		{name: "the project of the earlier question", loses: "ELDER"},
		{name: "the project of the new question's issue", loses: "DEMO", refusal: "ISSUE_NOT_FOUND"},
		{name: "the project of the new question's document", loses: "DEMO", onDocument: true, refusal: "ARTIFACT_NOT_FOUND"},
	} {
		for _, oneAddress := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, at the one address: %t", test.name, oneAddress), func(t *testing.T) {
				t.Parallel()
				held := make(chan struct{})
				release := sync.OnceFunc(func() { close(held) })
				defer release()
				w := newComparisonWorld(t, modeltest.Reply{Text: settlesFirst, Hold: held})
				apitest.CreateSuggestionProject(t, w.handler, "ELDER")
				owner := "issues/" + w.next
				if test.onDocument {
					document := testserver.CreateProjectDocument(t, w.handler, "DEMO", "Handbook", "# Handbook\n\nHow the tools are kept.\n")
					owner = "artifacts/" + document.ID
					w.answered(w.earlier, "May I push the branch?", "Push it.")
				} else {
					parent := apitest.CreateSearchIssue(t, w.handler, "ELDER", "Release the tool", "How the tool is released.")
					apitest.SeedExec(t, w.database, "the parent in another project", `update issues set parent_key = $2 where key = $1`, w.next, parent)
					w.answered(parent, "May I push the branch?", "Push it.")
				}
				const member = "robin@example.com"
				for _, project := range []string{"DEMO", "ELDER"} {
					testserver.SeedMember(t, w.database, w.deps, member, "restricted", project)
				}
				at := addressOfItsPlace(owner)
				if oneAddress {
					at = theOneAddressFor(owner)
				}
				token, id := w.tokenInDemo(member, "ELDER"), uuid.NewString()
				ask := func(query string) *httptest.ResponseRecorder {
					return apitest.AgentRequest(t, w.handler, http.MethodPost, at.target+query, w.bodyAt(at, map[string]any{"comparison": id}), token)
				}

				answered := make(chan *httptest.ResponseRecorder, 1)
				go func() { answered <- ask("?dry_run=true") }()
				testwait.Until(t, "the model holds the comparison", func() (int, bool) {
					requests := len(w.stand.Requests())
					return requests, requests == 1
				})
				apitest.AccessWrite(t, w.database, "take "+member+" off "+test.loses, func(tx pgx.Tx) error {
					_, _, err := access.RemovePrincipal(t.Context(), tx, w.deps.Events, test.loses, access.PrincipalPerson, member, model.Actor{Kind: "user", ID: "alice"})
					return err
				})
				release()
				tried := testwait.Receive(t, "the dry run", answered)
				created := ask("")
				if test.refusal == "" {
					if verdict := w.verdict(tried, id); verdict.Outcome != "passed" || verdict.WouldGoTo != "" || len(verdict.Matches) != 0 {
						t.Errorf("the verdict is %+v, want passed and nothing named", verdict)
					}
					if row := w.row(id); row.outcome != "passed" || len(row.named) != 0 || created.Code != http.StatusCreated {
						t.Errorf("the row is %+v and the create answers %d %s, want passed, nothing named and the question", row, created.Code, created.Body.String())
					}
					return
				}
				if tried.Code != http.StatusNotFound || tried.Body.String() != created.Body.String() || !strings.Contains(tried.Body.String(), test.refusal) {
					t.Errorf("the dry run answers %d %s and the create %s, want 404 %s from both", tried.Code, tried.Body.String(), created.Body.String(), test.refusal)
				}
				if rows := w.count("near_copy_checks where id = $1", id); rows != 0 {
					t.Errorf("the refused dry run left %d rows, want none", rows)
				}
			})
		}
	}
}

func TestAskComparisonChecksItsAskersCredentialAgainAfterTheModel(t *testing.T) {
	t.Parallel()
	held := func(t *testing.T, oneAddress bool, change ...func(*testserver.TestServerOptions)) (w *comparisonWorld, minted apitest.AgentTokenResponse, ask func(query string) *httptest.ResponseRecorder, id string, finish func() *httptest.ResponseRecorder) {
		hold := make(chan struct{})
		release := sync.OnceFunc(func() { close(hold) })
		t.Cleanup(release)
		w = newComparisonWorld(t, modeltest.Reply{Text: settlesFirst, Hold: hold}, change...)
		w.answered(w.earlier, "May I push the branch?", "Push it.")
		at := addressOfItsPlace("issues/" + w.next)
		if oneAddress {
			at = theOneAddressFor("issues/" + w.next)
		}
		minted, id = w.mintedInDemo("alice"), uuid.NewString()
		ask = func(query string) *httptest.ResponseRecorder {
			return apitest.AgentRequest(t, w.handler, http.MethodPost, at.target+query, w.bodyAt(at, map[string]any{"comparison": id}), minted.Token)
		}
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() { answered <- ask("?dry_run=true") }()
		testwait.Until(t, "the model holds the comparison", func() (int, bool) {
			requests := len(w.stand.Requests())
			return requests, requests == 1
		})
		return w, minted, ask, id, func() *httptest.ResponseRecorder {
			release()
			return testwait.Receive(t, "the dry run", answered)
		}
	}

	for _, oneAddress := range []bool{false, true} {
		t.Run(fmt.Sprintf("an ended credential gets the create's refusal, at the one address: %t", oneAddress), func(t *testing.T) {
			t.Parallel()
			w, minted, ask, id, finish := held(t, oneAddress)
			if revoked := apitest.DispatchRequest(t, w.handler, http.MethodDelete, "/api/v2/me/agent-tokens/"+minted.ID, nil, "alice"); revoked.Code >= http.StatusBadRequest {
				t.Fatalf("revoke the token: %d %s", revoked.Code, revoked.Body.String())
			}
			tried := finish()
			if created := ask(""); tried.Code != http.StatusUnauthorized || tried.Body.String() != created.Body.String() || tried.Code != created.Code {
				t.Errorf("the dry run answers %d %s and the create %d %s, want one 401 from both", tried.Code, tried.Body.String(), created.Code, created.Body.String())
			}
			if rows := w.count("near_copy_checks where id = $1", id); rows != 0 {
				t.Errorf("the refused dry run left %d rows, want none", rows)
			}
		})

		t.Run(fmt.Sprintf("a check that cannot be made leaves the question uncompared, at the one address: %t", oneAddress), func(t *testing.T) {
			t.Parallel()
			w, _, ask, id, finish := held(t, oneAddress, func(options *testserver.TestServerOptions) { options.IdentityCacheOff = true })
			apitest.SeedExec(t, w.database, "take the tokens out of reach", `alter table agent_tokens rename to agent_tokens_away`)
			tried := finish()
			apitest.SeedExec(t, w.database, "put the tokens back", `alter table agent_tokens_away rename to agent_tokens`)
			if verdict := w.verdict(tried, id); verdict.Outcome != "not_made" || verdict.Reason != "search" || verdict.WouldGoTo != "" || len(verdict.Matches) != 0 {
				t.Errorf("the verdict is %+v, want not_made for the search and nothing named", verdict)
			}
			if row, created := w.row(id), ask(""); row.outcome != "not_made" || len(row.named) != 0 || created.Code != http.StatusCreated {
				t.Errorf("the row is %+v and the create answers %d %s, want not_made, nothing named and the question", row, created.Code, created.Body.String())
			}
		})
	}
}

func TestAskComparisonRecordsTheUseOfItsSession(t *testing.T) {
	t.Parallel()
	w := newComparisonWorld(t, modeltest.Reply{Text: settlesNone})
	id := uuid.NewString()
	w.verdict(apitest.AgentRequest(t, w.handler, http.MethodPost, "/api/v2/issues/"+w.next+"/asks?dry_run=true",
		w.body(map[string]any{"comparison": id}), w.tokenInDemo("alice")), id)
	testserver.WantSessionUse(t, w.database, askingSession, "", "", "alice", "DEMO")
}

func TestAskComparisonOfAPersonAndWithoutAnIdIsMadeToo(t *testing.T) {
	t.Parallel()
	w := newComparisonWorld(t, modeltest.Reply{Text: settlesFirst})
	w.answered(w.earlier, "May I push the branch?", "Push it.")
	body := w.body(nil)
	delete(body, "actor")
	tried := apitest.DispatchRequest(t, w.handler, http.MethodPost, "/api/v2/issues/"+w.next+"/asks?dry_run=true", body, "alice")
	verdict := apitest.DecodeBody[comparisonVerdict](t, tried)
	if tried.Code != http.StatusOK || verdict.Outcome != "refused" || uuid.Validate(verdict.ID) != nil {
		t.Errorf("a person's dry run answers %d %s, want a refusal with an id", tried.Code, tried.Body.String())
	}
}

func wantSameRefusal(t *testing.T, created, tried *httptest.ResponseRecorder) {
	t.Helper()
	if created.Code/100 != 4 {
		t.Fatalf("the create answers %d %s, want a refusal to compare with", created.Code, created.Body.String())
	}
	type refusal struct {
		Code, Error, Title, Detail string
		Status                     int
	}
	if want, got := apitest.DecodeBody[refusal](t, created), apitest.DecodeBody[refusal](t, tried); tried.Code != created.Code || got != want {
		t.Errorf("the dry run answers %d %+v, want the create's %d %+v", tried.Code, got, created.Code, want)
	}
}

func TestAskComparisonRefusesWhatTheCreateRefuses(t *testing.T) {
	t.Parallel()
	w := newComparisonWorld(t, modeltest.Reply{Text: settlesNone})
	closed := apitest.CreateSearchIssue(t, w.handler, "DEMO", "Closed work", "How it was closed.")
	apitest.SeedExec(t, w.database, "a closed issue", `update issues set status = 'done', closed_at = now() where key = $1`, closed)
	document := testserver.CreateProjectDocument(t, w.handler, "DEMO", "Handbook", "# Handbook\n\nHow the tools are kept.\n")
	deleted := testserver.CreateProjectDocument(t, w.handler, "DEMO", "Old handbook", "# Old\n\nHow the tools were kept.\n")
	apitest.SeedExec(t, w.database, "a deleted document", `
		insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count) values ($1, now(), '{"kind":"user","id":"alice"}', 1)`, deleted.ID)
	spec := testserver.CreateAdviceIssue(t, w.handler, "DEMO", "Has a spec", new("# Spec\n\nHow it is built.\n"))
	absent := "dispatch://" + w.next + "/comment/" + uuid.NewString()
	issue, asked := "issues/"+w.next, w.count("asks")
	for _, c := range []struct {
		what, owner string
		more        map[string]any
	}{
		{"a closed issue", "issues/" + closed, nil},
		{"a missing issue", "issues/DEMO-999", nil},
		{"a missing document", "artifacts/" + uuid.NewString(), nil},
		{"a deleted document", "artifacts/" + deleted.ID, nil},
		{"an issue's document", "artifacts/" + spec.PrimaryArtifactID, nil},
		{"no question", issue, map[string]any{"question": " "}},
		{"a question past its length", issue, map[string]any{"question": strings.Repeat("a", 1001)}},
		{"two options of one label", issue, map[string]any{"options": []map[string]string{{"label": "Yes"}, {"label": "Yes"}}}},
		{"an option without a label", issue, map[string]any{"options": []map[string]string{{"label": ""}}}},
		{"nine options", issue, map[string]any{"options": slices.Repeat([]map[string]string{{"label": "Yes"}}, 9)}},
		{"a kind that is no question", issue, map[string]any{"kind": "approval"}},
		{"an unknown urgency", issue, map[string]any{"urgency": "now"}},
		{"a person who never signed in", issue, map[string]any{"asked_of": "nobody@example.com"}},
		{"an anchor in no document", issue, map[string]any{"anchor": map[string]any{"artifact": uuid.NewString(), "quote": "the tools"}}},
		{"no writer", issue, map[string]any{"actor": nil}},
		{"a place after a node and under none", issue, map[string]any{"after": "dispatch://" + w.next}},
		{"a place under a node that is not there", issue, map[string]any{"under": absent}},
		{"a place after a node that is not there", issue, map[string]any{"under": "dispatch://" + w.next, "after": absent}},
		{"an answer to a node that is not there", issue, map[string]any{"responds_to": absent}},
		{"a place under a node on a document", "artifacts/" + document.ID, map[string]any{"under": "dispatch://" + w.next}},
	} {
		t.Run(c.what, func(t *testing.T) {
			created := w.send(http.MethodPost, "/api/v2/"+c.owner+"/asks", w.body(c.more))
			tried := w.tryOn(c.owner, uuid.NewString(), c.more)
			wantSameRefusal(t, created, tried)
		})
	}
	if now := w.count("asks"); now != asked {
		t.Errorf("there are %d questions, want the %d from before", now, asked)
	}
	if rows := w.count("near_copy_checks where kind = 'ask'"); rows != 0 {
		t.Errorf("the refused dry runs left %d rows, want none", rows)
	}
	w.try(map[string]any{"under": "dispatch://" + w.next})
	id := uuid.NewString()
	w.verdict(w.tryOn("artifacts/"+document.ID, id, nil), id)
}

func TestAskComparisonNamesNoEarlierQuestionToAskSomebodyWhoCannotReadTheProject(t *testing.T) {
	t.Parallel()
	w := newComparisonWorld(t, modeltest.Reply{Text: settlesFirst})
	earlier := w.answered(w.earlier, "May I push the branch?", "Push it.")
	const member, outsider = "robin@example.com", "kim@example.com"
	testserver.SeedMember(t, w.database, w.deps, member, "restricted", "DEMO")
	testserver.SeedMember(t, w.database, w.deps, outsider, "restricted", "")
	assigned := apitest.CreateSearchIssue(t, w.handler, "DEMO", "Tag the branch", "How the branch is tagged.")
	apitest.SeedExec(t, w.database, "an assignee who cannot read the project", `update issues set assignee = $2 where key = $1`, assigned, outsider)
	limited, asked := w.tokenInDemo(member), w.count("asks")
	for _, c := range []struct {
		what, issue, token string
		more               map[string]any
		namesThem          bool
	}{
		{"named", w.next, "agent-token", map[string]any{"asked_of": outsider}, true},
		{"named by a limited member", w.next, limited, map[string]any{"asked_of": outsider}, true},
		{"the assignee", assigned, "agent-token", nil, true},
		{"the assignee, asked by a limited member", assigned, limited, nil, false},
		{"the assignee, asked by an agent under a node", assigned, "agent-token", map[string]any{"under": "dispatch://" + assigned}, true},
	} {
		t.Run(c.what, func(t *testing.T) {
			target := "/api/v2/issues/" + c.issue + "/asks"
			tried := apitest.AgentRequest(t, w.handler, http.MethodPost, target+"?dry_run=true", w.body(c.more), c.token)
			wantSameRefusal(t, apitest.AgentRequest(t, w.handler, http.MethodPost, target, w.body(c.more), c.token), tried)
			words := tried.Body.String()
			if !strings.Contains(words, "ASSIGNEE_NOT_ALLOWED") || strings.Contains(words, earlier) || strings.Contains(words, outsider) != c.namesThem {
				t.Errorf("the dry run answers %s, want ASSIGNEE_NOT_ALLOWED, the person named: %t, and no earlier question", words, c.namesThem)
			}
		})
	}
	if now, rows, requests := w.count("asks"), w.count("near_copy_checks where kind = 'ask'"), len(w.stand.Requests()); now != asked || rows != 0 || requests != 0 {
		t.Errorf("the refused dry runs left %d questions of %d, %d rows and %d requests to the model, want nothing new", now, asked, rows, requests)
	}

	body, id, target := w.body(map[string]any{"under": "dispatch://" + assigned}), uuid.NewString(), "/api/v2/issues/"+assigned+"/asks"
	delete(body, "actor")
	body["comparison"] = id
	tried := w.verdict(apitest.DispatchRequest(t, w.handler, http.MethodPost, target+"?dry_run=true", body, "alice"), id)
	if tried.Outcome != "refused" {
		t.Errorf("the verdict of a person's question to agents is %+v, want the earlier question named", tried)
	}
	if created := apitest.DispatchRequest(t, w.handler, http.MethodPost, target, body, "alice"); created.Code != http.StatusCreated {
		t.Errorf("a person's question to agents answers %d %s, want 201", created.Code, created.Body.String())
	}
}

func TestAskComparisonNotMadeCreatesTheQuestion(t *testing.T) {
	t.Parallel()
	private := func(w *comparisonWorld) { testserver.MakeProjectPrivate(w.T, w.database, w.deps, "DEMO") }
	for _, c := range []struct {
		reason  string
		reply   modeltest.Reply
		options func(*testserver.TestServerOptions)
		change  func(*comparisonWorld)
		create  map[string]any
	}{
		{reason: "off", options: func(o *testserver.TestServerOptions) { o.AskCompare = nil }},
		{reason: "private", change: private},
		{reason: "search", change: func(w *comparisonWorld) { w.embedder.Err = errors.New("no vector today") }},
		{reason: "model", reply: modeltest.Reply{Text: "I cannot say."}},
		{reason: "time", reply: modeltest.Reply{Text: settlesFirst}, options: func(o *testserver.TestServerOptions) {
			share := modelpace.Share{Deployment: modelpace.Deployment{Kind: "azure", Host: "models.example", Name: "reviewer"}, TokensPerMinute: reviewer.SettleReplyBound + 1}
			o.AskCompare.Model.Pace = modelpace.New(modelpace.Config{}).Join(share)
		}},
		{reason: "unread", reply: modeltest.Reply{Text: settlesFirst}, create: map[string]any{"unread": true}},
	} {
		t.Run(c.reason, func(t *testing.T) {
			t.Parallel()
			var options []func(*testserver.TestServerOptions)
			if c.options != nil {
				options = append(options, c.options)
			}
			w := newComparisonWorld(t, c.reply, options...)
			w.answered(w.earlier, "May I push the branch?", "Push it.")
			if c.change != nil {
				c.change(w)
			}
			id, target := uuid.NewString(), "/api/v2/issues/"+w.next+"/asks"
			body, send := w.body(map[string]any{"comparison": id}), w.send
			if c.reason == "private" {
				body["asked_of"] = "alice"
				token := w.tokenInDemo("alice")
				send = func(method, target string, body map[string]any) *httptest.ResponseRecorder {
					return apitest.AgentRequest(t, w.handler, method, target, body, token)
				}
			}
			verdict := w.verdict(send(http.MethodPost, target+"?dry_run=true", body), id)
			if c.create == nil && (verdict.Outcome != "not_made" || verdict.Reason != c.reason) {
				t.Errorf("the verdict is %+v, want not_made for %s", verdict, c.reason)
			}
			maps.Copy(body, c.create)
			created := send(http.MethodPost, target, body)
			if created.Code != http.StatusCreated {
				t.Fatalf("create the question: %d %s, want 201", created.Code, created.Body.String())
			}
			w.wantTied(apitest.DecodeBody[createdAsk](t, created), id, map[string]any{"outcome": "not_made", "reason": c.reason})
		})
	}
}

func TestAskComparisonLogsNothingThatTheModelsProviderWrote(t *testing.T) {
	t.Parallel()
	const provider = "no such key at https://models.example"
	for _, c := range []struct {
		what, logged string
		reply        modeltest.Reply
	}{
		{"a status", "the settle call ended on provider_error: status 401", modeltest.Reply{Status: http.StatusUnauthorized, Text: provider}},
		{"a reply it cannot read", "the settle call ended on malformed: no detail", modeltest.Reply{Text: provider}},
	} {
		t.Run(c.what, func(t *testing.T) {
			t.Parallel()
			w := newComparisonWorld(t, c.reply)
			w.answered(w.earlier, "May I push the branch?", "Push it.")
			if verdict := w.try(nil); verdict.Outcome != "not_made" || verdict.Reason != "model" {
				t.Errorf("the verdict is %+v, want not_made for model", verdict)
			}
			if logged := w.logged.String(); strings.Contains(logged, "models.example") || !strings.Contains(logged, c.logged) {
				t.Errorf("want a line with %q and nothing that the provider wrote, got:\n%s", c.logged, logged)
			}
		})
	}
}

func TestAskComparisonStopsWithTheServer(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	defer close(release)
	stand := modeltest.New(t, modeltest.Rule{Reply: modeltest.Reply{Text: settlesFirst, Hold: release}})
	w := &comparisonWorld{T: t, embedder: &apitest.FakeEmbedder{}, stand: stand}
	options := testserver.TestServerOptions{AskCompare: &core.AskCompare{Model: apitest.StandInModel(stand.URL)}}
	options.Embedder = w.embedder
	handler, deps, _, stop := testserver.NewStoppableTestServer(t, options)
	w.handler, w.deps, w.database = handler, deps, deps.Store
	apitest.CreateSuggestionProject(t, handler, "DEMO")
	w.earlier = apitest.CreateSearchIssue(t, handler, "DEMO", "Rebase the branch", "How the branch is rebased.")
	w.next = apitest.CreateSearchIssue(t, handler, "DEMO", "Ship the branch", "How the branch is shipped.")
	w.answered(w.earlier, "May I push the branch?", "Push it.")
	id := uuid.NewString()
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- w.tryOn("issues/"+w.next, id, nil) }()
	testwait.Until(t, "the model holds the comparison", func() (int, bool) {
		requests := len(stand.Requests())
		return requests, requests == 1
	})
	if held := w.database.Pool.Stat().AcquiredConns(); held != 0 {
		t.Errorf("the dry run holds %d connections while the model reads, want none", held)
	}
	stop()
	if stopped := testwait.Receive(t, "the dry run to end with the server", answered); stopped.Code != http.StatusServiceUnavailable {
		t.Errorf("the dry run that the server's stop ended answers %d %s, want 503", stopped.Code, stopped.Body.String())
	}
	w.handler, w.database, _ = testserver.NewTestServer(t, testserver.TestServerOptions{Store: w.database})
	w.wantTied(w.create(map[string]any{"comparison": id, "unread": true}), id, map[string]any{"outcome": "not_made", "reason": "unread"})
}

func TestAskComparisonIsLoggedApartFromTheCreateWithItsTimes(t *testing.T) {
	t.Parallel()
	w := newComparisonWorld(t, modeltest.Reply{Text: settlesNone})
	w.answered(w.earlier, "May I push the branch?", "Push it.")
	times := []string{"embed_ms", "search_ms", "model_ms"}
	for _, c := range []struct {
		what  string
		send  func()
		dry   string
		times bool
	}{
		{"a comparison", func() { w.try(nil) }, "true", true},
		{"a refused comparison", func() { w.tryOn("issues/DEMO-999", uuid.NewString(), nil) }, "true", false},
		{"a create", func() { w.create(nil) }, "", false},
	} {
		before := len(apitest.AccessLines(t, w.logged))
		c.send()
		line := apitest.OneAccessLogLine(t, w.logged, before)
		if dry := accesslogtest.Field(line, "dry_run"); dry != c.dry {
			t.Errorf("the line of %s has dry_run %q, want %q: %s", c.what, dry, c.dry, line)
		}
		for _, name := range times {
			if timed := accesslogtest.Field(line, name) != ""; timed != c.times {
				t.Errorf("the line of %s has %s: %t, want %t: %s", c.what, name, timed, c.times, line)
			}
		}
	}
}

func TestAskComparisonValuesRefuseNoCreate(t *testing.T) {
	t.Parallel()
	w := newComparisonWorld(t, modeltest.Reply{Text: settlesNone})
	for _, value := range []string{"", " ", "%", "a-comparison", "12345678", uuid.NewString(), strings.Repeat("é", 5000)} {
		for _, more := range []map[string]any{{}, {"force": true}, {"unread": true}, {"force": true, "unread": true}} {
			more = maps.Clone(more)
			more["comparison"] = value
			for _, version := range []string{"v1", "v2"} {
				w.createAt("/api/"+version+"/issues/"+w.next+"/asks", more)
			}
		}
	}
	unknown := uuid.NewString()
	w.wantTied(w.create(map[string]any{"comparison": unknown}), unknown, map[string]any{"outcome": "not_made", "reason": "unrecorded"})

	browser := w.body(map[string]any{"comparison": uuid.NewString()})
	delete(browser, "actor")
	if created := apitest.DispatchRequest(t, w.handler, http.MethodPost, "/api/v2/issues/"+w.next+"/asks", browser, "alice"); created.Code != http.StatusCreated {
		t.Errorf("a person's create that names a comparison: %d %s, want 201", created.Code, created.Body.String())
	}
}

func TestAskComparisonThatFailsLosesNoQuestion(t *testing.T) {
	t.Parallel()
	w := newComparisonWorld(t, modeltest.Reply{Text: settlesNone})
	apitest.SeedExec(t, w.database, "no table of comparisons", `alter table near_copy_checks rename to near_copy_checks_gone`)
	for _, more := range []map[string]any{{"comparison": uuid.NewString()}, {"force": true}} {
		created := w.create(more)
		if created.Comparison != nil {
			t.Errorf("the create says %v of a comparison that no table holds", created.Comparison)
		}
		if stored := w.count("asks where id = $1", created.ID); stored != 1 {
			t.Errorf("the created question is stored %d times, want once", stored)
		}
	}
	if warned := strings.Count(w.logged.String(), "dispatch: could not tie an ask comparison to its question"); warned != 2 {
		t.Errorf("the log holds %d warnings of the two failed ties, want 2:\n%s", warned, w.logged.String())
	}
}

func TestAskComparisonThatMeetsAnotherWriteAsksTheModelOnce(t *testing.T) {
	t.Parallel()
	for _, struck := range []struct {
		name, statement string
		more            map[string]any
		runs            int
		outcome, reason string
		rows            int
	}{
		{"before the model", "and visibility = 'public'", nil, 2, "refused", "", 1},
		{"before the model, at the refusal's read of whom the question waits on", "as artifact_id) a", nil, 2, "refused", "", 1},
		{"at the comparison's read of whom the question waits on", "as artifact_id) a", map[string]any{"asked_of": "alice"}, 1, "not_made", "search", 1},
		{"at the row", "insert into near_copy_checks", nil, 1, "not_made", "unrecorded", 0},
	} {
		t.Run(struck.name, func(t *testing.T) {
			t.Parallel()
			w := newComparisonWorld(t, modeltest.Reply{Text: settlesFirst}, withTestHooks)
			w.answered(w.earlier, "May I push the rebased branch to origin?", "Yes, each time.")
			apitest.ExpectConflict(t)
			path := "/api/v2/issues/" + w.next + "/asks"
			apitest.ArmConflict(t, w.handler, http.MethodPost, path, 1, store.BeforeStatement, struck.statement)

			verdict := w.try(struck.more)
			if verdict.Outcome != struck.outcome || verdict.Reason != struck.reason {
				t.Errorf("the verdict is %+v, want %s %s", verdict, struck.outcome, struck.reason)
			}
			runs := testserver.AttemptsOf(t, w.handler, http.MethodPost, path)
			if len(runs) != struck.runs || len(runs[0].Refusals) != 1 {
				t.Errorf("the comparison ran as %+v, want %d runs, the first with one conflict", runs, struck.runs)
			}
			if asked := len(w.stand.Requests()); asked != 1 {
				t.Errorf("the model was asked %d times, want once", asked)
			}
			if rows := w.count("near_copy_checks where id = $1", verdict.ID); rows != struck.rows {
				t.Errorf("the comparison left %d rows, want %d", rows, struck.rows)
			}
		})
	}
}

func TestAskComparisonIsTiedOnceByACreateThatRunsAgain(t *testing.T) {
	t.Parallel()
	w := newComparisonWorld(t, modeltest.Reply{Text: settlesNone}, withTestHooks)
	w.answered(w.earlier, "May I push the rebased branch to origin?", "Yes, each time.")
	tried := w.try(nil)
	apitest.ExpectConflict(t)
	path := "/api/v2/issues/" + w.next + "/asks"
	apitest.ArmConflict(t, w.handler, http.MethodPost, path, 1, store.CommitConflict, "")

	before := len(testserver.AttemptsOf(t, w.handler, http.MethodPost, path))
	created := w.create(map[string]any{"comparison": tried.ID})
	if runs := len(testserver.AttemptsOf(t, w.handler, http.MethodPost, path)) - before; runs != 2 {
		t.Errorf("the create ran %d times, want 2", runs)
	}
	w.wantTied(created, tried.ID, map[string]any{"outcome": "passed"})
	if asks := w.count("asks where issue_key = $1", w.next); asks != 1 {
		t.Errorf("the create that ran again left %d questions, want 1", asks)
	}
}

func TestAskComparisonCreateWithoutItsFieldsWritesNoRow(t *testing.T) {
	t.Parallel()
	w := newComparisonWorld(t, modeltest.Reply{Text: settlesNone})
	for _, version := range []string{"v1", "v2"} {
		for _, more := range []map[string]any{nil, {"unread": true}, {"comparison": "", "force": false, "unread": false}} {
			if created := w.createAt("/api/"+version+"/issues/"+w.next+"/asks", more); created.Comparison != nil {
				t.Errorf("%s: a create with %v answers the comparison %v, want none", version, more, created.Comparison)
			}
		}
	}
	if rows := w.count("near_copy_checks where kind = 'ask'"); rows != 0 {
		t.Errorf("the creates left %d rows, want none", rows)
	}
}

func TestAskComparisonForcedPastARefusal(t *testing.T) {
	t.Parallel()
	w := newComparisonWorld(t, modeltest.Reply{Text: settlesFirst})
	w.answered(w.earlier, "May I push the branch?", "Push it.")
	refused := w.try(nil)
	id := refused.ID
	if refused.Outcome != "refused" {
		t.Fatalf("the verdict is %+v, want a refusal", refused)
	}
	for _, c := range []struct {
		named, refusal string
		unknown        bool
	}{{id, id, false}, {id[:8], id, false}, {"", "", false}, {uuid.NewString(), "", true}} {
		created := w.create(map[string]any{"comparison": c.named, "force": true})
		tied, _ := created.Comparison["id"].(string)
		want := map[string]any{"outcome": "forced"}
		if c.unknown {
			want["refusal_unknown"] = true
		}
		w.wantTied(created, tied, want)
		if row := w.row(tied); row.refusal != c.refusal || row.unknown != c.unknown {
			t.Errorf("past %q the row is %+v, want the refusal %q and unknown %t", c.named, row, c.refusal, c.unknown)
		}
	}
	if row := w.row(id); row.ask != "" || row.outcome != "refused" {
		t.Errorf("the refusal's own row is now %+v, want it as it was", row)
	}
}

func TestAskComparisonIsTiedOnceByARepeatedCreate(t *testing.T) {
	t.Parallel()
	const secretAnswer = "Push it before the lantern festival."
	w := newComparisonWorld(t, modeltest.Reply{Text: settlesFirst})
	w.answered(w.earlier, "May I push the branch?", secretAnswer)
	token := apitest.MintPersonalToken(t, w.handler, "alice", "helper", nil).Token
	keyed := func(target, key string, body map[string]any, invocation ...string) *httptest.ResponseRecorder {
		t.Helper()
		return w.keyed(token, target, key, body, invocation...)
	}
	id := uuid.NewString()
	for _, invocation := range [][]string{nil, nil, {"the-command"}} {
		tried := keyed("/api/v2/issues/"+w.next+"/asks?dry_run=true", "the-create", w.body(map[string]any{"comparison": id}), invocation...)
		if verdict := w.verdict(tried, id); apitest.Replayed(tried) || tried.Header().Get("Idempotency-Key") != "" {
			t.Errorf("the dry run under a request key and the invocation %v answers %+v as kept or keyed, want it run as without them", invocation, verdict)
		}
	}
	if kept := w.count("request_keys"); kept != 0 {
		t.Errorf("the dry runs keep %d answers under their request key, want none", kept)
	}

	asked := w.count("asks")
	create := w.body(map[string]any{"comparison": id, "force": true})
	first := keyed("/api/v2/issues/"+w.next+"/asks", "the-create", create)
	again := keyed("/api/v2/issues/"+w.next+"/asks", "the-create", create)
	if first.Code != http.StatusCreated || again.Code != http.StatusCreated {
		t.Fatalf("the create and its repeat answer %d %s and %d %s, want 201", first.Code, first.Body.String(), again.Code, again.Body.String())
	}
	created, repeated := apitest.DecodeBody[createdAsk](t, first), apitest.DecodeBody[createdAsk](t, again)
	if created.ID != repeated.ID || fmt.Sprint(created.Comparison) != fmt.Sprint(repeated.Comparison) || created.Comparison["outcome"] != "forced" {
		t.Errorf("the create answers %+v and its repeat %+v, want the same forced one", created, repeated)
	}
	if now := w.count("asks"); now != asked+1 {
		t.Errorf("the repeated create made %d questions, want 1", now-asked)
	}
	if forced := w.count("near_copy_checks where outcome = 'forced'"); forced != 1 {
		t.Errorf("the repeated create left %d forced rows, want 1", forced)
	}
	if kept := w.count("request_keys where idempotency_key = 'the-create'"); kept != 1 {
		t.Fatalf("%d answers are kept, want the create's", kept)
	}
	if held := w.count("request_keys k where k::text like '%lantern festival%' or k::text like '%May I push the branch?%'"); held != 0 {
		t.Errorf("%d kept answers hold the earlier question or its answer", held)
	}
}

func TestAskComparisonIsSaidAgainAfterALostAnswer(t *testing.T) {
	t.Parallel()
	w := newComparisonWorld(t, modeltest.Reply{Text: settlesNone})
	document := testserver.CreateProjectDocument(t, w.handler, "DEMO", "Handbook", "# Handbook\n\nHow the tools are kept.\n")
	token := apitest.MintPersonalToken(t, w.handler, "alice", "helper", nil).Token
	for name, at := range map[string]askAddress{
		"an issue, v1": {target: "/api/v1/issues/" + w.next + "/asks"}, "an issue, v2": addressOfItsPlace("issues/" + w.next),
		"a document, v1": {target: "/api/v1/artifacts/" + document.ID + "/asks"}, "a document, v2": addressOfItsPlace("artifacts/" + document.ID),
		"an issue, at the one address": theOneAddressFor("issues/" + w.next), "a document, at the one address": theOneAddressFor("artifacts/" + document.ID),
	} {
		for outcome, more := range map[string]map[string]any{
			"not_made": {"comparison": uuid.NewString()},
			"forced":   {"force": true},
		} {
			t.Run(name+", "+outcome, func(t *testing.T) {
				key, asked, rows := uuid.NewString(), w.count("asks"), w.count("near_copy_checks where kind = 'ask'")
				first := w.keyed(token, at.target, key, w.bodyAt(at, more))
				apitest.RequireTaken(t, "the create", first, http.StatusCreated)
				created := apitest.DecodeBody[createdAsk](t, first)
				if created.Comparison["outcome"] != outcome {
					t.Fatalf("the create says %v of the comparison, want %s", created.Comparison, outcome)
				}
				apitest.LoseAnswer(t, w.database, key)
				again := w.keyed(token, at.target, key, w.bodyAt(at, more))
				if again.Code != http.StatusCreated || !apitest.Replayed(again) {
					t.Fatalf("the repeat: %d, replayed %t, %s, want 201 replayed", again.Code, apitest.Replayed(again), again.Body.String())
				}
				if repeated := apitest.DecodeBody[createdAsk](t, again); repeated.ID != created.ID || !maps.Equal(repeated.Comparison, created.Comparison) {
					t.Errorf("the repeat answers %+v, want %+v as the create", repeated, created)
				}
				if nowAsked, nowRows := w.count("asks"), w.count("near_copy_checks where kind = 'ask'"); nowAsked != asked+1 || nowRows != rows+1 {
					t.Errorf("the create and its repeat left %d questions and %d rows, want one of each", nowAsked-asked, nowRows-rows)
				}
				if logged := strings.Count(w.logged.String(), "id="+fmt.Sprint(created.Comparison["id"])+" outcome="+outcome); logged != 1 {
					t.Errorf("the comparison is logged %d times, want once", logged)
				}
			})
		}
	}
}

type comparisonStatements struct {
	mu   sync.Mutex
	sent map[*pgx.Conn][]string
}

func (s *comparisonStatements) note(conn *pgx.Conn, sql string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sent == nil {
		s.sent = map[*pgx.Conn][]string{}
	}
	s.sent[conn] = append(s.sent[conn], strings.ToLower(strings.Join(strings.Fields(sql), " ")))
}

func (s *comparisonStatements) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.note(conn, data.SQL)
	return ctx
}

func (*comparisonStatements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (*comparisonStatements) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (s *comparisonStatements) TraceBatchQuery(_ context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	s.note(conn, data.SQL)
}

func (*comparisonStatements) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (s *comparisonStatements) transactionOf(t *testing.T, marker string) []string {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, sent := range s.sent {
		at := slices.IndexFunc(sent, func(sql string) bool { return strings.Contains(sql, marker) })
		if at < 0 {
			continue
		}
		from, to := at, at
		for from > 0 && !strings.HasPrefix(sent[from], "begin") {
			from--
		}
		for to < len(sent)-1 && sent[to] != "commit" {
			to++
		}
		return sent[from : to+1]
	}
	t.Fatalf("no connection sent %q", marker)
	return nil
}

func TestAskComparisonIsTiedInTheCreatesTransaction(t *testing.T) {
	t.Parallel()
	statements := &comparisonStatements{}
	w := newComparisonWorld(t, modeltest.Reply{Text: settlesNone}, func(o *testserver.TestServerOptions) { o.Tracer = statements })
	w.answered(w.earlier, "May I push the branch?", "Push it.")
	verdict := w.try(nil)
	id := verdict.ID
	if verdict.Outcome != "passed" {
		t.Fatalf("the verdict is %+v, want passed", verdict)
	}
	w.create(map[string]any{"comparison": id})
	const tie = "jsonb_build_object('ask', $4::text)"
	sent := statements.transactionOf(t, tie)
	if !slices.ContainsFunc(sent, func(sql string) bool { return strings.Contains(sql, "insert into asks") }) || sent[len(sent)-1] != "commit" {
		t.Fatalf("the transaction that ties the comparison does not commit the question too:\n%s", strings.Join(sent, "\n"))
	}
	tied := slices.IndexFunc(sent, func(sql string) bool { return strings.Contains(sql, tie) })
	if !strings.HasPrefix(sent[tied-1], "savepoint") || !strings.HasPrefix(sent[tied+1], "release savepoint") {
		t.Fatalf("the tie is not one statement on a savepoint of its own:\n%s", strings.Join(sent, "\n"))
	}
}
