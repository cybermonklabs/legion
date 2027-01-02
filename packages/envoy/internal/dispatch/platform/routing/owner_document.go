package routing

import (
	"maps"
	"slices"
	"strings"

	"github.com/danielgtaylor/huma/v2"
)

// Extension is what the API document states of the keys as the x-owner of an operation.
func (owner OwnerKeys) Extension() map[string]any {
	return map[string]any{"in": string(owner.In), "one_of": owner.names(), "required": !owner.OrNone}
}

// Describe says at each parameter that is an owner key how many of the keys a request names, for which
// OpenAPI has no word of its own. One key alone is a required parameter.
func (owner OwnerKeys) Describe(parameters []*huma.Param) {
	if owner.In != PartQuery {
		return
	}
	names, count := owner.names(), "exactly"
	if owner.OrNone {
		count = "at most"
	}
	rule := "A request names " + count + " one of " + strings.Join(names, ", ") + "."
	for _, parameter := range parameters {
		switch {
		case !slices.Contains(names, parameter.Name):
		case len(names) == 1:
			parameter.Required = !owner.OrNone
		default:
			parameter.Description = strings.TrimSpace(parameter.Description + " " + rule)
		}
	}
}

// OneOf is schema, the schema of a JSON body, with the rule that a body names one of the keys. A key
// whose value is null names nothing.
func (owner OwnerKeys) OneOf(schema map[string]any) map[string]any {
	if owner.In != PartBody {
		return schema
	}
	var choices, named []any
	for _, name := range owner.names() {
		choice := map[string]any{"required": []any{name}, "properties": map[string]any{name: map[string]any{"type": "string"}}}
		choices, named = append(choices, choice), append(named, choice)
	}
	if owner.OrNone {
		choices = append(choices, map[string]any{"not": map[string]any{"anyOf": named}})
	}
	held := maps.Clone(schema)
	if len(choices) == 1 {
		maps.Copy(held, choices[0].(map[string]any))
		return held
	}
	held["oneOf"] = choices
	return held
}
