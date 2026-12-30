package app_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/app/humadoc"
	"github.com/sjawhar/envoy/internal/dispatch/app/humadoc/humadoctest"
	"github.com/sjawhar/envoy/internal/dispatch/app/scratch/scratchops"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// TestTheDocumentStatesEachMemberThatAnOperationWrites holds each type that an operation of a
// module answers or reads as JSON to the document: a member that its encoding writes and its schema
// does not state is named, and so is one that its schema states and its encoding never writes, or
// that an empty value writes as null where its schema allows none. A type that a filled value cannot
// test is logged.
func TestTheDocumentStatesEachMemberThatAnOperationWrites(t *testing.T) {
	t.Parallel()
	sets := append(humadoc.Sets(), scratchops.Operations)
	files, err := app.BuildSets(append(app.Modules(), scratchModule()), sets, core.Deps{TestHooksEnabled: true}).RenderOpenAPI()
	if err != nil {
		t.Fatal(err)
	}
	var operations []routing.OperationFacts
	for _, set := range sets {
		operations = append(operations, set.Operations()...)
	}
	for _, file := range files {
		faults, uncompared := humadoctest.MemberFaults(file.Version, operations, readDocument(t, file.Bytes).Components.Schemas, api.SchemaNames())
		for _, fault := range faults {
			t.Errorf("/api/v%d: %s", file.Version, fault)
		}
		for _, left := range uncompared {
			t.Logf("/api/v%d: not compared: %s", file.Version, left)
		}
	}
}
