package check_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/check"
	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/refuse"
	"github.com/sjawhar/legion/tools/moves/internal/splittest"
	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
)

const (
	moveID = "20261201120000-asks"
	oldDir = "internal/asks"
	newDir = "internal/modules/asks"
)

func asksMap() manifest.Manifest {
	return manifest.Manifest{
		ID: moveID, Kind: manifest.FileRename,
		Sources: []string{oldDir}, Destinations: []string{newDir},
		NonGoTargets: []string{"docs/**"},
		Writes:       []string{oldDir, newDir, "api", "docs"},
	}
}

func baseFiles() map[string]string {
	return map[string]string{
		"go.mod":            "module example.com/m\n\ngo 1.27\n",
		oldDir + "/asks.go": "package asks\n\nfunc Followers() int { return 1 }\n",
		"api/api.go":        "package api\n\nimport \"example.com/m/internal/asks\"\n\nvar N = asks.Followers()\n",
		"docs/notes.md":     "Asks live in internal/asks.\n",
		"README.md":         "readme\n",
	}
}

type repo struct {
	dir  string
	r    *gitx.Repo
	main string
}

// newRepo is a repository whose main is the base every Go move here starts from.
func newRepo(t *testing.T) repo {
	t.Helper()
	return newRepoOf(t, baseFiles())
}

// newRepoOf is a repository whose main holds files.
func newRepoOf(t *testing.T, files map[string]string) repo {
	t.Helper()
	dir := testrepo.Init(t, files)
	r, err := gitx.Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	return repo{dir: dir, r: r, main: testrepo.Git(t, dir, "rev-parse", "HEAD")}
}

func loaded(t *testing.T, x repo, head string) manifest.Loaded {
	t.Helper()
	m, err := manifest.Read(context.Background(), x.r, head, moveID)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// commitOn commits tree on parents and returns the commit.
func commitOn(t *testing.T, x repo, tree string, parents ...string) string {
	t.Helper()
	c, err := x.r.CommitTree(context.Background(), nil, tree, parents, "commit\n")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// edit is tree with each file of files set to its content.
func edit(t *testing.T, x repo, tree string, files map[string]string) string {
	t.Helper()
	ctx := context.Background()
	var edits []gitx.Edit
	for p, content := range files {
		blob, err := x.r.HashBlob(ctx, []byte(content))
		if err != nil {
			t.Fatal(err)
		}
		edits = append(edits, gitx.Edit{Path: p, Mode: "100644", OID: blob})
	}
	out, err := x.r.EditTree(ctx, tree, edits)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// A move's head equals its map applied to its base on its write set, and changes nothing else:
// a move made by the map passes; one that hand-edits a file the map writes, edits a file outside
// the map's writes, or whose map writes outside its own writes fails.
func TestMoveRegeneratesItsWriteSet(t *testing.T) {
	testrepo.Isolate(t)
	ctx := context.Background()
	x := newRepo(t)
	good := testrepo.MoveCommit(t, x.r, x.main, asksMap())
	if err := check.CheckRegenerates(ctx, x.r, good, x.main, loaded(t, x, good)); err != nil {
		t.Fatalf("a move made by its own map fails its map test: %v", err)
	}

	for _, tc := range []struct {
		name, says string
		head       func() string
	}{
		{"a hand edit of a file the map writes", newDir + "/asks.go", func() string {
			tree := testrepo.MoveTree(t, x.r, x.main+"^{tree}", asksMap())
			return commitOn(t, x, edit(t, x, tree, map[string]string{newDir + "/asks.go": "package asks\n\nfunc Followers() int { return 2 }\n"}), x.main)
		}},
		{"an edit outside the map's writes", "README.md", func() string {
			tree := testrepo.MoveTree(t, x.r, x.main+"^{tree}", asksMap())
			return commitOn(t, x, edit(t, x, tree, map[string]string{"README.md": "changed\n"}), x.main)
		}},
		{"a map that writes outside its writes", "docs/notes.md", func() string {
			narrow := asksMap()
			narrow.Writes = []string{oldDir, newDir, "api"}
			return testrepo.MoveCommit(t, x.r, x.main, narrow)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			head := tc.head()
			err := check.CheckRegenerates(ctx, x.r, head, x.main, loaded(t, x, head))
			if err == nil {
				t.Fatal("CheckRegenerates passed")
			}
			var mismatch *check.RegenerationMismatch
			if !errors.As(err, &mismatch) {
				t.Fatalf("CheckRegenerates returned %T, want a regeneration mismatch: %v", err, err)
			}
			if !strings.Contains(err.Error(), tc.says) {
				t.Fatalf("CheckRegenerates failed with %q, which names no %s", err, tc.says)
			}
		})
	}
}

// A TypeScript move's map test holds the moved files and the importers its map rewrites at once:
// the move of web/src/features/shell to web/src/lib/shell made by its own map passes, with the
// specifier of web/src/main.ts rewritten and other/app.ts, which the map does not read, left as
// it is. The same move whose map also reads other/**, and so rewrites other/app.ts, which its
// writes do not hold, fails, naming that importer.
func TestMoveRegeneratesATypeScriptMove(t *testing.T) {
	testrepo.RequireBun(t)
	testrepo.Isolate(t)
	ctx := context.Background()
	const (
		importer = "web/src/main.ts"
		outside  = "other/app.ts"
	)
	x := newRepoOf(t, map[string]string{
		"web/src/features/shell/roving.ts": "export const roving = () => \"roving ok\";\n",
		importer:                           "import { roving } from \"./features/shell/roving\";\nconsole.log(roving());\n",
		outside:                            "import { roving } from \"../web/src/features/shell/roving\";\nconsole.log(roving());\n",
	})
	shellMap := func(reads ...string) manifest.Manifest {
		return manifest.Manifest{
			ID: moveID, Kind: manifest.FileRename,
			Sources: []string{"web/src/features/shell"}, Destinations: []string{"web/src/lib/shell"},
			Reads: reads, Writes: []string{"web/src"},
		}
	}

	good := testrepo.MoveCommit(t, x.r, x.main, shellMap("web/src/**"))
	if err := check.CheckRegenerates(ctx, x.r, good, x.main, loaded(t, x, good)); err != nil {
		t.Fatalf("a TypeScript move made by its own map fails its map test: %v", err)
	}
	if got := testrepo.Show(t, x.dir, good, importer); !strings.Contains(got, `"./lib/shell/roving"`) {
		t.Fatalf("the move left %s as %q, with no specifier rewritten to ./lib/shell/roving", importer, got)
	}
	if got := testrepo.Show(t, x.dir, good, outside); !strings.Contains(got, `"../web/src/features/shell/roving"`) {
		t.Fatalf("the move rewrote %s, which its map does not read, to %q", outside, got)
	}

	wide := testrepo.MoveCommit(t, x.r, x.main, shellMap("web/src/**", "other/**"))
	err := check.CheckRegenerates(ctx, x.r, wide, x.main, loaded(t, x, wide))
	if err == nil {
		t.Fatalf("a move whose map rewrites %s outside its writes passes its map test", outside)
	}
	var mismatch *check.RegenerationMismatch
	if !errors.As(err, &mismatch) {
		t.Fatalf("CheckRegenerates returned %T, want a regeneration mismatch: %v", err, err)
	}
	if !strings.Contains(err.Error(), outside) {
		t.Fatalf("CheckRegenerates failed with %q, which names no %s", err, outside)
	}
}

// A move map mismatch is distinct from history that cannot identify one base: unrelated
// histories, a shallow checkout hiding shared history and a criss-cross history preserve their
// history-specific refusals and recovery advice.
func TestCheckKeepsHistoryRefusalsDistinctFromRegenerationMismatch(t *testing.T) {
	testrepo.Isolate(t)
	ctx := context.Background()

	t.Run("no merge base", func(t *testing.T) {
		x := newRepo(t)
		move := testrepo.MoveCommit(t, x.r, x.main, asksMap())
		unrelated := commitOn(t, x, x.main+"^{tree}")

		err := check.CheckRegenerates(ctx, x.r, move, unrelated, loaded(t, x, move))
		var refusal *refuse.Refusal
		if !errors.As(err, &refusal) || refusal.Kind != "no-merge-base" {
			t.Fatalf("CheckRegenerates with unrelated histories = %T %v, want no-merge-base refusal", err, err)
		}
	})

	t.Run("shallow checkout without a visible merge base", func(t *testing.T) {
		source := newRepo(t)
		testrepo.Git(t, source.dir, "checkout", "-q", "-b", "move", source.main)
		data, err := json.Marshal(asksMap())
		if err != nil {
			t.Fatal(err)
		}
		head := testrepo.Commit(t, source.dir, map[string]string{
			manifest.RegistryDir + "/" + moveID + "/manifest.json": string(data) + "\n",
		}, nil, "move map")
		testrepo.Git(t, source.dir, "checkout", "-q", "main")
		target := testrepo.Commit(t, source.dir, map[string]string{"README.md": "target\n"}, nil, "target")
		if got := testrepo.Git(t, source.dir, "merge-base", head, target); got != source.main {
			t.Fatalf("source history merge base = %s, want %s", got, source.main)
		}

		parent := t.TempDir()
		shallow := filepath.Join(parent, "shallow")
		testrepo.Git(t, parent, "clone", "-q", "--no-local", "--depth=1", "--no-single-branch", source.dir, shallow)
		testrepo.Git(t, shallow, "remote", "add", "backup", source.dir)
		testrepo.Git(t, shallow, "checkout", "-q", "--detach", "origin/move")
		if got := testrepo.Git(t, shallow, "rev-parse", "--is-shallow-repository"); got != "true" {
			t.Fatalf("clone shallow state = %q, want true", got)
		}
		if got, err := testrepo.Try(shallow, "git", "merge-base", "HEAD", "origin/main"); err == nil || got != "" {
			t.Fatalf("shallow checkout unexpectedly has visible merge base %q: %v", got, err)
		}
		r, err := gitx.Open(ctx, shallow)
		if err != nil {
			t.Fatal(err)
		}

		err = check.CheckRegenerates(ctx, r, "HEAD", "origin/main", loaded(t, repo{dir: shallow, r: r}, "HEAD"))
		var refusal *refuse.Refusal
		if !errors.As(err, &refusal) || refusal.Kind != "incomplete-history" {
			t.Fatalf("CheckRegenerates with hidden shared history = %T %v, want incomplete-history refusal", err, err)
		}
		_, quoted, _ := strings.Cut(refusal.Next, "`")
		command, _, _ := strings.Cut(quoted, "`")
		args := strings.Fields(strings.ReplaceAll(command, "<remote>", "origin"))
		if len(args) < 2 || args[0] != "git" || args[1] != "fetch" {
			t.Fatalf("shallow history recovery did not provide a Git fetch command: %q", refusal.Next)
		}
		testrepo.Git(t, shallow, args[1:]...)
		if got := testrepo.Git(t, shallow, "merge-base", "HEAD", "origin/main"); got != source.main {
			t.Fatalf("merge base after following recovery = %q, want %q", got, source.main)
		}
	})

	t.Run("multiple merge bases", func(t *testing.T) {
		x := newRepo(t)
		base := x.main
		first := commitOn(t, x, edit(t, x, base+"^{tree}", map[string]string{"README.md": "first\n"}), base)

		testrepo.Git(t, x.dir, "checkout", "-q", "-b", "move", base)
		move := testrepo.MoveCommit(t, x.r, base, asksMap())
		testrepo.Git(t, x.dir, "update-ref", "refs/heads/move", move)
		testrepo.Git(t, x.dir, "reset", "--hard", move)
		testrepo.Git(t, x.dir, "merge", "-q", "--no-edit", first)
		head := testrepo.Git(t, x.dir, "rev-parse", "HEAD")

		testrepo.Git(t, x.dir, "checkout", "-q", "main")
		testrepo.Git(t, x.dir, "update-ref", "refs/heads/main", first)
		testrepo.Git(t, x.dir, "reset", "--hard", first)
		testrepo.Git(t, x.dir, "merge", "-q", "--no-edit", move)
		target := testrepo.Git(t, x.dir, "rev-parse", "HEAD")

		err := check.CheckRegenerates(ctx, x.r, head, target, loaded(t, x, head))
		var refusal *refuse.Refusal
		if !errors.As(err, &refusal) || refusal.Kind != "multiple-merge-bases" {
			t.Fatalf("CheckRegenerates with criss-cross history = %T %v, want multiple-merge-bases refusal", err, err)
		}
		if !strings.Contains(refusal.Next, "merge or rebuild") {
			t.Fatalf("multiple-merge-bases guidance is not history-specific: %q", refusal.Next)
		}
	})
}

// After main moved on and added a file under the move's source directory and a caller of the old
// path, a move that took main by applying its map again to main's tree (the merge of main into
// the move, parents the move then main) passes against its merge base with main, which is main's
// commit, not its first parent. One that took main by an ordinary merge fails.
func TestMoveRegeneratesAfterForwardMerge(t *testing.T) {
	testrepo.Isolate(t)
	ctx := context.Background()
	x := newRepo(t)
	move := testrepo.MoveCommit(t, x.r, x.main, asksMap())
	mainNext := commitOn(t, x, edit(t, x, x.main+"^{tree}", map[string]string{
		oldDir + "/settle.go": "package asks\n\nfunc Settle() {}\n",
		"api/caller.go":       "package api\n\nimport \"example.com/m/internal/asks\"\n\nvar C = asks.Followers\n",
	}), x.main)

	refreshed := commitOn(t, x, testrepo.MoveTree(t, x.r, mainNext+"^{tree}", asksMap()), move, mainNext)
	if err := check.CheckRegenerates(ctx, x.r, refreshed, mainNext, loaded(t, x, refreshed)); err != nil {
		t.Fatalf("the move refreshed by its map fails its map test against main: %v", err)
	}
	if err := check.CheckRegenerates(ctx, x.r, refreshed, move, loaded(t, x, refreshed)); err == nil {
		t.Fatal("against the move's first parent, the refreshed head passes: the check would not read main's carried files")
	}

	out, _ := testrepo.Try(x.dir, "git", "merge-tree", "--write-tree", move, mainNext)
	ordinary := commitOn(t, x, strings.SplitN(out, "\n", 2)[0], move, mainNext)
	err := check.CheckRegenerates(ctx, x.r, ordinary, mainNext, loaded(t, x, ordinary))
	if err == nil {
		t.Fatal("a move that took main by an ordinary merge passes its map test")
	}
	if !strings.Contains(err.Error(), "api/caller.go") {
		t.Fatalf("the failure names no api/caller.go, the caller left on the old import path: %v", err)
	}
}

// A merged map is never edited: a branch that edits it or adds a file under its directory fails,
// and one that deletes its whole directory, adds a map of its own or edits other files passes.
func TestMergedMoveMapImmutability(t *testing.T) {
	testrepo.Isolate(t)
	ctx := context.Background()
	x := newRepo(t)
	merged := testrepo.MoveCommit(t, x.r, x.main, asksMap())
	testrepo.Git(t, x.dir, "update-ref", "refs/heads/main", merged)
	registry := manifest.RegistryDir + "/" + moveID
	for _, tc := range []struct {
		name  string
		files map[string]string
		gone  bool
		fails bool
	}{
		{"an edited merged map", map[string]string{registry + "/manifest.json": `{"id": "` + moveID + `"}` + "\n"}, false, true},
		{"a file added under a merged map's directory", map[string]string{registry + "/splitter.go": "package main\n"}, false, true},
		{"a merged map's whole directory deleted", nil, true, false},
		{"a map of the branch's own", map[string]string{manifest.RegistryDir + "/20261201130000-other/manifest.json": "{}\n"}, false, false},
		{"an edit outside the registry", map[string]string{"README.md": "changed\n"}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tree := edit(t, x, merged+"^{tree}", tc.files)
			if tc.gone {
				var err error
				if tree, err = x.r.EditTree(ctx, tree, []gitx.Edit{{Path: registry + "/manifest.json", Delete: true}}); err != nil {
					t.Fatal(err)
				}
			}
			head := commitOn(t, x, tree, merged)
			err := check.CheckUnedited(ctx, x.r, head, "main")
			if tc.fails && err == nil {
				t.Fatal("CheckUnedited passed")
			}
			if !tc.fails && err != nil {
				t.Fatalf("CheckUnedited failed: %v", err)
			}
			if tc.fails && !strings.Contains(err.Error(), registry) {
				t.Fatalf("the failure names no %s: %v", registry, err)
			}
		})
	}
}

// A file split whose map names a joiner holds the split of its base to the join: a move made by
// the map passes its map test, and one whose shipped joiner gives back other bytes than the
// shared file of the move's base is refused as malformed-split, which is no regeneration mismatch.
func TestMoveMapTestRefusesAJoinerThatDoesNotGiveTheBaseBack(t *testing.T) {
	testrepo.Isolate(t)
	ctx := context.Background()
	x := newRepoOf(t, map[string]string{"docs/guide.md": "Read each entry.\n\nentry alpha\n  value 1\n\nentry beta\n  value 2\n", "README.md": "readme\n"})
	good := splittest.JoinedMap(moveID, "docs/guide.md", "docs/guide", "^entry ")
	moved := splittest.MoveTree(t, x.r, x.main+"^{tree}", good)
	head := commitOn(t, x, moved, x.main)
	if err := check.CheckRegenerates(ctx, x.r, head, x.main, loaded(t, x, head)); err != nil {
		t.Fatalf("a split made by its own map, whose joiner gives its base back, fails its map test: %v", err)
	}

	shipped := good
	shipped.Joiner = []string{"sh", "-c", `cat > /dev/null; printf '%s\0' 'not the guide' docs/guide/entry-alpha 1 docs/guide/entry-beta 1`}
	tree, _ := splittest.WithRegistry(t, x.r, moved, shipped)
	bad := commitOn(t, x, tree, x.main)
	err := check.CheckRegenerates(ctx, x.r, bad, x.main, loaded(t, x, bad))
	var refusal *refuse.Refusal
	var mismatch *check.RegenerationMismatch
	if !errors.As(err, &refusal) || refusal.Kind != "malformed-split" || errors.As(err, &mismatch) {
		t.Fatalf("CheckRegenerates = %T %v, want a malformed-split refusal, not a regeneration mismatch", err, err)
	}
	testrepo.Contains(t, "the refusal", err.Error(), "the joiner of map "+moveID, "does not join the split of docs/guide.md", "differ from line 1 on")
}
