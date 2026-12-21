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

	"github.com/sjawhar/legion/tools/quality/internal/run"
	"github.com/sjawhar/legion/tools/quality/internal/testgit"
)

// prepareJSFakeBunExit makes this test binary act as bun and exit with its value, with no Bun
// installed and no command script written.
const prepareJSFakeBunExit = "QUALITY_TEST_FAKE_BUN_EXIT"

func init() {
	if code, ok := os.LookupEnv(prepareJSFakeBunExit); ok {
		n, err := strconv.Atoi(code)
		if err != nil {
			os.Exit(125)
		}
		if len(os.Args) > 1 && os.Args[1] == prepareJSGenerator {
			if generated, ok := os.LookupEnv("QUALITY_TEST_FAKE_BUN_GENERATOR_EXIT"); ok {
				n, err = strconv.Atoi(generated)
				if err != nil {
					os.Exit(125)
				}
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

func TestPrepareJSFailedLegacyGeneratorIsUnreadableEvenWithEarlierOutput(t *testing.T) {
	prepareJSFakeBun(t, 0)
	t.Setenv("QUALITY_TEST_FAKE_BUN_GENERATOR_EXIT", "1")
	root := t.TempDir()
	testgit.Write(t, root, map[string]string{
		"package.json":                                     "{}\n",
		"packages/contracts/package.json":                  "{}\n",
		"packages/contracts/scripts/gen-api.ts":            "export {};\n",
		"packages/contracts/src/dispatch-api.generated.ts": "export {};\n",
	})
	err := PrepareJS(context.Background(), root)
	var u *run.Unreadable
	if !errors.As(err, &u) || !strings.Contains(u.Reason, "bun "+prepareJSGenerator+" exited 1") {
		t.Fatalf("err = %v, want *run.Unreadable naming the failed generator", err)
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
	t.Setenv("QUALITY_TEST_FAKE_BUN_GENERATOR_EXIT", "1")
	root := t.TempDir()
	testgit.Write(t, root, map[string]string{
		"package.json":                            `{"scripts": {"contracts": "bun scripts/contracts.ts"}}` + "\n",
		"packages/contracts/package.json":         "{}\n",
		"packages/contracts/generated/stamp.json": "{}\n",
		"packages/contracts/scripts/gen-api.ts":   "export {};\n",
	})
	if err := PrepareJS(context.Background(), root); err != nil {
		t.Fatal(err)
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
