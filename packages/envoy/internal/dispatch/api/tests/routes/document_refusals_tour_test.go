//go:build testhooks

package routes_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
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

var unnamedDocumentFaults = map[string][]string{
	"a document outside the schema": {"GET /api/v2/artifacts/{id}/changes"},
	"the document service is down":  {"POST /api/v2/artifacts/{id}/versions", "PUT /api/v2/comments/{id}/state: accepted"},
}

// Every /api/v2 route declares each refusal that a document it reads can give it: the document,
// and each stored version of it, holds a block whose pointer breaks a rule, lies outside the
// schema or was written by a newer build, or the document service cannot load it.
//
// Control: with the refusal left out of core.StoredVersionRefusals, the walk of a broken block
// pointer names the routes that answer it.
func TestEveryRouteDeclaresTheRefusalsOfTheDocumentsItReads(t *testing.T) {
	t.Parallel()
	table := api.ComposedRoutesForTest(composed(t), nil)
	for _, fault := range []documentFault{
		{name: "a block pointer that breaks a rule", stored: "\n:::plan_task{#tour-fault serves=\"bad\"}\nA task.\n:::\n",
			live: docs.AppendTaskWithNoRoleForTest, answers: apicode.InvalidMarkdown},
		{name: "a document outside the schema", stored: "\n" + strings.Repeat("> ", 1000) + "deep\n",
			live: docs.OutsideSchemaCorruptionsForTest[0].Corrupt, answers: apicode.DocSchema},
		{name: "a document of a newer build", stored: apitest.DeclaredNewerElement,
			live: docs.AppendUnknownElementForTest, answers: apicode.DocNewerContent},
		{name: "the document service is down", serviceDown: true, answers: apicode.DocServiceUnavailable},
	} {
		t.Run(fault.name, func(t *testing.T) {
			t.Parallel()
			walkUnderADocumentFault(t, testserver.NewRouteTourServing(t, apptest.RegisterModules).Walking(table), fault)
		})
	}
}

func walkUnderADocumentFault(t *testing.T, shared *testserver.RouteTour, fault documentFault) {
	t.Helper()
	answered := 0
	faulty := map[string]bool{}
	for _, step := range testserver.TourSteps() {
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
			if slices.Contains(unnamedDocumentFaults[fault.name], step.NameMethod()) {
				if code != apicode.InternalError.Name() {
					t.Errorf("answered %d %s: take this step out of unnamedDocumentFaults", response.Code, code)
				}
				return
			}
			if code == fault.answers.Name() {
				answered++
			}
			if !slices.ContainsFunc(route.Refusals, func(refusal apicode.Refusal) bool { return refusal.Code.Name() == code }) {
				t.Errorf("answered %d %s (%s), and its row does not declare that code", response.Code, code, message)
			}
		})
	}
	if answered == 0 {
		t.Errorf("no route answered %s, so the walk shows nothing", fault.answers.Name())
	}
}
