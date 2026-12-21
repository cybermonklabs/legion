package api

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// The type of a /api/v2 refusal names its code's entry on the docs site's page of problem types,
// and the entry says what the code means: its doc comment at its declaration, or the conditions the
// /api/v2 rows declare it for.
func TestEachV2CodeHasAMeaning(t *testing.T) {
	t.Parallel()
	items, err := apicode.ProblemTypes(V2RowRefusals())
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		if item.Meaning == "" {
			t.Errorf("%s has no meaning: no /api/v2 row declares a condition for it, and its declaration in apicode has no doc comment with a sentence that begins with its Go identifier", item.Code)
		}
	}
}
