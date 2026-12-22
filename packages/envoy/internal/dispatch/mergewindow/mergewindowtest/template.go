package mergewindowtest

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// template is the origin of this test binary, which the first test that makes one builds: set by
// Run for as long as the binary's tests run, nil outside Run. A run of testdata/origin.sh takes
// seconds, most of the time of a test that makes an origin, so NewOrigin and Clone copy the one
// origin rather than build their own.
var template *originTemplate

// requireTemplate is the origin of this test binary, built by the first test that asks, and fails
// t where Run lets no test build one or the build failed. A test that asks while the build runs
// waits for it. A test that ran testdata/origin.sh for itself took from 25 to 65 s on a loaded
// runner, and the merge bot's tests, 14 of which made origins, ran past Bazel's 300 s
// (INFRA-7852), so no origin is built for one test alone.
func requireTemplate(t testing.TB) *originTemplate {
	t.Helper()
	built := template
	if built == nil {
		t.Fatal("mergewindowtest: this test binary can build no origin: its TestMain runs the tests through neither mergewindowtest.Main nor mergewindowtest.Run")
	}
	built.once.Do(func() {
		dir, err := os.MkdirTemp("", "mergewindowtest-origin-")
		if err != nil {
			built.err = fmt.Errorf("make the directory of the template origin: %w", err)
			return
		}
		built.dir = dir
		if built.shas, err = buildTemplate(dir); err != nil {
			built.err = fmt.Errorf("build the template origin in %s: %w", dir, err)
		}
	})
	if built.err != nil {
		t.Fatalf("mergewindowtest: %v", built.err)
	}
	return built
}

// originTemplate is the binary's origin, which the first test that asks builds once
// (requireTemplate): in dir, the tree testdata/origin.sh writes (server/ is the origin server
// NewOrigin copies, its repository packed by buildTemplate) and work/, the clone of o/r Clone
// copies. shas is the script's commits by name, which every Origin made from the template shares:
// no method writes it, and origin.sh fixes every commit's author and committer date, so every
// build of the script names the same commits. err is why the build failed; dir is "" where no
// test made an origin or the directory could not be made.
type originTemplate struct {
	once sync.Once
	dir  string
	shas map[string]string
	err  error
}

// Main runs the package's tests with one origin for them all, which each NewOrigin copies.
// A package whose tests call NewOrigin or NewHarness uses it as its TestMain:
// func TestMain(m *testing.M) { os.Exit(mergewindowtest.Main(m)) }.
func Main(m *testing.M) int { return Run(func() int { return testwait.Run(m) }) }

// Run is Main for a package whose tests also need another harness's Main, which runs the tests
// itself, through testwait.Run: run runs the package's tests through that Main, which can make
// origins while Run runs, as Main does:
// func TestMain(m *testing.M) { os.Exit(mergewindowtest.Run(func() int { return testnats.Main(m) })) }.
// A package can as well give Main to the other harness's Run, as the merge window's own tests do:
// os.Exit(storetest.Run(func() int { return mergewindowtest.Main(m) })).
//
// The first test that makes an origin builds the binary's one (buildTemplate) in a directory of
// its own (os.MkdirTemp, under TMPDIR). Where that fails, every test that makes an origin fails
// with why, with the script's or git's output. A binary none of whose tests makes an origin builds
// none: a run of only other tests, -test.list, and a test binary a test starts again as a child of
// its own, whose TestMain runs this one too. Once run returns Run removes the directory; a removal
// that fails is printed and turns a 0 code into 1. Run sweeps nothing else: a binary that go
// test's alarm ends before run returns leaves its directory under TMPDIR, as storetest leaves a
// binary's own templates on its server.
func Run(run func() int) int {
	built := &originTemplate{}
	template = built
	code := run()
	template = nil
	if built.dir != "" && !removeTemplate(built.dir) && code == 0 {
		code = 1
	}
	return code
}

// buildTemplate runs testdata/origin.sh into dir, packs the origin's repository (server/o/r.git),
// and clones its o/r into dir/work, with the commands Clone runs, under dir/work-home as HOME, and
// answers the script's commits by name. The script leaves a file for each object and each ref it
// writes, which each NewOrigin would copy; the repository packed is a few files: one pack of every
// object, with no bitmap index, which a repack of a bare repository writes by default, and one
// file of packed refs. It serves the same commits under the same refs.
func buildTemplate(dir string) (map[string]string, error) {
	shas, err := buildOrigin(dir)
	if err != nil {
		return nil, err
	}
	home := filepath.Join(dir, "work-home")
	if err := os.Mkdir(home, 0o700); err != nil {
		return nil, fmt.Errorf("make the HOME of the template clone: %w", err)
	}
	o := &Origin{root: dir, home: home, shas: shas}
	for _, args := range [][]string{{"repack", "-a", "-d", "-n", "-q", "--no-write-bitmap-index"}, {"pack-refs", "--all"}} {
		if _, err := o.run(context.Background(), o.Repository(), nil, args...); err != nil {
			return nil, fmt.Errorf("pack the template origin's repository: %w", err)
		}
	}
	if err := o.clone(context.Background(), filepath.Join(dir, "work")); err != nil {
		return nil, fmt.Errorf("clone the template origin: %w", err)
	}
	return shas, nil
}

// removeTemplate removes dir, the template's directory, and answers whether it could, printing
// why where it could not.
func removeTemplate(dir string) bool {
	if err := os.RemoveAll(dir); err != nil {
		fmt.Fprintf(os.Stderr, "mergewindowtest: remove the template origin: %v\n", err)
		return false
	}
	return true
}
