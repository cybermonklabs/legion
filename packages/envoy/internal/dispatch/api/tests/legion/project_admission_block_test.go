//go:build testhooks

package legion_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestTheAdmissionBlockOfAProjectIsItsEntryInTheListOfToday(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	apitest.SeedLegionProjects(t, rig.Handler, "EMPTY", "PLAIN")
	apitest.NameLegionDaemon(t, rig.Handler, "EMPTY", "https://no-read.internal.example")
	visible := rig.Issue(t, apitest.BrokerTestProject, "Visible admission issue", map[string]any{"priority": 0})
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Hidden admission issue", map[string]any{"priority": 0})
	for _, project := range []string{apitest.BrokerTestProject, apitest.PrivateTestProject} {
		apitest.NameLegionDaemon(t, rig.Handler, project, "https://legion.internal.example")
		apitest.SeedLegionObservation(t, rig.Database, project, legion.AdmissionKey, legion.FieldAdmission,
			fmt.Sprintf(`{"cap":2,"p0Holders":2,"active":[%q,%q]}`, hidden, visible), time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC))
	}
	rig.MakePrivate(t)
	const listed, unlisted = "listed@other.example", "unlisted@other.example"
	testserver.SeedMember(t, rig.Database, rig.Deps, listed, string(model.MemberRestricted), apitest.BrokerTestProject)
	testserver.SeedMember(t, rig.Database, rig.Deps, unlisted, string(model.MemberRestricted), "")
	const readOnly, daemon = "a-read-only-token", "the-daemon-of-the-project"
	rig.Broker.Says(readOnly, apitest.ReadOnlyToken(rig.Caller.Jkt))
	rig.Broker.Says(daemon, testserver.LiveDaemonTokenOf(rig.Caller.Jkt, apitest.BrokerTestProject))

	by := func(token string) func(string) *httptest.ResponseRecorder {
		return func(path string) *httptest.ResponseRecorder { return rig.Send(t, token, http.MethodGet, path, nil) }
	}
	as := func(login string) func(string) *httptest.ResponseRecorder {
		return func(path string) *httptest.ResponseRecorder {
			request := apitest.BrokerRequest(t, http.MethodGet, path, nil, "", "")
			if login != "" {
				request = apitest.WithPerson(request, login)
			}
			return rig.Serve(request)
		}
	}
	limited := []string{"a restricted member on the list of a project", "a restricted member on no list"}
	answered := 0
	for name, ask := range map[string]func(string) *httptest.ResponseRecorder{
		"the owner": as(apitest.BrokerTestPerson), "a full member": as("mallory@example.com"), "nobody": as(""),
		"a restricted member on the list of a project": as(listed), "a restricted member on no list": as(unlisted),
		"a read-only token": by(readOnly), "the project's daemon": by(daemon), "a token of one project": by(apitest.ScopedToken),
	} {
		list := ask("/api/v2/legion/admission-blocks")
		blocks := map[string]json.RawMessage{}
		if list.Code == http.StatusOK {
			for _, entry := range apitest.DecodeBody[struct{ Projects []json.RawMessage }](t, list).Projects {
				var block struct{ Project string }
				if err := json.Unmarshal(entry, &block); err != nil {
					t.Fatal(err)
				}
				blocks[block.Project] = entry
			}
		}
		for _, project := range []string{apitest.BrokerTestProject, apitest.PrivateTestProject, "EMPTY", "PLAIN"} {
			now := ask("/api/internal/projects/" + project + "/admission-block")
			block, held := blocks[project]
			switch {
			case list.Code != http.StatusOK:
				if now.Code != list.Code || apitest.GateRefusalOf(now).Code != apitest.GateRefusalOf(list).Code {
					t.Errorf("%s reads the block of %s: %d %s, want the refusal of the list: %d %s", name, project, now.Code, now.Body.String(), list.Code, list.Body.String())
				}
			case slices.Contains(limited, name):
				apitest.RequireRefused(t, now, http.StatusForbidden, apicode.RestrictedMember.Name())
			case !held && project != "PLAIN":
				apitest.RequireRefused(t, now, http.StatusNotFound, apicode.ProjectNotFound.Name())
			case !held || project == "EMPTY":
				apitest.RequireRefused(t, now, http.StatusNotFound, apicode.AdmissionBlockNotFound.Name())
			default:
				answered++
				if now.Code != http.StatusOK || string(apitest.SameShape(t, now.Body.Bytes())) != string(apitest.SameShape(t, block)) {
					t.Errorf("%s reads the block of %s: %d %s, want its entry in the list: %s", name, project, now.Code, now.Body.String(), block)
				}
			}
		}
	}
	if answered < 4 {
		t.Errorf("%d blocks were compared, want the two of the owner and those of a full member", answered)
	}
	apitest.RequireRefused(t, as(apitest.BrokerTestPerson)("/api/internal/projects/NONE/admission-block"), http.StatusNotFound, apicode.ProjectNotFound.Name())
}
