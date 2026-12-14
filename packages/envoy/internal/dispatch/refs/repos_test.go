package refs

import (
	"errors"
	"strings"
	"testing"
)

// A name is held to GitHub's bound as a GitHub path carries it, since the halves SplitGitHubRepo
// answers go into the path as they are: a stored name that still ends in `.git` is up to 100
// characters with its suffix, so `acme/<96 characters>.git` is taken and `acme/<97 characters>.git`
// is refused, though 97 characters are left once that `.git` is trimmed, and a stored
// `acme/<100 characters>.git`, 104 characters in the path, is refused. Once that `.git` is
// trimmed the name is still held to the rule, so a name GitHub would hold as nothing, `.` or `..`
// is refused. The halves come back as full spells them.
//
// The negative control is the bound put to the trimmed name alone, as it was, which takes
// `acme/<97 characters>.git` and `acme/<100 characters>.git`.
func TestSplitGitHubRepoBoundsTheNameAsTheGitHubPathCarriesIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		full string
		ok   bool
	}{
		{full: "acme/widgets", ok: true},
		{full: "Acme/Widgets.git", ok: true},
		{full: "acme/" + strings.Repeat("a", 100), ok: true},
		{full: "acme/" + strings.Repeat("a", 101)},
		{full: "acme/" + strings.Repeat("a", 96) + ".git", ok: true},
		{full: "acme/" + strings.Repeat("a", 97) + ".git"},
		{full: "acme/" + strings.Repeat("a", 100) + ".git"},
		{full: "acme/x.git.git", ok: true},
		{full: "acme/.git"},
		{full: "acme/...git"},
		{full: "acme/..git"},
		{full: "acme/.."},
		{full: "acme/."},
		{full: "acme/"},
		{full: "acme"},
		{full: "-acme/widgets"},
	} {
		owner, name, err := SplitGitHubRepo(row.full)
		switch {
		case row.ok && (err != nil || owner+"/"+name != row.full):
			t.Errorf("SplitGitHubRepo(%q) = %q, %q, %v; want its halves as written", row.full, owner, name, err)
		case !row.ok && (!errors.Is(err, ErrNotGitHubRepo) || !strings.Contains(err.Error(), `"`+row.full+`"`)):
			t.Errorf("SplitGitHubRepo(%q) = %q, %q, %v; want ErrNotGitHubRepo naming it", row.full, owner, name, err)
		}
	}
}
