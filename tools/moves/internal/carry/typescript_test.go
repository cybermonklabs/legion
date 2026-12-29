package carry_test

import (
	"context"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/tools/moves/internal/carry"
	"github.com/cybermonklabs/legion/tools/moves/internal/gitx"
	"github.com/cybermonklabs/legion/tools/moves/internal/manifest"
	"github.com/cybermonklabs/legion/tools/moves/internal/testrepo"
)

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

func newTSHistory(t *testing.T, m manifest.Manifest) rename {
	t.Helper()
	dir, base, upstream := movedHistory(t, map[string]string{
		"web/src/features/shell/roving.ts": tsRoving,
		"web/src/features/peer.ts":         tsPeer,
		"web/src/main.ts":                  tsMainB,
	}, nil, []manifest.Manifest{m})
	testrepo.Git(t, dir, "update-ref", "refs/heads/main", upstream)
	testrepo.Git(t, dir, "checkout", "-q", "-b", "branch", base)
	head := testrepo.Commit(t, dir, map[string]string{
		"web/src/features/inbox/pane.ts":  tsPane,
		"web/src/features/shell/added.ts": tsAdded,
		"web/src/main.ts":                 tsMainH,
		"outside/branch-importer.ts":      tsOutside,
	}, nil, "branch work")
	return rename{dir: dir, base: base, upstream: upstream, head: head}
}

func tsCarried() map[string]string {
	return map[string]string{
		"web/src/features/inbox/pane.ts": tsPaneCarried,
		"web/src/lib/shell/added.ts":     tsAddedCarried,
		"web/src/lib/shell/roving.ts":    tsRoving,
		"web/src/main.ts":                tsMainCarried,
		"outside/branch-importer.ts":     tsOutside,
	}
}

func tsRequireCarried(t *testing.T, r *gitx.Repo, rev string, want map[string]string) {
	t.Helper()
	entries, err := r.LsTree(context.Background(), rev)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Path, "web/src/features/shell/") {
			t.Errorf("%s is left at the moved directory's old path", e.Path)
		}
	}
	carried := blobsOf(t, r, slices.DeleteFunc(entries, func(e gitx.Entry) bool { _, ok := want[e.Path]; return !ok }))
	for _, p := range slices.Sorted(maps.Keys(want)) {
		content, ok := carried[p]
		if !ok {
			t.Errorf("the carried tree has no %s", p)
			continue
		}
		if content != want[p] {
			t.Errorf("%s =\n%s\nwant\n%s", p, content, want[p])
		}
	}
}

func TestCarryTypeScript(t *testing.T) {
	testrepo.RequireBun(t)
	t.Parallel()

	t.Run("git", func(t *testing.T) {
		t.Parallel()
		h := newTSHistory(t, tsShellMap([]string{"web/src/**"}))
		o := runCarry(t, carry.Options{Dir: h.dir, Target: "main"})
		if o.err != nil || o.code != 0 {
			t.Fatalf("the carry did not carry clean:\n%s", o)
		}
		if !slices.Equal(o.result.Moves, []string{tsMoveID}) {
			t.Errorf("Moves = %v, want [%s]", o.result.Moves, tsMoveID)
		}
		if p := revParse(t, h.dir, "HEAD^1", "HEAD^2"); p[0] != h.head || p[1] != h.upstream {
			t.Errorf("the carry's merge has parents %s %s, want H %s and U %s", p[0], p[1], h.head, h.upstream)
		}
		tsRequireCarried(t, openRepo(t, h.dir), "HEAD", tsCarried())

		plain := t.TempDir()
		testrepo.Git(t, plain, "clone", "-q", "--no-local", h.dir, ".")
		testrepo.Git(t, plain, "checkout", "-q", h.head)
		if out, err := testrepo.Try(plain, "git", "merge", "--no-edit", "origin/main"); err == nil {
			t.Errorf("an ordinary git merge of the same commits merged clean, so this test shows nothing the carry adds:\n%s", out)
		}
	})

	t.Run("git_empty_reads", func(t *testing.T) {
		t.Parallel()
		h := newTSHistory(t, tsShellMap(nil))
		o := runCarry(t, carry.Options{Dir: h.dir, Target: "main"})
		if o.err != nil || o.code != 0 {
			t.Fatalf("the carry did not carry clean:\n%s", o)
		}
		if p := revParse(t, h.dir, "HEAD^1", "HEAD^2"); p[0] != h.head || p[1] != h.upstream {
			t.Errorf("the carry's merge has parents %s %s, want H %s and U %s", p[0], p[1], h.head, h.upstream)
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
			t.Parallel()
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
			merge, parents, _ := strings.Cut(testrepo.JJ(t, ws, "log", "--no-graph", "-r", "@-", "-T", `commit_id ++ " " ++ parents.map(|c| c.commit_id()).join(" ")`), " ")
			if parents != h.head+" "+h.upstream {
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
			noLeftovers(t, r)
		})
	}
}
