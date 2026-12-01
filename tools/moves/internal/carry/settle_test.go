package carry_test

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/carry"
	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
)

// splitGuideWithout is the guide with the lines of entry name taken out.
func splitGuideWithout(t *testing.T, name string) string {
	t.Helper()
	entry := map[string]string{
		"alpha": "# Alpha's reason.\nentry alpha\n  value 1\n\n",
		"beta":  "entry beta\n  value 2\n\n",
	}[name]
	if !strings.Contains(splitGuide, entry) {
		t.Fatalf("the guide holds no entry %s", name)
	}
	return strings.Replace(splitGuide, entry, "", 1)
}

const (
	splitSkeleton = "# The guide.\nRead each entry.\n\n@entry docs/guide/entry-alpha\n@entry docs/guide/entry-beta\n@entry docs/guide/entry-gamma\n"
	alphaEntry    = "# Alpha's reason.\nentry alpha\n  value 1\n\n"
)

// splitShow is path at rev, or "" with ok false where rev's tree holds no path.
func splitShow(t *testing.T, dir, rev, path string) (string, bool) {
	t.Helper()
	out, err := openRepo(t, dir).Run(context.Background(), nil, "cat-file", "blob", rev+":"+path)
	return string(out), err == nil
}

// Each settle rule the map declares settles the one overlap it names on a per-entry file, which
// git's merge leaves in conflict, and the carry merges clean: removed (one side removed an entry
// and the other changed only its comment lines), reason (both added one entry and only one wrote
// comment lines) and appended (one side only added comment lines above the entry's unchanged
// body). A conflict no rule covers, or one only an undeclared rule covers, stays: exit 2. Under
// jj, a settled entry is written and the conflict left beside it is jj's own.
func TestTransformedBaseCarrySettleRules(t *testing.T) {
	testrepo.Isolate(t)
	all := []string{"removed", "reason", "appended"}
	for _, tc := range []struct {
		name         string
		settle       []string
		onMain       map[string]string
		removeOnMain []string
		onBranch     map[string]string
		rule         string
		path         string
		// want is the path's content after the carry; gone means the carry removed it.
		want string
		gone bool
	}{
		{
			name:   "removed: main removed the entry, the branch changed only its comment",
			settle: all, removeOnMain: []string{entryPath("alpha")},
			onMain:   map[string]string{splitShared: strings.Replace(splitSkeleton, "@entry docs/guide/entry-alpha\n", "", 1)},
			onBranch: map[string]string{splitShared: strings.Replace(splitGuide, "# Alpha's reason.", "# Alpha's better reason.", 1)},
			rule:     "removed", path: entryPath("alpha"), gone: true,
		},
		{
			name:     "removed: the branch removed the entry, main changed only its comment",
			settle:   all,
			onMain:   map[string]string{entryPath("alpha"): strings.Replace(alphaEntry, "# Alpha's reason.", "# Alpha's better reason.", 1)},
			onBranch: map[string]string{splitShared: splitGuideWithout(t, "alpha")},
			rule:     "removed", path: entryPath("alpha"), gone: true,
		},
		{
			name:   "reason: both added the entry, and only the branch wrote a comment",
			settle: all,
			onMain: map[string]string{
				entryPath("delta"): "entry delta\n  value 4\n",
				splitShared:        splitSkeleton + "@entry docs/guide/entry-delta\n",
			},
			onBranch: map[string]string{splitShared: splitGuide + "\n# Delta's reason.\nentry delta\n  value 4\n"},
			rule:     "reason", path: entryPath("delta"), want: "# Delta's reason.\nentry delta\n  value 4\n",
		},
		{
			name:   "reason: both added the entry, and only main wrote a comment",
			settle: all,
			onMain: map[string]string{
				entryPath("delta"): "# Delta's reason.\nentry delta\n  value 4\n",
				splitShared:        splitSkeleton + "@entry docs/guide/entry-delta\n",
			},
			onBranch: map[string]string{splitShared: splitGuide + "\nentry delta\n  value 4\n"},
			rule:     "reason", path: entryPath("delta"), want: "# Delta's reason.\nentry delta\n  value 4\n",
		},
		{
			name:     "appended: the branch only added a comment line, main changed the entry's start line",
			settle:   all,
			onMain:   map[string]string{entryPath("alpha"): strings.Replace(alphaEntry, "entry alpha\n", "entry alpha on main\n", 1)},
			onBranch: map[string]string{splitShared: strings.Replace(splitGuide, "# Alpha's reason.\n", "# Alpha's reason.\n# More of alpha's reason.\n", 1)},
			rule:     "appended", path: entryPath("alpha"),
			want: "# Alpha's reason.\n# More of alpha's reason.\nentry alpha on main\n  value 1\n\n",
		},
		{
			name:     "appended: main only added a comment line, the branch changed the comment and the body",
			settle:   all,
			onMain:   map[string]string{entryPath("alpha"): strings.Replace(alphaEntry, "# Alpha's reason.\n", "# Alpha's reason.\n# Main's note.\n", 1)},
			onBranch: map[string]string{splitShared: strings.Replace(strings.Replace(splitGuide, "# Alpha's reason.", "# Alpha's reason, revised.", 1), "  value 1\n", "  value 1 by the branch\n", 1)},
			rule:     "appended", path: entryPath("alpha"),
			want: "# Alpha's reason, revised.\n# Main's note.\nentry alpha\n  value 1 by the branch\n\n",
		},
		{
			name:     "no rule: both changed the entry's value",
			settle:   all,
			onMain:   map[string]string{entryPath("beta"): "entry beta\n  value 2 on main\n\n"},
			onBranch: map[string]string{splitShared: strings.Replace(splitGuide, "  value 2\n", "  value 2 by the branch\n", 1)},
			path:     entryPath("beta"),
		},
		{
			name:   "an undeclared rule: reason's overlap, with reason not declared",
			settle: []string{"removed", "appended"},
			onMain: map[string]string{
				entryPath("delta"): "entry delta\n  value 4\n",
				splitShared:        splitSkeleton + "@entry docs/guide/entry-delta\n",
			},
			onBranch: map[string]string{splitShared: splitGuide + "\n# Delta's reason.\nentry delta\n  value 4\n"},
			path:     entryPath("delta"),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSplit(t, splitGuideMap(tc.settle...), tc.onMain, tc.removeOnMain, tc.onBranch)
			o := runCarry(t, carry.Options{Dir: s.dir, Target: "main"})
			if tc.rule == "" {
				if o.err != nil || o.code != 2 || !slices.Equal(o.result.Conflicted, []string{tc.path}) {
					t.Fatalf("want exit 2 with %s left in conflict:\n%s\nConflicted: %v", tc.path, o, o.result.Conflicted)
				}
				if strings.Contains(o.stdout, "SETTLED") {
					t.Fatalf("a rule settled what no declared rule covers:\n%s", o)
				}
				if content := testrepo.Read(t, s.dir, tc.path); !strings.Contains(content, "<<<<<<< ") {
					t.Fatalf("%s holds no conflict markers:\n%s", tc.path, content)
				}
				return
			}
			if o.err != nil || o.code != 0 {
				t.Fatalf("the carry did not settle %s by %s and merge clean:\n%s", tc.path, tc.rule, o)
			}
			if !strings.Contains(o.stdout, "legion-carry: SETTLED ["+tc.rule+"]: "+tc.path+": ") {
				t.Fatalf("the report does not say %s was settled by %s:\n%s", tc.path, tc.rule, o)
			}
			got, ok := splitShow(t, s.dir, "HEAD", tc.path)
			switch {
			case tc.gone && ok:
				t.Fatalf("%s is still in the carried tree:\n%s", tc.path, got)
			case !tc.gone && got != tc.want:
				t.Fatalf("%s = %q, want %q", tc.path, got, tc.want)
			}
			if status := testrepo.Git(t, s.dir, "status", "--porcelain"); status != "" {
				t.Fatalf("the checkout is not clean after the carry: %s", status)
			}
		})
	}

	// One entry settled and one conflict left, in git and in jj: the settled entry is written and
	// is no unmerged path, and only the other is left in conflict.
	onMain := map[string]string{
		entryPath("beta"): "entry beta\n  value 2 on main\n\n",
		splitShared:       strings.Replace(splitSkeleton, "@entry docs/guide/entry-alpha\n", "", 1),
	}
	onBranch := map[string]string{splitShared: strings.Replace(strings.Replace(splitGuide, "# Alpha's reason.", "# Alpha's better reason.", 1), "  value 2\n", "  value 2 by the branch\n", 1)}
	s := newSplit(t, splitGuideMap(all...), onMain, []string{entryPath("alpha")}, onBranch)
	beta := entryPath("beta")

	t.Run("settled beside a conflict, git", func(t *testing.T) {
		dir := t.TempDir()
		testrepo.Git(t, dir, "clone", "-q", "--no-local", s.dir, ".")
		testrepo.Git(t, dir, "checkout", "-q", s.head)
		o := runCarry(t, carry.Options{Dir: dir})
		if o.err != nil || o.code != 2 || !slices.Equal(o.result.Conflicted, []string{beta}) {
			t.Fatalf("want exit 2 with only %s in conflict:\n%s\nConflicted: %v", beta, o, o.result.Conflicted)
		}
		if !strings.Contains(o.stdout, "legion-carry: SETTLED [removed]: "+entryPath("alpha")+": ") {
			t.Fatalf("the report does not say alpha was settled:\n%s", o)
		}
		if unmerged := testrepo.Git(t, dir, "ls-files", "--unmerged"); strings.Contains(unmerged, entryPath("alpha")) || !strings.Contains(unmerged, beta) {
			t.Fatalf("git ls-files --unmerged =\n%s\nwant %s alone", unmerged, beta)
		}
		if _, err := testrepo.Try(dir, "git", "cat-file", "-e", ":0:"+entryPath("alpha")); err == nil {
			t.Fatalf("the index still holds the settled-away %s", entryPath("alpha"))
		}
	})

	t.Run("settled beside a conflict, jj", func(t *testing.T) {
		testrepo.RequireJJ(t)
		for _, mode := range []string{"--colocate", "--no-colocate"} {
			t.Run(mode, func(t *testing.T) {
				ws := filepath.Join(t.TempDir(), "ws")
				testrepo.JJ(t, filepath.Dir(ws), "git", "clone", mode, s.dir, ws)
				testrepo.JJ(t, ws, "new", s.head)
				o := runCarry(t, carry.Options{Dir: ws})
				if o.err != nil || o.code != 2 || !slices.Equal(o.result.Conflicted, []string{beta}) {
					t.Fatalf("want exit 2 with only %s in conflict:\n%s\nConflicted: %v", beta, o, o.result.Conflicted)
				}
				if got := testrepo.JJ(t, ws, "file", "list", "-r", "@", "-T", `if(conflict, path ++ "\n")`); got != beta {
					t.Fatalf("@'s conflicted paths are %q, want %s", got, beta)
				}
				if files := testrepo.JJ(t, ws, "file", "list", "-r", "@"); strings.Contains(files, entryPath("alpha")) {
					t.Fatalf("@ still holds the settled-away %s:\n%s", entryPath("alpha"), files)
				}
				noLeftovers(t, ws)
			})
		}
	})
}
