//go:build testhooks

package search_test

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestTheV2SearchAtAPastTimeFindsNothingOfAProjectItsReaderMayNotSee(t *testing.T) {
	t.Parallel()
	const project, word = "ASVH", "halyard"
	w := newSearchAtCutWorldWith(t, testserver.TestServerOptions{CutStatementBound: apitest.PastTheRun}, project, "Rig the sloop", "The "+word+" plan.")
	comment := w.Comment(t, "The "+word+" is frayed.")
	cut := w.Cut(t)
	w.Fill(t, cut)
	search := func(path, login string) displaymodel.SearchResponse {
		t.Helper()
		target := testserver.WithAsOf(t, path+"?"+apitest.Keywords(word).Encode(), cut)
		response := apitest.DispatchRequest(t, w.handler, http.MethodGet, target, nil, login)
		page, err := testserver.SearchPageOf(apitest.AsOfAnswer{Status: response.Code, Header: response.Header(), Body: response.Body.Bytes()})
		if response.Code != http.StatusOK || err != nil {
			t.Fatalf("GET %s as %s: %d %s (%v), want 200", target, login, response.Code, response.Body, err)
		}
		if found := strings.Contains(response.Body.String(), comment); found != (len(page.Results) > 0) {
			t.Errorf("GET %s as %s finds the comment %t among %d hits: %s", target, login, found, len(page.Results), response.Body)
		}
		return page
	}
	if before := search("/api/v2/search-results", "bob"); len(before.Results) == 0 {
		t.Fatal("bob finds nothing of the project while it is public")
	}
	apitest.AccessWrite(t, w.database, "make "+project+" private", func(tx pgx.Tx) error {
		by, events := model.Actor{Kind: "user", ID: "alice"}, api.ServerDepsForTest(w.served).Events
		if _, _, err := access.SetOwner(t.Context(), tx, events, project, by.ID, by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, events, project, model.ProjectPrivate, by)
		return err
	})
	for login, sees := range map[string]bool{"alice": true, "bob": false} {
		old, page := search("/api/v1/search/results", login), search("/api/v2/search-results", login)
		if found := len(page.Results) > 0; found != sees || page.Total != old.Total || !reflect.DeepEqual(page.Results, old.Results) {
			t.Errorf("%s finds %d of %d hits, want those of /api/v1/search/results, %d of %d, and any at all: %t",
				login, len(page.Results), page.Total, len(old.Results), old.Total, sees)
		}
	}
}
