package carry_test

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/carry"
	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
)

// The history of a TypeScript carry over a move. B holds roving.ts under the moved
// directory, peer.ts beside it and main.ts, which imports roving.ts; U is the move of
// web/src/features/shell to web/src/lib/shell, made as a move pull request makes it; the branch H
// adds pane.ts, an importer of roving.ts, adds added.ts under the moved directory, which imports
// peer.ts and roving.ts, adds an import of pane.ts to main.ts beside its import of roving.ts, and
// adds outside/branch-importer.ts, which no reads pattern selects and which does not move.
const (
	tsMoveID       = "20261210120000-shell"
	tsRoving       = "export const roving = () => \"roving ok\";\n"
	tsPeer         = "export const peer = \"peer\";\n"
	tsMainB        = "import { roving } from \"./features/shell/roving\";\nconsole.log(roving());\n"
	tsMainH        = "import { roving } from \"./features/shell/roving\";\nimport { pane } from \"./features/inbox/pane\";\nconsole.log(roving());\nconsole.log(pane());\n"
	tsMainCarried  = "import { roving } from \"./lib/shell/roving\";\nimport { pane } from \"./features/inbox/pane\";\nconsole.log(roving());\nconsole.log(pane());\n"
	tsPane         = "import { roving } from \"../shell/roving\";\n\nexport const pane = () => roving().replace(\"roving\", \"pane\");\n"
	tsPaneCarried  = "import { roving } from \"../../lib/shell/roving\";\n\nexport const pane = () => roving().replace(\"roving\", \"pane\");\n"
	tsAdded        = "import { peer } from \"../peer\";\nimport { roving } from \"./roving\";\n\nexport const added = () => peer + roving();\n"
	tsAddedCarried = "import { peer } from \"../../features/peer\";\nimport { roving } from \"./roving\";\n\nexport const added = () => peer + roving();\n"
	tsOutside      = "import { roving } from \"../web/src/features/shell/roving\";\n\nconsole.log(roving());\n"
)

func tsShellMap(reads []string) manifest.Manifest {
	return manifest.Manifest{
		ID: tsMoveID, Kind: manifest.FileRename,
		Sources: []string{"web/src/features/shell"}, Destinations: []string{"web/src/lib/shell"},
		Reads: reads, Writes: []string{"web/src"},
	}
}

// newTSHistory builds the history with the move m in a git repository, with main at U and the
// branch checked out at H.
func newTSHistory(t *testing.T, m manifest.Manifest) rename {
	t.Helper()
	dir := testrepo.Init(t, map[string]string{
		"web/src/features/shell/roving.ts": tsRoving,
		"web/src/features/peer.ts":         tsPeer,
		"web/src/main.ts":                  tsMainB,
	})
	r := openRepo(t, dir)
	base := testrepo.Git(t, dir, "rev-parse", "HEAD")
	upstream := testrepo.MoveCommit(t, r, base, m)
	testrepo.Git(t, dir, "update-ref", "refs/heads/main", upstream)
	testrepo.Git(t, dir, "checkout", "-q", "-b", "branch", base)
	head := testrepo.Commit(t, dir, map[string]string{
		"web/src/features/inbox/pane.ts":  tsPane,
		"web/src/features/shell/added.ts": tsAdded,
		"web/src/main.ts":                 tsMainH,
		"outside/branch-importer.ts":      tsOutside,
	}, nil, "branch work")
	return rename{dir: dir, base: base, upstream: upstream, head: head, repo: r}
}

// tsCarried is the carried tree's files with reads web/src/**: every importer of a moved file and
// every moved file with its specifiers at the new paths, and the file outside reads as the branch
// wrote it.
func tsCarried() map[string]string {
	return map[string]string{
		"web/src/features/inbox/pane.ts": tsPaneCarried,
		"web/src/lib/shell/added.ts":     tsAddedCarried,
		"web/src/lib/shell/roving.ts":    tsRoving,
		"web/src/main.ts":                tsMainCarried,
		"outside/branch-importer.ts":     tsOutside,
	}
}

// tsRequireCarried holds the tree of rev to want, file by file and byte for byte, with nothing
// left under the moved directory's old path.
func tsRequireCarried(t *testing.T, r *gitx.Repo, rev string, want map[string]string) {
	t.Helper()
	ctx := context.Background()
	entries, err := r.LsTree(ctx, rev)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Path, "web/src/features/shell/") {
			t.Errorf("%s is left at the moved directory's old path", e.Path)
		}
	}
	paths := make([]string, 0, len(want))
	for p := range want {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	for _, p := range paths {
		content, err := r.Blob(ctx, rev+":"+p)
		if err != nil {
			t.Errorf("the carried tree has no %s: %v", p, err)
			continue
		}
		if string(content) != want[p] {
			t.Errorf("%s =\n%s\nwant\n%s", p, content, want[p])
		}
	}
}

// A branch that adds an importer of a moved file and a file under the moved directory carries
// clean over the move, in a git checkout and in a jj workspace, colocated and not, with both
// files' specifiers at the new paths; a map whose reads is empty still rewrites the branch's new
// file under the moved directory, which moves.
func TestCarryTypeScript(t *testing.T) {
	testrepo.RequireBun(t)
	testrepo.Isolate(t)

	t.Run("git", func(t *testing.T) {
		h := newTSHistory(t, tsShellMap([]string{"web/src/**"}))
		o := runCarry(t, carry.Options{Dir: h.dir, Target: "main"})
		if o.err != nil || o.code != 0 {
			t.Fatalf("the carry did not carry clean:\n%s", o)
		}
		if !slices.Equal(o.result.Moves, []string{tsMoveID + "-planted-control"}) {
			t.Errorf("Moves = %v, want [%s-planted-control]", o.result.Moves, tsMoveID)
		}
		if p1, p2 := testrepo.Git(t, h.dir, "rev-parse", "HEAD^1"), testrepo.Git(t, h.dir, "rev-parse", "HEAD^2"); p1 != h.head || p2 != h.upstream {
			t.Errorf("the carry's merge has parents %s %s, want H %s and U %s", p1, p2, h.head, h.upstream)
		}
		tsRequireCarried(t, openRepo(t, h.dir), "HEAD", tsCarried())

		plain := t.TempDir()
		testrepo.Git(t, plain, "clone", "-q", "--no-local", h.dir, ".")
		testrepo.Git(t, plain, "checkout", "-q", h.head)
		if out, err := testrepo.Try(plain, "git", "merge", "--no-edit", "origin/main"); err == nil {
			t.Errorf("an ordinary git merge of the same commits merged clean, so this test shows nothing the carry adds:\n%s", out)
		}
	})

	// reads selects no file: added.ts is read because it moves, and pane.ts and main.ts, which
	// reads does not select and which do not move, are as the branch wrote them.
	t.Run("git_empty_reads", func(t *testing.T) {
		h := newTSHistory(t, tsShellMap(nil))
		o := runCarry(t, carry.Options{Dir: h.dir, Target: "main"})
		if o.err != nil || o.code != 0 {
			t.Fatalf("the carry did not carry clean:\n%s", o)
		}
		if p1, p2 := testrepo.Git(t, h.dir, "rev-parse", "HEAD^1"), testrepo.Git(t, h.dir, "rev-parse", "HEAD^2"); p1 != h.head || p2 != h.upstream {
			t.Errorf("the carry's merge has parents %s %s, want H %s and U %s", p1, p2, h.head, h.upstream)
		}
		tsRequireCarried(t, openRepo(t, h.dir), "HEAD", map[string]string{
			"web/src/lib/shell/added.ts":     tsAddedCarried,
			"web/src/features/inbox/pane.ts": tsPane,
			"web/src/main.ts":                tsMainH,
		})
	})

	for _, tc := range []struct{ name, mode string }{
		{"jj_colocated", "--colocate"},
		{"jj_not_colocated", "--no-colocate"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testrepo.RequireJJ(t)
			h := newTSHistory(t, tsShellMap([]string{"web/src/**"}))
			gitClone := t.TempDir()
			testrepo.Git(t, gitClone, "clone", "-q", "--no-local", h.dir, ".")
			testrepo.Git(t, gitClone, "checkout", "-q", h.head)
			if o := runCarry(t, carry.Options{Dir: gitClone}); o.err != nil || o.code != 0 {
				t.Fatalf("the git carry failed:\n%s", o)
			}
			want := testrepo.Git(t, gitClone, "rev-parse", "HEAD^{tree}")

			ws := filepath.Join(t.TempDir(), "ws")
			testrepo.JJ(t, filepath.Dir(ws), "git", "clone", tc.mode, h.dir, ws)
			testrepo.JJ(t, ws, "new", h.head)
			o := runCarry(t, carry.Options{Dir: ws})
			if o.err != nil || o.code != 0 {
				t.Fatalf("the jj carry did not carry clean:\n%s", o)
			}
			merge := testrepo.JJ(t, ws, "log", "--no-graph", "-r", "@-", "-T", "commit_id")
			if parents := testrepo.JJ(t, ws, "log", "--no-graph", "-r", "@-", "-T", `parents.map(|c| c.commit_id()).join(" ")`); parents != h.head+" "+h.upstream {
				t.Errorf("the jj merge has parents %s, want %s %s", parents, h.head, h.upstream)
			}
			r := openRepo(t, ws)
			got, err := r.Tree(context.Background(), merge)
			if err != nil {
				t.Fatal(err)
			}
			if got != want {
				t.Errorf("the jj carry gave tree %s, the git carry %s", got, want)
			}
			tsRequireCarried(t, r, merge, tsCarried())
			noLeftovers(t, ws)
		})
	}
}
