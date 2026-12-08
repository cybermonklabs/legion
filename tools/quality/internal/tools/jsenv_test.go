package tools

//ci:reads tools/quality/npm/package.json TestIntegrationNpmToolsInstallsOnceIntoTheCache installs the report's npm tools from it under ../../npm
//ci:reads tools/quality/npm/bun.lock TestIntegrationNpmToolsInstallsOnceIntoTheCache installs the report's npm tools from it under ../../npm

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/quality/internal/diag"
	"github.com/sjawhar/legion/tools/quality/internal/run"
	"github.com/sjawhar/legion/tools/quality/internal/testgit"
)

// prepareJSFakeBunExit, when set, makes this test binary exit at once with its value: a test puts
// the binary on PATH as `bun`, so PrepareJS runs a bun that does nothing and exits with that
// status, with no Bun installed and no script file written.
const prepareJSFakeBunExit = "QUALITY_TEST_FAKE_BUN_EXIT"

// prepareJSFakeRender, when set beside prepareJSFakeBunExit, is what that fake bun does when it is
// asked to run prepareJSGenerator in its working directory: "render" writes the generated module
// there, as the generator does, and exits 0; "fail" writes nothing and exits 1.
const prepareJSFakeRender = "QUALITY_TEST_FAKE_RENDER"

func init() {
	if code, ok := os.LookupEnv(prepareJSFakeBunExit); ok {
		if render, ok := os.LookupEnv(prepareJSFakeRender); ok && len(os.Args) == 2 && os.Args[1] == prepareJSGenerator {
			os.Exit(prepareJSFakeGenerator(render))
		}
		n, err := strconv.Atoi(code)
		if err != nil {
			os.Exit(125)
		}
		os.Exit(n)
	}
}

// prepareJSFakeGenerator is the fake bun's run of prepareJSGenerator: its exit status.
func prepareJSFakeGenerator(render string) int {
	if render != "render" {
		return 1
	}
	generated := filepath.FromSlash(prepareJSGeneratedAPI)
	if os.MkdirAll(filepath.Dir(generated), 0o755) != nil ||
		os.WriteFile(generated, []byte("export type Rendered = {};\n"), 0o644) != nil {
		return 125
	}
	return 0
}

// prepareJSFakeBun puts this test binary first on PATH as `bun`, exiting with code.
func prepareJSFakeBun(t *testing.T, code int) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.Symlink(self, filepath.Join(dir, "bun")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv(prepareJSFakeBunExit, strconv.Itoa(code))
}

func TestPrepareJSWithoutGeneratedAPIIsUnreadable(t *testing.T) {
	prepareJSFakeBun(t, 0)
	root := t.TempDir()
	testgit.Write(t, root, map[string]string{"package.json": "{}\n", "packages/contracts/package.json": "{}\n"})
	err := PrepareJS(context.Background(), root)
	var u *run.Unreadable
	if !errors.As(err, &u) || !strings.Contains(u.Reason, "packages/contracts/src/dispatch-api.generated.ts") {
		t.Fatalf("err = %v, want *run.Unreadable naming packages/contracts/src/dispatch-api.generated.ts", err)
	}
}

func TestPrepareJSWithTheGeneratedAPIIsReady(t *testing.T) {
	prepareJSFakeBun(t, 0)
	root := t.TempDir()
	testgit.Write(t, root, map[string]string{
		"package.json":                                     "{}\n",
		"packages/contracts/package.json":                  "{}\n",
		"packages/contracts/src/dispatch-api.generated.ts": "export {};\n",
	})
	if err := PrepareJS(context.Background(), root); err != nil {
		t.Fatal(err)
	}
}

// A tree that holds the generator commits no generated module: the scriptless install leaves none,
// and PrepareJS renders the one its readers then check and build against.
func TestPrepareJSRendersTheGeneratedAPIItsReadersNeed(t *testing.T) {
	prepareJSFakeBun(t, 0)
	t.Setenv(prepareJSFakeRender, "render")
	root := t.TempDir()
	testgit.Write(t, root, map[string]string{
		"package.json":                    "{}\n",
		"packages/contracts/package.json": "{}\n",
		prepareJSGenerator:                "// the fake bun renders the module in this generator's place\n",
	})
	if err := PrepareJS(context.Background(), root); err != nil {
		t.Fatal(err)
	}
	if !prepareJSFileExists(filepath.Join(root, filepath.FromSlash(prepareJSGeneratedAPI))) {
		t.Fatalf("PrepareJS was ready, but %s does not exist", prepareJSGeneratedAPI)
	}
}

// A render that fails leaves the tree unreadable, though an earlier render's module is still there:
// those types need not be the ones the tree's document declares.
func TestPrepareJSFailedRenderIsUnreadableDespiteAnEarlierModule(t *testing.T) {
	prepareJSFakeBun(t, 0)
	t.Setenv(prepareJSFakeRender, "fail")
	root := t.TempDir()
	testgit.Write(t, root, map[string]string{
		"package.json":                    "{}\n",
		"packages/contracts/package.json": "{}\n",
		prepareJSGenerator:                "// the fake bun fails in this generator's place\n",
		prepareJSGeneratedAPI:             "export type Earlier = {};\n",
	})
	err := PrepareJS(context.Background(), root)
	var u *run.Unreadable
	if !errors.As(err, &u) {
		t.Fatalf("err = %v, want *run.Unreadable", err)
	}
}

func TestPrepareJSFailedInstallIsUnreadableAndNotRunAgain(t *testing.T) {
	prepareJSFakeBun(t, 1)
	root := t.TempDir()
	testgit.Write(t, root, map[string]string{"package.json": "{}\n"})
	err := PrepareJS(context.Background(), root)
	var u *run.Unreadable
	if !errors.As(err, &u) || !strings.Contains(u.Reason, "bun install --frozen-lockfile") {
		t.Fatalf("err = %v, want *run.Unreadable naming bun install --frozen-lockfile", err)
	}
	// A second call for the same root returns the first answer, though bun would now succeed.
	t.Setenv(prepareJSFakeBunExit, "0")
	if again := PrepareJS(context.Background(), root); again == nil || again.Error() != err.Error() {
		t.Fatalf("second call = %v, want the first call's %v", again, err)
	}
}

// prepareJSPackage and prepareJSLock are the package.json and bun.lock of every JavaScript
// fixture: TypeScript 5.9.3, as the root bun.lock resolves it. The lockfile is what
// `bun install` (Bun 1.4.4) wrote for that package.json in an empty directory.
const (
	prepareJSPackage = `{
  "name": "quality-fixture",
  "private": true,
  "devDependencies": {
    "typescript": "5.9.3"
  }
}
`
	prepareJSLock = `{
  "lockfileVersion": 2,
  "configVersion": 1,
  "workspaces": {
    "": {
      "name": "quality-fixture",
      "devDependencies": {
        "typescript": "5.9.3",
      },
    },
  },
  "packages": {
    "typescript": ["typescript@5.9.3", "", { "bin": { "tsc": "bin/tsc", "tsserver": "bin/tsserver" } }, "sha512-jl1vZzPDinLr9eUt3J/t7V6FgNEw9QjvBPdysz9KfQDD41fQrC2Y4vKQdiaUpFT4bXlb1RHhLpp8wtm6M5TgSw=="],
  }
}
`
)

// prepareJSFixture makes a repository whose first commit holds the JavaScript fixture's
// package.json and bun.lock, a census of the typescript and javascript classes, a copy of
// tools/quality/npm (which NpmTools installs from the head) and files.
func prepareJSFixture(t *testing.T, files map[string]string) string {
	t.Helper()
	all := map[string]string{
		"package.json":   prepareJSPackage,
		"bun.lock":       prepareJSLock,
		".gitignore":     "node_modules/\n",
		".gitattributes": "*.ts quality-class=typescript\n*.js quality-class=javascript\n",
	}
	for _, name := range []string{"package.json", "bun.lock"} {
		data, err := os.ReadFile(filepath.Join("..", "..", "npm", name))
		if err != nil {
			t.Fatal(err)
		}
		all["tools/quality/npm/"+name] = string(data)
	}
	for p, content := range files {
		all[p] = content
	}
	return testgit.Init(t, all)
}

// prepareJSEnv is the Env of a report on repo from base to its HEAD, with the base side in a
// worktree of its own and the base copy of each configuration file.
func prepareJSEnv(t *testing.T, repo, base string) run.Env {
	t.Helper()
	baseRoot := filepath.Join(t.TempDir(), "base")
	testgit.Git(t, repo, "worktree", "add", "--detach", baseRoot, base)
	return run.Env{
		Repo: repo, HeadRoot: repo, BaseRoot: baseRoot,
		Base: base, Head: testgit.Git(t, repo, "rev-parse", "HEAD"),
		Temp: t.TempDir(), Cache: integrationCache(t),
		ConfigSource: func(name string) (string, bool, error) {
			if p := filepath.Join(baseRoot, name); prepareJSFileExists(p) {
				return p, false, nil
			}
			return filepath.Join(repo, name), true, nil
		},
		Classes:  classesAs(""),
		Deadline: 6 * time.Minute,
	}
}

func prepareJSFileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// prepareJSNew is the head's findings less the base's, matched as a multiset on every field but
// Line, as the report matches them.
func prepareJSNew(base, head []diag.Finding) []diag.Finding {
	key := func(f diag.Finding) diag.Finding { f.Line = 0; return f }
	left := map[diag.Finding]int{}
	for _, f := range base {
		left[key(f)]++
	}
	var added []diag.Finding
	for _, f := range head {
		if left[key(f)] > 0 {
			left[key(f)]--
			continue
		}
		added = append(added, f)
	}
	return added
}

func TestNpmToolsDirIsKeyedByTheLockfile(t *testing.T) {
	lock := []byte(`{"lockfileVersion": 2}`)
	sum := sha256.Sum256(lock)
	want := filepath.Join("/cache", "npm-"+hex.EncodeToString(sum[:]))
	if got := npmToolsDir("/cache", lock); got != want {
		t.Fatalf("npmToolsDir = %s, want %s", got, want)
	}
	if npmToolsDir("/cache", []byte("other")) == want {
		t.Fatal("two lockfiles share one directory")
	}
}

func TestIntegrationNpmToolsInstallsOnceIntoTheCache(t *testing.T) {
	requireTools(t, "bun")
	root := t.TempDir()
	for _, name := range []string{"package.json", "bun.lock"} {
		data, err := os.ReadFile(filepath.Join("..", "..", "npm", name))
		if err != nil {
			t.Fatal(err)
		}
		dst := filepath.Join(root, "tools", "quality", "npm", name)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	env := run.Env{Repo: root, HeadRoot: root, Cache: t.TempDir(), Temp: t.TempDir()}
	dir, err := NpmTools(context.Background(), env)
	if err != nil {
		t.Fatal(err)
	}
	for _, bin := range []string{"ryl", "tsc", "knip", "depcruise", "markdownlint-cli2"} {
		if _, err := os.Stat(filepath.Join(dir, "node_modules", ".bin", bin)); err != nil {
			t.Errorf("the install holds no %s: %v", bin, err)
		}
	}
	marker := filepath.Join(dir, npmInstalledMarker)
	before, err := os.Stat(marker)
	if err != nil {
		t.Fatal(err)
	}
	again, err := NpmTools(context.Background(), env)
	if err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(marker)
	if err != nil {
		t.Fatal(err)
	}
	if again != dir || !after.ModTime().Equal(before.ModTime()) {
		t.Fatalf("the second call installed again: %s at %v, then %s at %v", dir, before.ModTime(), again, after.ModTime())
	}
}
