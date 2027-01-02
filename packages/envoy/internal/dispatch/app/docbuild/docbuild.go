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
	files, err := api.RenderOpenAPI(composed)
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
// declare and that file states.
func Join(file api.OpenAPIFile, composed []core.Route, sets []*routing.Set) ([]byte, error) {
	declared := map[core.RouteRef]bool{}
	for _, set := range sets {
		for _, facts := range set.Operations() {
			declared[core.OperationRouteRef(facts)] = true
		}
	}
	stamped := slices.DeleteFunc(api.StampedOperations(file, composed), func(operation humaserve.StampedOperation) bool {
		return !declared[core.OperationRouteRef(operation.Facts)]
	})
	if len(stamped) == 0 {
		return file.Bytes, nil
	}
	part, err := Part(file, composed, stamped)
	if err != nil {
		return nil, fmt.Errorf("state the modules' operations in %s: %w", file.Path, err)
	}
	joined, err := humadoc.Join(file.Bytes, part, humadoc.Places())
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file.Path, err)
	}
	return joined, nil
}

// Part is what the document of file states of operations, some of composed. The documents whose
// version is 0, that of /api/internal and the test hooks' own, state every schema in /api/v2's form.
func Part(file api.OpenAPIFile, composed []core.Route, operations []humaserve.StampedOperation) (humadoc.Part, error) {
	sets, err := api.SchemaSets(file, composed, operations)
	if err != nil {
		return humadoc.Part{}, err
	}
	inputs := humadoc.Inputs{Names: api.SchemaNames(), Sets: sets}
	for _, operation := range operations {
		stated := api.OperationDocument(operation)
		inputs.Operations = append(inputs.Operations, humadoc.Operation{
			Facts: operation.Facts, Version: int(operation.Version), Extensions: stated.Extensions,
			Responses: stated.Answers, KeptRefusals: stated.KeptRefusals, Form: stated.Form, Keyed: stated.Keyed,
		})
	}
	part, err := humadoc.Build(cmp.Or(file.Version, 2), inputs)
	part.RefusalCodes = api.InternalRefusalCodes(file, operations)
	return part, err
}
