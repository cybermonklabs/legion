package testrepo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/transform"
	"github.com/sjawhar/legion/tools/moves/internal/tsbridge"
)

var gitIdentity = []string{
	"GIT_AUTHOR_NAME=moves test",
	"GIT_AUTHOR_EMAIL=moves@example.invalid",
	"GIT_COMMITTER_NAME=moves test",
	"GIT_COMMITTER_EMAIL=moves@example.invalid",
}

var checkoutEnv = append(gitIdentity,
	"GIT_CONFIG_NOSYSTEM=1",
	"GIT_CONFIG_GLOBAL="+os.DevNull,
	"JJ_CONFIG=",
	"JJ_USER=moves test",
	"JJ_EMAIL=moves@example.invalid",
)

func Context(ctx context.Context) context.Context {
	return gitx.WithCommandEnv(ctx, checkoutEnv...)
}

func WithGitIdentity(ctx context.Context) context.Context {
	return gitx.WithCommandEnv(ctx, gitIdentity...)
}

// Env replaces Git and Jujutsu variables in a fixture child's environment.
func Env(base []string) []string {
	return append(slices.DeleteFunc(base, func(entry string) bool {
		return strings.HasPrefix(entry, "GIT_") || strings.HasPrefix(entry, "JJ_")
	}), checkoutEnv...)
}

func Command(dir, program string, args ...string) *exec.Cmd {
	cmd := exec.Command(program, args...)
	cmd.Dir = dir
	cmd.Env = Env(cmd.Environ())
	return cmd
}

func RequireJJ(t testing.TB) {
	t.Helper()
	require(t, "jj", "jj is not on PATH, and on GitHub Actions the job installs it for this test", "jj is not on PATH: this test runs a jj checkout")
}

func RequireBun(t testing.TB) {
	t.Helper()
	require(t, "bun", "bun is not on PATH, and on GitHub Actions the job installs Bun for this test", "bun is not on PATH: this test runs TypeScript in Bun")
}

func require(t testing.TB, program, fail, skip string) {
	t.Helper()
	if _, err := exec.LookPath(program); err == nil {
		return
	}
	if os.Getenv("LEGION_MOVES_TYPESCRIPT_KEY") != "" || os.Getenv("GITHUB_ACTIONS") == "true" {
		t.Fatal(fail)
	}
	t.Skip(skip)
}

func Bridge(t *testing.T) context.Context {
	t.Helper()
	RequireBun(t)
	ctx, stop := tsbridge.With(Context(context.Background()))
	t.Cleanup(func() {
		if err := stop(); err != nil {
			t.Error(err)
		}
	})
	return ctx
}

func Git(t testing.TB, dir string, args ...string) string {
	t.Helper()
	out, err := Try(dir, "git", args...)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func JJ(t testing.TB, dir string, args ...string) string {
	t.Helper()
	out, err := Try(dir, "jj", args...)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func Try(dir, program string, args ...string) (string, error) {
	return TryCommand(Command(dir, program, args...))
}

func TryCommand(cmd *exec.Cmd) (string, error) {
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return strings.TrimRight(stdout.String(), "\n"), errors.New(strings.Join(cmd.Args, " ") + ": " + err.Error() + ": " + strings.TrimSpace(stderr.String()))
	}
	return strings.TrimRight(stdout.String(), "\n"), nil
}

func Init(t testing.TB, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	Git(t, dir, "init", "-q", "-b", "main")
	Commit(t, dir, files, nil, "base")
	return dir
}

func Commit(t testing.TB, dir string, files map[string]string, remove []string, message string) string {
	t.Helper()
	Write(t, dir, files)
	for _, p := range remove {
		if err := os.RemoveAll(filepath.Join(dir, filepath.FromSlash(p))); err != nil {
			t.Fatal(err)
		}
	}
	Git(t, dir, "add", "-A")
	Git(t, dir, "commit", "-q", "--allow-empty", "--no-verify", "-m", message)
	return Git(t, dir, "rev-parse", "HEAD")
}

func Write(t testing.TB, dir string, files map[string]string) {
	t.Helper()
	for p, content := range files {
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func Read(t testing.TB, dir, p string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(p)))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func Show(t testing.TB, dir, rev, p string) string {
	t.Helper()
	return Git(t, dir, "show", rev+":"+p)
}

func Paths(t testing.TB, dir, rev string) []string {
	t.Helper()
	out := Git(t, dir, "ls-tree", "-r", "--name-only", "--full-tree", rev)
	if out == "" {
		return nil
	}
	return strings.Split(out, "\n")
}

func MoveCommit(t testing.TB, r *gitx.Repo, parent string, m manifest.Manifest) string {
	t.Helper()
	ctx := Context(context.Background())
	tree := MoveTree(t, r, parent+"^{tree}", m)
	commit, err := r.CommitTree(ctx, nil, tree, []string{parent}, "move "+m.ID+"\n")
	if err != nil {
		t.Fatal(err)
	}
	return commit
}

func MoveTree(t testing.TB, r *gitx.Repo, tree string, m manifest.Manifest) string {
	t.Helper()
	ctx := Context(context.Background())
	moved, err := transform.Apply(ctx, r, tree, m)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	blob, err := r.HashBlob(ctx, append(data, '\n'))
	if err != nil {
		t.Fatal(err)
	}
	out, err := r.EditTree(ctx, moved, []gitx.Edit{{Path: manifest.RegistryDir + "/" + m.ID + "/manifest.json", Mode: "100644", OID: blob}})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

const LegionCarryEnv = "LEGION_CARRY_BINARY"

func LegionCarry(t testing.TB, src string) string {
	t.Helper()
	if srcdir := os.Getenv("TEST_SRCDIR"); srcdir != "" {
		runfile := os.Getenv(LegionCarryEnv)
		if runfile == "" {
			t.Fatalf("%s is unset under Bazel: the target holds //tools/moves/cmd/legion-carry in its data and names its rlocationpath in %s", LegionCarryEnv, LegionCarryEnv)
		}
		return filepath.Join(srcdir, runfile)
	}
	bin := filepath.Join(t.TempDir(), "legion-carry")
	build := exec.Command("go", "build", "-buildvcs=false", "-o", bin, src)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build %s: %v\n%s", src, err, out)
	}
	return bin
}
