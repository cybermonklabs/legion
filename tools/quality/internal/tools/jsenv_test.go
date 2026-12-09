package tools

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

// prepareJSFakeBunExit makes this test binary act as bun and exit with its value, with no Bun
// installed and no command script written. A row may also ask it to record its arguments or
// publish the build's stamp.
const prepareJSFakeBunExit = "QUALITY_TEST_FAKE_BUN_EXIT"

func init() {
	if code, ok := os.LookupEnv(prepareJSFakeBunExit); ok {
		n, err := strconv.Atoi(code)
		if err != nil {
			os.Exit(125)
		}
		if trace := os.Getenv("QUALITY_TEST_FAKE_BUN_TRACE"); trace != "" {
			f, err := os.OpenFile(trace, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
			if err != nil {
				os.Exit(125)
			}
			if _, err := f.WriteString(strings.Join(os.Args[1:], " ") + "\n"); err != nil {
				os.Exit(125)
			}
			if err := f.Close(); err != nil {
				os.Exit(125)
			}
		}
		if strings.Join(os.Args[1:], " ") == "run --cwd packages/contracts build" && os.Getenv("QUALITY_TEST_FAKE_BUN_WRITE_STAMP") == "1" {
			if err := os.MkdirAll(filepath.Dir(prepareJSStamp), 0o755); err != nil {
				os.Exit(125)
			}
			if err := os.WriteFile(prepareJSStamp, []byte("{}\n"), 0o644); err != nil {
				os.Exit(125)
			}
		}
		os.Exit(n)
	}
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

// A tree whose root package.json has the `contracts` script generates nothing on install, so its
// generated files are what `bun run contracts` writes, which the stamp marks.
func TestPrepareJSWithTheContractsScriptAndNoStampIsUnreadable(t *testing.T) {
	prepareJSFakeBun(t, 0)
	root := t.TempDir()
	testgit.Write(t, root, map[string]string{
		"package.json":                                     `{"scripts": {"contracts": "bun scripts/contracts.ts"}}` + "\n",
		"packages/contracts/package.json":                  "{}\n",
		"packages/contracts/src/dispatch-api.generated.ts": "export {};\n",
	})
	err := PrepareJS(context.Background(), root)
	var u *run.Unreadable
	if !errors.As(err, &u) || !strings.Contains(u.Reason, "packages/contracts/generated/stamp.json is missing after bun run --cwd packages/contracts build") {
		t.Fatalf("err = %v, want *run.Unreadable naming the stamp bun run contracts writes", err)
	}
}

func TestPrepareJSWithTheContractsScriptAndItsStampIsReady(t *testing.T) {
	prepareJSFakeBun(t, 0)
	root := t.TempDir()
	testgit.Write(t, root, map[string]string{
		"package.json":                            `{"scripts": {"contracts": "bun scripts/contracts.ts"}}` + "\n",
		"packages/contracts/package.json":         "{}\n",
		"packages/contracts/generated/stamp.json": "{}\n",
	})
	if err := PrepareJS(context.Background(), root); err != nil {
		t.Fatal(err)
	}
}

func TestPrepareJSBuildGeneratesContractsOnceAndThenChecksItsStamp(t *testing.T) {
	prepareJSFakeBun(t, 0)
	root := t.TempDir()
	trace := filepath.Join(t.TempDir(), "commands")
	t.Setenv("QUALITY_TEST_FAKE_BUN_TRACE", trace)
	t.Setenv("QUALITY_TEST_FAKE_BUN_WRITE_STAMP", "1")
	testgit.Write(t, root, map[string]string{
		"package.json":                    `{"scripts": {"contracts": "bun scripts/contracts.ts"}}` + "\n",
		"packages/contracts/package.json": "{}\n",
	})
	if err := PrepareJS(context.Background(), root); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	if want := "install --frozen-lockfile\nrun --cwd packages/contracts build\n"; string(got) != want {
		t.Fatalf("commands = %q, want %q", got, want)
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
