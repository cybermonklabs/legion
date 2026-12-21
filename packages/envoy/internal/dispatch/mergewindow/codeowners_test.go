package mergewindow_test

import (
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// A path's owners are those of the last line of the CODEOWNERS file whose pattern matches it, as
// GitHub reads the file: gitignore patterns, where a pattern with no slash but a trailing one
// matches at any depth, a leading or inner slash anchors it to the root, a trailing slash matches
// a directory and everything under it, a last segment `*` matches one level alone and `**/`
// matches any leading directories; a line with no owner owns nothing, so a file it matches last
// has no owner; a line GitHub cannot read (`!` negation, `[ ]` ranges) is skipped; and the first
// `#` no `\` escapes starts a comment, also inside a pattern, while `\#` is a literal `#`. A parser
// that keeps the first match, anchors an unanchored pattern, lets `docs/*`
// reach a nested file, lets a trailing slash match a file of that name, or keeps the owners of
// an earlier line for a file an ownerless line matches last fails a case.
func TestCodeOwnersFollowsGitHubsRules(t *testing.T) {
	t.Parallel()
	owners := mergewindow.ParseCodeOwners(`# The owners of the repository.
* @everyone
*.go @gophers   # Go files anywhere

/docs/ @docs
docs/*.md @writers
**/AGENTS.md @sjawhar
skills/ @sjawhar
**/logs @ops
/apps/ @octocat @acme/Platform
/apps/github
reports/* @analysts
!vendor/ @nobody
[abc].txt @nobody
/notes/C\#/ @x # the C# notes
/drafts/a#b @z
`)
	for _, row := range []struct {
		path string
		want []string
	}{
		{"README", []string{"@everyone"}},
		{"main.go", []string{"@gophers"}},
		{"cmd/tool/main.go", []string{"@gophers"}},
		{"docs/index.md", []string{"@writers"}},
		{"docs/guide/index.md", []string{"@docs"}},
		{"docs/guide/main.go", []string{"@docs"}},
		{"api/docs/index.md", []string{"@everyone"}},
		{"docs", []string{"@everyone"}},
		{"AGENTS.md", []string{"@sjawhar"}},
		{"packages/envoy/AGENTS.md", []string{"@sjawhar"}},
		{"skills/x/SKILL.md", []string{"@sjawhar"}},
		{"packages/pi/skills/x/SKILL.md", []string{"@sjawhar"}},
		{"skills", []string{"@everyone"}},
		{"logs", []string{"@ops"}},
		{"logs/today.txt", []string{"@ops"}},
		{"build/deep/logs/today.txt", []string{"@ops"}},
		{"apps/web/index.html", []string{"@octocat", "@acme/Platform"}},
		{"apps/github/index.html", nil},
		{"apps/github", nil},
		{"reports/q1.csv", []string{"@analysts"}},
		{"reports/2026/q1.csv", []string{"@everyone"}},
		{"vendor/lib.c", []string{"@everyone"}},
		{"a.txt", []string{"@everyone"}},
		{"notes/C#/a.md", []string{"@x"}},
		{"drafts/a", nil},
		{"drafts/a#b", []string{"@everyone"}},
	} {
		if got := owners.Owners(row.path); !slices.Equal(got, row.want) {
			t.Errorf("the owners of %s are %q, want %q", row.path, got, row.want)
		}
	}
}

// Of a change's files, each distinct set of owners is one set, at the first file it owns in path
// order, its owners as the line names them, the logins of the users it names, lower-cased, whose
// approval counts for it, an email or a team adding none, and whether it names a team, whose
// approval GitHub's review decision answers for. A file no line owns adds no set.
func TestCodeOwnersSetsOfAChange(t *testing.T) {
	t.Parallel()
	owners := mergewindow.ParseCodeOwners("skills/ @sjawhar\n**/SKILL.md @SJawhar\n/apps/ @octocat @acme/platform docs@example.com\n/free/\n")
	files := []string{"skills/z/SKILL.md", "README", "apps/web/index.html", "skills/a/SKILL.md", "free/x", "skills/a/notes.md"}
	want := []mergewindow.CodeOwnerSet{
		{Path: "apps/web/index.html", Owners: []string{"@octocat", "@acme/platform", "docs@example.com"}, Members: []string{"octocat"}, Team: true},
		{Path: "skills/a/SKILL.md", Owners: []string{"@SJawhar"}, Members: []string{"sjawhar"}},
	}
	if sets := owners.Sets(files); !reflect.DeepEqual(sets, want) {
		t.Fatalf("the sets are %+v, want %+v", sets, want)
	}
	if sets := owners.Sets([]string{"README"}); len(sets) != 0 {
		t.Fatalf("a change no line owns has the sets %+v, want none", sets)
	}
}
