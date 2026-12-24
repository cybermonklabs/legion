package tools

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/quality/internal/diag"
	"github.com/sjawhar/legion/tools/quality/internal/run"
	"github.com/sjawhar/legion/tools/quality/internal/testgit"
)

func TestIntegrationTscIdentityRelocatesRootsAndKeepsRootContainingValues(t *testing.T) {
	requireTools(t, "bun", "git", "cp", "rm")
	repo := prepareJSFixture(t, map[string]string{
		"tsconfig.json": `{"compilerOptions":{"lib":["ES5"],"strict":true,"noEmit":true,"types":[],"skipLibCheck":true,"module":"ESNext","moduleResolution":"bundler"},"files":["use.ts"]}` + "\n",
		"mine.ts":       "export interface Values { mine: number }\n",
		"other.ts":      "export interface Values { theirs: number }\n",
		"key.ts":        "export const key = 'known', importKey = 'known';\n",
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
		"use.ts": fmt.Sprintf("import type { Values as Mine } from './mine';\nimport type { Values as Other } from './other';\nimport { absent } from %q;\n", filepath.ToSlash(filepath.Join(external, "local"))) +
			"import { key, importKey } from './key';\n" +
			"import { generatedKey } from './generated';\n" +
			"declare const mine: Mine;\nexport const other: Other = mine;\nexport { absent };\n" +
			"const { [key]: a } = {} as { known: number };\n" +
			"const { [importKey]: b } = {} as { known: number };\n" +
			"const { [generatedKey]: c } = {} as { known: number };\nexport { a, b, c };\n",
	}, nil, "add module, external-file and source-value errors")
	env := prepareJSEnv(t, resolved, testgit.Git(t, resolved, "rev-parse", "HEAD"))
	logical := filepath.Join(t.TempDir(), "logical-root")
	if err := os.Symlink(resolved, logical); err != nil {
		t.Fatal(err)
	}
	env.HeadRoot = logical
	sides := []run.Side{{Name: "base", Root: env.BaseRoot}, {Name: "head", Root: logical}}
	keys := make([][]string, len(sides))
	for i, side := range sides {
		root := filepath.ToSlash(side.Root)
		keys[i] = []string{root + "/value", `import("` + root + `/fake").Value`, root + `/generated\value`}
		testgit.Write(t, side.Root, map[string]string{
			"key.ts":       fmt.Sprintf("export const key = %q as const;\nexport const importKey = %q as const;\n", keys[i][0], keys[i][1]),
			"generated.ts": fmt.Sprintf("export const generatedKey = %q as const;\n", keys[i][2]),
		})
	}
	ctx := context.Background()
	tool := NewTsc()
	files := []string{"use.ts"}
	plan, err := tool.Plan(ctx, env, files, files, false)
	if err != nil {
		t.Fatal(err)
	}
	var results []run.Result
	for i, side := range sides {
		result, err := tool.Run(ctx, env, side, plan)
		if err != nil {
			t.Fatal(err)
		}
		if result.Version != "5.9.3" || result.Inputs != 1 || len(result.Findings) != 2+len(keys[i]) {
			t.Fatalf("%s result %+v, want compiler 5.9.3, one program, one synthesized-module error, one external-file error and three source-value errors", side.Name, result)
		}
		values := 0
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
			case "TS2339":
				values++
			default:
				t.Fatalf("unexpected compiler finding %+v", finding)
			}
		}
		if values != len(keys[i]) {
			t.Fatalf("%s findings %#v, want three source-value errors beside one synthesized-module error and one external-file error", side.Name, result.Findings)
		}
		for _, key := range keys[i] {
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
	if delta := diag.Compare(results[0].Findings, results[1].Findings, nil); len(delta.Unchanged) != 2 || len(delta.New) != 3 || len(delta.Fixed) != 3 {
		t.Fatalf("delta %+v, want both module and external-file diagnostics unchanged and all three meaningful property-value changes new and fixed", delta)
	}
}

func TestIntegrationTscIdentityRefusesCounterfactualInputDifferences(t *testing.T) {
	requireTools(t, "bun", "git", "cp", "rm")
	repo := prepareJSFixture(t, map[string]string{
		"tsconfig.json": `{"compilerOptions":{"lib":["ES5"],"strict":true,"noEmit":true,"types":[],"skipLibCheck":true},"include":["*.ts"]}` + "\n",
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
	identical, err := tscRunAt(ctx, compiler, twin, steps)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := identity.pair(steps.Check, original, identical); err != nil {
		t.Fatal(err)
	}
	for _, change := range []struct {
		name, path, contents, reason string
	}{
		{"bytes", "value.ts", "export const value: number = 'second';\n", "input bytes differ"},
		{"reached files", "extra.ts", "export const extra = 1;\n", "reached-file count differs"},
	} {
		t.Run(change.name, func(t *testing.T) {
			if !maps.Equal(tscFixtureSources(t, twin), tscFixtureSources(t, repo)) {
				t.Fatal("the twin differs from the original before the change")
			}
			file := filepath.Join(twin, change.path)
			undo := func() error { return os.Remove(file) }
			if before, err := os.ReadFile(file); err == nil {
				undo = func() error { return os.WriteFile(file, before, 0o644) }
			} else if !errors.Is(err, fs.ErrNotExist) {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := undo(); err != nil {
					t.Error(err)
				}
			})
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

// tscFixtureSources leaves out node_modules, which holds the 23 MB compiler and which no change writes.
func tscFixtureSources(t *testing.T, root string) map[string]string {
	t.Helper()
	sources := map[string]string{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if entry.Name() == "node_modules" || entry.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		sources[rel] = string(data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return sources
}
