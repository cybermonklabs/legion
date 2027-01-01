package transform

import (
	"context"
	"crypto/sha256"
	"errors"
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
)

type goProgramsKey struct{}

type goPrograms struct {
	dir   string
	mu    sync.Mutex
	built map[[sha256.Size]byte]string
}

// WithGoPrograms returns a context under which a splitter or joiner that go run runs is built once
// for the content of its source files, and the function that removes the built programs. go run still
// runs a program that embeds a file, since it needs the files beside it, and one that does not build,
// so that it says what is wrong. Without the context each run links the program again wherever
// GOCACHEPROG is set, as in a Bazel test: go keeps the executable of a go run only in a cache on its
// own disk (updateBuildID in cmd/go/internal/work/buildid.go).
func WithGoPrograms(ctx context.Context) (context.Context, func() error, error) {
	dir, err := os.MkdirTemp("", "legion-carry-programs-")
	if err != nil {
		return nil, nil, err
	}
	programs := &goPrograms{dir: dir, built: map[[sha256.Size]byte]string{}}
	return context.WithValue(ctx, goProgramsKey{}, programs), func() error { return os.RemoveAll(dir) }, nil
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
