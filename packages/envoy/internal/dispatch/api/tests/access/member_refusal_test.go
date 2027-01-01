//go:build testhooks

package access_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestTheMemberRefusalTellsAnAdministratorNothingOfHiddenProjects(t *testing.T) {
	t.Parallel()
	const hidden = "one or more projects you do not see"
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Admins: []string{apitest.AccessAdmin}})
	f := testserver.AccessFixture{Handler: handler, Database: database, Deps: deps}
	testserver.SeedMember(t, database, deps, apitest.AccessAdmin, "full", "")
	testserver.SeedMember(t, database, deps, apitest.AccessOwner, "full", "")
	storetest.TurnRowSecurityOn(t, database)
	refusal := func() string {
		t.Helper()
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatalf("begin the change of the owner's kind: %v", err)
		}
		defer tx.Rollback(t.Context())
		_, err = access.SetMemberKind(t.Context(), tx, apitest.AccessOwner, model.MemberRestricted)
		var owns *access.MemberOwns
		if !errors.As(err, &owns) {
			t.Fatalf("make the owner restricted: %v, want the refusal of a member who owns projects", err)
		}
		mounted := context.WithValue(t.Context(), core.MountKey{}, &core.Mount{Version: core.ApiV2})
		request := core.AdmitCaller(httptest.NewRequestWithContext(mounted, http.MethodPut, "/api/v2/members/"+apitest.AccessOwner, nil),
			core.ResolvedCaller{Actor: model.BrowserActor(apitest.AccessAdmin), Human: true})
		response := httptest.NewRecorder()
		api.ServerWriteMemberOwnsForTest(served, response, request, owns)
		apitest.WantAccess(t, "the refusal of a member who owns projects", response, http.StatusConflict, apicode.MemberOwns)
		return response.Body.String()
	}
	f.Project(t, "HIDDEN")
	f.MakePrivate(t, "HIDDEN")
	one := refusal()
	f.Project(t, "SECRET")
	f.MakePrivate(t, "SECRET")
	two := refusal()
	f.Project(t, "OPEN")
	beside := refusal()
	if one != two {
		t.Errorf("the answer tells one hidden project from two:\n%s\n%s", one, two)
	}
	for _, answer := range []string{one, two, beside} {
		if !strings.Contains(answer, hidden) || strings.Contains(answer, "HIDDEN") || strings.Contains(answer, "SECRET") {
			t.Errorf("the answer must say of the hidden projects only that there are some: %s", answer)
		}
	}
	if !strings.Contains(beside, "the projects OPEN and "+hidden) {
		t.Errorf("the answer must name the project that the administrator sees beside the hidden ones: %s", beside)
	}
}
