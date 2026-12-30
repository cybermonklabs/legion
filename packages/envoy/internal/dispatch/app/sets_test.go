package app_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/app"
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
	faultsWithout := func(left string, testHooks bool) []string {
		kept := slices.DeleteFunc(slices.Clone(bindings), func(binding routing.Binding) bool {
			ref := binding.Facts().Ref
			return ref.Method+" "+ref.Path == left
		})
		module := app.Module{Name: "scratch", Build: func(core.Deps) app.Built { return app.Built{Operations: kept} }}
		return app.BuildSets(append(app.Modules(), module), sets, core.Deps{TestHooksEnabled: testHooks}).Faults
	}
	for _, testHooks := range []bool{false, true} {
		if faults := faultsWithout("", testHooks); len(faults) > 0 {
			t.Errorf("with every operation bound, and test hooks %t, the composition refused %s", testHooks, strings.Join(faults, "; "))
		}
		for _, left := range []string{
			"GET /scratch/paints/{name}", "POST /projects/{key}/scratch-varnishes", "POST /scratch/_test/strip",
		} {
			want := "module scratch declares " + left + ", which no binding binds"
			if faults := faultsWithout(left, testHooks); !slices.Equal(faults, []string{want}) {
				t.Errorf("with %s unbound, and test hooks %t, the composition refused %q, want %q", left, testHooks, faults, want)
			}
		}
	}
}
