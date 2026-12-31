package tools

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/tools/quality/internal/diag"
	"github.com/cybermonklabs/legion/tools/quality/internal/run"
	"github.com/cybermonklabs/legion/tools/quality/internal/testgit"
)

func configIn(dir string) func(string) (string, bool, error) {
	return func(name string) (string, bool, error) { return filepath.Join(dir, name), false, nil }
}

func configAt(path string) func(string) (string, bool, error) {
	return func(string) (string, bool, error) { return path, false, nil }
}

func classesAs(class string) func(string, []string) (map[string]string, error) {
	return func(_ string, paths []string) (map[string]string, error) {
		out := make(map[string]string, len(paths))
		for _, p := range paths {
			out[p] = class
		}
		return out, nil
	}
}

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
