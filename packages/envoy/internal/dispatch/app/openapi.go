package app

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/humaserve"
	"github.com/sjawhar/envoy/internal/dispatch/app/humadoc"
)

// RenderOpenAPI renders the OpenAPI documents of package api's rows and each module's operations: each
// version's, /api/v1's first, and after them, in the testhooks build alone, the test hooks' own.
func RenderOpenAPI() ([]api.OpenAPIFile, error) {
	return Build(modules, api.EveryRouteDeps()).RenderOpenAPI()
}

// RenderOpenAPI is the package's RenderOpenAPI over the operations of c.
func (c Composition) RenderOpenAPI() ([]api.OpenAPIFile, error) {
	if len(c.Faults) > 0 {
		return nil, errors.New("the composed routes cannot be served: " + strings.Join(c.Faults, "; "))
	}
	files, err := api.RenderOpenAPI()
	if err != nil {
		return nil, err
	}
	for index, file := range files {
		if files[index].Bytes, err = c.joinOperations(file, routesOf(c.Routes)); err != nil {
			return nil, err
		}
	}
	return files, nil
}

func (c Composition) joinOperations(file api.OpenAPIFile, composed []core.Route) ([]byte, error) {
	declared := declaredBy(c.sets)
	stamped := slices.DeleteFunc(api.StampedOperations(file.Version, composed), func(operation humaserve.StampedOperation) bool {
		return !declared[declarationOf(operation.Facts)]
	})
	if len(stamped) == 0 {
		return file.Bytes, nil
	}
	sets, err := api.SchemaSets(file.Version, stamped)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file.Path, err)
	}
	inputs := humadoc.Inputs{Names: api.SchemaNames(), Sets: sets}
	for _, operation := range stamped {
		extensions, answers, keyed := api.OperationDocument(operation)
		inputs.Operations = append(inputs.Operations, humadoc.Operation{
			Facts: operation.Facts, Version: int(operation.Version), Extensions: extensions, Responses: answers, Keyed: keyed,
		})
	}
	// The test hooks' document, whose version is 0, states every schema in /api/v2's form.
	part, err := humadoc.Build(cmp.Or(file.Version, 2), inputs)
	if err != nil {
		return nil, fmt.Errorf("state the modules' operations in %s: %w", file.Path, err)
	}
	joined, err := humadoc.Join(file.Bytes, part, humadoc.Places())
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file.Path, err)
	}
	return joined, nil
}
