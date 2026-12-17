package store

import (
	"slices"
	"testing"
)

// TestNoIndexIsRetiredYet: this release retires no index, so a recurring rebuild may rebuild every
// index it finds. The control swaps in a list of one: IndexRetired then answers true for that
// index's schema-qualified name alone, and RetiredIndexes lists it, so the empty answers above come
// from the empty list and not from a reader that never says yes.
func TestNoIndexIsRetiredYet(t *testing.T) {
	// Not parallel: its control swaps retiredIndexes, a package variable every other test reads through IndexRetired.
	if got := RetiredIndexes(); len(got) != 0 {
		t.Errorf("RetiredIndexes() = %q, want none", got)
	}
	if IndexRetired("public.embeddings_cosine") {
		t.Error("IndexRetired(public.embeddings_cosine) = true, want false: this release retires no index")
	}

	kept := retiredIndexes
	t.Cleanup(func() { retiredIndexes = kept })
	retiredIndexes = []retiredIndex{{schema: "public", table: "embeddings", name: "embeddings_cosine"}}
	if got := RetiredIndexes(); !slices.Equal(got, []string{"public.embeddings_cosine"}) {
		t.Errorf("control: RetiredIndexes() with one entry = %q, want [public.embeddings_cosine]", got)
	}
	for name, want := range map[string]bool{
		"public.embeddings_cosine":       true,
		"embeddings_cosine":              false,
		"public.embeddings_cosine_issue": false,
		"other.embeddings_cosine":        false,
	} {
		if got := IndexRetired(name); got != want {
			t.Errorf("control: IndexRetired(%q) with public.embeddings_cosine retired = %t, want %t", name, got, want)
		}
	}
}
