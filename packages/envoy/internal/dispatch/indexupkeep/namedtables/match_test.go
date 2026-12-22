package namedtables

import (
	"slices"
	"strings"
	"testing"
)

// TestTheTablesSettingMatchesNamesAndPrefixes: an entry names one table by its schema and name, or
// every table of a schema whose name starts with a prefix that ends in *, as the catalog spells
// them; a prefix entry matches no table whose name is shorter than the prefix, and no table of
// another schema. The setting refuses an entry with no schema, a * anywhere but last, and an empty
// entry, each naming the entry, and an unset setting names no table.
func TestTheTablesSettingMatchesNamesAndPrefixes(t *testing.T) {
	t.Parallel()
	matches, err := Parse("public.meaning_vectors_p_*, public.embeddings")
	if err != nil {
		t.Fatalf("Parse = %v, want the two entries", err)
	}
	want := []Match{{Schema: "public", Name: "meaning_vectors_p_", Prefix: true}, {Schema: "public", Name: "embeddings"}}
	if !slices.Equal(matches, want) {
		t.Fatalf("Parse = %+v, want %+v", matches, want)
	}
	for _, row := range []struct {
		schema, table string
		want          bool
	}{
		{"public", "meaning_vectors_p_abc", true},
		{"public", "meaning_vectors_p_", true},
		{"public", "meaning_vectors", false},
		{"other", "meaning_vectors_p_abc", false},
		{"public", "embeddings", true},
		{"public", "embeddings_write_counts", false},
		{"other", "embeddings", false},
	} {
		got := slices.ContainsFunc(matches, func(m Match) bool { return m.Matches(row.schema, row.table) })
		if got != row.want {
			t.Errorf("%s.%s matched = %t, want %t", row.schema, row.table, got, row.want)
		}
	}
	if matches, err := Parse(""); err != nil || len(matches) != 0 {
		t.Errorf("Parse of the unset setting = %+v, %v, want no table and no error", matches, err)
	}
	for _, row := range []struct{ raw, names string }{
		{"embeddings", `"embeddings"`},
		{"public.embeddings,,public.t", `empty`},
		{"public.embeddings, ", `empty`},
		{"public.meaning_*_p", `"public.meaning_*_p"`},
		{"pub*.t", `"pub*.t"`},
		{".t", `".t"`},
		{"public.", `"public."`},
		{"public.*", `"public.*"`},
	} {
		if matches, err := Parse(row.raw); err == nil || !strings.Contains(err.Error(), row.names) {
			t.Errorf("Parse(%q) = %+v, %v, want a refusal naming %s", row.raw, matches, err, row.names)
		}
	}
}
