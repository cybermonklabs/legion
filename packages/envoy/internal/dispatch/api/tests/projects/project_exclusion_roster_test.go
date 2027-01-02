//go:build testhooks

package projects_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func TestProjectExclusionRosterAdmitsOnlyTheProjectReader(t *testing.T) {
	t.Parallel()
	for _, prefix := range []string{"/api/v2", core.InternalPrefix} {
		t.Run(prefix, func(t *testing.T) {
			t.Parallel()
			requireOnlyTheRosterReader(t, prefix)
		})
	}
}

func requireOnlyTheRosterReader(t *testing.T, prefix string) {
	t.Helper()
	const service = "receipt-worker"
	target := prefix + "/projects/ACME/exclusion-roster"
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		ExclusionRosterReaders: map[string]string{"ACME": service},
	})
	apitest.CreateTestProject(t, rig.Handler, "ACME", "OTHER")
	apitest.SeedExec(t, rig.Database, "explicit members", `
		insert into people (email, member_kind) values
			('owner@example.org', 'full'), ('group@example.org', 'full'), ('restricted@example.org', 'restricted'), ('bystander@example.org', 'full');
		update projects set name = 'Acme Work', owner = 'owner@example.org' where key = 'ACME';
		update projects set name = 'Outside scope' where key = 'OTHER';
		insert into access_groups (name, owner) values ('acme-crew', 'owner@example.org');
		insert into access_group_members (group_name, person) values ('acme-crew', 'group@example.org'), ('acme-crew', 'restricted@example.org');
		insert into project_access (project_key, principal_kind, principal, added_by) values
			('ACME', 'person', 'guest@example.org', '{"kind":"user","id":"owner@example.org"}'),
			('ACME', 'group', 'acme-crew', '{"kind":"user","id":"owner@example.org"}');`)
	type refusal struct {
		status int
		code   apicode.Code
	}
	notReader, unseen := refusal{http.StatusForbidden, apicode.ServiceCallerRequired}, refusal{http.StatusNotFound, apicode.ProjectNotFound}
	for visibility, unlisted := range map[string]refusal{"public": notReader, "private": unseen} {
		apitest.SeedExec(t, rig.Database, "make both projects "+visibility, `update projects set visibility = $1 where key in ('ACME', 'OTHER')`, visibility)
		for _, tc := range []struct {
			name, path, service, session string
			want                         int
			code                         apicode.Code
		}{
			{"listed reader", target, service, service, http.StatusOK, apicode.Code{}},
			{"other project", prefix + "/projects/OTHER/exclusion-roster", service, service, unlisted.status, unlisted.code},
			{"other service", target, "other-worker", service, unlisted.status, unlisted.code},
			{"other session", target, service, "other-session", unlisted.status, unlisted.code},
			{"wrong requested session", target + "?session=other-session", service, service, http.StatusForbidden, apicode.ActorSessionMismatch},
		} {
			t.Run(visibility+", "+tc.name, func(t *testing.T) {
				caller := testserver.NewBrokerCaller(t)
				answer := apitest.ReadOnlyToken(caller.Jkt)
				answer.Service, answer.Session = tc.service, tc.session
				token := "return-roster-" + visibility + "-" + strings.ReplaceAll(tc.name, " ", "-")
				rig.Broker.Says(token, answer)
				got := rig.Serve(caller.Presenting(t, http.MethodGet, tc.path, token, nil))
				if got.Code != tc.want {
					t.Fatalf("status %d: %s; want %d", got.Code, got.Body, tc.want)
				}
				if cached := got.Header().Get("Cache-Control"); tc.want == http.StatusOK && cached != "no-store" {
					t.Errorf("the roster has Cache-Control %q, want no-store", cached)
				}
				if tc.want == http.StatusOK {
					body := apitest.DecodeBody[struct {
						Project, Name string
						Emails        []string
					}](t, got)
					if body.Project != "ACME" || body.Name != "Acme Work" || !slices.Equal(body.Emails, []string{"group@example.org", "guest@example.org", "owner@example.org", "restricted@example.org"}) {
						t.Fatalf("wrong roster: %+v", body)
					}
				} else if code, _ := testserver.RefusalOf(t, got); code != tc.code.Name() || strings.Contains(got.Body.String(), "@example.org") || strings.Contains(got.Body.String(), "Outside scope") {
					t.Fatalf("refusal names protected data or has wrong code: %s", got.Body)
				}
			})
		}
		for person, want := range map[string]refusal{"group@example.org": notReader, "restricted@example.org": {http.StatusForbidden, apicode.RestrictedMember}} {
			got := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, target, nil, person)
			if code, _ := testserver.RefusalOf(t, got); got.Code != want.status || code != want.code.Name() || strings.Contains(got.Body.String(), "Acme Work") {
				t.Errorf("%s reads the %s project's roster: %d %s, want %d %s", person, visibility, got.Code, got.Body, want.status, want.code.Name())
			}
		}
		caller := testserver.NewBrokerCaller(t)
		agent := apitest.PersonScopedTokenAnswer(caller.Jkt)
		agent.Person, agent.Projects = "group@example.org", []string{"OTHER"}
		token := "return-agent-of-another-project-while-" + visibility
		rig.Broker.Says(token, agent)
		for who, read := range map[string]func(path string) *httptest.ResponseRecorder{
			"a full member who is not on the list": func(path string) *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, "bystander@example.org")
			},
			"a listed member's agent whose token names another project": func(path string) *httptest.ResponseRecorder {
				return rig.Serve(caller.Presenting(t, http.MethodGet, path, token, nil))
			},
		} {
			got, missing := read(target), read(prefix+"/projects/NONE/exclusion-roster")
			if code, _ := testserver.RefusalOf(t, got); got.Code != unlisted.status || code != unlisted.code.Name() || strings.Contains(got.Body.String(), "Acme Work") {
				t.Errorf("%s reads the %s project's roster: %d %s, want %d %s", who, visibility, got.Code, got.Body, unlisted.status, unlisted.code.Name())
			}
			if got.Code != missing.Code || got.Body.String() != missing.Body.String() || got.Header().Get("Content-Type") != missing.Header().Get("Content-Type") {
				t.Errorf("%s reads the %s project's roster as %d %s, want what a missing project answers, %d %s", who, visibility, got.Code, got.Body, missing.Code, missing.Body)
			}
		}
	}
}
