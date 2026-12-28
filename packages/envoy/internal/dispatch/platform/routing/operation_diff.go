package routing

import (
	"maps"
	"slices"
	"strconv"
	"strings"
)

// OperationDiff names each difference between two operations of an OpenAPI document. Every value has
// to be the same, and each list in the same order, but for a schema, which is judged as
// ClientShapeDiff judges it. Each difference starts with its JSON pointer and a colon.
func OperationDiff(a, b []byte) []string {
	return diffOf(a, b, func(pointer string, a, b any) []string { return entryDiff(pointer, a, b, shapeDiff) })
}

// entryDiff walks two values to their leaves, and hands each member named schema to schema.
func entryDiff(pointer string, a, b any, schema func(pointer string, a, b any) []string) []string {
	var diff []string
	if left, right, both := bothOf[map[string]any](a, b); both {
		keys := slices.AppendSeq(slices.Collect(maps.Keys(left)), maps.Keys(right))
		slices.Sort(keys)
		for _, key := range slices.Compact(keys) {
			at := pointer + "/" + escapePointer(key)
			switch {
			case key == "schema":
				diff = append(diff, schema(at, left[key], right[key])...)
			case strings.HasPrefix(key, "x-"):
				// What an extension calls schema is a value like its others.
				diff = append(diff, entryDiff(at, left[key], right[key], valueDiff)...)
			default:
				diff = append(diff, entryDiff(at, left[key], right[key], schema)...)
			}
		}
		return diff
	}
	if left, right, both := bothOf[[]any](a, b); both {
		for index := range max(len(left), len(right)) {
			var before, after any
			if index < len(left) {
				before = left[index]
			}
			if index < len(right) {
				after = right[index]
			}
			diff = append(diff, entryDiff(pointer+"/"+strconv.Itoa(index), before, after, schema)...)
		}
		return diff
	}
	return valueDiff(pointer, a, b)
}

func bothOf[T any](a, b any) (left, right T, both bool) {
	left, isLeft := a.(T)
	right, isRight := b.(T)
	return left, right, isLeft && isRight
}
