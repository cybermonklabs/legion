package splittest

import (
	"context"
	"embed"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
	"github.com/sjawhar/legion/tools/moves/internal/transform"
)

//go:embed testdata/split.go
var Splitter string

//go:embed testdata/*.go
var programs embed.FS

const programsEnv = "SPLITTEST_PROGRAMS"

const (
	Guide         = "# The guide.\nRead each entry.\n\n# Alpha's reason.\nentry alpha\n  value 1\n\nentry beta\n  value 2\n"
	GuideSkeleton = "# The guide.\nRead each entry.\n\n@entry docs/guide/entry-alpha\n@entry docs/guide/entry-beta\n"
)

var declared = sync.OnceValue(func() map[string]string {
	srcdir, runfiles := os.Getenv("TEST_SRCDIR"), os.Getenv(programsEnv)
	if srcdir == "" || runfiles == "" {
		return nil
	}
	binaries := map[string]string{}
	for _, runfile := range strings.Fields(runfiles) {
		binaries[filepath.Base(runfile)+".go"] = filepath.Join(srcdir, runfile)
	}
	return binaries
})

func program(file string, args ...string) []string {
	binaries := declared()
	if binaries == nil {
		return slices.Concat([]string{"go", "run", file}, args)
	}
	binary, ok := binaries[file]
	if !ok {
		panic(programsEnv + " names no binary built from testdata/" + file)
	}
	return slices.Concat([]string{binary}, args)
}

func sourceOf(arg string) string {
	for file, binary := range declared() {
		if binary == arg {
			return file
		}
	}
	return arg
}

func fileSplit(id, shared, dir string, splitter []string) manifest.Manifest {
	return manifest.Manifest{
		ID: id, Kind: manifest.FileSplit,
		Sources: []string{shared}, Destinations: []string{dir},
		Splitter: splitter,
		Reads:    []string{shared},
		Writes:   []string{shared, dir},
	}
}

func Map(id, shared, dir, start string, settle ...string) manifest.Manifest {
	m := fileSplit(id, shared, dir, program("split.go", shared, dir, start))
	m.Settle = settle
	return m
}

func SourceMap(id, shared, dir, start string) manifest.Manifest {
	return fileSplit(id, shared, dir, []string{"go", "run", "split.go", shared, dir, start})
}

func JoinedMap(id, shared, dir, start string) manifest.Manifest {
	m := Map(id, shared, dir, start)
	m.Joiner = Joiner(shared, "^@entry (.+)$")
	return m
}

func PythonMap(id, shared, dir string) manifest.Manifest {
	m := fileSplit(id, shared, dir, program("pysplit.go", shared, dir))
	m.Joiner = Joiner(shared, `^from [\w.]+ import \w+  # entry (\S+)$`)
	return m
}

func GoMap(id, shared, dir string) manifest.Manifest {
	m := fileSplit(id, shared, dir, program("gosplit.go", dir, shared))
	m.Joiner = Joiner(shared, `^// entry (\S+)$`)
	return m
}

func Joiner(shared, placeholder string) []string {
	return program("join.go", placeholder, shared)
}

func Beside(m manifest.Manifest, glob string) manifest.Manifest {
	m.Destinations = []string{glob}
	m.Writes = []string{m.Sources[0], glob}
	return m
}

func WithRegistry(t testing.TB, r *gitx.Repo, tree string, m manifest.Manifest) (string, manifest.Manifest) {
	t.Helper()
	ctx := context.Background()
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	dir := manifest.RegistryDir + "/" + m.ID
	files := map[string][]byte{"manifest.json": append(data, '\n')}
	for _, arg := range slices.Concat(m.Splitter, m.Joiner) {
		name := sourceOf(arg)
		if source, err := programs.ReadFile("testdata/" + name); err == nil {
			files[name] = source
		}
	}
	var edits []gitx.Edit
	for name, content := range files {
		blob, err := r.HashBlob(ctx, content)
		if err != nil {
			t.Fatal(err)
		}
		edits = append(edits, gitx.Edit{Path: dir + "/" + name, Mode: "100644", OID: blob})
	}
	out, err := r.EditTree(ctx, tree, edits)
	if err != nil {
		t.Fatal(err)
	}
	if m.Registry, err = r.Line(ctx, "rev-parse", "--verify", "--end-of-options", out+":"+dir); err != nil {
		t.Fatal(err)
	}
	return out, m
}

func MoveTree(t testing.TB, r *gitx.Repo, tree string, m manifest.Manifest) string {
	t.Helper()
	tree, m = WithRegistry(t, r, tree, m)
	moved, err := transform.Apply(context.Background(), r, tree, m)
	if err != nil {
		t.Fatal(err)
	}
	return moved
}

func MoveCommit(t testing.TB, r *gitx.Repo, parent string, m manifest.Manifest) string {
	t.Helper()
	commit, err := r.CommitTree(testrepo.Context(t.Context()), nil, MoveTree(t, r, parent+"^{tree}", m), []string{parent}, "move "+m.ID+"\n")
	if err != nil {
		t.Fatal(err)
	}
	return commit
}
