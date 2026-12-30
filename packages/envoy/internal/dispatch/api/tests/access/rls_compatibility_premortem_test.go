//go:build testhooks

package access_test

import (
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func compatibilityPremortemRequest(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
	t.Helper()
	fixture := tour.CompatibilityPremortem
	var rig testserver.PremortemRig
	if fixture == nil {
		rig = compatibilityLegacyPremortem(t, tour)
		fixture = &testserver.CompatibilityPremortemFixture{Rig: rig, Project: tour.ProjectOf(t, apitest.TourIssue{Key: rig.Issue})}
		rows, err := tour.Database.Pool.Query(t.Context(), `
			select a.id::text, a.ref_key
			from artifacts a join issues i on i.key = a.issue_key
			where i.project_key = $1 and a.slug in ('spec', 'verification-md')
			order by a.id`, fixture.Project)
		if err != nil {
			t.Fatalf("read the immutable pre-mortem documents: %v", err)
		}
		type document struct{ id, refKey string }
		documents, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (document, error) {
			var value document
			err := row.Scan(&value.id, &value.refKey)
			return value, err
		})
		if err != nil || len(documents) != 4 {
			t.Fatalf("read %d immutable pre-mortem documents, want four: %v", len(documents), err)
		}
		for _, document := range documents {
			fixture.Documents = append(fixture.Documents, document.id)
			fixture.RefKeys = append(fixture.RefKeys, document.refKey)
		}
		tour.CompatibilityPremortem = fixture
	} else {
		fixture.RequireUnchanged(t, tour)
		rig = fixture.Rig
		name := fmt.Sprintf("graph-premortem-%d.md", tour.Keys.Add(1))
		document := apitest.UploadDocument(t, tour.Handler, "/api/v1/issues/"+rig.Issue, name, rig.Capture.Document.Markdown)
		testserver.AwaitSettled(t, tour.Database, document.Artifact.ID)
		rig.Slug = document.Artifact.Slug
	}
	fixture.RequireUnchanged(t, tour)
	return testserver.TourRequest{
		Path: map[string]string{"key": rig.Issue, "slug": rig.Slug},
		Body: map[string]any{"prevented_by": rig.PremortemMap(), "dry_run": false},
		As:   testserver.TourPerson("alice"),
	}
}

func compatibilityRequirePremortemInputs(t *testing.T, tour *testserver.RouteTour, route core.ApiRouteForTest) {
	t.Helper()
	if route.Method+" "+route.Pattern != api.PremortemConvertRouteForTest {
		return
	}
	if fixture := tour.CompatibilityPremortem; fixture != nil {
		fixture.RequireUnchanged(t, tour)
	}
}
