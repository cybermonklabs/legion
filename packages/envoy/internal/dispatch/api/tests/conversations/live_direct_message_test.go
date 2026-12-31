//go:build testhooks

package conversations_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestADirectMessageWithAPublicProjectsAgentArrivesWhileAnotherProjectIsPrivate(t *testing.T) {
	t.Parallel()
	live := true
	var sent []map[string]any
	listener := apitest.SessionListener(t, &live, &sent)
	testcleanup.Add(t, listener.Close)
	rig := newLostProjectRigOn(t, storetest.Open(t), false, testserver.TestServerOptions{EnvoyURL: listener.URL}, nil)
	testserver.SeedMember(t, rig.Database, *api.ServerDepsForTest(rig.Served), carol, "full", "OPEN")
	apitest.RequireTaken(t, "the agent's comment in the public project", apitest.BearerRequest(t, rig.Handler, http.MethodPost,
		"/api/v1/issues/"+rig.public+"/comments", map[string]any{"body": "Done.", "actor": map[string]any{"kind": "session", "id": "s1"}}), http.StatusCreated)
	apitest.SeedExec(t, rig.Database, "tie the agent to "+carol, `insert into session_owners (session_id, login) values ('s1', $1)`, carol)
	rig.hideVault(t)

	page := rig.open(t, carol)
	page.subscribe(t, nil)
	message := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/agents/s1/messages", map[string]any{"body": "How is it going?", "delivery": "btw"}, carol)
	apitest.RequireTaken(t, carol+"'s message to the agent", message, http.StatusCreated)
	page.through(t, apitest.SeedEvents(t, rig.Database, rig.public, 1, 0))
	if !slices.ContainsFunc(page.events, func(event apitest.FeedEvent) bool { return event.Type == "message.created" }) {
		t.Errorf("%s's open page got the events %+v, want the new message to the agent among them", carol, page.events)
	}
}
