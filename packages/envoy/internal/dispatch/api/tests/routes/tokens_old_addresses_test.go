//go:build testhooks

package routes_test

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	oldTokensAddress   = "/api/v2/me/agent-tokens"
	finalTokensAddress = "/api/v2/tokens"
	tokenCallerProject = "TOKENS"
)

type tokenCallerWorld struct {
	*callerWorld
	target callerTarget
}

func newTokenCallerWorld(t *testing.T) tokenCallerWorld {
	t.Helper()
	world := newCallerWrites(t, callerServer{}, apitest.NewServiceTokenIssuer(t), newCallerIAP(t), callerQuiet)
	apitest.RequireTaken(t, "create the project of the callers", apitest.DispatchRequest(t, world.handler, http.MethodPost, "/api/v2/projects",
		map[string]string{"key": tokenCallerProject, "name": "The project of the callers"}, "alice"), http.StatusCreated)
	world.privatize(t)
	return tokenCallerWorld{world, callerTarget{project: tokenCallerProject, projects: []string{tokenCallerProject}, person: true}}
}

func (w tokenCallerWorld) mint(t *testing.T, login, name string, scopes []string, projects ...string) apitest.AgentTokenResponse {
	t.Helper()
	minted := apitest.DispatchRequest(t, w.handler, http.MethodPost, oldTokensAddress,
		map[string]any{"name": name, "scopes": scopes, "projects": projects}, login)
	apitest.RequireTaken(t, "mint "+name, minted, http.StatusCreated)
	return apitest.DecodeBody[apitest.AgentTokenResponse](t, minted)
}

type tokenAnswer struct {
	status        int
	reply, fields string
	body          string
}

const tokenAnswerReplayed = ", replayed"

func (answer tokenAnswer) String() string { return answer.reply + "\n\t\t" + answer.fields }

func (answer tokenAnswer) beforeItsKeyIsRead() tokenAnswer {
	answer.reply = strings.Replace(strings.TrimSuffix(answer.reply, tokenAnswerReplayed), callerNamesKey, "", 1)
	return answer
}

func (w tokenCallerWorld) ask(t *testing.T, kind capturedCaller, send callerSend, varies ...string) tokenAnswer {
	t.Helper()
	request := kind.present(t, w.callerWorld, send, w.target)
	response := httptest.NewRecorder()
	w.handler.ServeHTTP(response, request)
	reply := callerReplyOf(t, send.method+" "+send.target, response.Code, response.Result().Header,
		bytes.NewReader(response.Body.Bytes()), request.Header.Get(contracts.IdempotencyKeyHeader))
	answer := tokenAnswer{status: response.Code, reply: reply.withCaller(), body: response.Body.String()}
	if response.Header().Get(contracts.IdempotencyReplayedHeader) != "" {
		answer.reply += tokenAnswerReplayed
	}
	if response.Code < http.StatusBadRequest {
		answer.fields = tokenFields(t, response.Body.Bytes(), varies)
	}
	return answer
}

func tokenFields(t *testing.T, body []byte, varies []string) string {
	t.Helper()
	var value any
	if err := json.Unmarshal(body, &value); err != nil {
		t.Fatalf("decode the answer %s: %v", body, err)
	}
	var steady func(value any)
	steady = func(value any) {
		switch value := value.(type) {
		case []any:
			for _, item := range value {
				steady(item)
			}
		case map[string]any:
			for name, member := range value {
				if slices.Contains(varies, name) && member != nil {
					value[name] = "varies"
				}
				steady(value[name])
			}
		}
	}
	steady(value)
	if page, paged := value.(map[string]any); paged && page["items"] != nil {
		for _, name := range []string{"limit", "offset", "next"} {
			delete(page, name)
		}
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode the steady part of %s: %v", body, err)
	}
	return string(encoded)
}

type tokenCase struct {
	name        string
	want, again int
	send        func(t *testing.T) (suffix string, body any)
}

func (w tokenCallerWorld) holdOldAddress(t *testing.T, method string, cases []tokenCase, varies ...string) {
	t.Helper()
	statuses := map[int]int{}
	for _, c := range cases {
		for _, kind := range capturedCallers {
			if kind.only != nil {
				continue
			}
			var answers [2][2]tokenAnswer
			for at, address := range []string{oldTokensAddress, finalTokensAddress} {
				suffix, body := c.send(t)
				send := callerSend{method: method, target: address + suffix, body: body}
				if method != http.MethodGet {
					send.header = http.Header{contracts.IdempotencyKeyHeader: {uuid.NewString()}}
				}
				answers[at] = [2]tokenAnswer{w.ask(t, kind, send, varies...), w.ask(t, kind, send, varies...)}
				if kind.id == "cookie" && (answers[at][0].status != c.want || answers[at][1].status != c.again) {
					t.Errorf("%s: %s %s for its owner at a browser: %s\n\tand once more: %s\n\twant %d and then %d",
						c.name, method, send.target, answers[at][0], answers[at][1], c.want, c.again)
				}
				statuses[answers[at][0].status]++
			}
			for round, when := range []string{"", ", sent once more"} {
				was, is := answers[0][round], answers[1][round]
				if was.status == http.StatusNotFound {
					was = was.beforeItsKeyIsRead()
				}
				if was.String() != is.String() {
					t.Errorf("%s, as %s%s:\n\tthe old address answered %s\n\tthe final one answered %s", c.name, kind.id, when, was, is)
				}
			}
		}
	}
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		if statuses[status] == 0 {
			t.Errorf("no caller of %s was answered %d: %v", method, status, slices.Sorted(maps.Keys(statuses)))
		}
	}
}

func TestTheTokenListAnswersEachCallerAsItsOldAddressDoes(t *testing.T) {
	t.Parallel()
	w := newTokenCallerWorld(t)
	w.mint(t, "alice", "lists none", []string{model.ScopePerson})
	hidden := w.mint(t, "alice", "lists another project", []string{model.ScopePerson}, callerOtherProject)
	w.mint(t, "alice", "reads", []string{model.ScopeRead})
	revoked := w.mint(t, "alice", "was revoked", []string{model.ScopePerson})
	apitest.RequireTaken(t, "revoke a token", apitest.DispatchRequest(t, w.handler, http.MethodDelete, oldTokensAddress+"/"+revoked.ID, nil, "alice"), http.StatusNoContent)
	others := w.mint(t, callerOutsider, "another person's", []string{model.ScopePerson})
	query := func(suffix string) func(*testing.T) (string, any) {
		return func(*testing.T) (string, any) { return suffix, nil }
	}
	w.holdOldAddress(t, http.MethodGet, []tokenCase{
		{"every token", 200, 200, query("")},
		{"the newest token alone", 200, 200, query("?limit=1")},
		{"a page past the most", 400, 400, query("?limit=201")},
		{"the tokens of a person it names", 400, 400, query("?owner=" + callerOutsider)},
	}, "last_used_at")

	lists := func(id string) []string {
		t.Helper()
		kind := capturedCallers[slices.IndexFunc(capturedCallers, func(kind capturedCaller) bool { return kind.id == id })]
		answer := w.ask(t, kind, callerSend{method: http.MethodGet, target: finalTokensAddress + "?limit=200"})
		if answer.status != http.StatusOK {
			t.Fatalf("the final list as %s: %s", id, answer)
		}
		var page struct {
			Items []struct {
				ID    string  `json:"id"`
				Token *string `json:"token"`
			} `json:"items"`
		}
		if err := json.Unmarshal([]byte(answer.body), &page); err != nil {
			t.Fatalf("decode the final list %s: %v", answer.body, err)
		}
		var ids []string
		for _, item := range page.Items {
			if item.Token != nil {
				t.Errorf("the final list as %s shows the secret of %s", id, item.ID)
			}
			ids = append(ids, item.ID)
		}
		return ids
	}
	if got := lists("cookie"); !slices.Contains(got, hidden.ID) || !slices.Contains(got, revoked.ID) || slices.Contains(got, others.ID) {
		t.Errorf("an administrator's final list holds %v, want their own %s and %s and not another person's %s", got, hidden.ID, revoked.ID, others.ID)
	}
	if got := lists("outsider"); !slices.Equal(got, []string{others.ID}) {
		t.Errorf("another person's final list holds %v, want %s alone", got, others.ID)
	}
	if got := lists("personal-person"); slices.Contains(got, hidden.ID) || !slices.Contains(got, revoked.ID) {
		t.Errorf("the final list of a token that sees no private project holds %v, want %s among them and not %s", got, revoked.ID, hidden.ID)
	}
}

type tokenListPage struct {
	Items []apitest.AgentTokenResponse `json:"items"`
	Total int                          `json:"total"`
	Next  *string                      `json:"next"`
}

func TestTheTokenListIsReadByThePlaceOfItsLastToken(t *testing.T) {
	t.Parallel()
	w := newTokenCallerWorld(t)
	get := func(target string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, w.handler, http.MethodGet, target, nil, callerOutsider)
	}
	read := func(target string) tokenListPage {
		t.Helper()
		answer := get(target)
		apitest.RequireTaken(t, "read "+target, answer, http.StatusOK)
		var members map[string]json.RawMessage
		if err := json.Unmarshal(answer.Body.Bytes(), &members); err != nil {
			t.Fatalf("decode %s: %v", answer.Body, err)
		}
		if got := slices.Sorted(maps.Keys(members)); !slices.Equal(got, []string{"items", "next", "total"}) {
			t.Errorf("GET %s answers the members %v, want items, next and total", target, got)
		}
		if links := strings.Join(answer.Header().Values("Link"), ", "); strings.Contains(links, `rel="next"`) {
			t.Errorf("GET %s names its next page in a Link header too: %s", target, links)
		}
		return apitest.DecodeBody[tokenListPage](t, answer)
	}
	if none := read(finalTokensAddress); none.Items == nil || len(none.Items) != 0 || none.Total != 0 || none.Next != nil {
		t.Errorf("the list of a person without a token is %+v, want an empty list and no next page", none)
	}

	var want []string
	for _, scope := range []string{model.ScopePerson, model.ScopeRead, model.ScopePerson, model.ScopeRead, model.ScopePerson} {
		want = append([]string{w.mint(t, callerOutsider, "a listed token", []string{scope}).ID}, want...)
	}
	for _, table := range []string{"agent_tokens", "agent_read_tokens"} {
		if _, err := w.database.Pool.Exec(t.Context(), `update `+table+` set created_at = (select created_at from agent_tokens where id = $1) where id = any($2::uuid[])`, want[0], want[:3]); err != nil {
			t.Fatalf("make three tokens of one moment: %v", err)
		}
	}
	slices.SortFunc(want[:3], func(a, b string) int { return strings.Compare(b, a) })
	if count := read(finalTokensAddress + "?limit=0"); len(count.Items) != 0 || count.Total != len(want) || count.Next != nil {
		t.Errorf("limit=0 answers %+v, want the total %d alone", count, len(want))
	}
	if whole := read(finalTokensAddress); len(whole.Items) != len(want) || whole.Next != nil {
		t.Errorf("the whole list holds %d tokens, next %v, want %d and no next page", len(whole.Items), whole.Next, len(want))
	}

	first := read(finalTokensAddress + "?limit=2")
	if first.Total != len(want) {
		t.Errorf("a page of two answers the total %d, want %d", first.Total, len(want))
	}
	w.mint(t, callerOutsider, "made between two pages", []string{model.ScopePerson})
	var got []string
	pages := 0
	for page := first; ; page = read(*page.Next) {
		for _, token := range page.Items {
			got = append(got, token.ID)
		}
		if pages++; page.Next == nil {
			break
		}
	}
	if !slices.Equal(got, want) || pages != 3 {
		t.Errorf("the pages of two hold %v in %d pages, want %v in 3: newest first, those of one moment by their ids, each once, whatever is made between", got, pages, want)
	}

	for _, refused := range []struct {
		name, target string
		code         apicode.Code
	}{
		{"an offset", finalTokensAddress + "?offset=0", apicode.QueryKeyUnknown},
		{"a page_token that is none", finalTokensAddress + "?page_token=none", apicode.PageTokenInvalid},
		{"an empty page_token", finalTokensAddress + "?page_token=", apicode.PageTokenInvalid},
		{"a page_token of another query", *first.Next + "&session=another", apicode.PageTokenFilters},
	} {
		apitest.WantAccess(t, refused.name, get(refused.target), http.StatusBadRequest, refused.code)
	}
	w.mint(t, "alice", "newer than the page_token", []string{model.ScopePerson})
	readAs := func(target string) tokenListPage {
		t.Helper()
		answer := apitest.DispatchRequest(t, w.handler, http.MethodGet, target, nil, "alice")
		apitest.RequireTaken(t, "an administrator reads "+target, answer, http.StatusOK)
		return apitest.DecodeBody[tokenListPage](t, answer)
	}
	others := readAs(*first.Next)
	if count := readAs(finalTokensAddress + "?limit=0"); others.Total != count.Total || others.Total == 0 {
		t.Errorf("a page behind the caller's newest token answers the total %d, want all %d of the caller's tokens", others.Total, count.Total)
	}
	for _, token := range others.Items {
		if slices.Contains(want, token.ID) {
			t.Errorf("an administrator with another person's page_token reads that person's token %s", token.ID)
		}
	}
}

func TestATokenIsMadeForEachCallerAsAtItsOldAddress(t *testing.T) {
	t.Parallel()
	w := newTokenCallerWorld(t)
	body := func(fields map[string]any) func(*testing.T) (string, any) {
		return func(*testing.T) (string, any) { return "", fields }
	}
	person := []string{model.ScopePerson}
	w.holdOldAddress(t, http.MethodPost, []tokenCase{
		{"a token of the default scopes", 201, 409, body(map[string]any{"name": "default"})},
		{"a token that lists a project", 201, 409, body(map[string]any{"name": "listing", "scopes": person, "projects": []string{callerOtherProject}})},
		{"a read-only token", 201, 409, body(map[string]any{"name": "reader", "scopes": []string{model.ScopeRead}})},
		{"a token that sets p0", 201, 409, body(map[string]any{"name": "first", "scopes": []string{model.ScopeP0}})},
		{"a token that lists no project there is", 400, 400, body(map[string]any{"name": "nowhere", "scopes": person, "projects": []string{"NOWHERE"}})},
		{"a token with no name", 400, 400, body(map[string]any{"name": " "})},
		{"a token of an unknown scope", 400, 400, body(map[string]any{"name": "unknown", "scopes": []string{"everything"}})},
		{"a token that ended before it began", 400, 400, body(map[string]any{"name": "ended", "expires_at": "2020-01-01T00:00:00Z"})},
		{"a token for a person it names", 201, 409, body(map[string]any{"name": "given", "owner": callerOutsider})},
		{"a body past the limit", 413, 413, body(map[string]any{"name": strings.Repeat("n", 2<<20)})},
	}, "id", "prefix", "created_at", "expires_at", "token")

	key := http.Header{contracts.IdempotencyKeyHeader: {uuid.NewString()}}
	made := callerSend{method: http.MethodPost, target: finalTokensAddress, body: map[string]any{"name": "shown once"}, header: key}
	browser := capturedCaller{id: "cookie", present: callerCookie("alice")}
	first := w.ask(t, browser, made)
	var token apitest.AgentTokenResponse
	if err := json.Unmarshal([]byte(first.body), &token); err != nil || !strings.HasPrefix(token.Token, "dsp_") {
		t.Fatalf("the final mint answered %s (%v), want its secret", first.body, err)
	}
	if as := apitest.AgentRequest(t, w.handler, http.MethodGet, finalTokensAddress, nil, token.Token); as.Code != http.StatusOK {
		t.Errorf("the token that the final address made lists the tokens: %d %s", as.Code, as.Body)
	}
	for _, later := range []callerSend{
		made,
		{method: http.MethodGet, target: finalTokensAddress + "?limit=200"},
		{method: http.MethodPatch, target: finalTokensAddress + "/" + token.ID, body: map[string]any{"scopes": person}},
	} {
		if answer := w.ask(t, browser, later); strings.Contains(answer.body, token.Token) || strings.Contains(answer.body, `"token"`) {
			t.Errorf("%s %s shows the secret again: %s", later.method, later.target, answer.body)
		}
	}
}

func TestATokensScopesChangeForEachCallerAsAtItsOldAddress(t *testing.T) {
	t.Parallel()
	w := newTokenCallerWorld(t)
	person := []string{model.ScopePerson}
	both := []string{model.ScopePerson, model.ScopeApprove}
	change := func(login string, held []string, body map[string]any, projects ...string) func(*testing.T) (string, any) {
		return func(t *testing.T) (string, any) {
			t.Helper()
			return "/" + w.mint(t, login, "a token to change", held, projects...).ID, body
		}
	}
	missing := func(id string) func(*testing.T) (string, any) {
		return func(*testing.T) (string, any) { return "/" + id, map[string]any{"scopes": person} }
	}
	w.holdOldAddress(t, http.MethodPatch, []tokenCase{
		{"a token it sees", 200, 200, change("alice", both, map[string]any{"scopes": person})},
		{"a token that lists a project some do not see", 200, 200, change("alice", both, map[string]any{"scopes": person}, callerOtherProject)},
		{"another person's token", 404, 404, change(callerOutsider, both, map[string]any{"scopes": person})},
		{"a token that does not exist", 404, 404, missing(uuid.NewString())},
		{"an id that is none", 404, 404, missing("none")},
		{"a scope that some do not hold", 200, 200, change("alice", both, map[string]any{"scopes": []string{model.ScopeP0}})},
		{"a change to read only", 400, 400, change("alice", both, map[string]any{"scopes": []string{model.ScopeRead}})},
		{"a read-only token", 400, 400, change("alice", []string{model.ScopeRead}, map[string]any{"scopes": person})},
		{"a body without the scopes", 400, 400, change("alice", both, map[string]any{})},
		{"a field that no change takes", 200, 200, change("alice", both, map[string]any{"scopes": person, "name": "renamed"})},
	}, "id", "prefix", "created_at", "expires_at")

	token := w.mint(t, "alice", "narrowed", both)
	narrowed := apitest.DispatchRequest(t, w.handler, http.MethodPatch, finalTokensAddress+"/"+token.ID, map[string]any{"scopes": person}, "alice")
	apitest.RequireTaken(t, "narrow a token at the final address", narrowed, http.StatusOK)
	apitest.WantAccess(t, "the narrowed token makes another", apitest.AgentRequest(t, w.handler, http.MethodPost, finalTokensAddress, map[string]any{"name": "more"}, token.Token),
		http.StatusForbidden, apicode.OAuthScopeRequired)
}

func TestAPersonsRequestKeyTellsATokenNothingOfTheOthers(t *testing.T) {
	t.Parallel()
	w := newTokenCallerWorld(t)
	both := []string{model.ScopePerson, model.ScopeApprove}
	change := map[string]any{"scopes": []string{model.ScopePerson}}
	hidden := w.mint(t, "alice", "lists another project", both, callerOtherProject)
	narrow := w.mint(t, "alice", "lists one project", both, tokenCallerProject)
	key := uuid.NewString()
	apitest.RequireTaken(t, "the person changes the token under the key", apitest.KeyedRequest(t, w.handler, http.MethodPatch,
		finalTokensAddress+"/"+hidden.ID, change, "alice", key), http.StatusOK)

	repeat := func(id, key string) *httptest.ResponseRecorder {
		request := apitest.NewAgentRequest(t, http.MethodPatch, finalTokensAddress+"/"+id, change, narrow.Token)
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		response := httptest.NewRecorder()
		w.handler.ServeHTTP(response, request)
		return response
	}
	var answers []string
	for _, row := range []struct{ name, id string }{
		{"an id that is no token", uuid.NewString()},
		{"a token out of its reach", hidden.ID},
	} {
		answer := repeat(row.id, key)
		if answer.Code != http.StatusNotFound || answer.Header().Get(contracts.IdempotencyKeyHeader) != "" {
			t.Errorf("%s, under the person's key: %d %s, naming the key %q, want 404 and no key", row.name, answer.Code, answer.Body, answer.Header().Get(contracts.IdempotencyKeyHeader))
		}
		answers = append(answers, http.StatusText(answer.Code)+" "+strings.ReplaceAll(answer.Body.String(), row.id, "{id}"))
	}
	if answers[0] != answers[1] {
		t.Errorf("the person's key tells an id that is no token from a token out of reach:\n\t%s\n\t%s", answers[0], answers[1])
	}
	apitest.RequireTaken(t, "the token changes one in its reach under a key of its own", repeat(narrow.ID, uuid.NewString()), http.StatusOK)
}
