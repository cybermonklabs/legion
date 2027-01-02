//go:build testhooks

package app_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/app/humadoc"
	"github.com/sjawhar/envoy/internal/dispatch/app/humadoc/humadoctest"
	"github.com/sjawhar/envoy/internal/dispatch/app/scratch/scratchops"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// TestTheDocumentStatesEachMemberThatAnOperationWrites holds each type that an operation of a
// module answers or reads as JSON to the document that states the operation: a member that its
// encoding writes and its schema does not state is named, and so is one that its schema states and
// its encoding never writes, or that an empty value writes as null where its schema allows none. A
// type that a filled value cannot test is logged.
func TestTheDocumentStatesEachMemberThatAnOperationWrites(t *testing.T) {
	t.Parallel()
	sets := append(humadoc.Sets(), scratchops.Operations)
	files, err := app.BuildSets(append(app.Modules(), scratchModule()), sets, everyRouteDeps).RenderOpenAPI()
	if err != nil {
		t.Fatal(err)
	}
	var operations, internal, hooks []routing.OperationFacts
	for _, set := range sets {
		for _, facts := range set.Operations() {
			switch {
			case facts.Policy.TestHook.Marked():
				hooks = append(hooks, facts)
			case facts.Policy.Versions == routing.OnlyInternal:
				internal = append(internal, facts)
			default:
				operations = append(operations, facts)
			}
		}
	}
	for _, file := range files {
		version, stated := file.Version, operations
		switch file.Path {
		case api.OpenAPIInternalDocumentPath:
			version, stated = 2, internal
		case api.OpenAPITestHooksDocumentPath:
			version, stated = 2, hooks
		}
		faults, uncompared := humadoctest.MemberFaults(version, stated, readDocument(t, file.Bytes).Components.Schemas, api.SchemaNames())
		for _, fault := range faults {
			t.Errorf("%s: %s", file.Path, fault)
		}
		for _, left := range uncompared {
			t.Logf("%s: not compared: %s", file.Path, left)
		}
	}
}
