//go:build testhooks

package asks_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

type pastAnswer struct {
	State  string
	Answer *struct {
		Text string
		User string
		Act  *struct{ Session string }
	}
	Resolution *struct{ Kind, Reason string }
}

func answersAt(t *testing.T, rig *testserver.BrokerTokenRig, of answeredProject, pasts ...string) map[string]string {
	t.Helper()
	bodies := map[string]string{}
	for _, asked := range slices.Concat(answerListsOfEveryProject, answerListsOf(of)) {
		for _, past := range pasts {
			if asked.atPast {
				target := testserver.WithAsOfValue(t, asked.target, past)
				bodies[target] = comparableAnswer(t, rig, target)
			}
		}
	}
	return bodies
}

func TestAnAnswerAtAPastTime(t *testing.T) {
	t.Parallel()
	rig, project := askingProject(t)
	const person = apitest.SightOutsider
	send := func(what, method, target string, body map[string]any) string {
		t.Helper()
		return apitest.WantStatus(t, what, apitest.DispatchRequest(t, rig.Handler, method, target, body, person), http.StatusOK).Body.String()
	}
	now := func() string { return time.Now().UTC().Format(time.RFC3339Nano) }
	open := func(issue, question string) string {
		t.Helper()
		return testserver.OpenAskAs(t, rig.Handler, issue, askingInBothProjects, question)
	}
	other := apitest.CreatedIssue(t, "file the issue to reopen", rig.AsPerson(t, http.MethodPost, "/api/v2/issues",
		map[string]any{"project": project.Key, "title": "To close and to open again", "force": true})).Key
	answered, declined, reopened := open(project.Issue, "Who answers?"), open(project.Issue, "Who declines?"), open(other, "Who opens it again?")
	opened := now()

	agent := testserver.NewPersonsAgent(t, rig, person, project.Key)
	first := apitest.WantStatus(t, "an agent answers", rig.Serve(agent.Broker.Presenting(t, http.MethodPost, "/api/v1/asks/"+answered+"/answer", agent.Token,
		map[string]any{"text": "The settlement of an agent.", "expected_edited_at": nil})), http.StatusOK).Body.String()
	apitest.CloseIssue(t, rig.Handler, other)
	settled := now()

	at := func(body string) string {
		t.Helper()
		var given struct{ Answer struct{ At string } }
		if err := json.Unmarshal([]byte(body), &given); err != nil {
			t.Fatal(err)
		}
		return given.Answer.At
	}
	second := send("change the answer", http.MethodPost, "/api/v1/asks/"+answered+"/answer",
		map[string]any{"text": "The settlement of the person.", "expected_edited_at": nil, "expected_answer_at": at(first)})
	send("decline", http.MethodPost, "/api/v1/asks/"+declined+"/decline", map[string]any{"note": "The settlement is no."})
	send("reopen", http.MethodPatch, "/api/v2/issues/"+other, map[string]any{"status": "todo"})
	changed := now()
	send("change the answer again", http.MethodPost, "/api/v1/asks/"+answered+"/answer",
		map[string]any{"text": "The last settlement.", "expected_edited_at": nil, "expected_answer_at": at(second)})

	of := answeredProject{ProjectFixture: project, closed: other, reopened: other, session: askingInBothProjects, marks: []string{answered, answered, answered}}
	of.Ask = answered
	of.spec = apitest.DecodeBody[struct {
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, rig.AsPerson(t, http.MethodGet, "/api/v1/issues/"+project.Issue, nil)).PrimaryArtifactID
	apitest.FillTextVersionsPast(t, rig.Database, apitest.DatabaseCut(t, rig.Database))
	before := answersAt(t, rig, of, opened, settled, changed)
	facts.EmptyAnswers(t, rig.Database.Pool)
	requireSameAnswers(t, before, answersAt(t, rig, of, opened, settled, changed))

	for _, past := range []struct{ name, at, answered, declined, reopened string }{
		{"before the answer", opened, "open", "open", "open"},
		{"before the change", settled, "answered: The settlement of an agent. by " + person + " through an agent", "open", "resolved: withdrawn"},
		{"before the last change", changed, "answered: The settlement of the person. by " + person, "resolved: declined The settlement is no.", "open"},
	} {
		for ask, want := range map[string]string{answered: past.answered, declined: past.declined, reopened: past.reopened} {
			body := send("read a question "+past.name, http.MethodGet, testserver.WithAsOfValue(t, "/api/v1/asks/"+ask, past.at), nil)
			var found struct{ Ask pastAnswer }
			if err := json.Unmarshal([]byte(body), &found); err != nil {
				t.Fatal(err)
			}
			read := found.Ask
			got := read.State
			if read.Answer != nil {
				got += ": " + read.Answer.Text + " by " + read.Answer.User
				if read.Answer.Act != nil {
					got += " through an agent"
				}
			}
			if read.Resolution != nil {
				got += ": " + read.Resolution.Kind
				if read.Resolution.Kind == model.AskResolutionDeclined {
					got += " " + read.Resolution.Reason
				}
			}
			if got != want {
				t.Errorf("%s a question reads %q, want %q: %.800s", past.name, got, want, body)
			}
		}
		for _, state := range []string{"open", "answered"} {
			target := testserver.WithAsOfValue(t, "/api/v1/issues/"+project.Issue+"/asks?state="+state, past.at)
			listed := send("list the questions "+past.name, http.MethodGet, target, nil)
			for ask, reads := range map[string]string{answered: past.answered, declined: past.declined} {
				stood, _, _ := strings.Cut(reads, ":")
				if lists := strings.Contains(listed, ask); lists != (stood == state) {
					t.Errorf("GET %s lists a question that was %s: %t: %.800s", target, stood, lists, listed)
				}
			}
		}
	}
}
