package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"

	"github.com/sjawhar/legion/tools/incremental/gotests/reusego"
	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/analysis"
)

// hook is the import path that rewritten code calls. It has no dot in it, so the go command looks for it
// in the standard library, where the overlay puts it. So any module can import it, whatever its go.mod or
// vendor directory says.
const hook = "legionrechook"

// hookVariables is what the variables of this copy of the hook begin with. A test binary can have the package that it is a copy of in it
// too, and gives its processes the variables of that one: the tests of the package itself do.
const hookVariables = "GOTESTS_RECORD_"

//go:embed early.go.txt
var early string

//go:embed limits.go
var limitsFile string

// flags are how the test binary is built.
type flags struct {
	tags string
	race bool
}

func (f flags) args() []string {
	var out []string
	if f.tags != "" {
		out = append(out, "-tags="+f.tags)
	}
	if f.race {
		out = append(out, "-race")
	}
	return out
}

func (f flags) options(keep string) analysis.Options {
	o := analysis.Options{Store: keep, Race: f.race}
	if f.tags != "" {
		o.Tags = strings.Split(f.tags, ",")
	}
	return o
}

// build compiles the recorded test binary of b into work, from a rewritten copy of each package of our
// own. It writes nothing outside work and the go command's cache.
//
// It notes in b each declaration that the rewriter left without a mark.
func build(ctx context.Context, b *analysed, rewriter, root, work string, f flags) (string, error) {
	replace := map[string]string{}
	if err := installHook(ctx, root, work, replace); err != nil {
		return "", err
	}
	if err := rewriteAll(ctx, b.Binary, rewriter, work, replace); err != nil {
		return "", err
	}
	data, err := json.Marshal(map[string]any{"Replace": replace})
	if err != nil {
		return "", err
	}
	overlay := filepath.Join(work, "overlay.json")
	if err := os.WriteFile(overlay, data, 0o644); err != nil {
		return "", err
	}
	env, err := b.compiler.apart(b.settings)
	if err != nil {
		return "", err
	}
	binary, err := compile(ctx, root, b.Path, filepath.Join(work, "binary"), env, append([]string{"-overlay", overlay}, f.args()...)...)
	if err != nil {
		return "", fmt.Errorf("the recorded test binary of %s does not build: %w", b.Path, err)
	}
	return binary, nil
}

// compile builds the test binary of a package into in, which it makes: in a directory the go command gives the binary the name that it
// has under go test.
func compile(ctx context.Context, root, path, in string, env []string, args ...string) (string, error) {
	if err := os.Mkdir(in, 0o755); err != nil {
		return "", err
	}
	args = slices.Concat([]string{"test", "-c", "-vet=off", "-o", in}, args, []string{path})
	if _, err := commandWith(ctx, env, root, "go", args...); err != nil {
		return "", err
	}
	made, err := os.ReadDir(in)
	if err != nil {
		return "", err
	}
	if len(made) != 1 {
		return "", fmt.Errorf("the go command made %d files for %s", len(made), path)
	}
	return filepath.Join(in, made[0].Name()), nil
}

// endWithUs makes the kernel end a program with this one, also where this one is killed: the engine then starts
// another plug-in in the same tree.
func endWithUs() *syscall.SysProcAttr { return &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL} }

// command gives what a program printed on its standard output. The go command says on its standard error
// what it downloads, so that stands in the error alone.
func command(ctx context.Context, dir, name string, args ...string) (string, error) {
	return commandWith(ctx, nil, dir, name, args...)
}

// commandWith is the same with these variables beside those of this process.
func commandWith(ctx context.Context, env []string, dir, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir, cmd.SysProcAttr, cmd.Env = dir, endWithUs(), append(os.Environ(), env...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("%s %s: %w\n%s%s", name, args[0], err, out, stderr.String())
	}
	return strings.TrimSpace(string(out)), nil
}

func put(file, text string) error {
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}
	return os.WriteFile(file, []byte(text), 0o644)
}

func installHook(ctx context.Context, root, work string, replace map[string]string) error {
	settings, err := settingsOf(ctx, root)
	if err != nil {
		return err
	}
	goroot, version := settings["GOROOT"], settings["GOVERSION"]
	if unknownGo(goroot, version) == "" {
		if err := tellAll(goroot, work, replace); err != nil {
			return err
		}
	}
	place := filepath.Join(goroot, "src", hook)
	add := func(name, source string) error {
		file := filepath.Join(work, "hook", filepath.FromSlash(name))
		replace[filepath.Join(place, filepath.FromSlash(name))] = file
		return put(file, source)
	}
	// Go starts the packages of a binary by their names where no import decides, so a module can read a file or
	// a variable before the hook, which imports much, is there to be told. A package that needs next to nothing
	// and whose name comes first starts before all that import the os package.
	for name, text := range map[string]string{"early.go": early, "limits.go": strings.Replace(limitsFile, "package main", "package early", 1)} {
		first := filepath.Join(goroot, "src", "0legionearly", name)
		replace[first] = filepath.Join(work, name)
		if err := os.WriteFile(replace[first], []byte(text), 0o644); err != nil {
			return err
		}
	}
	return fs.WalkDir(reusego.Hook, "rechook", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		source, err := reusego.Hook.ReadFile(name)
		if err != nil {
			return err
		}
		text := strings.ReplaceAll(string(source), "github.com/sjawhar/legion/tools/incremental/gotests/reusego/rechook", hook)
		text = strings.ReplaceAll(text, "package rechook\n", "package "+hook+"\n")
		text = strings.ReplaceAll(text, "rechook.", hook+".")
		text = strings.ReplaceAll(text, "LEGION_RECORD_", hookVariables)
		return add(strings.TrimPrefix(name, "rechook/"), strings.ReplaceAll(text, "legion"+hook, hook))
	})
}

// rewriting is one call of the rewriter: the files of one package that are compiled together.
type rewriting struct {
	path     string
	suffix   string
	external bool
	files    []string
}

func rewritings(b *analysis.Binary) []rewriting {
	library := map[string]rewriting{}
	test := rewriting{path: b.Path, suffix: "test_rec", external: true}
	for _, p := range b.Packages {
		if !p.Own {
			continue
		}
		lib := rewriting{path: p.Path, suffix: "lib_rec"}
		for _, file := range p.GoFiles {
			switch {
			case !strings.HasSuffix(file, "_test.go"):
				lib.files = append(lib.files, file)
			case !slices.Contains(test.files, file):
				test.files = append(test.files, file)
			}
		}
		if len(lib.files) > 0 {
			library[p.Path] = lib
		}
	}
	out := []rewriting{test}
	for _, r := range library {
		out = append(out, r)
	}
	return out
}

func rewriteAll(ctx context.Context, b *analysis.Binary, rewriter, work string, replace map[string]string) error {
	var mu sync.Mutex
	var wg sync.WaitGroup
	var failed error
	b.Unmarked = nil
	slots := make(chan struct{}, runtime.GOMAXPROCS(0))
	for _, r := range rewritings(b) {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			made, unmarked, err := rewrite(ctx, r, rewriter, work)
			mu.Lock()
			defer mu.Unlock()
			b.Unmarked = append(b.Unmarked, unmarked...)
			failed = errors.Join(failed, err)
			for from, to := range made {
				replace[from] = to
			}
		})
	}
	wg.Wait()
	slices.Sort(b.Unmarked)
	return failed
}

func rewrite(ctx context.Context, r rewriting, rewriter, work string) (made map[string]string, unmarked []string, err error) {
	into := filepath.Join(work, "src", filepath.FromSlash(r.path), r.suffix)
	if err := os.MkdirAll(into, 0o755); err != nil {
		return nil, nil, err
	}
	args := []string{"-hook", hook, "-importpath", r.path, "-var", r.suffix, "-out", into}
	if r.external {
		args = append(args, "-external")
	}
	if _, err := command(ctx, work, rewriter, append(args, r.files...)...); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", r.path, err)
	}
	dir := filepath.Dir(r.files[0])
	sources := map[string]bool{}
	for _, file := range r.files {
		sources[filepath.Base(file)] = true
	}
	made = map[string]string{}
	entries, err := os.ReadDir(into)
	if err != nil {
		return nil, nil, err
	}
	for _, e := range entries {
		name := e.Name()
		if strings.HasSuffix(name, "_report.json") {
			if unmarked, err = readReport(filepath.Join(into, name)); err != nil {
				return nil, nil, err
			}
		}
		switch {
		case !strings.HasSuffix(name, ".go"):
			continue
		case !sources[name]:
			// The compiler initializes a package's variables in the order of its files' names where
			// nothing else decides, and the registration has to come first.
			name = "00" + name
			if r.external && !strings.HasSuffix(name, "_test.go") {
				name = strings.TrimSuffix(name, ".go") + "_test.go"
			}
		}
		made[filepath.Join(dir, name)] = filepath.Join(into, e.Name())
	}
	return made, unmarked, nil
}

// readReport gives the declarations that the rewriter left without a mark. One with no name in the report is
// never called, or is a file of C, and then the analysis says of the whole binary that it is unknown.
func readReport(file string) ([]string, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var said struct {
		Packages []struct{ Decls []struct{ ID string } }
		Skipped  []struct{ ID string }
	}
	if err := json.Unmarshal(data, &said); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	marked := map[string]bool{}
	for _, p := range said.Packages {
		for _, d := range p.Decls {
			marked[d.ID] = true
		}
	}
	var out []string
	for _, d := range said.Skipped {
		if d.ID != "" && !marked[d.ID] {
			out = append(out, d.ID)
		}
	}
	return out, nil
}
