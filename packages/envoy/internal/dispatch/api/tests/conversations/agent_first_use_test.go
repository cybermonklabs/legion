//go:build testhooks

package conversations_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAnAgentsFirstRequestInAProjectReachesTheOpenPages(t *testing.T) {
	t.Parallel()
	const before = `{"kind":"status","n":1}`
	comment := func(t *testing.T, rig *privacyRig, call liveCaller) {
		t.Helper()
		response := httptest.NewRecorder()
		rig.Handler.ServeHTTP(response, call(t, http.MethodPost, "/api/v1/issues/"+rig.vault+"/comments", map[string]any{"body": vaultWords}))
		apitest.WantStatus(t, "the agent's first comment in VAULT", response, http.StatusCreated)
	}
	for _, tc := range []struct {
		name   string
		caller func(*testing.T, *privacyRig) liveCaller
	}{
		{"with a login of the project", func(t *testing.T, rig *privacyRig) liveCaller {
			return rig.agentCaller(t, openAgent, bob, "VAULT")
		}},
		{"with a personal token that lists the project", func(t *testing.T, rig *privacyRig) liveCaller {
			token := apitest.MintListingToken(t, rig.Handler, bob, "VAULT", []string{"VAULT"})
			return func(t *testing.T, method, path string, body any) *http.Request {
				body.(map[string]any)["actor"] = map[string]any{"kind": "session", "id": openAgent}
				return apitest.BrokerRequest(t, method, path, body, "Bearer "+token, "")
			}
		}},
	} {
		for _, announced := range []bool{true, false} {
			name := tc.name + "/announced"
			if !announced {
				name = tc.name + "/control without the trigger"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				rig := newPrivacyRig(t, nil, false)
				call := tc.caller(t, rig)
				if !announced {
					apitest.SeedExec(t, rig.Database, "announce no use", `alter table agent_sessions disable trigger agent_sessions_access_changed`)
				}
				client := rig.DialBuild(t, "dev", apitest.AsUser(carol))
				rig.openAgentView(t, client, openAgent)
				page := rig.open(t, carol)
				page.subscribe(t, nil)
				page.forget()
				rig.source.Publish(openAgent, agentstream.Frame(before))
				if got := client.AgentFrame(t, "agent", apiaccess.AgentEventFrameForTest); got != before {
					t.Fatalf("the frame before the first use = %s, want %s", got, before)
				}
				epoch := api.ServerSocketAccessForTest(rig.Served).Epoch()
				comment(t, rig, call)
				var pairs []string
				if err := rig.Database.Pool.QueryRow(t.Context(), `select target_project_keys from agent_sessions where id = $1`, openAgent).Scan(&pairs); err != nil || !slices.Contains(pairs, "VAULT") {
					t.Fatalf("the agent's row lists %v, %v, want VAULT in it", pairs, err)
				}
				if !announced {
					testwait.Quiet(t, "the end of what the open pages hold", epoch, time.Second, "no state shows a notice that is never sent")
					rig.source.Publish(openAgent, agentstream.Frame(vaultFrame))
					if got := client.AgentFrame(t, "agent", apiaccess.AgentEventFrameForTest); got != vaultFrame {
						t.Fatalf("without the trigger carol's page got %s, want the frame that the rule forbids", got)
					}
					return
				}
				testwait.Receive(t, "the end of what the open pages hold", epoch)
				apitest.WaitUntil(t, "the view to leave the agent's frames", func() bool { return rig.source.Viewers(openAgent) == 0 })
				rig.source.Publish(openAgent, agentstream.Frame(vaultFrame))
				if reason := client.EndedAs(t, "agent"); reason != apiaccess.LiveEndedBehindForTest {
					t.Errorf("the view ended as %q, want %q", reason, apiaccess.LiveEndedBehindForTest)
				}
				last := apitest.SeedEvents(t, rig.Database, rig.public, 1, 0)
				if got := page.through(t, last); !slices.Equal(got, []int64{last}) || page.names("VAULT") || page.names(vaultWords) || page.names(openAgent) {
					t.Errorf("carol's feed got the events %v, and names VAULT %t, the words %t, the agent %t; want only %d",
						got, page.names("VAULT"), page.names(vaultWords), page.names(openAgent), last)
				}
			})
		}
	}
}
