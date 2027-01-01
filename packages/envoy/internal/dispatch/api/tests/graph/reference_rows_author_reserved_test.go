//go:build testhooks

package graph_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
)

// A lens and a constraint of an issue of a public project, each written through its route and
// reserved by its author for herself, are part_of rows of the issue's pages and of its count, on
// both surfaces, for her alone: another full member of the project reads the pages and the count
// without those two rows, and with the rows of the lens and the constraint of the issue that
// nobody reserved.
func TestReferencedByPagesAndCountLeaveOutALensAndAConstraintTheirAuthorReserved(t *testing.T) {
	t.Parallel()
	handler, database, deps, reference := referenceRowsParentFixture(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, database, deps, "bob", "full", "")
	issue := strings.TrimPrefix(reference, "dispatch://")

	type standing struct{ row, visibility string }
	var standings []standing
	for _, visibility := range []string{graphstore.VisibilityProject, graphstore.VisibilityAuthor} {
		lens := map[string]any{"kind": graphstore.LensKindPreMortem, "on": reference}
		constraint := map[string]any{"standard": "Every write is idempotent.", "reference": "The design rule"}
		if visibility == graphstore.VisibilityAuthor {
			lens["visibility"], constraint["visibility"] = visibility, visibility
		}
		for _, write := range []struct {
			kind, target string
			body         map[string]any
		}{
			{graphstore.KindLens, apitest.NodeRoutes{}.Lenses(issue), lens},
			{graphstore.KindConstraint, "/api/v1/issues/" + issue + "/constraints", constraint},
		} {
			what := "POST " + write.target + ", alice's " + visibility + " " + write.kind + " of the issue"
			response := apitest.WantStatus(t, what, apitest.DispatchRequest(t, handler, http.MethodPost, write.target, write.body, "alice"), http.StatusCreated)
			written := apitest.DecodeBody[struct {
				ID         string `json:"id"`
				Visibility string `json:"visibility"`
			}](t, response)
			if written.Visibility != visibility {
				t.Fatalf("%s answers the visibility %q: %s", what, written.Visibility, response.Body.String())
			}
			standings = append(standings, standing{graphstore.TuplePartOf + " " + write.kind + "/" + written.ID, visibility})
		}
	}

	read := func(login, surface string) ([]string, int) {
		t.Helper()
		reader := referenceRowsPerson(handler, login, login == "alice")
		query := apitest.ReferenceRowsQuery(reference, surface)
		var rows []string
		for _, page := range readReferenceRowsPages(t, reader, query, 0) {
			for _, edge := range decodeReferenceRowsEdges(t, page.Items) {
				rows = append(rows, edge.name())
			}
		}
		target := "/api/v2/reference-row-count?" + query.Encode()
		response := reader.get(t, target)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s as %s: status=%d body=%s", target, login, response.Code, response.Body.String())
		}
		count := apitest.DecodeBody[graph.ReferencedByCountV2ForTest](t, response).Count
		if count != len(rows) {
			t.Errorf("%s's %s count is %d; %s's %s pages hold %d rows: %s", login, surface, count, login, surface, len(rows), strings.Join(rows, ", "))
		}
		return rows, count
	}
	for _, surface := range []string{"header", "details"} {
		aliceRows, aliceCount := read("alice", surface)
		bobRows, bobCount := read("bob", surface)
		for _, stood := range standings {
			if !slices.Contains(aliceRows, stood.row) {
				t.Errorf("alice's %s pages, counted %d, hold no row %s of her %s node; they hold %d rows: %s",
					surface, aliceCount, stood.row, stood.visibility, len(aliceRows), strings.Join(aliceRows, ", "))
			}
			reserved := stood.visibility == graphstore.VisibilityAuthor
			if held := slices.Contains(bobRows, stood.row); held == reserved {
				t.Errorf("bob's %s pages, counted %d, hold the row %s of alice's %s node: %t, want %t; they hold %d rows: %s",
					surface, bobCount, stood.row, stood.visibility, held, !reserved, len(bobRows), strings.Join(bobRows, ", "))
			}
		}
		if bobCount != aliceCount-2 {
			t.Errorf("bob's %s count is %d and alice's %d, want 2 less for bob: the rows of the lens and the constraint she reserved", surface, bobCount, aliceCount)
		}
		unreserved := slices.DeleteFunc(slices.Clone(aliceRows), func(row string) bool {
			return slices.Contains(standings, standing{row, graphstore.VisibilityAuthor})
		})
		if !slices.Equal(bobRows, unreserved) {
			t.Errorf("bob's %s pages, counted %d, hold the rows\n  %s\nwant alice's but the two she reserved, %d rows\n  %s",
				surface, bobCount, strings.Join(bobRows, ", "), len(unreserved), strings.Join(unreserved, ", "))
		}
	}
}
