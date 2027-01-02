// Package docbuild builds each whole OpenAPI document from its two parts: the rows that package api's
// own emitter states, and the modules' operations, which package humadoc states through Huma.
// `envoy-dispatch openapi` writes what it builds, and the server serves it.
package docbuild

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/humaserve"
	"github.com/sjawhar/envoy/internal/dispatch/app/humadoc"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Render is each document of a server that serves composed: each version's, /api/v1's first, then that
// of /api/internal, and after them, in the testhooks build alone, the test hooks' own. sets are what
// the modules declare.
func Render(composed []core.Route, sets []*routing.Set) ([]api.OpenAPIFile, error) {
	files, err := api.RenderOpenAPI()
	if err != nil {
		return nil, err
	}
	for index, file := range files {
		if files[index].Bytes, err = Join(file, composed, sets); err != nil {
			return nil, err
		}
	}
	return files, nil
}

// Join is file, a document that states package api's rows, with the operations of composed that sets
// declare and that file states: those of its version, or in the document of /api/internal those with
// an address there.
func Join(file api.OpenAPIFile, composed []core.Route, sets []*routing.Set) ([]byte, error) {
	declared := map[core.RouteRef]bool{}
	for _, set := range sets {
		for _, facts := range set.Operations() {
			declared[core.OperationRouteRef(facts)] = true
		}
	}
	stamped := api.StampedOperations(file.Version, composed)
	partOf := func(operations []humaserve.StampedOperation) (humadoc.Part, error) {
		return Part(file.Version, operations)
	}
	if file.Path == api.OpenAPIInternalDocumentPath {
		stamped, partOf = api.StampedInternalOperations(composed), internalPart
	}
	stamped = slices.DeleteFunc(stamped, func(operation humaserve.StampedOperation) bool {
		return !declared[core.OperationRouteRef(operation.Facts)]
	})
	if len(stamped) == 0 {
		return file.Bytes, nil
	}
	part, err := partOf(stamped)
	if err != nil {
		return nil, fmt.Errorf("state the modules' operations in %s: %w", file.Path, err)
	}
	joined, err := humadoc.Join(file.Bytes, part, humadoc.Places())
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file.Path, err)
	}
	return joined, nil
}

// Part is what the document of version states of operations. The test hooks' own document, whose
// version is 0, states every schema in /api/v2's form.
func Part(version int, operations []humaserve.StampedOperation) (humadoc.Part, error) {
	sets, err := api.SchemaSets(version, operations)
	if err != nil {
		return humadoc.Part{}, err
	}
	return humadoc.Build(cmp.Or(version, 2), inputsOf(sets, operations))
}

func internalPart(operations []humaserve.StampedOperation) (humadoc.Part, error) {
	sets, err := api.InternalSchemaSets(operations)
	if err != nil {
		return humadoc.Part{}, err
	}
	part, err := humadoc.Build(2, inputsOf(sets, operations))
	part.RefusalCodes = api.InternalRefusalCodes(operations)
	return part, err
}

func inputsOf(sets routing.SchemaSets, operations []humaserve.StampedOperation) humadoc.Inputs {
	inputs := humadoc.Inputs{Names: api.SchemaNames(), Sets: sets}
	for _, operation := range operations {
		stated := api.OperationDocument(operation)
		inputs.Operations = append(inputs.Operations, humadoc.Operation{
			Facts: operation.Facts, Version: int(operation.Version), Internal: operation.Internal, Extensions: stated.Extensions,
			Responses: stated.Answers, KeptRefusals: stated.KeptRefusals, Form: stated.Form, Keyed: stated.Keyed,
		})
	}
	return inputs
}
