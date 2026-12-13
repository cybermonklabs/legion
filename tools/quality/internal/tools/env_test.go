package tools

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/quality/internal/diag"
	"github.com/sjawhar/legion/tools/quality/internal/run"
	"github.com/sjawhar/legion/tools/quality/internal/testgit"
)

// configIn is an Env.ConfigSource that finds each configuration file in dir, as the base's copy.
func configIn(dir string) func(string) (string, bool, error) {
	return func(name string) (string, bool, error) { return filepath.Join(dir, name), false, nil }
}

// configAt is an Env.ConfigSource that gives path for every configuration file.
func configAt(path string) func(string) (string, bool, error) {
	return func(string) (string, bool, error) { return path, false, nil }
}

// classesAs is an Env.Classes that gives every path of a batch the class class.
func classesAs(class string) func(string, []string) (map[string]string, error) {
	return func(_ string, paths []string) (map[string]string, error) {
		out := make(map[string]string, len(paths))
		for _, p := range paths {
			out[p] = class
		}
		return out, nil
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
