//go:build testhooks

package app_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/app/humadoc"
	"github.com/sjawhar/envoy/internal/dispatch/app/scratch/scratchhandlers"
	"github.com/sjawhar/envoy/internal/dispatch/app/scratch/scratchops"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// TestAnOperationThatNoBindingBindsIsRefused composes the scratch module with one binding left out,
// for a typed operation, a generated one and a test hook: the composition names the module and the
// operation, with the test-hooks flag and without it.
func TestAnOperationThatNoBindingBindsIsRefused(t *testing.T) {
	t.Parallel()
	sets := []*routing.Set{scratchops.Operations}
	bindings := scratchhandlers.Bindings(routing.Hooks{})
	faultsWithout := func(left string, deps core.Deps) []string {
		kept := slices.DeleteFunc(slices.Clone(bindings), func(binding routing.Binding) bool {
			ref := binding.Facts().Ref
			return ref.Method+" "+ref.Path == left
		})
		module := app.Module{Name: "scratch", Build: func(core.Deps) app.Built { return app.Built{Operations: kept} }}
		return app.BuildSets(append(app.Modules(), module), sets, deps).Faults
	}
	for _, deps := range []core.Deps{{}, everyRouteDeps} {
		testHooks := deps.TestHooks.On()
		if faults := faultsWithout("", deps); len(faults) > 0 {
			t.Errorf("with every operation bound, and test hooks %t, the composition refused %s", testHooks, strings.Join(faults, "; "))
		}
		for _, left := range []string{
			"GET /scratch/paints/{name}", "POST /projects/{key}/scratch-varnishes", "POST /scratch/_test/strip",
		} {
			want := "module scratch declares " + left + ", which no binding binds"
			if faults := faultsWithout(left, deps); !slices.Equal(faults, []string{want}) {
				t.Errorf("with %s unbound, and test hooks %t, the composition refused %q, want %q", left, testHooks, faults, want)
			}
		}
	}
}

// TestAnOperationThatNoSetDeclaresIsNamed composes the scratch module with its set and without it: a
// server that serves an operation states it in the API documents.
func TestAnOperationThatNoSetDeclaresIsNamed(t *testing.T) {
	t.Parallel()
	module := app.Module{Name: "scratch", Build: func(core.Deps) app.Built {
		return app.Built{Operations: scratchhandlers.Bindings(routing.Hooks{})}
	}}
	modules := append(app.Modules(), module)
	if named := app.BuildSets(modules, append(humadoc.Sets(), scratchops.Operations), everyRouteDeps).Undocumented(); len(named) > 0 {
		t.Errorf("with the module's set listed, the composition names %s", strings.Join(named, "; "))
	}
	named := app.BuildSets(modules, humadoc.Sets(), everyRouteDeps).Undocumented()
	if len(named) != len(scratchops.Operations.Operations()) || !slices.Contains(named, "module scratch serves GET /scratch/paints/{name}, which no set of humadoc.Sets declares") {
		t.Errorf("without the module's set, the composition names %q, want each of the module's operations", named)
	}
}

type paintByID struct {
	ID string `path:"id"`
}

// TestAnOperationSaysWhatTheIDInItsPathNames composes one operation with an {id} in its path, whose
// policy says what the id names, that no rule reads it, and nothing of it.
func TestAnOperationSaysWhatTheIDInItsPathNames(t *testing.T) {
	t.Parallel()
	for _, stated := range []struct {
		why    string
		ids    *routing.IDRoute
		faults []string
	}{
		{"an id of a kind", &routing.IDRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound}, nil},
		{"an id of a kind and no answer for one that is not there", &routing.IDRoute{Kind: "artifact"}, []string{
			"POST /api/v1/artifacts/{id}/scratch-paints: its IDs column resolves an id there and does not say what 404 the route answers for one it does not hold",
			"POST /api/v2/artifacts/{id}/scratch-paints: its IDs column resolves an id there and does not say what 404 the route answers for one it does not hold"}},
		{"an opaque id", &routing.IDRoute{Opaque: true, Reason: "a made-up id"}, nil},
		{"nothing", nil, []string{
			"POST /api/v1/artifacts/{id}/scratch-paints: its IDs column says neither what its id names nor why no prefix is resolved there",
			"POST /api/v2/artifacts/{id}/scratch-paints: its IDs column says neither what its id names nor why no prefix is resolved there"}},
	} {
		operation := routing.Declare(routing.NewSet("scratch", routing.Policy{}), routing.Operation[paintByID, struct{}]{
			Huma: huma.Operation{Method: http.MethodPost, Path: "/artifacts/{id}/scratch-paints", Description: "Paint the document."},
			Policy: routing.Policy{
				Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightPath,
				Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathArtifact, IDs: stated.ids,
			},
		})
		module := app.Module{Name: "scratch", Build: func(core.Deps) app.Built {
			return app.Built{Operations: []routing.Binding{routing.Bind(operation, func(context.Context, *paintByID) (*struct{}, error) { return nil, nil }, routing.Hooks{})}}
		}}
		if faults := app.BuildSets(append(app.Modules(), module), nil, everyRouteDeps).Faults; !slices.Equal(faults, stated.faults) {
			t.Errorf("where its policy states %s, the composition refused %q, want %q", stated.why, faults, stated.faults)
		}
	}
}
