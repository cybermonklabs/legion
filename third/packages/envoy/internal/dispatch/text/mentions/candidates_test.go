package mentions

import (
	"slices"
	"strings"
	"testing"
)

func TestCandidateOffsetsIncludeReferencesThatResolveOnlyLater(t *testing.T) {
	t.Parallel()
	const body = "See CORE-120, #q-later, and dispatch://CORE-2, plus `CORE-9`."
	want := []int{strings.Index(body, "CORE-120"), strings.Index(body, "#q-later"), strings.Index(body, "dispatch://"), strings.Index(body, "CORE-9")}
	if got := CandidateOffsets(body); !slices.Equal(got, want) {
		t.Fatalf("candidate offsets = %v, want %v", got, want)
	}
	if got := CandidateOffsets("No reference here."); len(got) != 0 {
		t.Fatalf("plain paragraph has candidates %v", got)
	}
}
