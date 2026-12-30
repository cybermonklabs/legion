//go:build testhooks

package issues_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAClaimRefusalNamesNoHiddenHolder(t *testing.T) {
	t.Parallel()
	const holder, title = "holder-of-the-private-project", "The private holder"
	for _, row := range []struct {
		name          string
		live, answers bool
		code          apicode.Code
	}{
		{"the holder is live", true, true, apicode.IssueClaimed},
		{"the listener does not answer", true, false, apicode.EnvoyUnavailable},
		{"no listener is configured", false, false, apicode.EnvoyUnavailable},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var options testserver.TestServerOptions
			if row.live {
				live := &apitest.LiveRegistry{}
				live.Set(holder)
				listener := apitest.ClaimListener(t, live, nil)
				if !row.answers {
					listener.Close()
				}
				options.EnvoyURL = listener.URL
			}
			rig := testserver.NewPrivateProjectRig(t, options)
			issue := rig.Issue(t, apitest.BrokerTestProject, "Work that an agent of the private project claims", nil)
			claimAsPrivateAgent(t, rig, issue, holder, title)
			rig.MakePrivate(t)
			testserver.SeedMember(t, rig.Database, rig.Deps, "carol@example.com", "full", apitest.PrivateTestProject)
			testserver.SeedMember(t, rig.Database, rig.Deps, "bob", "full", "")

			for version, method := range map[core.ApiVersion]string{core.ApiV1: http.MethodPost, core.ApiV2: http.MethodPut} {
				code, status, _ := core.CodePair(version, row.code)
				path := fmt.Sprintf("/api/v%d/issues/%s/claim", version, issue)
				for login, seesHolder := range map[string]bool{"carol@example.com": true, "bob": false} {
					response := apitest.DispatchRequest(t, rig.Handler, method, path, map[string]any{}, login)
					refusal := apitest.DecodeBody[struct {
						Claim json.RawMessage `json:"claim"`
						Code  string          `json:"code"`
						Error string          `json:"error"`
					}](t, response)
					if response.Code != status || refusal.Code != code {
						t.Fatalf("%s %s as %s: %d %s, want %d %s", method, path, login, response.Code, response.Body.String(), status, code)
					}
					parts := map[string]string{"words": refusal.Error}
					if row.answers {
						parts["claim"] = string(refusal.Claim)
					}
					for part, text := range parts {
						if named := strings.Contains(text, holder) || strings.Contains(text, title); named != seesHolder {
							t.Errorf("%s %s as %s: the refusal's %s name the holder: %t, want %t: %s", method, path, login, part, named, seesHolder, text)
						}
					}
				}
			}
		})
	}
}

func TestAContendedClaimNamesNoHiddenHolder(t *testing.T) {
	t.Parallel()
	holders := []string{"first-private-holder", "second-private-holder", "third-private-holder"}
	for login, seesHolder := range map[string]bool{"carol@example.com": true, "bob": false} {
		t.Run(login, func(t *testing.T) {
			t.Parallel()
			live := &apitest.LiveRegistry{}
			live.Set(holders...)
			lookups := make(chan int, 2*len(holders))
			var held [2]<-chan struct{}
			var releases [2]func()
			for attempt := range held {
				held[attempt], releases[attempt] = apitest.HeldUntilReleased(t)
			}
			listener := apitest.ClaimListener(t, live, func(lookup int) {
				lookups <- lookup
				if lookup <= len(held) {
					<-held[lookup-1]
				}
			})
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
			issue := rig.Issue(t, apitest.BrokerTestProject, "Work that agents of the private project claim in turn", nil)
			claimAsPrivateAgent(t, rig, issue, holders[0], holders[0])
			rig.MakePrivate(t)
			testserver.SeedMember(t, rig.Database, rig.Deps, "carol@example.com", "full", apitest.PrivateTestProject)
			testserver.SeedMember(t, rig.Database, rig.Deps, "bob", "full", "")

			path := "/api/v1/issues/" + issue + "/claim"
			contested := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				contested <- apitest.DispatchRequest(t, rig.Handler, http.MethodPost, path, map[string]any{}, login)
			}()
			for attempt, next := range holders[1:] {
				awaitLookup(t, lookups, attempt+1)
				apitest.RequireTaken(t, "release the claim", apitest.DispatchRequest(t, rig.Handler, http.MethodDelete, path, nil, apitest.BrokerTestPerson), http.StatusOK)
				claimAsPrivateAgent(t, rig, issue, next, next)
				releases[attempt]()
			}
			response := testwait.Receive(t, "the contested claim's answer once each lookup was let go", contested)
			refusal := apitest.DecodeBody[struct{ Code string }](t, response)
			if response.Code != http.StatusConflict || refusal.Code != apicode.ClaimContended.Name() {
				t.Fatalf("the contested claim answered %d %s, want %s", response.Code, response.Body, apicode.ClaimContended.Name())
			}
			for _, holder := range holders {
				if named, want := strings.Contains(response.Body.String(), holder), seesHolder && holder == holders[2]; named != want {
					t.Errorf("the refusal names %s to %s: %t, want %t: %s", holder, login, named, want, response.Body)
				}
			}
		})
	}
}

func claimAsPrivateAgent(t *testing.T, rig *testserver.PrivateProjectRig, issue, session, title string) {
	t.Helper()
	proves := apitest.LiveNamedToken(rig.Caller.Jkt)
	proves.Session, proves.Projects = session, []string{apitest.PrivateTestProject}
	rig.Broker.Says("token-of-"+session, proves)
	apitest.RequireTaken(t, "claim as "+session, rig.Serve(rig.Caller.Presenting(t, http.MethodPost, "/api/v1/issues/"+issue+"/claim",
		"token-of-"+session, map[string]any{"actor": apitest.ClaimActorBody(session, title)})), http.StatusOK)
}
