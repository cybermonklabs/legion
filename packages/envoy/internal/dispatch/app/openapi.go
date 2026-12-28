package app

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/app/humadoc"
)

// RenderOpenAPI renders the OpenAPI document of each version of the API, /api/v1's first, with its
// test hooks in: package api's rows and each module's operations.
func RenderOpenAPI() ([]api.OpenAPIFile, error) {
	return Build(modules, api.Deps{TestHooksEnabled: true}).RenderOpenAPI()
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
		if files[index].Bytes, err = c.joinOperations(file.Version, file.Bytes, routesOf(c.Routes)); err != nil {
			return nil, err
		}
	}
	return files, nil
}

// joinOperations is rendered, version's document of package api's rows, with the operations of
// composed that the sets of c declare in it.
func (c Composition) joinOperations(version int, rendered []byte, composed []api.Route) ([]byte, error) {
	declared := declaredBy(c.sets)
	stamped := slices.DeleteFunc(api.StampedOperations(version, composed), func(operation api.StampedOperation) bool {
		return !declared[declarationOf(operation.Facts)]
	})
	if len(stamped) == 0 {
		return rendered, nil
	}
	sets, err := api.SchemaSets(version, stamped)
	if err != nil {
		return nil, fmt.Errorf("the /api/v%d document: %w", version, err)
	}
	inputs := humadoc.Inputs{Names: api.SchemaNames(), Sets: sets}
	for _, operation := range stamped {
		extensions, answers := operation.Document(version)
		inputs.Operations = append(inputs.Operations, humadoc.Operation{Facts: operation.Facts, Extensions: extensions, Responses: answers})
	}
	part, err := humadoc.Build(version, inputs)
	if err != nil {
		return nil, fmt.Errorf("state the modules' operations in the /api/v%d document: %w", version, err)
	}
	joined, err := humadoc.Join(rendered, part, humadoc.Places())
	if err != nil {
		return nil, fmt.Errorf("the /api/v%d document: %w", version, err)
	}
	return joined, nil
}
