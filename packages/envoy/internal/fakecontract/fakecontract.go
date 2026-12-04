// Package fakecontract compares two JSON answers by their shape, as the contract tests of the Go
// fakes of Dispatch's browser harness hold a fake's answer to the real program's, and the real
// program's answer to its capture: cipherfake's TestTheFakeAnswersAsTheBrokerDoes and
// cmd/listener's TestTheFakeListenerAnswersAsTheListenerDoes. Each test passes its own vocabulary
// (ShapeDifferences) and normalizes its own captures.
package fakecontract

import (
	"fmt"
	"slices"
)

// ShapeDifferences is each member at path or below it that one of a and b has and the other has
// not, or that the two give values of different JSON types, named by its path ($.pending[0].kind),
// and each member named in vocabulary whose strings differ: vocabulary is the members whose value
// is a word of a closed set that a reader branches on, so a fake that answers another word there
// differs. aName and bName are the two sides as a difference names them ("the broker", "the
// fake"). An empty list and one that lists something differ. Otherwise each element of one list is
// held to the other's element at its index, or to the other's last element past its end: a list's
// length is a value, as a string's is, so two lists of one shape and of different lengths differ
// in nothing. a and b are values json.Unmarshal decoded into an any.
func ShapeDifferences(path string, a, b any, aName, bName string, vocabulary []string) []string {
	if typeA, typeB := JSONType(a), JSONType(b); typeA != typeB {
		return []string{fmt.Sprintf("%s: %s gives %s, %s gives %s", path, aName, typeA, bName, typeB)}
	}
	var differences []string
	switch a := a.(type) {
	case map[string]any:
		b := b.(map[string]any)
		names := make([]string, 0, len(a)+len(b))
		for name := range a {
			names = append(names, name)
		}
		for name := range b {
			if _, both := a[name]; !both {
				names = append(names, name)
			}
		}
		slices.Sort(names)
		for _, name := range names {
			valueA, inA := a[name]
			valueB, inB := b[name]
			switch {
			case !inB:
				differences = append(differences, fmt.Sprintf("%s.%s: %s answers it (%s), %s does not", path, name, aName, JSONType(valueA), bName))
			case !inA:
				differences = append(differences, fmt.Sprintf("%s.%s: %s answers it (%s), %s does not", path, name, bName, JSONType(valueB), aName))
			default:
				differences = append(differences, ShapeDifferences(path+"."+name, valueA, valueB, aName, bName, vocabulary)...)
				if slices.Contains(vocabulary, name) && JSONType(valueA) == "a string" && valueA != valueB {
					differences = append(differences, fmt.Sprintf("%s.%s: %s answers %q, %s %q", path, name, aName, valueA, bName, valueB))
				}
			}
		}
	case []any:
		b := b.([]any)
		if (len(a) == 0) != (len(b) == 0) {
			differences = append(differences, fmt.Sprintf("%s: %s lists %d, %s lists %d", path, aName, len(a), bName, len(b)))
			break
		}
		for i := range max(len(a), len(b)) {
			differences = append(differences, ShapeDifferences(fmt.Sprintf("%s[%d]", path, i),
				a[min(i, len(a)-1)], b[min(i, len(b)-1)], aName, bName, vocabulary)...)
		}
	}
	return differences
}

// JSONType is the JSON type of a value json.Unmarshal decoded into an any.
func JSONType(value any) string {
	switch value.(type) {
	case nil:
		return "null"
	case bool:
		return "a boolean"
	case float64:
		return "a number"
	case string:
		return "a string"
	case []any:
		return "an array"
	case map[string]any:
		return "an object"
	}
	return fmt.Sprintf("%T", value)
}

// RefusalCode is a refusal's code, the string member code of a JSON object json.Unmarshal decoded
// into an any, "" for a body that names none.
func RefusalCode(body any) string {
	if object, ok := body.(map[string]any); ok {
		if code, ok := object["code"].(string); ok {
			return code
		}
	}
	return ""
}
