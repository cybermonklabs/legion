package routing

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// clientValues are the keywords a client reads as one value each.
var clientValues = []string{
	"$ref", "const", "default", "dependentRequired", "description", "exclusiveMaximum",
	"exclusiveMinimum", "format", "maxItems", "maxLength", "maxProperties", "maximum", "minItems",
	"minLength", "minProperties", "minimum", "multipleOf", "pattern", "x-discriminator",
}

// clientSets are the keywords whose lists a client reads as sets.
var clientSets = []string{"enum", "required", "type"}

var clientArms = []string{"allOf", "anyOf", "oneOf"}

// ClientShapeDiff names each difference between two JSON schemas in what a client reads of them:
// types, formats, enums and const, default, required and dependentRequired, properties, items,
// additionalProperties, the arms of anyOf, oneOf and allOf, $ref targets, bounds, descriptions and
// x-discriminator. Type lists, required, enums and arms are read as sets and key order is ignored,
// since a moved schema may differ from today's in bytes no client reads, such as the order of a
// nullable type's list of types. Each difference starts with its JSON pointer and a colon; a schema
// that is no JSON is one difference at the root.
func ClientShapeDiff(a, b []byte) []string { return diffOf(a, b, shapeDiff) }

func diffOf(a, b []byte, diff func(pointer string, a, b any) []string) []string {
	var left, right any
	if err := json.Unmarshal(a, &left); err != nil {
		return []string{": the first is no JSON: " + err.Error()}
	}
	if err := json.Unmarshal(b, &right); err != nil {
		return []string{": the second is no JSON: " + err.Error()}
	}
	return diff("", left, right)
}

func shapeDiff(pointer string, a, b any) []string {
	left, leftIsObject := a.(map[string]any)
	right, rightIsObject := b.(map[string]any)
	if !leftIsObject || !rightIsObject {
		return valueDiff(pointer, a, b)
	}
	var diff []string
	for _, keyword := range clientValues {
		diff = append(diff, valueDiff(pointer+"/"+escapePointer(keyword), left[keyword], right[keyword])...)
	}
	for _, keyword := range clientSets {
		if !sameSet(left[keyword], right[keyword]) {
			diff = append(diff, difference(pointer+"/"+keyword, left[keyword], right[keyword]))
		}
	}
	diff = append(diff, propertiesDiff(pointer+"/properties", left["properties"], right["properties"])...)
	for _, keyword := range []string{"items", "additionalProperties"} {
		if _, inLeft := left[keyword]; inLeft || hasKey(right, keyword) {
			diff = append(diff, shapeDiff(pointer+"/"+keyword, left[keyword], right[keyword])...)
		}
	}
	for _, keyword := range clientArms {
		if !sameArms(left[keyword], right[keyword]) {
			diff = append(diff, difference(pointer+"/"+keyword, left[keyword], right[keyword]))
		}
	}
	return diff
}

func propertiesDiff(pointer string, a, b any) []string {
	left, _ := a.(map[string]any)
	right, _ := b.(map[string]any)
	var diff []string
	for _, name := range slices.Sorted(maps.Keys(left)) {
		if _, inRight := right[name]; !inRight {
			diff = append(diff, difference(pointer+"/"+escapePointer(name), left[name], nil))
			continue
		}
		diff = append(diff, shapeDiff(pointer+"/"+escapePointer(name), left[name], right[name])...)
	}
	for _, name := range slices.Sorted(maps.Keys(right)) {
		if _, inLeft := left[name]; !inLeft {
			diff = append(diff, difference(pointer+"/"+escapePointer(name), nil, right[name]))
		}
	}
	return diff
}

func valueDiff(pointer string, a, b any) []string {
	if canonical(a) == canonical(b) {
		return nil
	}
	return []string{difference(pointer, a, b)}
}

func sameSet(a, b any) bool {
	return slices.Equal(setOf(a), setOf(b))
}

func setOf(value any) []string {
	values, isList := value.([]any)
	if !isList {
		if value == nil {
			return nil
		}
		values = []any{value}
	}
	set := make([]string, len(values))
	for index, member := range values {
		set[index] = canonical(member)
	}
	slices.Sort(set)
	return slices.Compact(set)
}

func sameArms(a, b any) bool {
	left, _ := a.([]any)
	right, _ := b.([]any)
	if len(left) != len(right) {
		return false
	}
	matched := make([]bool, len(right))
	for _, arm := range left {
		found := false
		for index, other := range right {
			if !matched[index] && len(shapeDiff("", arm, other)) == 0 {
				matched[index], found = true, true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func hasKey(object map[string]any, key string) bool {
	_, ok := object[key]
	return ok
}

func canonical(value any) string {
	if value == nil {
		return "absent"
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		panic("routing: a decoded JSON value does not encode: " + err.Error())
	}
	return string(encoded)
}

func difference(pointer string, a, b any) string {
	return fmt.Sprintf("%s: %s against %s", pointer, canonical(a), canonical(b))
}

func escapePointer(token string) string {
	return strings.ReplaceAll(strings.ReplaceAll(token, "~", "~0"), "/", "~1")
}
