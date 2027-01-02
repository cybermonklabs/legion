package registry_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/tools/moves/internal/gitx"
	"github.com/cybermonklabs/legion/tools/moves/internal/manifest"
	"github.com/cybermonklabs/legion/tools/moves/internal/splittest"
	"github.com/cybermonklabs/legion/tools/moves/internal/testrepo"
	"github.com/cybermonklabs/legion/tools/moves/internal/transform"
)

type goPrograms struct {
	dir   string
	mu    sync.Mutex
	built map[[sha256.Size]byte]string
}

func withGoPrograms(t *testing.T, ctx context.Context) context.Context {
	t.Helper()
	programs := &goPrograms{dir: t.TempDir(), built: map[[sha256.Size]byte]string{}}
	return transform.WithProgram(ctx, programs.command)
}

func TestASplitterIsBuiltOnceForItsSource(t *testing.T) {
	const (
		guide    = "# The guide.\nRead each entry.\n\n# Alpha's reason.\nentry alpha\n  value 1\n\nentry beta\n  value 2\n"
		skeleton = "# The guide.\nRead each entry.\n\n@entry docs/guide/entry-alpha\n@entry docs/guide/entry-beta\n"
	)
	fixtureGo(t, "")
	ctx := testrepo.Context(t.Context())
	goCommand, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	bin, calls := t.TempDir(), filepath.Join(t.TempDir(), "calls")
	script := fmt.Sprintf("#!/bin/sh\necho \"$1\" >>'%s'\nexec '%s' \"$@\"\n", calls, goCommand)
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	programs := withGoPrograms(t, ctx)
	otherLine := strings.ReplaceAll(splittest.Splitter, "@entry ", "@part ")
	embeds := strings.Replace(splittest.Splitter, "import (\n", "import (\n\t_ \"embed\"\n", 1) + "\n//go:embed split.go\nvar _ string\n"
	names := splittest.Splitter + "\nvar _ = \"//go:embed split.go\"\n"
	for _, step := range []struct {
		name, shared, source, skeleton, refusal string
		ctx                                     context.Context
		calls                                   []string
	}{
		{"each map runs go without the programs", "docs/guide.md", splittest.Splitter, skeleton, "", ctx, []string{"run"}},
		{"the first map builds the program", "docs/guide.md", splittest.Splitter, skeleton, "", programs, []string{"run", "build"}},
		{"a second map takes it", "docs/other.md", splittest.Splitter, skeleton, "", programs, []string{"run", "build"}},
		{"another source is another program", "docs/guide.md", otherLine, strings.ReplaceAll(skeleton, "@entry ", "@part "), "", programs,
			[]string{"run", "build", "build"}},
		{"a program that embeds a file stays with go run", "docs/guide.md", embeds, skeleton, "", programs,
			[]string{"run", "build", "build", "run"}},
		{"a program that names the directive in a string is built", "docs/guide.md", names, skeleton, "", programs,
			[]string{"run", "build", "build", "run", "build"}},
		{"go run says why a program does not build", "docs/guide.md", "package main\n\nfunc main() { split }\n", "", "undefined: split", programs,
			[]string{"run", "build", "build", "run", "build", "build", "run"}},
		{"go run says that a test file is no program", "docs/guide.md", splittest.Splitter, "", "cannot run *_test.go files", programs,
			[]string{"run", "build", "build", "run", "build", "build", "run", "run"}},
	} {
		dir := testrepo.Init(t, map[string]string{step.shared: guide})
		r, err := gitx.Open(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		tree := testrepo.Git(t, dir, "rev-parse", "HEAD^{tree}")
		tree, m := splittest.WithRegistry(t, r, tree, splittest.SourceMap("20261201120000-guide", step.shared, "docs/guide", "^entry "))
		source, err := r.HashBlob(ctx, []byte(step.source))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(step.refusal, "_test.go") {
			m.Splitter[2] = "split_test.go"
		}
		registry := manifest.RegistryDir + "/" + m.ID
		if tree, err = r.EditTree(ctx, tree, []gitx.Edit{{Path: registry + "/" + m.Splitter[2], Mode: "100644", OID: source}}); err != nil {
			t.Fatal(err)
		}
		if m.Registry, err = r.Line(ctx, "rev-parse", "--verify", tree+":"+registry); err != nil {
			t.Fatal(err)
		}
		got, err := transform.Apply(step.ctx, r, tree, m)
		if step.refusal != "" {
			if err == nil || !strings.Contains(err.Error(), step.refusal) {
				t.Fatalf("%s: Apply = %v, want a refusal that says %q", step.name, err, step.refusal)
			}
		} else {
			if err != nil {
				t.Fatalf("%s: %v", step.name, err)
			}
			if out, err := r.Run(ctx, nil, "cat-file", "blob", got+":"+step.shared); err != nil || string(out) != step.skeleton {
				t.Fatalf("%s: the skeleton is %q (%v), want %q", step.name, out, err, step.skeleton)
			}
		}
		ran, err := os.ReadFile(calls)
		if err != nil || !slices.Equal(strings.Fields(string(ran)), step.calls) {
			t.Fatalf("%s: go ran for %q (%v), want %q", step.name, strings.Fields(string(ran)), err, step.calls)
		}
	}
}

func (p *goPrograms) command(ctx context.Context, registry string, argv, env []string) ([]string, error) {
	files, args := goRunFiles(argv)
	if len(files) == 0 {
		return argv, nil
	}
	if _, err := os.Lstat(filepath.Join(registry, "go.mod")); !errors.Is(err, fs.ErrNotExist) {
		return argv, err
	}
	sources := make(map[string][]byte, len(files))
	key := sha256.New()
	for _, file := range files {
		source, err := os.ReadFile(filepath.Join(registry, file))
		if err != nil || !buildsAlone(source) {
			return argv, nil
		}
		sources[file] = source
		sum := sha256.Sum256(source)
		key.Write([]byte(file + "\x00"))
		key.Write(sum[:])
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	id := [sha256.Size]byte(key.Sum(nil))
	program, tried := p.built[id]
	if !tried {
		var err error
		if program, err = p.build(ctx, files, sources, env); err != nil {
			return nil, err
		}
		p.built[id] = program
	}
	if program == "" {
		return argv, nil
	}
	return append([]string{program}, args...), nil
}

func (p *goPrograms) build(ctx context.Context, files []string, sources map[string][]byte, env []string) (string, error) {
	dir, err := os.MkdirTemp(p.dir, "")
	if err != nil {
		return "", err
	}
	for file, source := range sources {
		if err := os.WriteFile(filepath.Join(dir, file), source, 0o600); err != nil {
			return "", err
		}
	}
	program := filepath.Join(dir, "program")
	cmd := exec.CommandContext(ctx, "go", append([]string{"build", "-o", program}, files...)...)
	cmd.Dir = dir
	cmd.Env = env
	if err := cmd.Run(); err != nil {
		return "", ctx.Err()
	}
	return program, nil
}

func buildsAlone(source []byte) bool {
	file, err := parser.ParseFile(token.NewFileSet(), "", source, parser.ImportsOnly)
	return err == nil && !slices.ContainsFunc(file.Imports, func(spec *ast.ImportSpec) bool {
		return strings.Trim(spec.Path.Value, "`\"") == "embed"
	})
}

func goRunFiles(argv []string) (files, args []string) {
	if len(argv) < 3 || argv[0] != "go" || argv[1] != "run" {
		return nil, nil
	}
	args = argv[2:]
	for len(args) > 0 && strings.HasSuffix(args[0], ".go") {
		if filepath.Base(args[0]) != args[0] || strings.HasSuffix(args[0], "_test.go") {
			return nil, nil
		}
		files, args = append(files, args[0]), args[1:]
	}
	return files, args
}
