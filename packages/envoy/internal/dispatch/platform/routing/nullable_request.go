package routing

import (
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/danielgtaylor/huma/v2"
)

func hasNullableObject(typ reflect.Type) bool {
	if typ == nil {
		return false
	}
	found := false
	within(typ, func(typ reflect.Type) {
		if typ.Kind() == reflect.Struct {
			for _, field := range reflect.VisibleFields(typ) {
				found = found || field.Tag.Get("ornull") == "true"
			}
		}
	})
	return found
}

func nullableBodyFaults(registry huma.Registry, schema *huma.Schema, raw []byte) []error {
	if len(raw) == 0 {
		return nil
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil
	}
	path := huma.NewPathBuffer(nil, 0)
	path.Push("body")
	return NullableChildFaults(registry, schema, path, value)
}

// NullableChildFaults uses Huma's schemas to check required null children that its validator skips
// inside a present nullable object. It leaves optional children and children whose schemas admit null alone.
func NullableChildFaults(registry huma.Registry, schema *huma.Schema, path *huma.PathBuffer, value any) []error {
	for schema.Ref != "" {
		schema = registry.SchemaFromRef(schema.Ref)
	}
	var faults []error
	switch value := value.(type) {
	case map[string]any:
		for _, name := range slices.Sorted(maps.Keys(schema.Properties)) {
			child, exists := value[name]
			if !exists {
				continue
			}
			stated := schema.Properties[name]
			path.Push(name)
			if schema.Nullable && child == nil && slices.Contains(schema.Required, name) && !stated.ReadOnly {
				result := &huma.ValidateResult{}
				huma.Validate(registry, stated, path, huma.ModeWriteToServer, child, result)
				faults = append(faults, result.Errors...)
			}
			faults = append(faults, NullableChildFaults(registry, stated, path, child)...)
			path.Pop()
		}
		if additional, ok := schema.AdditionalProperties.(*huma.Schema); ok {
			for _, name := range slices.Sorted(maps.Keys(value)) {
				if _, declared := schema.Properties[name]; declared {
					continue
				}
				path.Push(name)
				faults = append(faults, NullableChildFaults(registry, additional, path, value[name])...)
				path.Pop()
			}
		}
	case []any:
		if schema.Items != nil {
			for index, child := range value {
				path.PushIndex(index)
				faults = append(faults, NullableChildFaults(registry, schema.Items, path, child)...)
				path.Pop()
			}
		}
	}
	return faults
}

func mergeInputFaults(given, nullable []error) []error {
	if len(nullable) == 0 {
		return given
	}
	for _, err := range given {
		if _, detail := errors.AsType[*huma.ErrorDetail](err); !detail {
			return given
		}
	}
	joined := append(slices.Clone(given), nullable...)
	slices.SortStableFunc(joined, func(a, b error) int {
		left, _ := errors.AsType[*huma.ErrorDetail](a)
		right, _ := errors.AsType[*huma.ErrorDetail](b)
		leftBody, rightBody := strings.HasPrefix(left.Location, "body"), strings.HasPrefix(right.Location, "body")
		if !leftBody || !rightBody {
			switch {
			case leftBody:
				return 1
			case rightBody:
				return -1
			default:
				return 0
			}
		}
		return strings.Compare(left.Location, right.Location)
	})
	return joined
}
