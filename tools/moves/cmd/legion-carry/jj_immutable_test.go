package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/tools/moves/internal/manifest"
	"github.com/cybermonklabs/legion/tools/moves/internal/testrepo"
)

// sessionTrailer marks a commit the person's own session made, as omp's attribution configuration
// has each agent session's commits carry `Omp-Session: <session id>`.
const sessionTrailer = "\n\nOmp-Session: moves-test"

// immutableUnlessTrailed adds to the test's jj configuration the immutable_heads() alias that omp's
// attribution configuration gives every agent session (~/.cache/omp/jj/omp-attribution-<id>.toml,
// on JJ_CONFIG): a non-empty commit near the visible heads is immutable unless its description
// carries the session's trailer. The commits legion-carry makes carry no such trailer, so under
// this configuration jj refuses to abandon or edit them.
func immutableUnlessTrailed(t *testing.T) {
	t.Helper()
	f, err := os.OpenFile(os.Getenv("JJ_CONFIG"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if _, err := f.WriteString(`[revset-aliases]
"immutable_heads()" = 'builtin_immutable_heads() | (ancestors(visible_heads(), 4) ~ ::builtin_immutable_heads() ~ description(glob:"*Omp-Session: moves-test*") ~ empty() ~ present(@) ~ (description(exact:"") ~ working_copies()))'
`); err != nil {
		t.Fatal(err)
	}
}

// noCarryCommitsLeft fails the test where jj still shows a commit the carry made for itself (a
// helper commit, described "legion-carry: ...") or a bookmark of the carry's.
func noCarryCommitsLeft(t *testing.T, ws string) {
	t.Helper()
	if got := testrepo.JJ(t, ws, "log", "--no-graph", "-r", `description(glob:"legion-carry:*")`, "-T", `commit_id.short() ++ " " ++ description.first_line() ++ "\n"`); got != "" {
		t.Fatalf("the carry's own commits are left visible:\n%s", got)
	}
	if got := testrepo.JJ(t, ws, "bookmark", "list", "--all", "-T", `name ++ "\n"`); strings.Contains(got, "legion-carry") {
		t.Fatalf("the carry's bookmarks are left:\n%s", got)
	}
}

func parentsOf(t *testing.T, ws, rev string) string {
	t.Helper()
	return testrepo.JJ(t, ws, "log", "--no-graph", "-r", rev, "-T", `parents.map(|c| c.commit_id()).join(" ")`)
}

// A person's jj configuration can make commits immutable by its own rule, and every Legion agent
// runs under one that does: omp's attribution configuration makes each commit without the
// session's trailer immutable. The carry's own commits are the carry's to rewrite and remove, so
// apply, apply onto main, --no-commit and a conflicted carry must finish there as they do under a
// plain configuration, and leave no commit or bookmark of the carry's behind.
func TestJJCarryWhereThePersonsConfigMakesTheCarrysCommitsImmutable(t *testing.T) {
	testrepo.RequireJJ(t)
	testrepo.Isolate(t)
	immutableUnlessTrailed(t)

	dir := testrepo.Init(t, baseFiles())
	base := testrepo.Git(t, dir, "rev-parse", "HEAD")
	move := testrepo.MoveCommit(t, repoOf(t, dir), base, asksMap())
	testrepo.Git(t, dir, "reset", "-q", "--hard", move)
	upstream := testrepo.Commit(t, dir, map[string]string{newDir + "/a.go": strings.Replace(aBase, "// one", "// one, as main says", 1)}, nil, "main edits the moved file")
	testrepo.Git(t, dir, "checkout", "-q", "-b", "conflicted", base)
	testrepo.Commit(t, dir, map[string]string{oldDir + "/a.go": strings.Replace(aBase, "// one", "// one, as the branch says", 1)}, nil, "the branch edits the same line"+sessionTrailer)
	testrepo.Git(t, dir, "checkout", "-q", "-b", "clean", base)
	clean := testrepo.Commit(t, dir, map[string]string{"api/more.go": "package api\n\nimport \"example.com/m/internal/asks\"\n\nvar M = asks.Two()\n"}, nil, "the branch adds a caller"+sessionTrailer)
	testrepo.Git(t, dir, "checkout", "-q", "-b", "late", base)
	late := testrepo.Commit(t, dir, map[string]string{oldDir + "/late.go": "package asks\n\nfunc Late() {}\n"}, nil, "main adds under the source")
	testrepo.Git(t, dir, "checkout", "-q", "main")

	clone := func(t *testing.T) string {
		t.Helper()
		ws := filepath.Join(t.TempDir(), "ws")
		testrepo.JJ(t, filepath.Dir(ws), "git", "clone", "--colocate", dir, ws)
		return ws
	}

	t.Run("a conflicted carry", func(t *testing.T) {
		ws := clone(t)
		testrepo.JJ(t, ws, "new", "conflicted@origin")
		out := legionCarry("-C", ws, "main@origin")
		if out.code != 2 {
			t.Fatalf("want exit 2 for a conflict left, as under a plain configuration:\n%s", out)
		}
		if got := testrepo.JJ(t, ws, "log", "--no-graph", "-r", "@", "-T", "conflict"); got != "true" {
			t.Fatalf("@ holds no jj conflict (conflict = %q)", got)
		}
		noCarryCommitsLeft(t, ws)
	})

	t.Run("a clean carry with --no-commit", func(t *testing.T) {
		ws := clone(t)
		testrepo.JJ(t, ws, "new", "clean@origin")
		out := legionCarry("-C", ws, "--no-commit", "main@origin")
		if out.code != 0 {
			t.Fatalf("want exit 0, as under a plain configuration:\n%s", out)
		}
		if got := parentsOf(t, ws, "@"); got != clean+" "+upstream {
			t.Fatalf("@ has parents %q, want H %s then U %s", got, clean, upstream)
		}
		noCarryCommitsLeft(t, ws)
	})

	t.Run("apply", func(t *testing.T) {
		ws := clone(t)
		testrepo.JJ(t, ws, "new", base)
		testrepo.Write(t, ws, map[string]string{manifest.RegistryDir + "/" + moveID + "/manifest.json": mapJSON(t, asksMap())})
		testrepo.JJ(t, ws, "commit", "-m", "the move's map"+sessionTrailer)
		out := legionCarry("apply", "-C", ws, moveID)
		if out.code != 0 {
			t.Fatalf("want exit 0, as under a plain configuration:\n%s", out)
		}
		if _, err := os.Stat(filepath.Join(ws, filepath.FromSlash(newDir+"/a.go"))); err != nil {
			t.Fatalf("apply left no moved file in the working copy: %v", err)
		}
		noCarryCommitsLeft(t, ws)
	})

	t.Run("apply onto main", func(t *testing.T) {
		ws := clone(t)
		testrepo.JJ(t, ws, "new", move)
		out := legionCarry("apply", "-C", ws, moveID, "late@origin")
		if out.code != 0 {
			t.Fatalf("want exit 0, as under a plain configuration:\n%s", out)
		}
		if got := parentsOf(t, ws, "@"); got != move+" "+late {
			t.Fatalf("@ has parents %q, want the move %s then main %s", got, move, late)
		}
		noCarryCommitsLeft(t, ws)
	})
}
