//go:build testhooks

package access_test

import (
	"fmt"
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
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

// A route that judges the body before it looks for the row keeps a 400 for a missing row. A repeat to a hidden row has to
// answer that same 400: a 404 in its place would say that the row exists. A credential that names a project is refused
// before the key is read, so only a person's rows have a kept answer.
func TestARepeatedWriteToAHiddenRowAnswersAsToAMissingOne(t *testing.T) {
	t.Parallel()
	rig := newPrivateAskRig(t)
	const unlistedDaemon, listedDaemon = "the daemon of a person off the list", "the daemon of the owner"
	rig.Broker.Says(listedDaemon, testserver.LiveDaemonTokenOf(rig.Caller.Jkt, apitest.PrivateTestProject))
	unlisted := testserver.LiveDaemonTokenOf(rig.Caller.Jkt, apitest.PrivateTestProject)
	unlisted.Person = apitest.UnlistedPerson
	rig.Broker.Says(unlistedDaemon, unlisted)

	callers := rig.AskCallers(t)
	person, token := callers[0], callers[1]
	daemon := apitest.AskCaller{Name: "by the project's daemon", Hidden: rig.Presenting(t, unlistedDaemon), Control: rig.Presenting(t, listedDaemon)}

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
			return rig.SendWrite(c.write, c.issue, c.hidden, 0, soon, c.caller.Hidden, hiddenKey)
		}
		toMissing := func() *httptest.ResponseRecorder {
			return rig.SendWrite(c.write, apitest.MissingIssue, apitest.MissingAsk, 0, soon, c.caller.Hidden, missingKey)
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

		taken := rig.SendWrite(c.write, c.issue, c.control, 0, soon, c.caller.Control, "")
		if c.refused && taken.Code != http.StatusBadRequest || !c.refused && taken.Code/100 != 2 {
			t.Errorf("%s, by somebody who sees the project: %d %s, want the body refused: %t", name, taken.Code, strings.TrimSpace(taken.Body.String()), c.refused)
		}
	}
}

func keyedAskWrites() []apitest.AskWrite {
	keyed := map[string]bool{}
	for _, route := range apptest.Table(false) {
		keyed[route.Method+" "+route.Pattern] = core.KeyedMethodForTest(route) && strings.Contains(route.Pattern, "{")
	}
	return slices.DeleteFunc(askWrites(), func(write apitest.AskWrite) bool { return !keyed[write.Route] })
}

func TestARepeatByAnotherAgentAnswersAsForAMissingAsk(t *testing.T) {
	t.Parallel()
	rig := newPrivateAskRig(t)
	callers, soon := rig.AskCallers(t), time.Now().Add(30*time.Second).UTC().Format(time.RFC3339)
	person, agent := callers[0].Hidden, callers[1].Hidden
	type target struct {
		issue, ask, key string
		event           int64
	}
	writes := keyedAskWrites()
	hidden := make([]target, len(writes))
	for index, write := range writes {
		issue := rig.Issue(t, apitest.PrivateTestProject, "The asks of "+write.Path, nil)
		ask := rig.OpenAsk(t, issue)
		hidden[index] = target{issue, ask, fmt.Sprintf("unseen-ask-%d", index), rig.Prepare(t, write, issue, ask, apitest.UnlistedPerson)}
	}
	rig.MakePrivate(t)
	for index, write := range writes {
		unseen := hidden[index]
		missing := target{apitest.MissingIssue, apitest.MissingAsk, unseen.key + "-missing", unseen.event}
		private := strings.NewReplacer(missing.key, unseen.key, missing.ask, unseen.ask, missing.issue, unseen.issue)
		send := func(to target, by func(*http.Request)) *httptest.ResponseRecorder {
			return rig.SendWrite(write, to.issue, to.ask, to.event, soon, by, to.key)
		}
		send(unseen, person)
		send(missing, person)
		if differences := apitest.AnswerDifferences(send(unseen, agent), send(missing, agent), private); len(differences) > 0 {
			t.Errorf("%s, repeated by another agent of the person: the hidden ask %s", write.Name(), strings.Join(differences, "; "))
		}
	}
}

func TestAMarkRepeatedByAnAgentThatDoesNotSeeTheAskAnswersAsForAMissingOne(t *testing.T) {
	t.Parallel()
	rig := newPrivateAskRig(t)
	person := rig.AskCallers(t)[0].Control
	says := apitest.PersonScopedTokenAnswer(rig.Caller.Jkt)
	says.Person, says.Projects = apitest.ListedPerson, []string{apitest.BrokerTestProject}
	rig.Broker.Says("the listed person's token for another project", says)
	agent := rig.Presenting(t, "the listed person's token for another project")
	now := time.Now().UTC()
	marks := []struct{ kind, member, at, ask string }{
		{kind: "ask", member: "snoozed_until", at: now.Add(48 * time.Hour).Format(time.RFC3339)},
		{kind: "thread", member: "read_through", at: now.Format(time.RFC3339)},
	}
	for index := range marks {
		marks[index].ask = rig.OpenAsk(t, rig.Issue(t, apitest.PrivateTestProject, "An ask to mark as "+marks[index].kind, nil))
	}
	rig.MakePrivate(t)
	for _, mark := range marks {
		kind, ask, soon := mark.kind, mark.ask, mark.at
		write := apitest.AskWrite{Route: "PATCH /api/v2/me/marks/{kind}/{id}", Path: "/api/v2/me/marks/" + kind + "/{id}", Body: `{"` + mark.member + `":"{soon}"}`}
		key, missingKey := "mark-"+kind, "mark-missing-"+kind
		if first := rig.SendWrite(write, "", ask, 0, soon, person, key); first.Code != http.StatusOK {
			t.Fatalf("the person marks the %s: %d %s, want 200", kind, first.Code, first.Body.String())
		}
		if first := rig.SendWrite(write, "", apitest.MissingAsk, 0, soon, person, missingKey); first.Code != http.StatusNotFound {
			t.Fatalf("the person marks a missing %s: %d %s, want 404", kind, first.Code, first.Body.String())
		}
		hidden := rig.SendWrite(write, "", ask, 0, soon, agent, key)
		missing := rig.SendWrite(write, "", apitest.MissingAsk, 0, soon, agent, missingKey)
		t.Logf("ROW %s | hidden: %d %s | missing: %d %s", kind, hidden.Code, strings.TrimSpace(hidden.Body.String()), missing.Code, strings.TrimSpace(missing.Body.String()))
		private := strings.NewReplacer(missingKey, key, apitest.MissingAsk, ask)
		if differences := apitest.AnswerDifferences(hidden, missing, private); len(differences) > 0 || hidden.Code != http.StatusNotFound {
			t.Errorf("another agent repeats the mark of a hidden %s: %s", kind, strings.Join(differences, "; "))
		}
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
		first := rig.SendWrite(c.write, c.issue, c.ask, c.event, soon, sees, c.key)
		taken := first.Code < http.StatusMultipleChoices || strings.HasSuffix(c.write.Route, "/notice-comments")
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
		again := rig.SendWrite(c.write, c.issue, c.ask, c.event, soon, sees, c.key)
		rig.SendWrite(c.write, apitest.MissingIssue, apitest.MissingAsk, c.event, soon, sees, missingKey)
		missing := rig.SendWrite(c.write, apitest.MissingIssue, apitest.MissingAsk, c.event, soon, sees, missingKey)
		t.Logf("ROW %s: %d %s", c.write.Name(), again.Code, strings.TrimSpace(again.Body.String()))
		private := strings.NewReplacer(missingKey, c.key, apitest.MissingAsk, c.ask, apitest.MissingIssue, c.issue)
		if differences := apitest.AnswerDifferences(again, missing, private); len(differences) > 0 {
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
	if err := rig.Database.Pool.QueryRow(t.Context(), `insert into going_requests (author, project, words, ends_at)
		values (jsonb_build_object('kind', 'user', 'id', $1::text), '', 'Rewrite the question.', now() + interval '1 hour') returning id::text`, apitest.UnlistedPerson).Scan(&run); err != nil {
		t.Fatalf("record the command run: %v", err)
	}
	unseen := rig.AskCallers(t)[0].Hidden
	inTheRun := func(request *http.Request) {
		unseen(request)
		request.Header.Set(contracts.GoingRunHeader, run)
	}
	const path = "/api/v1/asks/{id}/instructed-rewrites"
	write := apitest.AskWrite{Route: http.MethodPost + " " + path, Path: path, Body: `{"instructions":null}`}
	for key, target := range map[string]string{"in-a-run": ask, "in-a-run-missing": apitest.MissingAsk} {
		if first := rig.SendWrite(write, "", target, 0, "", inTheRun, key); first.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d %s, want the body refused before the ask is read", key, first.Code, first.Body.String())
		}
	}
	apitest.SeedExec(t, rig.Database, "the command run ends", `update going_requests set ends_at = now() where id = $1`, run)
	again, missing := rig.SendWrite(write, "", ask, 0, "", inTheRun, "in-a-run"), rig.SendWrite(write, "", apitest.MissingAsk, 0, "", inTheRun, "in-a-run-missing")
	if missing.Code != http.StatusBadRequest || !apitest.Replayed(missing) {
		t.Fatalf("the repeat for a missing ask answers %d %s, want its kept 400", missing.Code, missing.Body.String())
	}
	if differences := apitest.AnswerDifferences(again, missing, strings.NewReplacer("in-a-run-missing", "in-a-run", apitest.MissingAsk, ask)); len(differences) > 0 {
		t.Errorf("the repeat for the hidden ask %s", strings.Join(differences, "; "))
	}
}
