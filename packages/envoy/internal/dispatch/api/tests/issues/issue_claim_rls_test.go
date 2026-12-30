//go:build testhooks

package issues_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func TestAClaimRefusalNamesNoHiddenHolder(t *testing.T) {
	t.Parallel()
	const holder, title, holderToken = "holder-of-the-private-project", "The private holder", "a-token-of-the-private-holder"
	for _, row := range []struct {
		name string
		live bool
		code apicode.Code
	}{
		{"the holder is live", true, apicode.IssueClaimed},
		{"no listener is configured", false, apicode.EnvoyUnavailable},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var options testserver.TestServerOptions
			if row.live {
				live := &apitest.LiveRegistry{}
				live.Set(holder)
				options.EnvoyURL = apitest.ClaimListener(t, live, nil).URL
			}
			rig := testserver.NewPrivateProjectRig(t, options)
			issue := rig.Issue(t, apitest.BrokerTestProject, "Work that an agent of the private project claims", nil)
			proves := apitest.LiveNamedToken(rig.Caller.Jkt)
			proves.Session, proves.Projects = holder, []string{apitest.PrivateTestProject}
			rig.Broker.Says(holderToken, proves)
			apitest.RequireTaken(t, "claim as the private holder", rig.Serve(rig.Caller.Presenting(t, http.MethodPost, "/api/v1/issues/"+issue+"/claim",
				holderToken, map[string]any{"actor": apitest.ClaimActorBody(holder, title)})), http.StatusOK)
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
					if row.live {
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
