//go:build testhooks

package routes_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

const documentFaultGroups = 2

// The four tests below each hold every /api/v2 route to the refusal that one fault of a document
// can give it: the document, and each stored version of it, holds a block whose pointer breaks a
// rule, lies outside the schema or was written by a newer build, or the document service cannot
// load it. The steps run in documentFaultGroups subtests beside each other, each on a route tour of
// its own, which keeps each test within the 60-second cap of a Bazel test case.
//
// Control: with the refusal left out of core.StoredVersionRefusals, the walk of a broken block
// pointer names the routes that answer it.
func TestEveryRouteDeclaresTheRefusalOfABlockPointerThatBreaksARule(t *testing.T) {
	t.Parallel()
	walkUnderADocumentFault(t, documentFault{
		name: "a block pointer that breaks a rule", stored: "\n:::plan_task{#tour-fault serves=\"bad\"}\nA task.\n:::\n",
		live: docs.AppendTaskWithNoRoleForTest, answers: apicode.InvalidMarkdown,
	})
}

func TestEveryRouteDeclaresTheRefusalOfADocumentOutsideTheSchema(t *testing.T) {
	t.Parallel()
	walkUnderADocumentFault(t, documentFault{
		name: "a document outside the schema", stored: "\n" + strings.Repeat("> ", 1000) + "deep\n",
		live: docs.OutsideSchemaCorruptionsForTest[0].Corrupt, answers: apicode.DocSchema,
		unnamed: []string{"GET /api/v2/artifacts/{id}/changes"},
	})
}

func TestEveryRouteDeclaresTheRefusalOfADocumentOfANewerBuild(t *testing.T) {
	t.Parallel()
	walkUnderADocumentFault(t, documentFault{
		name: "a document of a newer build", stored: apitest.DeclaredNewerElement,
		live: docs.AppendUnknownElementForTest, answers: apicode.DocNewerContent,
	})
}

func TestEveryRouteDeclaresTheRefusalOfADocumentServiceThatIsDown(t *testing.T) {
	t.Parallel()
	walkUnderADocumentFault(t, documentFault{
		name: "the document service is down", serviceDown: true, answers: apicode.DocServiceUnavailable,
		unnamed: []string{"POST /api/v2/artifacts/{id}/versions", "PUT /api/v2/comments/{id}/state: accepted"},
	})
}

func walkUnderADocumentFault(t *testing.T, fault documentFault) {
	t.Helper()
	table := api.ComposedRoutesForTest(composed(t), nil)
	steps := testserver.TourSteps()
	var answered atomic.Int64
	t.Run("steps", func(t *testing.T) {
		for group := range documentFaultGroups {
			t.Run(fmt.Sprintf("group %d of %d", group+1, documentFaultGroups), func(t *testing.T) {
				t.Parallel()
				shared := testserver.NewRouteTourServing(t, apptest.RegisterModules).Walking(table)
				faulty := map[string]bool{}
				for index := group; index < len(steps); index += documentFaultGroups {
					step := steps[index]
					t.Run(step.NameMethod(), func(t *testing.T) {
						route := shared.StepRoute(t, step)
						tour, request := step.SetupMethod(t, shared)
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
						response := tour.Send(t, route, request, "")
						if response.Code < http.StatusBadRequest {
							return
						}
						code, message := testserver.RefusalOf(t, response)
						if slices.Contains(fault.unnamed, step.NameMethod()) {
							if code != apicode.InternalError.Name() {
								t.Errorf("answered %d %s: take this step out of the fault's unnamed", response.Code, code)
							}
							return
						}
						if code == fault.answers.Name() {
							answered.Add(1)
						}
						if !slices.ContainsFunc(route.Refusals, func(refusal apicode.Refusal) bool { return refusal.Code.Name() == code }) {
							t.Errorf("answered %d %s (%s), and its row does not declare that code", response.Code, code, message)
						}
					})
				}
			})
		}
	})
	if answered.Load() == 0 {
		t.Errorf("no route answered %s, so the walk shows nothing", fault.answers.Name())
	}
}
