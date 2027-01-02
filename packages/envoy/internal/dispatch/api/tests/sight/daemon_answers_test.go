//go:build testhooks

package sight_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

func TestAProjectsDaemonReadsTheAnswersOfItsProject(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
	const own, other, words = "CLOAKED", "SEALED", "The answer to keep."
	reviewed := func(project string) string {
		issue := apitest.CreateInteractionIssue(t, rig.Handler, project, "Answered in "+project, "A spec")
		apitest.ReviewDocument(t, rig.Handler, issue.PrimaryArtifactID, apitest.SightOutsider, "changes_requested", words)
		testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, project)
		return issue.PrimaryArtifactID
	}
	artifacts := map[string]string{own: reviewed(own), other: reviewed(other)}

	caller := testserver.NewBrokerCaller(t)
	daemon, agent := testserver.LiveDaemonTokenOf(caller.Jkt, own), apitest.LiveNamedToken(caller.Jkt)
	daemon.Person, agent.Person, agent.Projects = apitest.SightOutsider, apitest.SightOutsider, []string{own}
	const daemonToken, agentToken = "the-daemon-of-the-cloaked-project", "an-outsiders-agent-that-names-it"
	rig.Broker.Says(daemonToken, daemon)
	rig.Broker.Says(agentToken, agent)
	for project, artifact := range artifacts {
		target := "/api/v2/answers?sort=-event_seq&artifact=" + artifact
		for token, sees := range map[string]bool{daemonToken: project == own, agentToken: false} {
			answer := rig.Serve(caller.Presenting(t, http.MethodGet, target, token, nil))
			if sees != (answer.Code == http.StatusOK && strings.Contains(answer.Body.String(), words)) || !sees && answer.Code != http.StatusNotFound {
				t.Errorf("GET %s in %s by %s: %d %.400s, want the answer: %t", target, project, token, answer.Code, answer.Body, sees)
			}
		}
	}
}
