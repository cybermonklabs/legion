//go:build testhooks

package routes_test

import (
	"context"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

type documentFault struct {
	name        string
	stored      string
	live        func(ctx context.Context, database *store.Store, document string) error
	serviceDown bool
	answers     apicode.Code
	unnamed     []string
}

func (fault documentFault) put(t *testing.T, tour *testserver.RouteTour, document string, loads bool) {
	t.Helper()
	if fault.stored != "" {
		apitest.SeedExec(t, tour.Database, fault.name, `
			update artifact_versions set markdown = markdown || $2 where artifact_id = $1::uuid and markdown is not null`, document, fault.stored)
	}
	if err := api.ServerDepsForTest(tour.Served).Docs.Evict(t.Context(), document); err != nil {
		t.Fatalf("close the room of %s: %v", document, err)
	}
	if fault.live == nil || !loads {
		return
	}
	if err := fault.live(t.Context(), tour.Database, document); err != nil {
		t.Fatalf("%s: %v", fault.name, err)
	}
}

// The tests below each hold every /api/v2 route to the refusal that one fault of a document can give
// it: the document, and each stored version of it, holds a block whose pointer breaks a rule, lies
// outside the schema or was written by a newer build, or the document service cannot load it. The
// numbered tests of one fault take the steps in turn, each on a route tour of its own, which keeps
// each of them well within the 60-second cap of a Bazel test case.
//
// Control: with the refusal left out of core.StoredVersionRefusals, the walk of a broken block
// pointer names the routes that answer it.
func TestEveryRouteDeclaresTheRefusalOfABlockPointerThatBreaksARule1(t *testing.T) {
	t.Parallel()
	walkBrokenBlockPointers(t)
}

func TestEveryRouteDeclaresTheRefusalOfABlockPointerThatBreaksARule2(t *testing.T) {
	t.Parallel()
	walkBrokenBlockPointers(t)
}

func TestEveryRouteDeclaresTheRefusalOfABlockPointerThatBreaksARule3(t *testing.T) {
	t.Parallel()
	walkBrokenBlockPointers(t)
}

func TestEveryRouteDeclaresTheRefusalOfABlockPointerThatBreaksARule4(t *testing.T) {
	t.Parallel()
	walkBrokenBlockPointers(t)
}

func walkBrokenBlockPointers(t *testing.T) {
	t.Helper()
	walkUnderADocumentFault(t, []func(*testing.T){
		TestEveryRouteDeclaresTheRefusalOfABlockPointerThatBreaksARule1,
		TestEveryRouteDeclaresTheRefusalOfABlockPointerThatBreaksARule2,
		TestEveryRouteDeclaresTheRefusalOfABlockPointerThatBreaksARule3,
		TestEveryRouteDeclaresTheRefusalOfABlockPointerThatBreaksARule4,
	}, documentFault{
		name: "a block pointer that breaks a rule", stored: "\n:::plan_task{#tour-fault serves=\"bad\"}\nA task.\n:::\n",
		live: docs.AppendTaskWithNoRoleForTest, answers: apicode.InvalidMarkdown,
	})
}

func TestEveryRouteDeclaresTheRefusalOfADocumentOutsideTheSchema1(t *testing.T) {
	t.Parallel()
	walkDocumentsOutsideTheSchema(t)
}

func TestEveryRouteDeclaresTheRefusalOfADocumentOutsideTheSchema2(t *testing.T) {
	t.Parallel()
	walkDocumentsOutsideTheSchema(t)
}

func TestEveryRouteDeclaresTheRefusalOfADocumentOutsideTheSchema3(t *testing.T) {
	t.Parallel()
	walkDocumentsOutsideTheSchema(t)
}

func TestEveryRouteDeclaresTheRefusalOfADocumentOutsideTheSchema4(t *testing.T) {
	t.Parallel()
	walkDocumentsOutsideTheSchema(t)
}

func walkDocumentsOutsideTheSchema(t *testing.T) {
	t.Helper()
	walkUnderADocumentFault(t, []func(*testing.T){
		TestEveryRouteDeclaresTheRefusalOfADocumentOutsideTheSchema1,
		TestEveryRouteDeclaresTheRefusalOfADocumentOutsideTheSchema2,
		TestEveryRouteDeclaresTheRefusalOfADocumentOutsideTheSchema3,
		TestEveryRouteDeclaresTheRefusalOfADocumentOutsideTheSchema4,
	}, documentFault{
		name: "a document outside the schema", stored: "\n" + strings.Repeat("> ", 1000) + "deep\n",
		live: docs.OutsideSchemaCorruptionsForTest[0].Corrupt, answers: apicode.DocSchema,
		unnamed: []string{"GET /api/v2/artifacts/{id}/changes"},
	})
}

func TestEveryRouteDeclaresTheRefusalOfADocumentOfANewerBuild1(t *testing.T) {
	t.Parallel()
	walkDocumentsOfANewerBuild(t)
}

func TestEveryRouteDeclaresTheRefusalOfADocumentOfANewerBuild2(t *testing.T) {
	t.Parallel()
	walkDocumentsOfANewerBuild(t)
}

func TestEveryRouteDeclaresTheRefusalOfADocumentOfANewerBuild3(t *testing.T) {
	t.Parallel()
	walkDocumentsOfANewerBuild(t)
}

func TestEveryRouteDeclaresTheRefusalOfADocumentOfANewerBuild4(t *testing.T) {
	t.Parallel()
	walkDocumentsOfANewerBuild(t)
}

func walkDocumentsOfANewerBuild(t *testing.T) {
	t.Helper()
	walkUnderADocumentFault(t, []func(*testing.T){
		TestEveryRouteDeclaresTheRefusalOfADocumentOfANewerBuild1,
		TestEveryRouteDeclaresTheRefusalOfADocumentOfANewerBuild2,
		TestEveryRouteDeclaresTheRefusalOfADocumentOfANewerBuild3,
		TestEveryRouteDeclaresTheRefusalOfADocumentOfANewerBuild4,
	}, documentFault{
		name: "a document of a newer build", stored: apitest.DeclaredNewerElement,
		live: docs.AppendUnknownElementForTest, answers: apicode.DocNewerContent,
	})
}

func TestEveryRouteDeclaresTheRefusalOfADocumentServiceThatIsDown1(t *testing.T) {
	t.Parallel()
	walkWithTheDocumentServiceDown(t)
}

func TestEveryRouteDeclaresTheRefusalOfADocumentServiceThatIsDown2(t *testing.T) {
	t.Parallel()
	walkWithTheDocumentServiceDown(t)
}

func TestEveryRouteDeclaresTheRefusalOfADocumentServiceThatIsDown3(t *testing.T) {
	t.Parallel()
	walkWithTheDocumentServiceDown(t)
}

func TestEveryRouteDeclaresTheRefusalOfADocumentServiceThatIsDown4(t *testing.T) {
	t.Parallel()
	walkWithTheDocumentServiceDown(t)
}

func walkWithTheDocumentServiceDown(t *testing.T) {
	t.Helper()
	walkUnderADocumentFault(t, []func(*testing.T){
		TestEveryRouteDeclaresTheRefusalOfADocumentServiceThatIsDown1,
		TestEveryRouteDeclaresTheRefusalOfADocumentServiceThatIsDown2,
		TestEveryRouteDeclaresTheRefusalOfADocumentServiceThatIsDown3,
		TestEveryRouteDeclaresTheRefusalOfADocumentServiceThatIsDown4,
	}, documentFault{
		name: "the document service is down", serviceDown: true, answers: apicode.DocServiceUnavailable,
		unnamed: []string{"POST /api/v2/artifacts/{id}/versions", "PUT /api/v2/comments/{id}/state: accepted"},
	})
}

func walkUnderADocumentFault(t *testing.T, tests []func(*testing.T), fault documentFault) {
	t.Helper()
	tour := testserver.NewRouteTourServing(t, apptest.RegisterModules).Walking(api.ComposedRoutesForTest(composed(t), nil))
	steps, faulty, answered := testserver.TourSteps(), map[string]bool{}, 0
	for index := partOfWalk(t, tests); index < len(steps); index += len(tests) {
		step := steps[index]
		t.Run(step.NameMethod(), func(t *testing.T) {
			route := tour.StepRoute(t, step)
			tour, request := step.SetupMethod(t, tour)
			testserver.AwaitBackgroundWrites(t, tour.Served)
			var documents []string
			if err := tour.Database.Pool.QueryRow(t.Context(), `
				select coalesce(array_agg(distinct artifact_id::text), '{}') from artifact_versions where markdown is not null`).Scan(&documents); err != nil {
				t.Fatalf("list the tour's documents: %v", err)
			}
			for _, document := range documents {
				if fault.serviceDown || !faulty[document] {
					faulty[document] = true
					fault.put(t, tour, document, step.Pattern != "/artifacts/{id}/rebuilds" || document != request.Path["id"])
				}
			}
			if down := tour.DocumentsDown; down != nil {
				down.Store(fault.serviceDown)
				defer down.Store(false)
			}
			requests := []testserver.TourRequest{request}
			if route.Method == http.MethodGet {
				requests = append(requests, withDisplayTrees(request))
			}
			for _, request := range requests {
				response := tour.Send(t, route, request, "")
				if response.Code < http.StatusBadRequest {
					continue
				}
				code, message := testserver.RefusalOf(t, response)
				if slices.Contains(fault.unnamed, step.NameMethod()) {
					if code != apicode.InternalError.Name() {
						t.Errorf("answered %d %s: take this step out of the fault's unnamed", response.Code, code)
					}
					continue
				}
				if code == fault.answers.Name() {
					answered++
				}
				if !declares(route, code) {
					t.Errorf("answered %d %s (%s) with the headers %v, and its row does not declare that code", response.Code, code, message, request.Header)
				}
			}
		})
	}
	if answered == 0 {
		t.Errorf("no route answered %s, so the walk shows nothing", fault.answers.Name())
	}
}

func declares(route core.ApiRouteForTest, code string) bool {
	return slices.ContainsFunc(routesAndCases([]core.ApiRouteForTest{route}), func(at core.ApiRouteForTest) bool {
		return slices.ContainsFunc(at.Refusals, func(refusal apicode.Refusal) bool {
			return apirefusal.CodeIn(core.ApiRouteRefusalFormForTest(at), refusal.Code).Name() == code
		})
	})
}

func withDisplayTrees(request testserver.TourRequest) testserver.TourRequest {
	header := http.Header{texttrees.Header: {"1"}}
	maps.Copy(header, request.Header)
	request.Header = header
	return request
}

func partOfWalk(t *testing.T, tests []func(*testing.T)) int {
	t.Helper()
	part := slices.IndexFunc(tests, func(test func(*testing.T)) bool { return apitest.TestName(test) == t.Name() })
	if part < 0 {
		t.Fatalf("the tests that divide this walk do not list %s, so nothing says which steps it walks", t.Name())
	}
	return part
}
