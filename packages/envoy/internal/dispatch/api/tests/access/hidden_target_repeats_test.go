//go:build testhooks

package access_test

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"

	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

// A route that judges the body before it looks for the row keeps a 400 for a missing row. A repeat to a hidden row has to
// answer that same 400: a 404 in its place would say that the row exists. A credential that names a project is refused
// before the key is read, so only a person's rows have a kept answer.
func TestARepeatedWriteToAHiddenRowAnswersAsToAMissingOne(t *testing.T) {
	t.Parallel()
	rig := newPrivateAskRig(t)
	const unlistedDaemon, listedDaemon = "the daemon's session with a token that lacks its scope", "the daemon of the owner"
	rig.Broker.Says(listedDaemon, testserver.LiveDaemonTokenOf(rig.Caller.Jkt, apitest.PrivateTestProject))
	unlisted := testserver.LiveDaemonTokenOf(rig.Caller.Jkt, apitest.PrivateTestProject)
	unlisted.Person, unlisted.Scope = apitest.UnlistedPerson, ""
	rig.Broker.Says(unlistedDaemon, unlisted)

	callers := rig.AskCallers(t)
	person, token := callers[0], callers[1]
	daemon := apitest.AskCaller{Name: "by the daemon's session without its scope", Hidden: rig.Presenting(t, unlistedDaemon), Control: rig.Presenting(t, listedDaemon)}

	comments := func(version string) string { return "/api/" + version + "/issues/{key}/comments" }
	const notices, mark = "/api/v2/issues/{key}/notice-comments", "/api/v2/me/marks/"
	notice := func(body string) string {
		return fmt.Sprintf(`{"body":%q,"actor":{"kind":"session","id":"legion-daemon:%s"}}`, body, apitest.PrivateTestProject)
	}
	tomorrow := time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)
	type sent struct {
		caller        apitest.AskCaller
		write         apitest.AskWrite
		refused       bool
		keeps         bool
		status        int
		issue, hidden string
		control       string
	}
	var cases []sent
	for _, c := range []struct {
		callers            []apitest.AskCaller
		method, path       string
		valid, refused     string
		judgesTheBodyFirst bool
	}{
		{[]apitest.AskCaller{person, token}, http.MethodPost, comments("v1"), `{"body":"A guess."}`, `{"body":" "}`, true},
		{[]apitest.AskCaller{person, token}, http.MethodPost, comments("v2"), `{"body":"A guess."}`, `{"body":" "}`, false},
		{[]apitest.AskCaller{daemon}, http.MethodPost, notices, notice("A notice.\n\n<!-- legion-outbox:7 -->"), notice("A notice without its number."), true},
		{[]apitest.AskCaller{person}, http.MethodPut, "/api/v2/asks/{id}/rewrite", `{"instructions":"Say it in one line."}`, `{"instructions":null}`, true},
		{[]apitest.AskCaller{person}, http.MethodPatch, mark + "ask/{id}", `{"snoozed_until":"` + tomorrow + `"}`, `{"snoozed_until":"tomorrow"}`, false},
		{[]apitest.AskCaller{person}, http.MethodPatch, mark + "thread/{id}", `{"read_through":"{soon}"}`, `{"read_through":"tomorrow"}`, false},
	} {
		for _, caller := range c.callers {
			for _, body := range []string{c.valid, c.refused} {
				refused := body == c.refused
				issue := rig.Issue(t, apitest.PrivateTestProject, "A target of "+c.path, nil)
				write := apitest.AskWrite{Route: c.method + " " + c.path, Path: c.path, Body: body, Replied: strings.Contains(c.path, "thread")}
				made := sent{caller: caller, write: write, refused: refused, keeps: caller.Name == person.Name, issue: issue, hidden: rig.OpenAsk(t, issue), control: rig.OpenAsk(t, issue)}
				rig.Prepare(t, write, issue, made.control, apitest.ListedPerson)
				if made.keeps && refused && c.judgesTheBodyFirst {
					made.status = http.StatusBadRequest
				}
				cases = append(cases, made)
			}
		}
	}
	rig.MakePrivate(t)

	for index, c := range cases {
		name := c.write.Name() + ", " + c.caller.Name
		soon := time.Now().Add(30 * time.Second).UTC().Format(time.RFC3339)
		hiddenKey, missingKey := fmt.Sprintf("repeat-%d-hidden", index), fmt.Sprintf("repeat-%d-missing", index)
		toHidden := func() *httptest.ResponseRecorder {
			return rig.SendWrite(t, c.write, c.issue, c.hidden, 0, soon, c.caller.Hidden, hiddenKey)
		}
		toMissing := func() *httptest.ResponseRecorder {
			return rig.SendWrite(t, c.write, apitest.MissingIssue, apitest.MissingAsk, 0, soon, c.caller.Hidden, missingKey)
		}
		private := strings.NewReplacer(apitest.MissingAsk, c.hidden, apitest.MissingIssue, c.issue, missingKey, hiddenKey)

		before := rig.AskWritten(t, c.issue, c.hidden)
		for _, turn := range []string{"first", "repeated"} {
			hidden, missing := toHidden(), toMissing()
			t.Logf("ROW %s, %s | missing: %d %s | hidden: %d %s", name, turn, missing.Code, strings.TrimSpace(missing.Body.String()), hidden.Code, strings.TrimSpace(hidden.Body.String()))
			if missing.Code < http.StatusBadRequest || c.status != 0 && missing.Code != c.status {
				t.Errorf("%s, %s: a missing row answers %d %s, want its refusal, %d where the route judges the body first", name, turn, missing.Code, missing.Body.String(), c.status)
			}
			if c.keeps && turn == "repeated" && missing.Header().Get(contracts.IdempotencyReplayedHeader) == "" {
				t.Errorf("%s: the repeat to a missing row got no kept answer, so it compares nothing", name)
			}
			if differences := apitest.AnswerDifferences(hidden, missing, private); len(differences) > 0 {
				t.Errorf("%s, %s: the hidden row %s", name, turn, strings.Join(differences, "; "))
			}
		}
		if after := rig.AskWritten(t, c.issue, c.hidden); after != before {
			t.Errorf("%s: the writes to the hidden row changed %s to %s, want nothing written", name, before, after)
		}

		taken := rig.SendWrite(t, c.write, c.issue, c.control, 0, soon, c.caller.Control, "")
		if c.refused && taken.Code != http.StatusBadRequest || !c.refused && taken.Code/100 != 2 {
			t.Errorf("%s, by somebody who sees the project: %d %s, want the body refused: %t", name, taken.Code, strings.TrimSpace(taken.Body.String()), c.refused)
		}
	}
}

func keyedAskWrites() []apitest.AskWrite {
	keyed, rows := map[string]bool{}, core.RoutesAndEntries(apptest.Table(false))
	for _, route := range rows {
		keyed[route.TableName()] = usecases.KeyedMethodForTest(route) && strings.Contains(route.Pattern, "{")
	}
	writes := apitest.WithOtherForms(rows, askWrites(), func(write *apitest.AskWrite) *string { return &write.Route })
	return slices.DeleteFunc(writes, func(write apitest.AskWrite) bool { return !keyed[write.Route] })
}

// The agent's token holds the person scope and lists another project, so the repeat reaches the kept answer. Its person's
// first write was taken where they see the ask, and refused as for a missing ask where they don't.
func TestARepeatByAnotherAgentAnswersAsForAMissingAsk(t *testing.T) {
	t.Parallel()
	rig := newPrivateAskRig(t)
	type target struct {
		issue, ask, key string
		event           int64
	}
	type sent struct {
		login         string
		person, agent func(*http.Request)
		write         apitest.AskWrite
		hidden        target
	}
	var cases []sent
	for login, person := range map[string]func(*http.Request){
		apitest.ListedPerson: rig.AskCallers(t)[0].Control, apitest.UnlistedPerson: rig.AskCallers(t)[0].Hidden,
	} {
		token, says := login+"'s token for another project", apitest.PersonScopedTokenAnswer(rig.Caller.Jkt)
		says.Person, says.Projects = login, []string{apitest.BrokerTestProject}
		rig.Broker.Says(token, says)
		for _, write := range keyedAskWrites() {
			issue := rig.Issue(t, apitest.PrivateTestProject, "The asks of "+write.Path, nil)
			ask := rig.OpenAsk(t, issue)
			cases = append(cases, sent{login, person, rig.Presenting(t, token), write,
				target{issue, ask, fmt.Sprintf("another-agent-%d", len(cases)), rig.Prepare(t, write, issue, ask, login)}})
		}
	}
	rig.MakePrivate(t)
	unkept := map[string]bool{}
	for _, c := range cases {
		name, soon := c.write.Name()+", first sent by "+c.login, time.Now().Add(30*time.Second).UTC().Format(time.RFC3339)
		missing := target{apitest.MissingIssue, apitest.MissingAsk, c.hidden.key + "-missing", c.hidden.event}
		send := func(to target, by func(*http.Request)) *httptest.ResponseRecorder {
			return rig.SendWrite(t, c.write, to.issue, to.ask, to.event, soon, by, to.key)
		}
		if first := send(c.hidden, c.person); c.login == apitest.ListedPerson && first.Code >= http.StatusMultipleChoices && !strings.HasSuffix(c.write.Path, "/notice-comments") {
			t.Fatalf("%s: %d %s, want the write taken", name, first.Code, first.Body.String())
		}
		send(missing, c.person)
		rig.SettleRewrite(t, c.hidden.ask)
		held := rig.AskWritten(t, c.hidden.issue, c.hidden.ask)
		again, gone := send(c.hidden, c.agent), send(missing, c.agent)
		if !apitest.Replayed(gone) {
			unkept[c.write.Route] = true
		}
		private := strings.NewReplacer(missing.key, c.hidden.key, missing.ask, c.hidden.ask, missing.issue, c.hidden.issue)
		if differences := apitest.AnswerDifferences(again, gone, private); len(differences) > 0 {
			t.Errorf("%s, repeated by another agent of the person: the hidden ask %s", name, strings.Join(differences, "; "))
		}
		if after := rig.AskWritten(t, c.hidden.issue, c.hidden.ask); after != held {
			t.Errorf("%s: the agent's repeat changed %s to %s", name, held, after)
		}
	}
	if routes := slices.Sorted(maps.Keys(unkept)); !slices.Equal(routes, []string{"POST /api/v2/issues/{key}/notice-comments"}) {
		t.Errorf("the agent's repeat reads no kept answer on %q, want only the daemon's notices", routes)
	}
}

func TestARepeatByWhoLostTheAskAnswersAsForAMissingOne(t *testing.T) {
	t.Parallel()
	rig := newPrivateAskRig(t)
	sees, soon := rig.AskCallers(t)[0].Control, time.Now().Add(30*time.Second).UTC().Format(time.RFC3339)
	type sent struct {
		write           apitest.AskWrite
		issue, ask, key string
		event           int64
		held            string
	}
	var cases []sent
	const comments, blank = "/api/v1/issues/{key}/comments", `{"body":" "}`
	for _, write := range append(keyedAskWrites(), apitest.AskWrite{Route: http.MethodPost + " " + comments, Path: comments, Body: blank}) {
		issue := rig.Issue(t, apitest.PrivateTestProject, "The asks of "+write.Path, nil)
		ask := rig.OpenAsk(t, issue)
		cases = append(cases, sent{write: write, issue: issue, ask: ask, key: fmt.Sprintf("lost-ask-%d", len(cases)),
			event: rig.Prepare(t, write, issue, ask, apitest.ListedPerson)})
	}
	rig.MakePrivate(t)
	for _, c := range cases {
		first := rig.SendWrite(t, c.write, c.issue, c.ask, c.event, soon, sees, c.key)
		taken := first.Code < http.StatusMultipleChoices || strings.HasSuffix(c.write.Path, "/notice-comments")
		if refused := c.write.Body == blank; refused && first.Code != http.StatusBadRequest || !refused && !taken {
			t.Fatalf("%s by somebody who sees the ask: %d %s, want the body refused: %t", c.write.Name(), first.Code, first.Body.String(), refused)
		}
		rig.SettleRewrite(t, c.ask)
	}
	apitest.SeedExec(t, rig.Database, "the listed person loses the project", `delete from project_access where project_key = $1 and principal = $2`,
		apitest.PrivateTestProject, apitest.ListedPerson)
	for index := range cases {
		cases[index].held = rig.AskWritten(t, cases[index].issue, cases[index].ask)
	}
	for _, c := range cases {
		missingKey := c.key + "-missing"
		again := rig.SendWrite(t, c.write, c.issue, c.ask, c.event, soon, sees, c.key)
		rig.SendWrite(t, c.write, apitest.MissingIssue, apitest.MissingAsk, c.event, soon, sees, missingKey)
		missing := rig.SendWrite(t, c.write, apitest.MissingIssue, apitest.MissingAsk, c.event, soon, sees, missingKey)
		t.Logf("ROW %s: %d %s", c.write.Name(), again.Code, strings.TrimSpace(again.Body.String()))
		private := strings.NewReplacer(missingKey, c.key, apitest.MissingAsk, c.ask, apitest.MissingIssue, c.issue)
		if c.write.Body == blank {
			// The route refuses this body before it looks for the issue. So the repeat for the lost one is refused anew, with
			// the reason, and the one for the missing one has the code of its kept refusal alone.
			lost, reason := testserver.RefusalOf(t, again)
			gone, kept := testserver.RefusalOf(t, missing)
			if again.Code != missing.Code || lost != gone || reason == kept || kept != wordsOfAnyKeptRefusal {
				t.Errorf("%s: the repeat for the lost issue answers %d %s, and for a missing one %d %s, want one status and one code", c.write.Name(), again.Code, again.Body.String(), missing.Code, missing.Body.String())
			}
		} else if differences := apitest.AnswerDifferences(again, missing, private); len(differences) > 0 {
			t.Errorf("%s: the repeat for the lost ask %s", c.write.Name(), strings.Join(differences, "; "))
		}
		if after := rig.AskWritten(t, c.issue, c.ask); after != c.held {
			t.Errorf("%s: the repeat changed %s to %s", c.write.Name(), c.held, after)
		}
	}
}

// A command run that has ended admits no write, so a repeat made for it is answered from its key alone, without the
// route's handler. The body was refused before the ask was read.
func TestARepeatForAnEndedRunAnswersAsForAMissingAsk(t *testing.T) {
	t.Parallel()
	rig := newPrivateAskRig(t)
	ask := rig.OpenAsk(t, rig.Issue(t, apitest.PrivateTestProject, "An ask that a command run rewrites", nil))
	rig.MakePrivate(t)
	var run string
	facts.Row(t, rig.Database.Pool, &run, `insert into going_requests (author, project, words, ends_at)
		values (jsonb_build_object('kind', 'user', 'id', $1::text), '', 'Rewrite the question.', now() + interval '1 hour') returning id::text`, apitest.UnlistedPerson)
	unseen := rig.AskCallers(t)[0].Hidden
	inTheRun := func(request *http.Request) {
		unseen(request)
		request.Header.Set(contracts.GoingRunHeader, run)
	}
	const path = "/api/v2/asks/{id}/rewrite"
	write := apitest.AskWrite{Route: http.MethodPut + " " + path, Path: path, Body: `{"instructions":null}`}
	for key, target := range map[string]string{"in-a-run": ask, "in-a-run-missing": apitest.MissingAsk} {
		if first := rig.SendWrite(t, write, "", target, 0, "", inTheRun, key); first.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d %s, want the body refused before the ask is read", key, first.Code, first.Body.String())
		}
	}
	facts.Exec(t, rig.Database.Pool, `update going_requests set ends_at = now() where id = $1`, run)
	again, missing := rig.SendWrite(t, write, "", ask, 0, "", inTheRun, "in-a-run"), rig.SendWrite(t, write, "", apitest.MissingAsk, 0, "", inTheRun, "in-a-run-missing")
	if missing.Code != http.StatusBadRequest || !apitest.Replayed(missing) {
		t.Fatalf("the repeat for a missing ask answers %d %s, want its kept 400", missing.Code, missing.Body.String())
	}
	if differences := apitest.AnswerDifferences(again, missing, strings.NewReplacer("in-a-run-missing", "in-a-run", apitest.MissingAsk, ask)); len(differences) > 0 {
		t.Errorf("the repeat for the hidden ask %s", strings.Join(differences, "; "))
	}
}
