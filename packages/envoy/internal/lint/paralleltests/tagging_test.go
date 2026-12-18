package paralleltests

import (
	"go/parser"
	"go/token"
	"strings"
	"testing"
)

// taggingOf answers tagAlone for a file whose constraint is the tag alone, whitespace aside and
// whatever comment comes before it; misshapen, with that constraint, for a file whose constraint
// names the tag in another shape (a conjunction, a disjunction, a negation, a parenthesised form);
// notOfTag for a file with no constraint, one of another tag, one of a tag that holds the tag's
// name in a longer one, and one whose `//go:build` line comes after its package clause; and an
// error for a constraint that does not parse.
func TestTaggingOfReadsTheConstraintBeforeThePackageClause(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		source string
		want   tagging
	}{
		{"//go:build twobuild\n\npackage tagged\n", tagAlone},
		{"// rows_test.go\n//go:build  twobuild \n\npackage tagged\n", tagAlone},
		{"//go:build twobuild && linux\n\npackage tagged\n", misshapen},
		{"//go:build twobuild || e2e\n\npackage tagged\n", misshapen},
		{"//go:build !twobuild\n\npackage tagged\n", misshapen},
		{"//go:build (twobuild)\n\npackage tagged\n", misshapen},
		{"package tagged\n", notOfTag},
		{"//go:build e2e\n\npackage tagged\n", notOfTag},
		{"//go:build twobuilds\n\npackage tagged\n", notOfTag},
		{"package tagged\n\n//go:build twobuild\n", notOfTag},
	} {
		file, err := parser.ParseFile(token.NewFileSet(), "tagged_test.go", row.source, parser.ParseComments)
		if err != nil {
			t.Fatalf("parse %q: %v", row.source, err)
		}
		got, line, err := taggingOf(file, "twobuild")
		if err != nil || got != row.want {
			t.Errorf("taggingOf(%q) = %d, %v, want %d", row.source, got, err, row.want)
		}
		if got == misshapen && (line == nil || !strings.HasPrefix(row.source, line.Text)) {
			t.Errorf("taggingOf(%q) answered the constraint %v, want its first line", row.source, line)
		}
	}
	file, err := parser.ParseFile(token.NewFileSet(), "tagged_test.go", "//go:build twobuild &&\n\npackage tagged\n", parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := taggingOf(file, "twobuild"); err == nil {
		t.Error("taggingOf of a constraint that does not parse answered no error")
	}
}
