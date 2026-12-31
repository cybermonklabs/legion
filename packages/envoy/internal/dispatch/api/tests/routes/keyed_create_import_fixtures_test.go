//go:build testhooks

package routes_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

const createProofArchitectureProject = "KEYIMPORT"

func createProofArchitecture(t *testing.T) *testserver.RouteTour {
	t.Helper()
	fake := apitest.TwoSourceFake()
	fake.Repos["legion/arch"].Commit = apitest.ShaOne
	fake.Repos["legion/arch"].Files = map[string]string{
		"keyed-import.md": "---\ntitle: Keyed import\ndepends_on: {keyed-store: build}\n---\nA component created by the first keyed import.\n",
		"keyed-store.md":  "---\ntitle: Keyed store\n---\nThe component that the first one needs.\n",
	}
	handler, database := testserver.NewArchitectureSourceServer(t, fake)
	apitest.CreateTestProject(t, handler, createProofArchitectureProject)
	testserver.PutSource(t, handler, createProofArchitectureProject, "legion/arch", "main")
	return &testserver.RouteTour{Handler: handler, Database: database}
}

func importCreateProofFixtures() []createProofFixture {
	architectureSetup := func(body any) func(*testing.T, *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
		return func(t *testing.T, _ *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
			t.Helper()
			return createProofArchitecture(t), testserver.TourRequest{
				Path: map[string]string{"key": createProofArchitectureProject, "owner": "legion", "repo": "arch"},
				Body: body,
				As:   testserver.TourPerson("alice"),
			}
		}
	}
	var fixtures []createProofFixture
	for _, route := range []string{
		"POST /api/v1/projects/{key}/architecture-source/sync",
		"POST /api/v1/projects/{key}/architecture-sources/sync",
		"POST /api/v1/projects/{key}/architecture-sources/{owner}/{repo}/sync",
	} {
		fixtures = append(fixtures, createProofFixture{
			Route:   route,
			Variant: "first-import-with-new-component",
			Setup:   architectureSetup(nil),
			Status:  http.StatusOK,
			Stores:  map[string]int{"architecture_snapshots": 1, "components": 2, "component_depends": 1},
		})
	}
	for _, variant := range []struct {
		name string
		body any
	}{
		{"named-source-first-import", map[string]any{"repos": []string{"legion/arch"}}},
		{"every-source-first-import", map[string]any{}},
	} {
		fixtures = append(fixtures, createProofFixture{
			Route:   "POST /api/v2/projects/{key}/architecture-syncs",
			Variant: variant.name,
			Setup:   architectureSetup(variant.body),
			Status:  http.StatusOK,
			Stores:  map[string]int{"architecture_snapshots": 1, "components": 2, "component_depends": 1},
		})
	}
	for _, retraction := range []struct {
		route  string
		status int
		state  bool
	}{
		{"POST /api/v1/results/{id}/retract", http.StatusCreated, false},
		{"PUT /api/v2/results/{id}/state", http.StatusOK, true},
	} {
		fixtures = append(fixtures, createProofFixture{
			Route:   retraction.route,
			Variant: "new-retraction-retains-result",
			Arm:     "retracted",
			Setup: func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				t.Helper()
				result := tour.Result(t, tour.Issue(t))
				body := map[string]any{"reason": "The keyed result was recorded against the wrong commit."}
				if retraction.state {
					body["state"] = "retracted"
				}
				return tour, testserver.TourRequest{
					Path: map[string]string{"id": result},
					Body: body,
					As:   testserver.TourPerson("alice"),
				}
			},
			Status: retraction.status,
			Stores: map[string]int{"check_result_retractions": 1},
		})
	}
	return fixtures
}
