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
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	oldTokensAddress   = "/api/v2/me/agent-tokens"
	finalTokensAddress = "/api/v2/tokens"
	tokenCallerProject = "TOKENS"
)

type tokenCallerWorld struct {
	*callerfixture.CallerWorld
	target  callerfixture.CallerTarget
	callers []callerfixture.CapturedCaller
}

func newTokenCallerWorld(t *testing.T) tokenCallerWorld {
	t.Helper()
	world := callerfixture.NewCallerWrites(t, callerfixture.CallerServer{}, apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t), callerfixture.CallerQuiet)
	apitest.RequireTaken(t, "create the project of the callers", apitest.DispatchRequest(t, world.Handler, http.MethodPost, "/api/v2/projects",
		map[string]string{"key": tokenCallerProject, "name": "The project of the callers"}, "alice"), http.StatusCreated)
	world.Privatize(t)
	w := tokenCallerWorld{CallerWorld: world, target: callerfixture.CallerTarget{Project: tokenCallerProject, Projects: []string{tokenCallerProject}, Person: true}}
	w.callers = slices.DeleteFunc(slices.Clone(callerfixture.CapturedCallers()), func(kind callerfixture.CapturedCaller) bool { return kind.Only != nil })
	for id, token := range map[string]string{
		"personal-held-to-a-project": w.mint(t, "alice", "held to a project", []string{model.ScopePerson, model.ScopeApprove}, tokenCallerProject).Token,
		"personal-read-only":         w.mint(t, "alice", "reads", []string{model.ScopePerson, model.ScopeRead}).Token,
	} {
		w.callers = append(w.callers, callerfixture.CapturedCaller{Id: id, Present: callerfixture.CallerPresentsBearer(
			func(*testing.T, *callerfixture.CallerWorld, callerfixture.CallerTarget) string { return token })})
	}
	return w
}

func (w tokenCallerWorld) caller(id string) callerfixture.CapturedCaller {
	return w.callers[slices.IndexFunc(w.callers, func(kind callerfixture.CapturedCaller) bool { return kind.Id == id })]
}

func (w tokenCallerWorld) mint(t *testing.T, login, name string, scopes []string, projects ...string) apitest.AgentTokenResponse {
	t.Helper()
	minted := apitest.DispatchRequest(t, w.Handler, http.MethodPost, oldTokensAddress,
		map[string]any{"name": name, "scopes": scopes, "projects": projects}, login)
	apitest.RequireTaken(t, "mint "+name, minted, http.StatusCreated)
	return apitest.DecodeBody[apitest.AgentTokenResponse](t, minted)
}

type tokenAnswer struct {
	status             int
	reply, fields      string
	code, body         string
	namesKey, replayed bool
}

func (answer tokenAnswer) String() string { return answer.reply + "\n\t\t" + answer.fields }

func (w tokenCallerWorld) ask(t *testing.T, kind callerfixture.CapturedCaller, send callerfixture.CallerSend, varies ...string) tokenAnswer {
	t.Helper()
	request := kind.Present(t, w.CallerWorld, send, w.target)
	response := httptest.NewRecorder()
	w.Handler.ServeHTTP(response, request)
	reply := callerfixture.CallerReplyOf(t, send.Method+" "+send.Target, response.Code, response.Result().Header,
		bytes.NewReader(response.Body.Bytes()), request.Header.Get(contracts.IdempotencyKeyHeader))
	answer := tokenAnswer{status: response.Code, code: reply.Code, namesKey: reply.NamesKey, body: response.Body.String()}
	reply.NamesKey = reply.NamesKey && response.Code != http.StatusNotFound
	answer.reply = callerReplyWithCaller(reply)
	answer.replayed = response.Header().Get(contracts.IdempotencyReplayedHeader) != ""
	if answer.replayed && response.Code != http.StatusNotFound {
		answer.reply += ", replayed"
	}
	if response.Code < http.StatusBadRequest {
		answer.fields = tokenFields(t, response.Body.Bytes(), varies)
	} else {
		answer.fields = apitest.DecodeBody[struct{ Error string }](t, response).Error
		for _, address := range []string{oldTokensAddress, finalTokensAddress} {
			answer.fields = strings.ReplaceAll(answer.fields, address, "{address}")
		}
		if key := send.Header.Get(contracts.IdempotencyKeyHeader); key != "" {
			answer.fields = strings.ReplaceAll(answer.fields, key, "{key}")
		}
		if _, id, named := strings.Cut(send.Target, "tokens/"); named {
			answer.fields = strings.ReplaceAll(answer.fields, id, "{id}")
		}
	}
	return answer
}

func tokenFields(t *testing.T, body []byte, varies []string) string {
	t.Helper()
	var members map[string]any
	if err := json.Unmarshal(body, &members); err != nil {
		t.Fatalf("decode the answer %s: %v", body, err)
	}
	parts := []map[string]any{members}
	if items, listed := members["items"].([]any); listed {
		for _, item := range items {
			parts = append(parts, item.(map[string]any))
		}
		for _, name := range []string{"limit", "offset", "next"} {
			delete(members, name)
		}
	}
	for _, part := range parts {
		for _, name := range varies {
			if part[name] != nil {
				part[name] = "varies"
			}
		}
	}
	encoded, err := json.Marshal(members)
	if err != nil {
		t.Fatalf("encode the steady part of %s: %v", body, err)
	}
	return string(encoded)
}

type tokenCase struct {
	name        string
	want, again int
	send        func(t *testing.T) (suffix string, body any)
	misfit      string
	undeclared  string
	words       [2]string
}

func (w tokenCallerWorld) hold(t *testing.T, method string, cases []tokenCase, varies ...string) {
	t.Helper()
	statuses := map[int]int{}
	for _, c := range cases {
		for _, kind := range w.callers {
			var answers [2][2]tokenAnswer
			for at, address := range []string{oldTokensAddress, finalTokensAddress} {
				suffix, body := c.send(t)
				varies, want, again := varies, c.want, c.again
				if sent, ok := body.(map[string]any); ok && sent["expires_at"] != nil {
					varies = slices.DeleteFunc(slices.Clone(varies), func(name string) bool { return name == "expires_at" })
				}
				if c.undeclared != "" && address == finalTokensAddress {
					want, again = http.StatusBadRequest, http.StatusBadRequest
				}
				send := callerfixture.CallerSend{Method: method, Target: address + suffix, Body: body}
				if method != http.MethodGet {
					send.Header = http.Header{contracts.IdempotencyKeyHeader: {uuid.NewString()}}
				}
				answers[at] = [2]tokenAnswer{w.ask(t, kind, send, varies...), w.ask(t, kind, send, varies...)}
				if kind.Id == "cookie" && (answers[at][0].status != want || answers[at][1].status != again) {
					t.Errorf("%s: %s %s for its owner at a browser: %s\n\tand once more: %s\n\twant %d and then %d",
						c.name, method, send.Target, answers[at][0], answers[at][1], want, again)
				}
			}
			statuses[answers[1][0].status]++
			undeclared := c.undeclared != "" && (answers[0][0].status < http.StatusBadRequest || answers[0][0].code == apicode.ProjectsRequired.Name())
			for round, when := range []string{"", ", sent once more"} {
				was, is := answers[0][round], answers[1][round]
				was.fields = strings.Replace(was.fields, c.words[0], c.words[1], 1)
				if undeclared || c.misfit != "" && was.status == http.StatusBadRequest && was.code != apicode.ProjectsRequired.Name() {
					named := c.misfit + c.undeclared
					if is.status != http.StatusBadRequest || is.code != apicode.InvalidInput.Name() || !strings.Contains(is.fields, named) {
						t.Errorf("%s, as %s%s: the final address answered %s, want 400 %s that names %s", c.name, kind.Id, when, is, apicode.InvalidInput.Name(), named)
					}
				} else if was.String() != is.String() {
					t.Errorf("%s, as %s%s:\n\tthe old address answered %s\n\tthe final one answered %s", c.name, kind.Id, when, was, is)
				}
				if is.status == http.StatusNotFound && (is.namesKey || is.replayed) {
					t.Errorf("%s, as %s%s: the 404 names the request key (%t) or is replayed from it (%t), so it came after the key was read", c.name, kind.Id, when, is.namesKey, is.replayed)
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

type tokenListPage struct {
	Items []apitest.AgentTokenResponse `json:"items"`
	Total int                          `json:"total"`
	Next  *string                      `json:"next"`
}

func TestTheTokenListAnswersEachCallerAsItsOldAddressDoes(t *testing.T) {
	t.Parallel()
	w := newTokenCallerWorld(t)
	unlisted := w.mint(t, "alice", "lists none", []string{model.ScopePerson})
	hidden := w.mint(t, "alice", "lists another project", []string{model.ScopePerson}, callerfixture.CallerOtherProject)
	w.mint(t, "alice", "reads", []string{model.ScopeRead})
	revoked := w.mint(t, "alice", "was revoked", []string{model.ScopePerson})
	apitest.RequireTaken(t, "revoke a token", apitest.DispatchRequest(t, w.Handler, http.MethodDelete, finalTokensAddress+"/"+revoked.ID, nil, "alice"), http.StatusNoContent)
	others := w.mint(t, callerfixture.CallerOutsider, "another person's", []string{model.ScopePerson})
	query := func(suffix string) func(*testing.T) (string, any) {
		return func(*testing.T) (string, any) { return suffix, nil }
	}
	w.hold(t, http.MethodGet, []tokenCase{
		{name: "every token", want: 200, again: 200, send: query("")},
		{name: "the newest token alone", want: 200, again: 200, send: query("?limit=1")},
		{name: "a page past the most", want: 400, again: 400, send: query("?limit=201"), misfit: "limit"},
		{name: "the tokens of a person it names", want: 400, again: 400, send: query("?owner=" + callerfixture.CallerOutsider),
			words: [2]string{"it declares limit, offset, session", "it declares limit, page_token, session"}},
	}, "last_used_at")

	lists := func(whose string, answer *httptest.ResponseRecorder) []string {
		t.Helper()
		apitest.RequireTaken(t, "read the final list of "+whose, answer, http.StatusOK)
		var page struct {
			Items []struct {
				ID    string  `json:"id"`
				Token *string `json:"token"`
			} `json:"items"`
		}
		if err := json.Unmarshal(answer.Body.Bytes(), &page); err != nil {
			t.Fatalf("decode the final list %s: %v", answer.Body, err)
		}
		var ids []string
		for _, item := range page.Items {
			if item.Token != nil {
				t.Errorf("the final list of %s shows the secret of %s", whose, item.ID)
			}
			ids = append(ids, item.ID)
		}
		return ids
	}
	whole := finalTokensAddress + "?limit=200"
	browser := func(login string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, w.Handler, http.MethodGet, whole, nil, login)
	}
	if got := lists("an administrator", browser("alice")); !slices.Contains(got, hidden.ID) || !slices.Contains(got, revoked.ID) || slices.Contains(got, others.ID) {
		t.Errorf("an administrator's final list holds %v, want their own %s and %s and not another person's %s", got, hidden.ID, revoked.ID, others.ID)
	}
	if got := lists("another person", browser(callerfixture.CallerOutsider)); !slices.Equal(got, []string{others.ID}) {
		t.Errorf("another person's final list holds %v, want %s alone", got, others.ID)
	}
	if got := lists("a token", apitest.AgentRequest(t, w.Handler, http.MethodGet, whole, nil, unlisted.Token)); slices.Contains(got, hidden.ID) || !slices.Contains(got, revoked.ID) {
		t.Errorf("the final list of a token that sees no private project holds %v, want %s among them and not %s", got, revoked.ID, hidden.ID)
	}
}

func TestTheTokenListIsReadByThePlaceOfItsLastToken(t *testing.T) {
	t.Parallel()
	w := newTokenCallerWorld(t)
	get := func(target string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, w.Handler, http.MethodGet, target, nil, callerfixture.CallerOutsider)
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
		want = append([]string{w.mint(t, callerfixture.CallerOutsider, "a listed token", []string{scope}).ID}, want...)
	}
	for _, table := range []string{"agent_tokens", "agent_read_tokens"} {
		if _, err := w.Database.Pool.Exec(t.Context(), `update `+table+` set created_at = (select created_at from agent_tokens where id = $1) where id = any($2::uuid[])`, want[0], want[:3]); err != nil {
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
	w.mint(t, callerfixture.CallerOutsider, "made between two pages", []string{model.ScopePerson})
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
		{"an empty page_token", finalTokensAddress + "?page_token=", apicode.InvalidInput},
		{"a page_token of another query", *first.Next + "&session=another", apicode.PageTokenFilters},
	} {
		apitest.WantAccess(t, refused.name, get(refused.target), http.StatusBadRequest, refused.code)
	}
	w.mint(t, "alice", "newer than the page_token", []string{model.ScopePerson})
	readAs := func(target string) tokenListPage {
		t.Helper()
		answer := apitest.DispatchRequest(t, w.Handler, http.MethodGet, target, nil, "alice")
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
	person, now := []string{model.ScopePerson}, time.Now().UTC().Truncate(time.Second)
	w.hold(t, http.MethodPost, []tokenCase{
		{name: "a token of the default scopes", want: 201, again: 409, send: body(map[string]any{"name": "default"})},
		{name: "a token that lists a project", want: 201, again: 409, send: body(map[string]any{"name": "listing", "scopes": person, "projects": []string{callerfixture.CallerOtherProject}})},
		{name: "a token that lists one project seventeen times", want: 201, again: 409, send: body(map[string]any{"name": "repeating", "scopes": person, "projects": slices.Repeat([]string{callerfixture.CallerOtherProject}, 17)})},
		{name: "a token that lists seventeen projects", want: 400, again: 400, send: body(map[string]any{"name": "wide", "scopes": person, "projects": strings.Split("ABCDEFGHIJKLMNOPQ", "")})},
		{name: "a token of no scope", want: 201, again: 409, send: body(map[string]any{"name": "none", "scopes": []string{}})},
		{name: "a token whose other members are null", want: 201, again: 409, send: body(map[string]any{"name": "nulls", "scopes": nil, "projects": nil, "expires_at": nil})},
		{name: "a read-only token", want: 201, again: 409, send: body(map[string]any{"name": "reader", "scopes": []string{model.ScopeRead}})},
		{name: "a read-only token that lists a project", want: 400, again: 400, send: body(map[string]any{"name": "reader", "scopes": []string{model.ScopeRead}, "projects": []string{callerfixture.CallerOtherProject}})},
		{name: "a token that reads and approves", want: 400, again: 400, send: body(map[string]any{"name": "both", "scopes": []string{model.ScopeRead, model.ScopePerson, model.ScopeApprove}}), misfit: "scopes"},
		{name: "a token that approves as no person", want: 400, again: 400, send: body(map[string]any{"name": "nobody", "scopes": []string{model.ScopeApprove}}), misfit: "scopes"},
		{name: "a token that sets p0", want: 201, again: 409, send: body(map[string]any{"name": "first", "scopes": []string{model.ScopeP0}})},
		{name: "a token that lists no project there is", want: 400, again: 400, send: body(map[string]any{"name": "nowhere", "scopes": person, "projects": []string{"NOWHERE"}})},
		{name: "a token with no name", want: 400, again: 400, send: body(map[string]any{"name": " "}), misfit: "name"},
		{name: "a token of an unknown scope", want: 400, again: 400, send: body(map[string]any{"name": "unknown", "scopes": []string{"everything"}}), misfit: "scopes"},
		{name: "a token that ended before it began", want: 400, again: 400, send: body(map[string]any{"name": "ended", "expires_at": "2020-01-01T00:00:00Z"}), misfit: "expires_at"},
		{name: "a token that works for a year", want: 201, again: 409, send: body(map[string]any{"name": "year", "expires_at": now.Add(365 * 24 * time.Hour)})},
		{name: "a token that works for 367 days", want: 400, again: 400, send: body(map[string]any{"name": "late", "expires_at": now.Add(367 * 24 * time.Hour)}), misfit: "expires_at"},
		{name: "a token for a person it names", want: 201, again: 409, send: body(map[string]any{"name": "given", "owner": callerfixture.CallerOutsider}), undeclared: "owner"},
		{name: "a body past the limit", want: 413, again: 413, send: body(map[string]any{"name": strings.Repeat("n", 2<<20)})},
		{name: "a body without a name", want: 400, again: 400, send: body(map[string]any{"scopes": person}), misfit: "name"},
		{name: "an empty name", want: 400, again: 400, send: body(map[string]any{"name": ""}), misfit: "name"},
		{name: "a name that is a number", want: 400, again: 400, send: body(map[string]any{"name": 7}), misfit: "name"},
		{name: "scopes that are no list", want: 400, again: 400, send: body(map[string]any{"name": "one", "scopes": model.ScopePerson}), misfit: "scopes"},
		{name: "a project that is a number", want: 400, again: 400, send: body(map[string]any{"name": "seven", "projects": []int{7}}), misfit: "projects"},
		{name: "an expiry that is no time", want: 400, again: 400, send: body(map[string]any{"name": "soon", "expires_at": "soon"}), misfit: "expires_at"},
	}, "id", "prefix", "created_at", "expires_at", "token")

	key := http.Header{contracts.IdempotencyKeyHeader: {uuid.NewString()}}
	made := callerfixture.CallerSend{Method: http.MethodPost, Target: finalTokensAddress, Body: map[string]any{"name": "shown once"}, Header: key}
	browser := w.caller("cookie")
	first := w.ask(t, browser, made)
	var token apitest.AgentTokenResponse
	if err := json.Unmarshal([]byte(first.body), &token); err != nil || !strings.HasPrefix(token.Token, "dsp_") {
		t.Fatalf("the final mint answered %s (%v), want its secret", first.body, err)
	}
	if as := apitest.AgentRequest(t, w.Handler, http.MethodGet, "/api/v2/me", nil, token.Token); as.Code != http.StatusOK {
		t.Errorf("the token that the final address made reads who it is: %d %s", as.Code, as.Body)
	}
	for _, later := range []callerfixture.CallerSend{
		made,
		{Method: http.MethodGet, Target: oldTokensAddress + "?limit=200"},
		{Method: http.MethodPatch, Target: finalTokensAddress + "/" + token.ID, Body: map[string]any{"scopes": person}},
	} {
		if answer := w.ask(t, browser, later); strings.Contains(answer.body, token.Token) || strings.Contains(answer.body, `"token"`) {
			t.Errorf("%s %s shows the secret again: %s", later.Method, later.Target, answer.body)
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
	w.hold(t, http.MethodPatch, []tokenCase{
		{name: "a token it sees", want: 200, again: 200, send: change("alice", both, map[string]any{"scopes": person})},
		{name: "a token that lists a project some do not see", want: 200, again: 200, send: change("alice", both, map[string]any{"scopes": person}, callerfixture.CallerOtherProject)},
		{name: "a token that gains a scope", want: 200, again: 200, send: change("alice", person, map[string]any{"scopes": both})},
		{name: "another person's token", want: 404, again: 404, send: change(callerfixture.CallerOutsider, both, map[string]any{"scopes": person})},
		{name: "a token that does not exist", want: 404, again: 404, send: missing(uuid.NewString())},
		{name: "an id that is none", want: 404, again: 404, send: missing("none")},
		{name: "a scope that some do not hold", want: 200, again: 200, send: change("alice", both, map[string]any{"scopes": []string{model.ScopeP0}})},
		{name: "a change to read only", want: 400, again: 400, send: change("alice", both, map[string]any{"scopes": []string{model.ScopeRead}}), misfit: "scopes"},
		{name: "a read-only token", want: 400, again: 400, send: change("alice", []string{model.ScopeRead}, map[string]any{"scopes": person}), misfit: "scopes"},
		{name: "a body without the scopes", want: 400, again: 400, send: change("alice", both, map[string]any{}), misfit: "scopes"},
		{name: "a field that no change takes", want: 200, again: 200, send: change("alice", both, map[string]any{"scopes": person, "name": "renamed"}), undeclared: "name"},
		{name: "scopes that are null", want: 400, again: 400, send: change("alice", both, map[string]any{"scopes": nil}), misfit: "scopes"},
		{name: "a scope that nobody knows", want: 400, again: 400, send: change("alice", both, map[string]any{"scopes": []string{"everything"}}), misfit: "scopes"},
	}, "id", "prefix", "created_at", "expires_at")

	token := w.mint(t, "alice", "narrowed", both)
	narrowed := apitest.DispatchRequest(t, w.Handler, http.MethodPatch, finalTokensAddress+"/"+token.ID, map[string]any{"scopes": person}, "alice")
	apitest.RequireTaken(t, "narrow a token at the final address", narrowed, http.StatusOK)
	apitest.WantAccess(t, "the narrowed token makes another", apitest.AgentRequest(t, w.Handler, http.MethodPost, finalTokensAddress, map[string]any{"name": "more"}, token.Token),
		http.StatusForbidden, apicode.OAuthScopeRequired)
}

func TestAPersonsRequestKeyTellsATokenNothingOfTheOthers(t *testing.T) {
	t.Parallel()
	w := newTokenCallerWorld(t)
	both := []string{model.ScopePerson, model.ScopeApprove}
	change := map[string]any{"scopes": []string{model.ScopePerson}}
	hidden := w.mint(t, "alice", "lists another project", both, callerfixture.CallerOtherProject)
	narrow := w.mint(t, "alice", "lists one project", both, tokenCallerProject)
	key := uuid.NewString()
	apitest.RequireTaken(t, "the person changes the token under the key", apitest.KeyedRequest(t, w.Handler, http.MethodPatch,
		finalTokensAddress+"/"+hidden.ID, change, "alice", key), http.StatusOK)

	repeat := func(id, key string) *httptest.ResponseRecorder {
		request := apitest.NewAgentRequest(t, http.MethodPatch, finalTokensAddress+"/"+id, change, narrow.Token)
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		response := httptest.NewRecorder()
		w.Handler.ServeHTTP(response, request)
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
