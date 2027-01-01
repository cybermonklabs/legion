//go:build testhooks

package access_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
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
		{Route: "POST /api/v1/asks/{id}/instructed-rewrites", Path: "/api/v1/asks/{id}/instructed-rewrites", Body: `{"instructions":"Say it in one line."}`},
		{Route: "GET /api/v1/asks/{id}/rewrites/stream", Path: "/api/v1/asks/{id}/rewrites/stream"},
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
		{Route: "PATCH /api/v2/me/marks/{kind}/{id}", Path: "/api/v2/me/marks/ask/{id}", Body: `{"snoozed_until":null}`, Snoozed: true},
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
		RewriteDefine: requestkit.NewRewriteDefine(core.RewriteDefineConfig{Model: apitest.StandInModel(stand.URL), Rules: reviewer.DefaultRules}),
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
	return len(requestkit.CallerRuleScopesForTest(route.Caller)) > 0 && answer.Code == http.StatusForbidden && answerRefusesWith(t, answer, apicode.OAuthScopeRequired)
}

func TestARequestForAPrivateProjectsAskAnswersAsAMissingOne(t *testing.T) {
	t.Parallel()
	probeStart := time.Now()
	rig := newPrivateAskRig(t)
	callers := rig.AskCallers(t)[:1]
	t.Logf("ask-phase rig_and_callers %d", time.Since(probeStart).Nanoseconds())
	requireAPrivateProjectsAskAnswersAsAMissingOne(t, rig, callers)
}

func TestATokensRequestForAPrivateProjectsAskAnswersAsAMissingOne(t *testing.T) {
	t.Parallel()
	probeStart := time.Now()
	rig := newPrivateAskRig(t)
	callers := rig.AskCallers(t)[1:]
	t.Logf("ask-phase rig_and_callers %d", time.Since(probeStart).Nanoseconds())
	requireAPrivateProjectsAskAnswersAsAMissingOne(t, rig, callers)
}

func requireAPrivateProjectsAskAnswersAsAMissingOne(t *testing.T, rig *testserver.PrivateProjectRig, callers []apitest.AskCaller) {
	t.Helper()
	writes := askWrites()
	fixtureStart := time.Now()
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
		var sharedAskIssue string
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
			issue := sharedAskIssue
			// Reply preparation and issue-addressed requests can inspect the issue's own thread.
			if write.Replied || strings.Contains(write.Path, "{key}") {
				issue = rig.Issue(t, apitest.PrivateTestProject, "The asks of "+write.Path, nil)
			} else if issue == "" {
				sharedAskIssue = rig.Issue(t, apitest.PrivateTestProject, "The private ask route controls", nil)
				issue = sharedAskIssue
			}
			hidden, control := rig.OpenAsk(t, issue), rig.OpenAsk(t, issue)
			cases = append(cases, sent{write: write, caller: caller, issue: issue, hidden: hidden, control: control,
				hiddenEvent: rig.Prepare(t, write, issue, hidden, apitest.UnlistedPerson), controlEvent: rig.Prepare(t, write, issue, control, apitest.ListedPerson),
				controlBy: caller.Control})
		}
	}
	rig.MakePrivate(t)
	t.Logf("ask-phase route_fixtures_and_make_private %d", time.Since(fixtureStart).Nanoseconds())
	var observations, refusalRequests, controlRequests, rewrites time.Duration
	walkStart := time.Now()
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
		phaseStart := time.Now()
		before := rig.AskWritten(t, c.issue, c.hidden)
		observations += time.Since(phaseStart)
		phaseStart = time.Now()
		hidden := rig.SendWrite(c.write, c.issue, hiddenID, c.hiddenEvent, soon, c.caller.Hidden, hiddenKey)
		hiddenAgain := rig.SendWrite(c.write, c.issue, hiddenID, c.hiddenEvent, soon, c.caller.Hidden, hiddenKey)
		refusalRequests += time.Since(phaseStart)
		phaseStart = time.Now()
		after := rig.AskWritten(t, c.issue, c.hidden)
		observations += time.Since(phaseStart)
		phaseStart = time.Now()
		missing := rig.SendWrite(c.write, apitest.MissingIssue, missingID, c.hiddenEvent, soon, c.caller.Hidden, missingKey)
		missingAgain := rig.SendWrite(c.write, apitest.MissingIssue, missingID, c.hiddenEvent, soon, c.caller.Hidden, missingKey)
		refusalRequests += time.Since(phaseStart)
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
		phaseStart = time.Now()
		taken := rig.SendWrite(c.write, c.issue, controlID, c.controlEvent, soon, c.controlBy, "")
		controlRequests += time.Since(phaseStart)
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
		phaseStart = time.Now()
		rig.SettleRewrite(t, c.hidden)
		rig.SettleRewrite(t, c.control)
		rewrites += time.Since(phaseStart)
	}
	t.Logf("ask-phase snapshots %d", observations.Nanoseconds())
	t.Logf("ask-phase refusal_requests %d", refusalRequests.Nanoseconds())
	t.Logf("ask-phase control_requests %d", controlRequests.Nanoseconds())
	t.Logf("ask-phase rewrite_settle %d", rewrites.Nanoseconds())
	t.Logf("ask-phase other_walk_work %d", (time.Since(walkStart) - observations - refusalRequests - controlRequests - rewrites).Nanoseconds())
}

func storeSideQuestion(t *testing.T, rig *testserver.PrivateProjectRig, source, sourceID, project, writer string) string {
	t.Helper()
	var id string
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		insert into definitions (id, person, `+source+`, project, words, writer, agent_question)
		values (gen_random_uuid(), $1, $2::uuid, $3, '{node}', $4, 'What is a node?')
		returning id::text`, apitest.ListedPerson, sourceID, project, writer).Scan(&id); err != nil {
		t.Fatalf("store a definition whose side question went to %s: %v", writer, err)
	}
	return id
}

func TestASessionAnswersTheSideQuestionsOfTheProjectsItsPersonSees(t *testing.T) {
	t.Parallel()
	rig := newPrivateAskRig(t)
	type words struct{ source, id, project string }
	var asked []words
	for _, project := range []string{apitest.BrokerTestProject, apitest.PrivateTestProject} {
		asked = append(asked,
			words{"ask_id", rig.OpenAsk(t, rig.Issue(t, project, "The walk", nil)), project},
			words{"artifact_id", testserver.CreateProjectDocument(t, rig.Handler, project, "The nodes", "# The nodes\n").ID, project})
	}
	rig.MakePrivate(t)

	for _, person := range []string{apitest.ListedPerson, apitest.UnlistedPerson} {
		token := rig.NamingTokenOf(person)
		for _, path := range []string{"/api/v1/messages/{id}/reply", "/api/v2/messages/{id}/replies"} {
			reply := func(id string) *httptest.ResponseRecorder {
				return rig.Send(t, token, http.MethodPost, strings.ReplaceAll(path, "{id}", id), map[string]any{
					"actor": map[string]any{"kind": "session", "id": apitest.BrokerTestSession}, "attempt": 1, "body": "The machine it runs on.",
				})
			}
			missing := reply(apitest.MissingAsk)
			for _, of := range asked {
				id := storeSideQuestion(t, rig, of.source, of.id, of.project, apitest.BrokerTestSession)
				name := fmt.Sprintf("the answer of %s's session on %s to a definition of %s in %s", person, path, of.source, of.project)
				answer, want := reply(id), int64(1)
				if person == apitest.UnlistedPerson && of.project == apitest.PrivateTestProject {
					want = 0
					for _, difference := range apitest.AnswerDifferences(answer, missing, strings.NewReplacer(apitest.MissingAsk, id)) {
						t.Errorf("%s %s", name, difference)
					}
				} else if answer.Code != http.StatusAccepted {
					t.Errorf("%s: %d %s, want 202", name, answer.Code, answer.Body.String())
				}
				if kept := apitest.CountRows(t, rig.Database,
					`select count(*) from definitions where id::text = $1 and agent_answer = 'The machine it runs on.'`, id); kept != want {
					t.Errorf("%s is kept %d times, want %d", name, kept, want)
				}
			}
		}
	}
}

func TestAKeyedRepeatOfADefinitionsAnswerGoesToItsWriterAlone(t *testing.T) {
	t.Parallel()
	rig := newPrivateAskRig(t)
	ask := rig.OpenAsk(t, rig.Issue(t, apitest.BrokerTestProject, "The walk", nil))
	send := func(request *http.Request, key string) *httptest.ResponseRecorder {
		if key != "" {
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
		}
		return rig.Serve(request)
	}
	requireRepeated := func(name string, first, again *httptest.ResponseRecorder) {
		t.Helper()
		apitest.RequireTaken(t, name, first, http.StatusAccepted)
		if again.Code != http.StatusAccepted || again.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" ||
			apitest.DecodeBody[conversations.DefinitionAnswerReadForTest](t, again) != apitest.DecodeBody[conversations.DefinitionAnswerReadForTest](t, first) {
			t.Errorf("%s, sent again under its key: %d %v %s, want the first answer replayed: %s", name, again.Code, again.Header(), again.Body, first.Body)
		}
	}
	unnamed := map[string]any{"attempt": 1, "body": "The machine it runs on."}
	named := map[string]any{"attempt": 1, "body": "The machine it runs on.", "actor": apitest.NamedSession(apitest.BrokerTestSession)}
	routes := map[string]struct {
		path    string
		refused int
	}{
		"v1": {"/api/v1/messages/{id}/reply", http.StatusForbidden},
		"v2": {"/api/v2/messages/{id}/replies", http.StatusNotFound},
	}
	for version, route := range routes {
		path := strings.ReplaceAll(route.path, "{id}", storeSideQuestion(t, rig, "ask_id", ask, apitest.BrokerTestProject, apitest.BrokerTestSession))
		shared := func() *httptest.ResponseRecorder {
			return send(apitest.BrokerRequest(t, http.MethodPost, path, named, "Bearer agent-token", ""), "a-shared-token-answers-"+version)
		}
		requireRepeated("the answer of a token that proves no session, on "+path, shared(), shared())
	}
	rig.MakePrivate(t)

	writer := rig.NamingTokenOf(apitest.ListedPerson)
	const another = "another session of the same person"
	answer := apitest.LiveNamedToken(rig.Caller.Jkt)
	answer.Person, answer.Session, answer.Projects = apitest.ListedPerson, "ses_another_of_the_person", []string{apitest.PrivateTestProject}
	rig.Broker.Says(another, answer)
	for version, route := range routes {
		for form, body := range map[string]map[string]any{"unnamed": unnamed, "named": named} {
			path := strings.ReplaceAll(route.path, "{id}", storeSideQuestion(t, rig, "ask_id", ask, apitest.BrokerTestProject, apitest.BrokerTestSession))
			as := func(token, key string) *httptest.ResponseRecorder {
				return send(rig.Caller.Presenting(t, http.MethodPost, path, token, body), key)
			}
			key, name := "a-session-answers-"+version+"-"+form, "the "+form+" writer's answer on "+path
			first := as(writer, key)
			unkeyed, repeated := as(another, ""), as(another, key)
			if unkeyed.Code < http.StatusBadRequest || form == "unnamed" && unkeyed.Code != route.refused {
				t.Errorf("%s, sent by %s: %d %s, want %d", name, another, unkeyed.Code, unkeyed.Body, route.refused)
			}
			if repeated.Code != unkeyed.Code || repeated.Body.String() != unkeyed.Body.String() || repeated.Header().Get(contracts.IdempotencyReplayedHeader) != "" {
				t.Errorf("%s, sent again under its key by %s: %d %v %s, want the refusal it gets without the key: %d %s", name, another,
					repeated.Code, repeated.Header(), repeated.Body, unkeyed.Code, unkeyed.Body)
			}
			requireRepeated(name, first, as(writer, key))
		}
	}
}

// A definition of a private project's ask answers a session that may not read the project as an id
// that names nothing does, on both versions of the reply route: the session its side question went
// to and any other one learn nothing, and no answer is kept. The same session's answer is kept
// while the project is not private.
func TestAReplyToAPrivateProjectsDefinitionAnswersAsAMissingOne(t *testing.T) {
	t.Parallel()
	rig := newPrivateAskRig(t)
	ask := rig.OpenAsk(t, rig.Issue(t, apitest.PrivateTestProject, "The walk", nil))
	define := func(writer string) string {
		t.Helper()
		return storeSideQuestion(t, rig, "ask_id", ask, apitest.PrivateTestProject, writer)
	}
	token := rig.NamingTokenOf(apitest.UnlistedPerson)
	reply := func(path, id string) *httptest.ResponseRecorder {
		t.Helper()
		return rig.Send(t, token, http.MethodPost, strings.ReplaceAll(path, "{id}", id), map[string]any{
			"actor": map[string]any{"kind": "session", "id": apitest.BrokerTestSession}, "attempt": 1, "body": "The machine it runs on.",
		})
	}
	paths := []string{"/api/v1/messages/{id}/reply", "/api/v2/messages/{id}/replies"}
	for _, path := range paths {
		apitest.RequireTaken(t, "the asked session's answer while the project is not private, on "+path,
			reply(path, define(apitest.BrokerTestSession)), http.StatusAccepted)
	}
	asked, anothers := define(apitest.BrokerTestSession), define("ses_another_writer")
	rig.MakePrivate(t)

	for _, path := range paths {
		missing := reply(path, apitest.MissingAsk)
		if missing.Code != http.StatusNotFound || !answerRefusesWith(t, missing, apicode.MessageNotFound) {
			t.Fatalf("a reply on %s to an id that names nothing: %d %s, want 404 MESSAGE_NOT_FOUND", path, missing.Code, missing.Body.String())
		}
		for name, hidden := range map[string]string{"this session": asked, "another session": anothers} {
			names := strings.NewReplacer(apitest.MissingAsk, hidden)
			for _, difference := range apitest.AnswerDifferences(reply(path, hidden), missing, names) {
				t.Errorf("a reply on %s to a private definition that asks %s %s", path, name, difference)
			}
		}
	}
	if kept := apitest.CountRows(t, rig.Database,
		`select count(*) from definitions where id::text = any($1) and agent_answer is not null`, []string{asked, anothers}); kept != 0 {
		t.Errorf("%d of the private definitions keep an answer, want none", kept)
	}
}
