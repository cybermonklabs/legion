package mergewindowtest

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// template is the origin Run built for this test binary, nil outside Run. A run of
// testdata/origin.sh takes seconds, most of the time of a test that makes an origin, so NewOrigin
// and Clone copy the template's rather than build their own.
var template *originTemplate

// originTemplate is the origin Run built: in dir, the tree testdata/origin.sh writes (server/ is
// the origin server NewOrigin copies, its repository packed by buildTemplate) and work/, the clone
// of o/r Clone copies. shas is the script's commits by name, which every Origin made from the
// template shares: no method writes it, and origin.sh fixes every commit's author and committer
// date, so every build of the script names the same commits.
type originTemplate struct {
	dir  string
	shas map[string]string
}

// Main runs the package's tests with one origin built for them all, which each NewOrigin copies.
// A package whose tests call NewOrigin or NewHarness uses it as its TestMain:
// func TestMain(m *testing.M) { os.Exit(mergewindowtest.Main(m)) }.
func Main(m *testing.M) int { return Run(m.Run) }

// Run is Main for a package whose tests also need another harness's Main, which runs m.Run
// itself: run runs the package's tests through that Main, and Run builds the origin before it
// and removes it after, as Main does:
// func TestMain(m *testing.M) { os.Exit(mergewindowtest.Run(func() int { return testnats.Main(m) })) }.
// A package can as well give Main to the other harness's Run, as the merge window's own tests do:
// os.Exit(storetest.Run(func() int { return mergewindowtest.Main(m) })).
//
// Before run it makes a directory of its own (os.MkdirTemp, under TMPDIR), runs
// testdata/origin.sh into it as NewOrigin does where no Run built one, packs the origin's
// repository, so each NewOrigin copies a few files, and clones the origin there as Clone does,
// under a HOME inside the directory (buildTemplate). Where any of that fails it prints why, with
// the script's or git's output, on stderr and returns 1 without running the tests. Once run
// returns it removes the directory; a removal that fails is printed and turns a 0 code into 1.
// Run sweeps nothing else: a binary that go test's alarm ends before run returns leaves its
// directory under TMPDIR, as storetest leaves a binary's own templates on its server. Under
// -test.list, where m.Run lists the tests and runs none, it builds nothing (listOnly).
func Run(run func() int) int {
	if listOnly() {
		return run()
	}
	dir, err := os.MkdirTemp("", "mergewindowtest-origin-")
	if err != nil {
		fmt.Fprintf(os.Stderr, "mergewindowtest: make the directory of the template origin: %v\n", err)
		return 1
	}
	built, err := buildTemplate(dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "mergewindowtest: build the template origin in %s: %v\n", dir, err)
		removeTemplate(dir)
		return 1
	}
	template = built
	code := run()
	template = nil
	if !removeTemplate(dir) && code == 0 {
		code = 1
	}
	return code
}

// listOnly reports whether the command line names -test.list, under which m.Run lists the tests
// and runs none (go test -list runs TestMain and no test), so no test makes an origin. It parses
// the command line when nothing has yet, as m.Run would, and as storetest's Run does for the same
// flag.
func listOnly() bool {
	if !flag.Parsed() {
		flag.Parse()
	}
	list := flag.Lookup("test.list")
	return list != nil && list.Value.String() != ""
}

// buildTemplate runs testdata/origin.sh into dir, packs the origin's repository (server/o/r.git),
// and clones its o/r into dir/work, with the commands Clone runs, under dir/work-home as HOME. The
// script leaves a file for each object and each ref it writes, which each NewOrigin would copy;
// the repository packed is a few files: one pack of every object, with no bitmap index, which a
// repack of a bare repository writes by default, and one file of packed refs. It serves the same
// commits under the same refs.
func buildTemplate(dir string) (*originTemplate, error) {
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
		if _, err := o.run(context.Background(), o.repository(), nil, args...); err != nil {
			return nil, fmt.Errorf("pack the template origin's repository: %w", err)
		}
	}
	if err := o.clone(context.Background(), filepath.Join(dir, "work")); err != nil {
		return nil, fmt.Errorf("clone the template origin: %w", err)
	}
	return &originTemplate{dir: dir, shas: shas}, nil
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
