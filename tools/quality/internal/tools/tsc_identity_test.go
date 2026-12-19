package tools

import (
	"context"
	"errors"
	"fmt"
	"github.com/sjawhar/legion/tools/quality/internal/diag"
	"github.com/sjawhar/legion/tools/quality/internal/run"
	"github.com/sjawhar/legion/tools/quality/internal/testgit"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Computed destructuring prints the value of each key as a TS2339 property name. These are
// source values, not paths, even when one looks exactly like a compiler-printed import type.
// The dirty key.ts and untracked generated.ts must be copied from each checked tree, not Git.
func TestIntegrationTscIdentityPreservesRootContainingValues(t *testing.T) {
	requireTools(t, "bun", "git", "rm")
	repo := prepareJSFixture(t, map[string]string{
		"tsconfig.json": `{"compilerOptions":{"strict":true,"noEmit":true,"types":[]},"include":["*.ts"]}` + "\n",
		"key.ts":        "export const key = 'known', importKey = 'known';\n",
		"use.ts": "import { key, importKey } from './key';\n" +
			"import { generatedKey } from './generated';\n" +
			"const { [key]: a } = {} as { known: number };\n" +
			"const { [importKey]: b } = {} as { known: number };\n" +
			"const { [generatedKey]: c } = {} as { known: number };\nexport { a, b, c };\n",
	})
	env := prepareJSEnv(t, repo, testgit.Git(t, repo, "rev-parse", "HEAD"))
	var results []run.Result
	for _, side := range []run.Side{{Name: "base", Root: env.BaseRoot}, {Name: "head", Root: env.HeadRoot}} {
		root := filepath.ToSlash(side.Root)
		keys := []string{root + "/value", `import("` + root + `/fake").Value`, root + `/generated\value`}
		testgit.Write(t, side.Root, map[string]string{
			"key.ts":       fmt.Sprintf("export const key = %q as const;\nexport const importKey = %q as const;\n", keys[0], keys[1]),
			"generated.ts": fmt.Sprintf("export const generatedKey = %q as const;\n", keys[2]),
		})
		result, err := NewTsc().Run(context.Background(), env, side, run.Plan{Pin: "5.9.3", Units: []string{"tsconfig.json"}})
		if err != nil {
			t.Fatal(err)
		}
		if result.Version != "5.9.3" || result.Inputs != 1 || len(result.Findings) != len(keys) {
			t.Fatalf("%s result %+v, want compiler 5.9.3, one program and three source-value errors", side.Name, result)
		}
		for _, key := range keys {
			found := false
			for _, finding := range result.Findings {
				if finding.Rule == "TS2339" && finding.Path == "use.ts" && strings.Contains(finding.Message, "Property '"+key+"'") {
					found = true
				}
			}
			if !found {
				t.Fatalf("%s findings %#v lost the verbatim property value %q", side.Name, result.Findings, key)
			}
		}
		results = append(results, result)
	}
	if delta := diag.Compare(results[0].Findings, results[1].Findings, nil); len(delta.Unchanged) != 0 || len(delta.New) != 3 || len(delta.Fixed) != 3 {
		t.Fatalf("delta %+v, want all three meaningful property-value changes new and fixed", delta)
	}
}

// The compiler prints synthesized module names with string escaping, raw file arguments without
// it, and the shared head libraries at one absolute location. The logical head root is a symlink;
// its resolved path contains spaces, both quotes and Unicode. A sibling whose name starts with
// that resolved root is external, so its TS2306 path must remain absolute and unchanged.
func TestIntegrationTscIdentityEscapedRootsAndSymlinkBoundaries(t *testing.T) {
	requireTools(t, "bun", "git", "rm")
	repo := prepareJSFixture(t, map[string]string{
		"tsconfig.json": `{"compilerOptions":{"strict":true,"noEmit":true,"types":[],"module":"ESNext","moduleResolution":"bundler"},"files":["use.ts"]}` + "\n",
		"mine.ts":       "export interface Values { mine: number }\n",
		"other.ts":      "export interface Values { theirs: number }\n",
	})
	resolved := filepath.Join(t.TempDir(), "a space ' and \" and café")
	if err := os.Rename(repo, resolved); err != nil {
		t.Fatal(err)
	}
	external := resolved + "-old"
	if err := os.Mkdir(external, 0o755); err != nil {
		t.Fatal(err)
	}
	testgit.Write(t, external, map[string]string{"local.ts": "const hidden = 1;\n"})
	testgit.Commit(t, resolved, map[string]string{
		"use.ts": fmt.Sprintf("import type { Values as Mine } from './mine';\nimport type { Values as Other } from './other';\nimport { absent } from %q;\ndeclare const mine: Mine;\nexport const other: Other = mine;\nexport { absent };\n", filepath.ToSlash(filepath.Join(external, "local"))),
	}, nil, "add module and external-file errors")
	env := prepareJSEnv(t, resolved, testgit.Git(t, resolved, "rev-parse", "HEAD"))
	logical := filepath.Join(t.TempDir(), "logical-root")
	if err := os.Symlink(resolved, logical); err != nil {
		t.Fatal(err)
	}
	env.HeadRoot = logical
	ctx := context.Background()
	tool := NewTsc()
	files := []string{"use.ts"}
	plan, err := tool.Plan(ctx, env, files, files, false)
	if err != nil {
		t.Fatal(err)
	}
	before, err := tool.Run(ctx, env, run.Side{Name: "base", Root: env.BaseRoot}, plan)
	if err != nil {
		t.Fatal(err)
	}
	after, err := tool.Run(ctx, env, run.Side{Name: "head", Root: logical}, plan)
	if err != nil {
		t.Fatal(err)
	}
	for _, result := range []run.Result{before, after} {
		if len(result.Findings) != 2 {
			t.Fatalf("findings %#v, want one synthesized-module error and one external-file error", result.Findings)
		}
		for _, finding := range result.Findings {
			switch finding.Rule {
			case "TS2741":
				if !strings.Contains(finding.Message, `import("mine").Values`) || !strings.Contains(finding.Message, `import("other").Values`) {
					t.Fatalf("module paths were not made relative: %+v", finding)
				}
			case "TS2306":
				if !strings.Contains(finding.Message, filepath.ToSlash(filepath.Join(external, "local.ts"))) {
					t.Fatalf("external root-prefix neighbour was changed: %+v", finding)
				}
			default:
				t.Fatalf("unexpected compiler finding %+v", finding)
			}
		}
	}
	if delta := diag.Compare(before.Findings, after.Findings, nil); len(delta.Unchanged) != 2 || len(delta.New) != 0 || len(delta.Fixed) != 0 {
		t.Fatalf("delta %+v, want both actual compiler diagnostics unchanged", delta)
	}
}

// Exercise mismatches with actual compiler executions, not edited captures or echo compilers.
// The snapshot is also an ordinary prepared directory with no .git administration.
func TestIntegrationTscIdentityRefusesCounterfactualInputDifferences(t *testing.T) {
	requireTools(t, "bun", "git", "rm")
	repo := prepareJSFixture(t, map[string]string{
		"tsconfig.json": `{"compilerOptions":{"strict":true,"noEmit":true,"types":[]},"include":["*.ts"]}` + "\n",
		"value.ts":      "export const value: number = 'first';\n",
	})
	ctx := context.Background()
	if err := PrepareJS(ctx, repo); err != nil {
		t.Fatal(err)
	}
	compiler := tscCompiler(run.Env{HeadRoot: repo})
	steps := tscStepsFor([]string{"tsconfig.json"}, map[string]tscConfig{"tsconfig.json": {}})
	original, err := tscRunAt(ctx, compiler, repo, steps)
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range []struct {
		name, path, contents, reason string
	}{
		{"bytes", "value.ts", "export const value: number = 'second';\n", "input bytes differ"},
		{"reached files", "extra.ts", "export const extra = 1;\n", "reached-file count differs"},
	} {
		t.Run(change.name, func(t *testing.T) {
			twin, err := tscSnapshot(ctx, repo)
			if twin != "" {
				t.Cleanup(func() {
					if err := os.RemoveAll(twin); err != nil {
						t.Error(err)
					}
				})
			}
			if err != nil {
				t.Fatal(err)
			}
			identity, err := tscIdentity(ctx, compiler, repo, twin)
			if err != nil {
				t.Fatal(err)
			}
			// First prove this plain-directory twin really checks and pairs at the pinned compiler.
			identical, err := tscRunAt(ctx, compiler, twin, steps)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := identity.pair(steps.Check, original, identical); err != nil {
				t.Fatal(err)
			}
			testgit.Write(t, twin, map[string]string{change.path: change.contents})
			changed, err := tscRunAt(ctx, compiler, twin, steps)
			if err != nil {
				t.Fatal(err)
			}
			_, err = identity.pair(steps.Check, original, changed)
			var unread *run.Unreadable
			if !errors.As(err, &unread) || !strings.Contains(unread.Reason, change.reason) || !strings.Contains(unread.Reason, "tsconfig.json") {
				t.Fatalf("err %v, want an explicit unread failure naming the program and %q", err, change.reason)
			}
		})
	}
}

func TestTscSnapshotPreservesSymlinksModesTimesAndIsolatesWrites(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "src")
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".jj"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "ro-dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	testgit.Write(t, root, map[string]string{
		".git/HEAD":      "ref: refs/heads/main\n",
		".jj/store":      "ignored\n",
		"plain.ts":       "export const x = 1;\n",
		"ro-dir/file.ts": "export const y = 2;\n",
	})
	if err := os.Symlink("../plain.ts", filepath.Join(root, "ro-dir", "link.ts")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(root, "ro-dir", "file.ts"), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(root, "plain.ts"), 0o664); err != nil {
		t.Fatal(err)
	}
	wantTime := time.Date(2024, 5, 6, 7, 8, 9, 0, time.UTC)
	if err := os.Chtimes(filepath.Join(root, "plain.ts"), wantTime, wantTime); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(root, "ro-dir"), 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = os.Chmod(filepath.Join(root, "ro-dir"), 0o755)
		_ = os.Chmod(filepath.Join(root, "ro-dir", "file.ts"), 0o644)
	})

	twin, err := tscSnapshot(context.Background(), root)
	if twin != "" {
		t.Cleanup(func() {
			_ = os.Chmod(filepath.Join(twin, "ro-dir"), 0o755)
			_ = os.Chmod(filepath.Join(twin, "ro-dir", "file.ts"), 0o644)
			if err := os.RemoveAll(twin); err != nil {
				t.Error(err)
			}
		})
	}
	if err != nil {
		t.Fatal(err)
	}
	for _, omitted := range []string{".git", ".jj"} {
		if _, err := os.Lstat(filepath.Join(twin, omitted)); !os.IsNotExist(err) {
			t.Fatalf("%s copied into twin: err=%v", omitted, err)
		}
	}
	target, err := os.Readlink(filepath.Join(twin, "ro-dir", "link.ts"))
	if err != nil || target != "../plain.ts" {
		t.Fatalf("symlink target = %q, %v; want ../plain.ts", target, err)
	}
	roInfo, err := os.Stat(filepath.Join(twin, "ro-dir", "file.ts"))
	if err != nil || roInfo.Mode().Perm() != 0o444 {
		t.Fatalf("ro file mode = %v, %v; want 0444", roInfo.Mode().Perm(), err)
	}
	plainInfo, err := os.Stat(filepath.Join(twin, "plain.ts"))
	if err != nil || !plainInfo.ModTime().Equal(wantTime) || plainInfo.Mode().Perm() != 0o664 {
		t.Fatalf("plain.ts mode=%v mtime=%v err=%v; want 0664 and %v", plainInfo.Mode().Perm(), plainInfo.ModTime(), err, wantTime)
	}
	// Modifying a copied file in twin must not alter the original (no hard link).
	if err := os.WriteFile(filepath.Join(twin, "plain.ts"), []byte("export const x = 999;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	orig, err := os.ReadFile(filepath.Join(root, "plain.ts"))
	if err != nil || string(orig) != "export const x = 1;\n" {
		t.Fatalf("original plain.ts mutated through twin: %q, %v", string(orig), err)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	cancelTwin, cancelErr := tscSnapshot(cancelled, root)
	if cancelTwin != "" {
		_ = os.RemoveAll(cancelTwin)
	}
	if cancelErr == nil {
		t.Fatal("cancelled tscSnapshot succeeded; want unreadable error")
	}
}
