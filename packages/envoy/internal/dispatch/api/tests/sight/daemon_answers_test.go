//go:build testhooks

package sight_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAProjectsDaemonReadsTheAnswersOfItsProject(t *testing.T) {
	t.Parallel()
	reads := newHiddenIssueReads(t)
	handler, database := reads.Rig.Handler, reads.Rig.Database
	const words, other = "The answer to keep.", "SEALED"
	answered := func(project string) []string {
		issue := apitest.CreateInteractionIssue(t, handler, project, "Answered in "+project, "A spec")
		ask := apitest.CreateIssueAsk(t, handler, issue.Key, "What of "+project+"?")
		apitest.AnswerAskV2(t, handler, ask, apitest.SightOutsider, map[string]any{"text": words})
		apitest.ReviewDocument(t, handler, issue.PrimaryArtifactID, apitest.SightOutsider, "changes_requested", words)
		testserver.MakeProjectPrivate(t, database, reads.Rig.Deps, project)
		return []string{"ask=" + ask, "issue=" + issue.Key, "artifact=" + issue.PrimaryArtifactID}
	}
	const own = "CLOAKED"
	targets := map[string][]string{own: answered(own), other: answered(other)}

	caller := testserver.NewBrokerCaller(t)
	daemon, agent := testserver.LiveDaemonTokenOf(caller.Jkt, own), apitest.LiveNamedToken(caller.Jkt)
	daemon.Person, agent.Person, agent.Projects = apitest.SightOutsider, apitest.SightOutsider, []string{own}
	const daemonToken, agentToken = "the-daemon-of-the-cloaked-project", "an-outsiders-agent-that-names-it"
	reads.Rig.Broker.Says(daemonToken, daemon)
	reads.Rig.Broker.Says(agentToken, agent)
	for project, filters := range targets {
		for _, filter := range append(filters, "", "type=answer", "type=review") {
			target := "/api/v2/answers?" + filter
			for token, sees := range map[string]bool{daemonToken: project == own && strings.Contains(filter, "=") && !strings.HasPrefix(filter, "type"), agentToken: false} {
				answer := reads.Rig.Serve(caller.Presenting(t, http.MethodGet, target, token, nil))
				if sees != strings.Contains(answer.Body.String(), words) {
					t.Errorf("GET %s in %s gives the answer to %s: %t, want %t: %d %.400s", target, project, token, !sees, sees, answer.Code, answer.Body)
				}
			}
			for login, sees := range map[string]bool{"alice": strings.Contains(filter, "=") && !strings.HasPrefix(filter, "type"), apitest.SightOutsider: false} {
				answer := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, login)
				if sees != strings.Contains(answer.Body.String(), words) {
					t.Errorf("GET %s in %s gives the answer to %s: %t, want %t: %d %.400s", target, project, login, !sees, sees, answer.Code, answer.Body)
				}
			}
		}
	}
}

func TestAReadingIsKeptInTheStepThatMadeIt(t *testing.T) {
	t.Parallel()
	const agent, token = "session-of-both-0001", "foundry"
	hook := &apitest.AfterTheViewerRead{}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: hook, Settle: time.Hour})
	apitest.SeedSnapshotReader(t, rig.Database)
	apitest.SeedExec(t, rig.Database, "the agents' projects marked filled", `insert into session_projects_filled default values on conflict do nothing`)
	apitest.SeedExec(t, rig.Database, "the projects the agent worked in", `insert into session_projects (session_id, project_key) select $1, unnest($2::text[])`,
		agent, []string{apitest.BrokerTestProject, apitest.PrivateTestProject})
	issue := rig.Issue(t, apitest.BrokerTestProject, "Rebuild the quay", nil)
	ask := apitest.CreateIssueAsk(t, rig.Handler, issue, "Which way?")
	artifact := testserver.UploadProjectDocument(t, rig.Handler, apitest.BrokerTestProject, "quay.md", "# The quay\n")
	apitest.AnswerAskV2(t, rig.Handler, ask, apitest.SnapshotReader, map[string]any{"text": "The left one."})
	apitest.ReviewDocument(t, rig.Handler, artifact, apitest.SnapshotReader, "changes_requested", "Shorten it.")
	act := map[string]any{"act": model.ActorAct{Session: agent, TokenName: token}}
	apitest.SeedExec(t, rig.Database, "the answer through the agent", `update events set actor = actor || $1::jsonb where type = 'ask.answered'`, act)
	apitest.SeedExec(t, rig.Database, "the review through the agent", `update artifact_reviews set actor = actor || $1::jsonb`, act)
	testserver.AwaitBackgroundWrites(t, rig.Served)
	hook.Act = func() { apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, apitest.PrivateTestProject) }

	for _, filter := range []string{"ask=" + ask, "issue=" + issue, "artifact=" + artifact, "type=answer", "type=review"} {
		tokens := func() map[string]int {
			t.Helper()
			read := rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, "/api/v2/answers?"+filter, nil, "", ""), apitest.SnapshotReader))
			apitest.RequireTaken(t, filter, read, http.StatusOK)
			found := map[string]int{}
			for _, answer := range apitest.DecodeBody[struct{ Items []struct{ Actor model.Actor } }](t, read).Items {
				if answer.Actor.Act == nil {
					t.Fatalf("%s: an answer without its act: %.800s", filter, read.Body)
				}
				found[answer.Actor.Act.TokenName]++
			}
			return found
		}
		before := tokens()
		if before[token] == 0 || len(before) != 1 {
			t.Fatalf("%s: the acts name the tokens %v, want %s alone", filter, before, token)
		}
		hook.Ran.Store(false)
		hook.Armed.Store(true)
		if after := tokens(); !hook.Ran.Load() || after[""] != before[token] || len(after) != 1 {
			t.Errorf("%s: after the step (%t) the acts name the tokens %v, want none for %d", filter, hook.Ran.Load(), after, before[token])
		}
		apitest.AccessWrite(t, rig.Database, "as before the step", func(tx pgx.Tx) error {
			_, _, err := access.SetVisibility(t.Context(), tx, rig.Deps.Events, apitest.PrivateTestProject, model.ProjectPublic,
				model.Actor{Kind: "user", ID: apitest.BrokerTestPerson})
			return err
		})
	}
}
