//go:build testhooks

package search_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveSearch "github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A restricted member's search without a project reads each kind through its own index, and one that
// names projects with as many rows as the wide read takes reads the shared index.
func restrictedReader(projects ...string) depthReader {
	return depthReader{name: hiddenRowsRestrictedReader, wideRows: 1, targets: func(query, suffix string) []depthTarget {
		var targets []depthTarget
		for _, route := range []string{"/api/v1/search", "/api/v1/search/results", "/api/v2/search-results"} {
			every := fmt.Sprintf("%s?q=%s%s&limit=%d", route, query, suffix, apiMoveSearch.SearchMaxLimitForTest)
			targets = append(targets, depthTarget{every, hiddenRowsNarrow})
			if len(projects) > 1 && route != "/api/v2/search-results" {
				continue
			}
			for _, project := range projects {
				every += "&project=" + project
			}
			targets = append(targets, depthTarget{every, hiddenRowsWide})
		}
		return targets
	}}
}

func TestSwitchHiddenRowsTakeNoPlaceInARestrictedMembersKeywordDepth(t *testing.T) {
	t.Parallel()
	crowd := depthsOfLists[oneList].crowd
	filled := depthFilled(t, fmt.Sprintf("the depth fixture of a restricted member with REVK's readable crowd of %d", crowd),
		func(t *testing.T, handler http.Handler, database *store.Store, deps core.Deps) {
			relay := apitest.CreateInteractionIssue(t, handler, "REVK", hiddenRowsRelayTitle, "").Key
			seedDepthCrowd(t, database, relay, "relay")
			testserver.MakeProjectPrivate(t, database, deps, "REVK")
			testserver.SeedMember(t, database, deps, hiddenRowsRestrictedReader, "restricted", "HOME")
			testserver.SeedMember(t, database, deps, hiddenRowsRestrictedReader, "restricted", "REVK")
		})
	relayCrowd := func(w *depthWorld, t *testing.T) []string {
		return w.comments(t, `select 'comment ' || c.id::text from comments c join issues i on i.key = c.issue_key where i.project_key = 'REVK' and strpos(c.body, 'relay') > 0`)
	}
	runDepthWalk(t, filled, []depthStep{
		{name: "add PRIV's crowd", crowds: []string{"PRIV", "REVK"}, fixture: func(w *depthWorld, t *testing.T) { w.hide(w.postCrowd(t, "PRIV", "private")) }},
		{name: "change their text", crowds: []string{"PRIV", "REVK"}, fixture: func(w *depthWorld, t *testing.T) { w.changeCrowd(t, "private") }},
		{name: "take REVK away from the reader", below: true, crowds: []string{"PRIV", "REVK"},
			fixture: func(w *depthWorld, t *testing.T) {
				apitest.AccessWrite(t, w.database, "take the reader from REVK's access list", func(tx pgx.Tx) error {
					_, _, err := access.RemovePrincipal(t.Context(), tx, w.deps.Events, "REVK", access.PrincipalPerson, hiddenRowsRestrictedReader, model.Actor{Kind: "user", ID: "alice"})
					return err
				})
				w.hide(relayCrowd(w, t))
			},
			twin: func(w *depthWorld, t *testing.T) { w.deleteCrowd(t, relayCrowd(w, t)) }},
		{name: "delete PRIV's crowd", crowds: []string{"REVK"}, fixture: func(w *depthWorld, t *testing.T) { w.deleteCrowd(t, w.crowd["private"]) }},
	}, oneList, restrictedReader("HOME", "REVK"))
}

func TestSwitchHiddenRowsChangeNoCountPastARestrictedMembersKeywordDepth(t *testing.T) {
	t.Parallel()
	shipped := pastDepthFilled(t, depthsOfLists[oneList].past)
	reader := restrictedReader("HOME")
	world := func(side string) *depthWorld {
		w := depthWorldOn(t, side, storetest.OpenFilled(t, shipped), testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{KeywordListWideRows: reader.wideRows}}, oneList)
		testserver.SeedMember(t, w.database, w.deps, hiddenRowsRestrictedReader, "restricted", "HOME")
		w.reader = reader
		return w
	}
	hiddenRowsChangeNoCountOf(t, world("fixture"), world("twin"), oneList)
}

func TestSwitchTheCountCapCountsOnlyRowsARestrictedMemberMayRead(t *testing.T) {
	t.Parallel()
	testserver.WithMeaningVectorArms(t, func(t *testing.T, options testserver.TestServerOptions) {
		options.SearchOneKeywordList, options.SearchOneListRestricted = true, true
		requireTheCountCapOf(t, options, oneList, restrictedReader("HOME"))
	})
}
