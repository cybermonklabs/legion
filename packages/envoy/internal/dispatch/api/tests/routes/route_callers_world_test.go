//go:build testhooks

package routes_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var callerServers = []callerfixture.CallerServer{{}, {Hooks: true}, {IssueCreateScope: true}, {Public: true}}

func callerServerIssueCreateScopeSetting(s callerfixture.CallerServer) string {
	if s.IssueCreateScope {
		return "on"
	}
	return ""
}

func callerServerProjectsSetting(s callerfixture.CallerServer) string {
	if s.Public {
		return "public"
	}
	return ""
}

func callerServerSends(s callerfixture.CallerServer, mount callerfixture.CallerMount) bool {
	return mount.Hook == s.Hooks && (!s.IssueCreateScope || slices.Contains(callerfixture.CallerIssueCreateMounts, mount.Name()) ||
		mount.Name() == "POST /api/v2/projects/{key}/legion-outages" || mount.Name() == "POST /api/internal/projects/{key}/outages")
}

var _ identity.PrincipalIdentity = (*callerfixture.CallerIdentity)(nil)

func TestASessionThatASweepPlacedIsPutBackWhereItStood(t *testing.T) {
	w := &callerfixture.CallerWorld{Database: storetest.Open(t)}
	for _, project := range []string{"STOOD", "SWEPT"} {
		apitest.SeedExec(t, w.Database, "the project "+project, `insert into projects (key, name, default_assignee) values ($1, $1, 'alice')`, project)
	}
	apitest.SeedExec(t, w.Database, "place the session", `insert into session_projects (session_id, project_key) values ('placed', 'STOOD')`)
	state := func() []string {
		return w.Strings(t, `
			select 'in ' || project_key from session_projects union all select 'tied to ' || login from session_owners
			union all select 'the pairs are filled' from session_projects_filled order by 1`)
	}
	before := state()
	putBack := w.SessionPlace(t, "placed")
	w.PlaceSession(t, "placed", "SWEPT")
	if swept := state(); !slices.Contains(swept, "in SWEPT") || slices.Contains(swept, "in STOOD") {
		t.Fatalf("a placed session leaves %q, want it in SWEPT alone", swept)
	}
	putBack()
	if after := state(); !slices.Equal(after, before) {
		t.Errorf("a session put back leaves %q, want %q as before", after, before)
	}
}
