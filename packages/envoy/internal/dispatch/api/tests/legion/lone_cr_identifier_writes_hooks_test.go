//go:build testhooks

package legion_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/agentstream"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/conversations"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestSessionAndGateIdentifierWritesWarnOfALoneCR(t *testing.T) {
	t.Parallel()
	stream := agentstream.NewMemory()
	listener := apitest.NewQueueingListener(t, map[string]apitest.FakeSession{apitest.InterruptTestSession: {Title: "stop target", Capabilities: []string{"steer"}}})
	rig := testserver.NewControllerAPIRig(t, testserver.TestServerOptions{AgentStream: stream, EnvoyURL: listener.Url, Relay: true})
	handler, database := rig.Handler, rig.Database
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		t.Run(prefix+" turn_id", func(t *testing.T) {
			for _, sent := range identifierForms("turn-plain") {
				message := testserver.SendWithdrawalMessage(t, handler, "", apitest.InterruptTestSession)
				apitest.SetStopped(t, stream, apitest.InterruptTestSession, message.ID)
				response := apitest.DispatchRequest(t, handler, http.MethodPost, prefix+apitest.InterruptTestPath, conversations.AgentInterruptInputForTest{TurnID: sent}, "alice")
				apitest.WantStatus(t, "interrupt", response, http.StatusOK)
				if got := apitest.StoredText(t, database, "the withdrawal's turn", `select payload->>'turn_id' from events where type = 'message.withdrawn' and payload->>'message_id' = $1`, message.ID); got != sent {
					t.Errorf("turn = %q, want %q", got, sent)
				}
			}
		})
		t.Run(prefix+" artifact_id", func(t *testing.T) {
			project := map[string]string{"/api/v1": "CGA", "/api/v2": "CGB"}[prefix]
			created := apitest.CreateInteractionIssue(t, handler, project, "A gate's identifiers", "A spec\n")
			for _, sent := range identifierForms(created.PrimaryArtifactID) {
				before := apitest.EventCount(t, database, created.Key)
				gates := []map[string]any{{"step": model.GatedStepSpec, "artifact_id": sent}}
				var response *httptest.ResponseRecorder
				if prefix == "/api/v1" {
					response = apitest.PublishDesignGatesResponse(t, handler, created.Key, map[string]any{"gates": gates, "actor": apitest.SessionActor()})
				} else {
					response = apitest.DispatchRequest(t, handler, http.MethodPatch, prefix+"/issues/"+created.Key, map[string]any{"design_gates": gates}, "alice")
				}
				apitest.WantStatus(t, "publish gate", response, http.StatusOK)
				if got := apitest.StoredText(t, database, "the gate's document", `select artifact_id from design_gates where issue = $1 and step = $2`, created.Key, model.GatedStepSpec); got != sent {
					t.Errorf("artifact_id = %q, want %q", got, sent)
				}
				if apitest.EventCount(t, database, created.Key) != before {
					t.Fatal("a gate publish appended an event")
				}
			}
		})
		t.Run(prefix+" controller session", func(t *testing.T) {
			project := map[string]string{"/api/v1": apitest.BrokerTestProject, "/api/v2": apitest.OtherControllerProject}[prefix]
			for index, sent := range identifierForms("controller-plain") {
				before := apitest.StoredText(t, database, "the controller", `select coalesce((select coalesce(session, '') || '|' || coalesce(published_session, '') from project_controllers where project_key = $1), '')`, project)
				events := rig.ControllerChanges(t, project)
				response := rig.Send(t, "daemon-"+project, http.MethodPut, prefix+"/projects/"+project+"/controller", map[string]any{"session": sent, "revision": index + 1})
				want := sent + "|" + sent
				if strings.TrimSpace(sent) != sent {
					apitest.ExpectRefusal(t, "the existing controller trim check", response, http.StatusBadRequest, "INVALID_PROJECT")
					want = before
					if rig.ControllerChanges(t, project) != events {
						t.Fatal("an invalid controller appended an event")
					}
				} else {
					apitest.WantStatus(t, "controller", response, http.StatusOK)
					if got := apitest.StoredText(t, database, "the controller event", `select payload->>'session' from events where project_key = $1 and type = 'project.controller_changed' order by id desc limit 1`, project); got != sent {
						t.Errorf("event session = %q, want %q", got, sent)
					}
				}
				if got := apitest.StoredText(t, database, "the controller", `select coalesce((select coalesce(session, '') || '|' || coalesce(published_session, '') from project_controllers where project_key = $1), '')`, project); got != want {
					t.Errorf("controller = %q, want %q", got, want)
				}
			}
		})
	}
}
