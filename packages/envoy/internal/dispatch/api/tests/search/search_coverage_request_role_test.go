//go:build testhooks

package search_test

import (
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/kepttriggers"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const coverageRoute = "/api/v2/search-coverage"

func coverageCounts(t *testing.T, handler http.Handler, login string) model.SearchCoverage {
	t.Helper()
	answer := apitest.DispatchRequest(t, handler, http.MethodGet, coverageRoute, nil, login)
	apitest.RequireTaken(t, "read the search coverage as "+login, answer, http.StatusOK)
	report := apitest.DecodeBody[model.SearchCoverage](t, answer)
	for _, counts := range []*model.SearchCoverageCounts{&report.Total, &report.Kinds.Issue, &report.Kinds.DocumentBlock,
		&report.Kinds.CommentBlock, &report.Kinds.MessageBlock, &report.Kinds.AskPart} {
		if counts.OldestLackingSeconds != nil {
			counts.OldestLackingSeconds = new(int64)
		}
	}
	return report
}

func requireTheOwnersCoverage(t *testing.T, when string, owners, requests http.Handler, login string) {
	t.Helper()
	for range 5 {
		before := coverageCounts(t, owners, login)
		got := coverageCounts(t, requests, login)
		if after := coverageCounts(t, owners, login); !reflect.DeepEqual(before, after) {
			continue
		}
		if !reflect.DeepEqual(got, before) {
			t.Errorf("%s, %s reads the coverage %+v through the request role, want the owner's %+v", when, login, got, before)
		}
		return
	}
	t.Fatalf("%s, the owner's coverage changed between its two reads in each of 5 tries", when)
}

func requireNoCoverage(t *testing.T, when string, handler http.Handler, login string) {
	t.Helper()
	refused := apitest.DispatchRequest(t, handler, http.MethodGet, coverageRoute, nil, login)
	if refused.Code != http.StatusNotFound || !strings.Contains(refused.Body.String(), `"code":"NOT_FOUND"`) {
		t.Errorf("%s, %s reads the coverage: status=%d body=%s, want 404 NOT_FOUND", when, login, refused.Code, refused.Body.String())
	}
}

// TestTheSearchCoverageAnswersTheSameInEachStateOfRowSecurity: beside a request pool, with row security off, with it off
// and a member limited, and with it on, GET /api/v2/search-coverage answers each open member who sees every project what
// the route answers on the tables' owner's pool, from the older counts with every project public, and from the search
// upkeep's with HIDDEN private, which no request may read. An open member who does not see HIDDEN, and a limited member
// who sees every project, get 404, and the database role shows that the route reads the caller's access as a request.
func TestTheSearchCoverageAnswersTheSameInEachStateOfRowSecurity(t *testing.T) {
	t.Parallel()
	for _, upkeep := range []bool{false, true} {
		name := "the older counts, every project public"
		if upkeep {
			name = "the search upkeep, HIDDEN private"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			searchCoverageInEachStateOfRowSecurity(t, upkeep)
		})
	}
}

func searchCoverageInEachStateOfRowSecurity(t *testing.T, upkeep bool) {
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Admins:   []string{apitest.AccessAdmin},
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, apptest.RegisterModules),
	})
	owner := served.Deps
	owner.Requests = owner.Store
	byRule := testserver.RoutesUnderViewer(t, served, testserver.DirectServer(owner), http.MethodGet+" "+coverageRoute)
	for _, email := range []string{apitest.AccessOwner, apitest.AccessFull} {
		testserver.SeedMember(t, database, deps, email, "full", "")
	}
	f := testserver.AccessFixture{Handler: handler, Database: database, Deps: deps}
	for _, project := range []string{"SHOWN", "HIDDEN"} {
		f.Project(t, project)
	}
	readers := []string{apitest.AccessOwner, apitest.AccessFull}
	if upkeep {
		f.MakePrivate(t, "HIDDEN")
		apitest.SeedExec(t, database, "drop the kept count triggers", kepttriggers.DropSQL)
		apitest.ApplySearchUpkeep(t, database)
		readers = readers[:1]
	}
	limit := func() {
		for _, project := range []string{"SHOWN", "HIDDEN"} {
			testserver.SeedMember(t, database, deps, apitest.AccessRestricted, "restricted", project)
		}
	}
	testserver.InEachRowSecurityState(t, database, &roles, limit, func(state testserver.RowSecurityState) {
		state.RequireRole(t, "the search coverage", func() {
			for _, login := range readers {
				requireTheOwnersCoverage(t, "while "+state.Name, byRule, handler, login)
			}
		})
		if upkeep {
			state.RequireRole(t, "the search coverage", func() {
				requireNoCoverage(t, "while "+state.Name+", an open member who does not see HIDDEN", handler, apitest.AccessFull)
			})
		}
		if state.Policies {
			state.RequireRole(t, "the search coverage", func() {
				requireNoCoverage(t, "while "+state.Name+", a limited member who sees every project", handler, apitest.AccessRestricted)
			})
		}
	})
	if upkeep {
		requireNoCoverage(t, "on the tables' owner's pool, an open member who does not see HIDDEN", byRule, apitest.AccessFull)
	}
	requireNoCoverage(t, "on the tables' owner's pool, a limited member who sees every project", byRule, apitest.AccessRestricted)
}
