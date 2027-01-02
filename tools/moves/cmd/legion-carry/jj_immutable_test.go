package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/tools/moves/internal/gitx"
	"github.com/cybermonklabs/legion/tools/moves/internal/manifest"
	"github.com/cybermonklabs/legion/tools/moves/internal/testrepo"
)

const sessionTrailer = "\n\nOmp-Session: moves-test"

func immutableUnlessTrailed(t *testing.T) string {
	t.Helper()
	config := filepath.Join(t.TempDir(), "jj.toml")
	const settings = `[user]
name = "moves test"
email = "moves@example.invalid"
[revset-aliases]
"immutable_heads()" = 'builtin_immutable_heads() | (ancestors(visible_heads(), 4) ~ ::builtin_immutable_heads() ~ description(glob:"*Omp-Session: moves-test*") ~ empty() ~ present(@) ~ (description(exact:"") ~ working_copies()))'
`
	if err := os.WriteFile(config, []byte(settings), 0o644); err != nil {
		t.Fatal(err)
	}
	return config
}

func inheritedJJ(t *testing.T, config, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("jj", args...)
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), "JJ_CONFIG="+config)
	out, err := testrepo.TryCommand(cmd)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func noCarryCommitsLeft(t *testing.T, config, ws string) {
	t.Helper()
	if got := inheritedJJ(t, config, ws, "log", "--no-graph", "-r", `description(glob:"legion-carry:*")`, "-T", `commit_id.short() ++ " " ++ description.first_line() ++ "\n"`); got != "" {
		t.Fatalf("the carry's own commits are left visible:\n%s", got)
	}
	if got := inheritedJJ(t, config, ws, "bookmark", "list", "--all", "-T", `name ++ "\n"`); strings.Contains(got, "legion-carry") {
		t.Fatalf("the carry's bookmarks are left:\n%s", got)
	}
}

func parentsOf(t *testing.T, config, ws, rev string) string {
	t.Helper()
	return inheritedJJ(t, config, ws, "log", "--no-graph", "-r", rev, "-T", `parents.map(|c| c.commit_id()).join(" ")`)
}

func TestJJCarryWhereThePersonsConfigMakesTheCarrysCommitsImmutable(t *testing.T) {
	t.Parallel()
	testrepo.RequireJJ(t)
	config := immutableUnlessTrailed(t)
	carry := func(t *testing.T, args ...string) cli {
		t.Helper()
		return legionCarryContext(gitx.WithCommandEnv(testrepo.WithGitIdentity(t.Context()), "JJ_CONFIG="+config), args...)
	}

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
		inheritedJJ(t, config, filepath.Dir(ws), "git", "clone", "--colocate", dir, ws)
		return ws
	}

	t.Run("a conflicted carry", func(t *testing.T) {
		t.Parallel()
		ws := clone(t)
		inheritedJJ(t, config, ws, "new", "conflicted@origin")
		out := carry(t, "-C", ws, "main@origin")
		if out.code != 2 {
			t.Fatalf("want exit 2 for a conflict left, as under a plain configuration:\n%s", out)
		}
		if got := inheritedJJ(t, config, ws, "log", "--no-graph", "-r", "@", "-T", "conflict"); got != "true" {
			t.Fatalf("@ holds no jj conflict (conflict = %q)", got)
		}
		noCarryCommitsLeft(t, config, ws)
	})

	t.Run("a clean carry with --no-commit", func(t *testing.T) {
		t.Parallel()
		ws := clone(t)
		inheritedJJ(t, config, ws, "new", "clean@origin")
		out := carry(t, "-C", ws, "--no-commit", "main@origin")
		if out.code != 0 {
			t.Fatalf("want exit 0, as under a plain configuration:\n%s", out)
		}
		if got := parentsOf(t, config, ws, "@"); got != clean+" "+upstream {
			t.Fatalf("@ has parents %q, want H %s then U %s", got, clean, upstream)
		}
		noCarryCommitsLeft(t, config, ws)
	})

	t.Run("apply", func(t *testing.T) {
		t.Parallel()
		ws := clone(t)
		inheritedJJ(t, config, ws, "new", base)
		testrepo.Write(t, ws, map[string]string{manifest.RegistryDir + "/" + moveID + "/manifest.json": mapJSON(t, asksMap())})
		inheritedJJ(t, config, ws, "commit", "-m", "the move's map"+sessionTrailer)
		out := carry(t, "apply", "-C", ws, moveID)
		if out.code != 0 {
			t.Fatalf("want exit 0, as under a plain configuration:\n%s", out)
		}
		if _, err := os.Stat(filepath.Join(ws, filepath.FromSlash(newDir+"/a.go"))); err != nil {
			t.Fatalf("apply left no moved file in the working copy: %v", err)
		}
		noCarryCommitsLeft(t, config, ws)
	})

	t.Run("apply onto main", func(t *testing.T) {
		t.Parallel()
		ws := clone(t)
		inheritedJJ(t, config, ws, "new", move)
		out := carry(t, "apply", "-C", ws, moveID, "late@origin")
		if out.code != 0 {
			t.Fatalf("want exit 0, as under a plain configuration:\n%s", out)
		}
		if got := parentsOf(t, config, ws, "@"); got != move+" "+late {
			t.Fatalf("@ has parents %q, want the move %s then main %s", got, move, late)
		}
		noCarryCommitsLeft(t, config, ws)
	})
}
