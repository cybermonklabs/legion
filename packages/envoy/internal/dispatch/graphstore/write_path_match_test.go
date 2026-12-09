package graphstore

import (
	"strings"
	"testing"
)

// mapPathMatchSplit is mapPathMatch as it was before it stopped allocating:
// both paths split by mapSegments, and the rest of the read path joined again.
func mapPathMatchSplit(stored, read string) (covered bool, rest string, partial bool) {
	storedSegments, readSegments := mapSegments(stored), mapSegments(read)
	for at := range min(len(storedSegments), len(readSegments)) {
		if !mapSegmentMatch(storedSegments[at], readSegments[at]) {
			return false, "", false
		}
	}
	if len(storedSegments) <= len(readSegments) {
		return true, strings.Join(readSegments[len(storedSegments):], "."), false
	}
	return false, "", true
}

// Prediction: mapPathMatch gives the split matcher's covered, rest and partial
// for every pair of the distinct paths of 0 to 3 segments drawn from "", a,
// b, [], [key], [0] and x%2Ey, empty leading, trailing and inner segments
// among them.
func TestWritePathMapPathMatchAgreesWithSplitMatching(t *testing.T) {
	segments := []string{"", "a", "b", "[]", "[key]", "[0]", "x%2Ey"}
	seen := map[string]bool{}
	var paths []string
	var build func(prefix []string)
	build = func(prefix []string) {
		if path := strings.Join(prefix, "."); !seen[path] {
			seen[path] = true
			paths = append(paths, path)
		}
		if len(prefix) == 3 {
			return
		}
		for _, segment := range segments {
			build(append(prefix[:len(prefix):len(prefix)], segment))
		}
	}
	build(nil)
	for _, stored := range paths {
		for _, read := range paths {
			covered, rest, partial := mapPathMatch(stored, read)
			wantCovered, wantRest, wantPartial := mapPathMatchSplit(stored, read)
			if covered != wantCovered || rest != wantRest || partial != wantPartial {
				t.Fatalf("mapPathMatch(%q, %q) = (%v, %q, %v), want (%v, %q, %v)",
					stored, read, covered, rest, partial, wantCovered, wantRest, wantPartial)
			}
		}
	}
}

// mapPathMatchSink keeps each result, so no call is optimised away.
var mapPathMatchSink struct {
	covered, partial bool
	rest             string
}

// Prediction: no allocation for a covered match, a match with a rest, a
// partial match or a mismatch.
func TestWritePathMapPathMatchAllocatesNothing(t *testing.T) {
	for _, pair := range []struct{ name, stored, read string }{
		{"covered", "a.b", "a.b"},
		{"remainder", "a", "a.b.[0]"},
		{"partial", "a.b.c", "a"},
		{"mismatch", "a.[key]", "a.[0]"},
	} {
		allocations := testing.AllocsPerRun(100, func() {
			mapPathMatchSink.covered, mapPathMatchSink.rest, mapPathMatchSink.partial = mapPathMatch(pair.stored, pair.read)
		})
		if allocations != 0 {
			t.Errorf("%s: mapPathMatch(%q, %q) allocated %v times per call", pair.name, pair.stored, pair.read, allocations)
		}
	}
}
