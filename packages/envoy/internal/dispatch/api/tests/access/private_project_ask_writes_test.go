//go:build testhooks

package access_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

func askWrites() []apitest.AskWrite {
	snooze := fmt.Sprintf(`{"snoozed_until":%q}`, time.Now().Add(48*time.Hour).UTC().Format(time.RFC3339))
	readThrough := `{"read_through":"{soon}"}`
	follower := "/followers/" + apitest.AskFollowerSession
	reword := `{"question":"Reworded by a person who does not read its project?"}`
	marks := func(item string) string { return `{"items":[` + item + `]}` }
	snoozeItem := fmt.Sprintf(`{"kind":"ask","id":"{ask}","snoozed_until":%q}`, time.Now().Add(48*time.Hour).UTC().Format(time.RFC3339))
	threadItem := `{"kind":"thread","id":"{ask}","read_through":"{soon}"}`
	reply := `{"body":"A reply in the thread.","ask_id":"{ask}"}`
	comment := `{"body":"A comment on the ask's issue."}`
	return []apitest.AskWrite{
		{Route: "GET /api/v1/asks/{id}", Path: "/api/v1/asks/{id}", Answered: true},
		{Route: "GET /api/v1/asks/{id}/followers", Path: "/api/v1/asks/{id}/followers", Followed: true},
		{Route: "GET /api/v2/asks/{id}", Path: "/api/v2/asks/{id}?include=thread", Answered: true},
		{Route: "GET /api/v2/me/marks/{kind}/{id}", Path: "/api/v2/me/marks/ask/{id}", Snoozed: true},
		{Route: "GET /api/v2/me/marks/{kind}/{id}", Path: "/api/v2/me/marks/thread/{id}", Replied: true},
		{Route: "PATCH /api/v1/asks/{id}", Path: "/api/v1/asks/{id}", Body: reword},
		{Route: "PUT /api/v1/asks/{id}/agreement", Path: "/api/v1/asks/{id}/agreement", Body: `{"answer_event_id":{event},"agreed":true}`, Answered: true},
		{Route: "POST /api/v1/asks/{id}/answer", Path: "/api/v1/asks/{id}/answer", Body: `{"text":"Ship it.","expected_edited_at":null}`},
		{Route: "PUT /api/v1/asks/{id}/asked-of", Path: "/api/v1/asks/{id}/asked-of", Body: `{"asked_of":"carol@example.com"}`},
		{Route: "POST /api/v1/asks/{id}/decline", Path: "/api/v1/asks/{id}/decline", Body: `{"note":"Not mine to answer."}`},
		{Route: "PUT /api/v1/asks/{id}/followers/{session_id}", Path: "/api/v1/asks/{id}" + follower, Body: `{}`},
		{Route: "DELETE /api/v1/asks/{id}/followers/{session_id}", Path: "/api/v1/asks/{id}" + follower, Body: `{}`, Followed: true},
		{Route: "POST /api/v1/asks/{id}/resolve", Path: "/api/v1/asks/{id}/resolve", Body: `{"kind":"resolved","reason":"Answered elsewhere."}`},
		{Route: "POST /api/v1/asks/{id}/rewrites", Path: "/api/v1/asks/{id}/rewrites", Body: ``},
		{Route: "POST /api/v1/asks/{id}/instructed-rewrites", Path: "/api/v1/asks/{id}/instructed-rewrites", Body: `{"instructions":"Say it in one line."}`},
		{Route: "GET /api/v1/asks/{id}/rewrites/stream", Path: "/api/v1/asks/{id}/rewrites/stream"},
		{Route: "PUT /api/v1/me/asks/{id}/snooze", Path: "/api/v1/me/asks/{id}/snooze", Body: snooze},
		{Route: "DELETE /api/v1/me/asks/{id}/snooze", Path: "/api/v1/me/asks/{id}/snooze", Body: ``, Snoozed: true},
		{Route: "PUT /api/v1/me/threads/{id}/read", Path: "/api/v1/me/threads/{id}/read", Body: readThrough, Replied: true},
		{Route: "POST /api/v1/me/inbox/dismiss", Path: "/api/v1/me/inbox/dismiss", Body: `{"threads":["reply:{ask}"],"seen_replies":{"reply:{ask}":{"version":0}}}`, Replied: true},
		{Route: "PATCH /api/v2/asks/{id}", Path: "/api/v2/asks/{id}", Body: reword},
		{Route: "PUT /api/v2/asks/{id}/followers/{session_id}", Path: "/api/v2/asks/{id}" + follower, Body: `{}`},
		{Route: "DELETE /api/v2/asks/{id}/followers/{session_id}", Path: "/api/v2/asks/{id}" + follower, Body: `{}`, Followed: true},
		{Route: "POST /api/v2/asks/{id}/rewrites", Path: "/api/v2/asks/{id}/rewrites", Body: ``},
		{Route: "POST /api/v2/asks/{id}/instructed-rewrites", Path: "/api/v2/asks/{id}/instructed-rewrites", Body: `{"instructions":"Say it in one line."}`},
		{Route: "GET /api/v2/asks/{id}/rewrites/stream", Path: "/api/v2/asks/{id}/rewrites/stream"},
		{Route: "PUT /api/v2/asks/{id}/state", Path: "/api/v2/asks/{id}/state", Body: `{"state":"resolved","reason":"Answered elsewhere."}`},
		{Route: "PATCH /api/v2/me/marks/{kind}/{id}", Path: "/api/v2/me/marks/ask/{id}", Body: snooze},
		{Route: "PATCH /api/v2/me/marks/{kind}/{id}", Path: "/api/v2/me/marks/thread/{id}", Body: readThrough, Replied: true},
		{Route: "PATCH /api/v2/me/marks", Path: "/api/v2/me/marks", Body: marks(snoozeItem)},
		{Route: "PATCH /api/v2/me/marks", Path: "/api/v2/me/marks", Body: marks(`{"kind":"ask","id":"{ask}","snoozed_until":null}`), Snoozed: true},
		{Route: "PATCH /api/v2/me/marks", Path: "/api/v2/me/marks", Body: marks(threadItem)},
		{Route: "PATCH /api/v2/me/marks", Path: "/api/v2/me/marks", Body: marks(threadItem), Replied: true},
		{Route: "POST /api/v1/issues/{key}/comments", Path: "/api/v1/issues/{key}/comments", Body: reply},
		{Route: "POST /api/v1/issues/{key}/comments", Path: "/api/v1/issues/{key}/comments", Body: comment},
		{Route: "POST /api/v2/issues/{key}/comments", Path: "/api/v2/issues/{key}/comments", Body: reply},
		{Route: "POST /api/v2/issues/{key}/comments", Path: "/api/v2/issues/{key}/comments", Body: comment},
		{Route: "POST /api/v2/issues/{key}/notice-comments", Path: "/api/v2/issues/{key}/notice-comments",
			Body: `{"body":"A notice on the ask's issue.\n\n<!-- legion-outbox:7 -->","actor":{"kind":"session","id":"legion-daemon:PRIV"}}`},
		{Route: "POST /api/v1/definitions", Path: "/api/v1/definitions", Body: `{"ask_id":"{ask}","words":["node"]}`},
		{Route: "POST /api/v2/definitions", Path: "/api/v2/definitions", Body: `{"ask_id":"{ask}","words":["node"]}`},
		{Route: "GET /api/v1/asks/{id}/followers", Path: "/api/v1/asks/{id}/followers", OnFile: true},
		{Route: "GET /api/v1/asks/{id}/followers", Path: "/api/v1/asks/{id}/followers", Short: true},
		{Route: "GET /api/v1/asks/{id}/followers", Path: "/api/v1/asks/{id}/followers", OnFile: true, Short: true},
		{Route: "GET /api/v1/asks/{id}/followers", Path: "/api/v1/asks/{id}/followers", OnFile: true, Short: true, Twin: true},
	}
}

func newPrivateAskRig(t *testing.T) *testserver.PrivateProjectRig {
	t.Helper()
	stand := modeltest.New(t,
		modeltest.Rule{Contains: "<reader_instructions>", Reply: modeltest.Reply{Text: apitest.KeptAgainst(t)}},
		modeltest.Rule{Contains: apitest.RewriteMarker, Reply: modeltest.Reply{Text: apitest.KeptRewrite(t)}},
		modeltest.Rule{Contains: apitest.DefineMarker, Reply: modeltest.Reply{Text: `{"definitions":[{"words":"node","meaning":"The machine the reviewer runs on.","links":[]}]}`}},
	)
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
		Register:      apptest.RegisterModules,
		RewriteDefine: api.NewRewriteDefine(core.RewriteDefineConfig{Model: apitest.StandInModel(stand.URL), Rules: reviewer.DefaultRules}),
	})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.ListedPerson, "full", apitest.PrivateTestProject)
	return rig
}

func answerRefusesWith(t *testing.T, answer *httptest.ResponseRecorder, code apicode.Code) bool {
	t.Helper()
	if answer.Code < 400 {
		return false
	}
	got, _ := testserver.RefusalOf(t, answer)
	return apitest.AnswersCode(got, code)
}

func refusedForScope(t *testing.T, route core.ApiRouteForTest, answer *httptest.ResponseRecorder) bool {
	t.Helper()
	return len(api.CallerRuleScopesForTest(route.Caller)) > 0 && answer.Code == http.StatusForbidden && answerRefusesWith(t, answer, apicode.OAuthScopeRequired)
}

func TestARequestForAPrivateProjectsAskAnswersAsAMissingOne(t *testing.T) {
	t.Parallel()
	rig := newPrivateAskRig(t)
	requireAPrivateProjectsAskAnswersAsAMissingOne(t, rig, rig.AskCallers(t)[:1])
}

func TestATokensRequestForAPrivateProjectsAskAnswersAsAMissingOne(t *testing.T) {
	t.Parallel()
	rig := newPrivateAskRig(t)
	requireAPrivateProjectsAskAnswersAsAMissingOne(t, rig, rig.AskCallers(t)[1:])
}

func requireAPrivateProjectsAskAnswersAsAMissingOne(t *testing.T, rig *testserver.PrivateProjectRig, callers []apitest.AskCaller) {
	t.Helper()
	writes := askWrites()
	routes := map[string]core.ApiRouteForTest{}
	for _, route := range apptest.Table(false) {
		name := route.Method + " " + route.Pattern
		routes[name] = route
	}
	type sent struct {
		write                     apitest.AskWrite
		caller                    apitest.AskCaller
		issue, hidden, control    string
		hiddenEvent, controlEvent int64
		controlBy                 func(*http.Request)
	}
	var cases []sent
	for _, caller := range callers {
		for _, write := range writes {
			if write.OnFile {
				ask := ""
				if write.Twin {
					ask = rig.FileTwins(t)
				} else {
					ask = rig.FileAsk(t, "")
				}
				cases = append(cases, sent{write: write, caller: caller, hidden: ask, control: ask, controlBy: rig.Presenting(t, rig.FileSessionToken())})
				continue
			}
			issue := rig.Issue(t, apitest.PrivateTestProject, "The asks of "+write.Path, nil)
			hidden, control := rig.OpenAsk(t, issue), rig.OpenAsk(t, issue)
			cases = append(cases, sent{write: write, caller: caller, issue: issue, hidden: hidden, control: control,
				hiddenEvent: rig.Prepare(t, write, issue, hidden, apitest.UnlistedPerson), controlEvent: rig.Prepare(t, write, issue, control, apitest.ListedPerson),
				controlBy: caller.Control})
		}
	}
	rig.MakePrivate(t)
	for index, c := range cases {
		name := c.write.Name() + ", " + c.caller.Name
		method, _, _ := strings.Cut(c.write.Route, " ")
		soon := time.Now().Add(30 * time.Second).UTC().Format(time.RFC3339)
		hiddenKey, missingKey := "", ""
		if method != http.MethodGet {
			hiddenKey, missingKey = fmt.Sprintf("ask-walk-%d-hidden", index), fmt.Sprintf("ask-walk-%d-missing", index)
		}
		hiddenID, missingID, controlID := c.hidden, apitest.MissingAsk, c.control
		if c.write.Short {
			hiddenID, missingID, controlID = c.hidden[:8], apitest.MissingAsk[:8], c.control[:8]
		}
		before := rig.AskWritten(t, c.issue, c.hidden)
		hidden := rig.SendWrite(c.write, c.issue, hiddenID, c.hiddenEvent, soon, c.caller.Hidden, hiddenKey)
		hiddenAgain := rig.SendWrite(c.write, c.issue, hiddenID, c.hiddenEvent, soon, c.caller.Hidden, hiddenKey)
		after := rig.AskWritten(t, c.issue, c.hidden)
		missing := rig.SendWrite(c.write, apitest.MissingIssue, missingID, c.hiddenEvent, soon, c.caller.Hidden, missingKey)
		missingAgain := rig.SendWrite(c.write, apitest.MissingIssue, missingID, c.hiddenEvent, soon, c.caller.Hidden, missingKey)
		read := []string{missingID, hiddenID, apitest.MissingIssue, c.issue}
		if hiddenKey != "" {
			read = append(read, missingKey, hiddenKey)
		}
		private := strings.NewReplacer(read...)
		written := "nothing"
		if after != before {
			written = fmt.Sprintf("%s -> %s", before, after)
		}
		t.Logf("ROW %s | (a) missing: %d %s | (b) private: %d %s | (b) writes: %s", name,
			missing.Code, strings.TrimSpace(missing.Body.String()), hidden.Code, strings.TrimSpace(hidden.Body.String()), written)
		if differences := apitest.AnswerDifferences(hidden, missing, private); len(differences) > 0 {
			t.Errorf("%s: the private project's ask %s", name, strings.Join(differences, "; "))
		}
		if differences := apitest.AnswerDifferences(hiddenAgain, missingAgain, private); hiddenKey != "" && len(differences) > 0 {
			t.Errorf("%s, sent again under its Idempotency-Key: the private project's ask %s", name, strings.Join(differences, "; "))
		}
		if after != before {
			t.Errorf("%s: the write to the private project's ask changed %s to %s, want nothing written", name, before, after)
		}
		taken := rig.SendWrite(c.write, c.issue, controlID, c.controlEvent, soon, c.controlBy, "")
		refused, listed := c.caller.Refuses[c.write.Route]
		switch {
		case taken.Code >= 200 && taken.Code <= 299:
		case c.write.Twin && answerRefusesWith(t, taken, apicode.IDAmbiguous):
			t.Logf("CONTROL %s: the conversation's own session, who sees both asks, is answered that the short id names two, %d %s", name, taken.Code, strings.TrimSpace(taken.Body.String()))
		case refusedForScope(t, routes[c.write.Route], taken) && refusedForScope(t, routes[c.write.Route], hidden):
			t.Logf("CONTROL %s: refused the scope its route needs, %d %s, as the unlisted person's request was", name, taken.Code, strings.TrimSpace(taken.Body.String()))
		case listed && answerRefusesWith(t, taken, refused):
			t.Logf("CONTROL %s: refused its credential, %d %s, as the route refuses it for any ask", name, taken.Code, strings.TrimSpace(taken.Body.String()))
		default:
			t.Errorf("%s, by the person the access list names: %d %s, want the write taken", name, taken.Code, strings.TrimSpace(taken.Body.String()))
		}
		rig.SettleRewrite(t, c.hidden)
		rig.SettleRewrite(t, c.control)
	}
}
