//go:build testhooks

package issues_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestProjectExclusionRosterAdmitsOnlyTheProjectReader(t *testing.T) {
	t.Parallel()
	const service = "receipt-worker"
	const target = "/api/v2/projects/ACME/exclusion-roster"
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		ExclusionRosterReaders: map[string]string{"ACME": service},
	})
	apitest.CreateTestProject(t, rig.Handler, "ACME", "OTHER")
	apitest.SeedExec(t, rig.Database, "explicit members", `
		insert into people (email, member_kind) values
			('owner@example.org', 'full'), ('group@example.org', 'full'), ('restricted@example.org', 'restricted');
		update projects set name = 'Acme Work', owner = 'owner@example.org' where key = 'ACME';
		update projects set name = 'Outside scope' where key = 'OTHER';
		insert into access_groups (name, owner) values ('acme-crew', 'owner@example.org');
		insert into access_group_members (group_name, person) values ('acme-crew', 'group@example.org'), ('acme-crew', 'restricted@example.org');
		insert into project_access (project_key, principal_kind, principal, added_by) values
			('ACME', 'person', 'guest@example.org', '{"kind":"user","id":"owner@example.org"}'),
			('ACME', 'group', 'acme-crew', '{"kind":"user","id":"owner@example.org"}');`)
	for _, tc := range []struct {
		name, path, service, session string
		want                         int
		code                         apicode.Code
	}{
		{"listed reader", target, service, service, http.StatusOK, apicode.Code{}},
		{"other project", "/api/v2/projects/OTHER/exclusion-roster", service, service, http.StatusForbidden, apicode.ServiceCallerRequired},
		{"other service", target, "other-worker", service, http.StatusForbidden, apicode.ServiceCallerRequired},
		{"other session", target, service, "other-session", http.StatusForbidden, apicode.ServiceCallerRequired},
		{"wrong requested session", target + "?session=other-session", service, service, http.StatusForbidden, apicode.ActorSessionMismatch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			caller := testserver.NewBrokerCaller(t)
			answer := apitest.ReadOnlyToken(caller.Jkt)
			answer.Service, answer.Session = tc.service, tc.session
			token := "return-roster-" + strings.ReplaceAll(tc.name, " ", "-")
			rig.Broker.Says(token, answer)
			got := rig.Serve(caller.Presenting(t, http.MethodGet, tc.path, token, nil))
			if got.Code != tc.want {
				t.Fatalf("status %d: %s; want %d", got.Code, got.Body, tc.want)
			}
			if tc.want == http.StatusOK {
				body := apitest.DecodeBody[struct {
					Project, Name string
					Emails        []string
				}](t, got)
				if body.Project != "ACME" || body.Name != "Acme Work" || !slices.Equal(body.Emails, []string{"group@example.org", "guest@example.org", "owner@example.org"}) {
					t.Fatalf("wrong roster: %+v", body)
				}
			} else if code, _ := testserver.RefusalOf(t, got); code != tc.code.Name() || strings.Contains(got.Body.String(), "@example.org") || strings.Contains(got.Body.String(), "Outside scope") {
				t.Fatalf("refusal names protected data or has wrong code: %s", got.Body)
			}
		})
	}
}

// A private project's own service reads the same roster as while the project is public. Another project's service gets
// one refusal for both, and a project that does not exist is not found for the service that is configured for it.
func TestProjectExclusionRosterOfAPrivateProject(t *testing.T) {
	t.Parallel()
	const service, otherService, owner = "receipt-worker", "other-worker", "owner@example.org"
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		ExclusionRosterReaders: map[string]string{"ACME": service, "ABSENT": service, "OTHER": otherService},
	})
	apitest.CreateTestProject(t, rig.Handler, "ACME", "OTHER")
	apitest.SeedExec(t, rig.Database, "ACME's owner and guest", `
		insert into people (email, member_kind) values ('owner@example.org', 'full');
		update projects set name = 'Acme Work', owner = 'owner@example.org' where key = 'ACME';
		insert into project_access (project_key, principal_kind, principal, added_by) values
			('ACME', 'person', 'guest@example.org', '{"kind":"user","id":"owner@example.org"}');`)
	read := func(project, reader string) *httptest.ResponseRecorder {
		t.Helper()
		caller := testserver.NewBrokerCaller(t)
		answer := apitest.ReadOnlyToken(caller.Jkt)
		answer.Service, answer.Session = reader, reader
		token := "roster-" + uuid.NewString()
		rig.Broker.Says(token, answer)
		return rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v2/projects/"+project+"/exclusion-roster", token, nil))
	}

	public, refused := read("ACME", service), read("ACME", otherService)
	apitest.RequireTaken(t, "ACME's service while ACME is public", public, http.StatusOK)
	if body := public.Body.String(); !strings.Contains(body, "Acme Work") || !strings.Contains(body, owner) || !strings.Contains(body, "guest@example.org") {
		t.Fatalf("ACME's roster while it is public leaves out its name or a member: %s", body)
	}
	apitest.RequireTaken(t, "another project's service while ACME is public", refused, http.StatusForbidden)

	apitest.MakeProjectPrivateTo(t, rig.Database, rig.Deps.Events, "ACME", owner)
	for reader, want := range map[string]*httptest.ResponseRecorder{service: public, otherService: refused} {
		if got := read("ACME", reader); got.Code != want.Code || got.Body.String() != want.Body.String() {
			t.Errorf("%s reads private ACME: %d %s; want %d %s as while it was public", reader, got.Code, got.Body, want.Code, want.Body)
		}
	}
	apitest.WantAccess(t, "the service of a project that does not exist", read("ABSENT", service), http.StatusNotFound, apicode.ProjectNotFound)
}
