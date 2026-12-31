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
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// A route that judges the body before it looks for the row keeps a 400 for a missing row. A repeat to a hidden row has to
// answer that same 400: a 404 in its place would say that the row exists.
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
				made := sent{caller: caller, write: write, refused: refused, issue: issue, hidden: rig.OpenAsk(t, issue), control: rig.OpenAsk(t, issue)}
				rig.Prepare(t, write, issue, made.control, apitest.ListedPerson)
				if refused && c.judgesTheBodyFirst {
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
			if turn == "repeated" && missing.Header().Get(contracts.IdempotencyReplayedHeader) == "" {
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
	for _, write := range askWrites() {
		if strings.HasPrefix(write.Route, "GET ") || !strings.Contains(write.Route, "{") {
			continue
		}
		issue := rig.Issue(t, apitest.PrivateTestProject, "The asks of "+write.Path, nil)
		ask := rig.OpenAsk(t, issue)
		cases = append(cases, sent{write: write, issue: issue, ask: ask, key: fmt.Sprintf("lost-ask-%d", len(cases)),
			event: rig.Prepare(t, write, issue, ask, apitest.ListedPerson)})
	}
	rig.MakePrivate(t)
	for _, c := range cases {
		first := rig.SendWrite(c.write, c.issue, c.ask, c.event, soon, sees, c.key)
		if first.Code >= http.StatusMultipleChoices && !strings.HasSuffix(c.write.Route, "/notice-comments") {
			t.Fatalf("%s by somebody who sees the ask: %d %s, want the write taken", c.write.Name(), first.Code, first.Body.String())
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
