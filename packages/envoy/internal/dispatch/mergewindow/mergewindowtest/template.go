package mergewindowtest

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// originTemplates holds one lazy origin per Git object format.
type originTemplates struct {
	sha1, sha256 originTemplate
}

var templates *originTemplates

// requireTemplate builds the first origin of this format. Concurrent tests wait
// for that build and copy its result.
func requireTemplate(t testing.TB, format string) *originTemplate {
	t.Helper()
	if templates == nil {
		t.Fatal("mergewindowtest: this test binary can build no origin: its TestMain runs the tests through neither mergewindowtest.Main nor mergewindowtest.Run")
	}
	var built *originTemplate
	switch format {
	case "sha1":
		built = &templates.sha1
	case "sha256":
		built = &templates.sha256
	default:
		t.Fatalf("mergewindowtest: unsupported origin format %q", format)
	}
	built.once.Do(func() {
		dir, err := os.MkdirTemp("", "mergewindowtest-origin-")
		if err != nil {
			built.err = fmt.Errorf("make the directory of the template origin: %w", err)
			return
		}
		built.dir = dir
		if built.shas, err = buildTemplate(dir, format); err != nil {
			built.err = fmt.Errorf("build the %s template origin in %s: %w", format, dir, err)
		}
	})
	if built.err != nil {
		t.Fatalf("mergewindowtest: %v", built.err)
	}
	return built
}

// originTemplate is the binary's origin for one object format. In dir is the tree
// testdata/origin.sh writes (server/ is the origin server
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

// Main runs the package's tests with a shared origin per object format.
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
// The first test that needs a given format builds it in a directory of its own
// under TMPDIR. Tests that need no origins build none. Once run returns, Run
// removes every template it made; a removal error changes a zero exit code to 1.
func Run(run func() int) int {
	built := &originTemplates{}
	templates = built
	code := run()
	templates = nil
	for _, origin := range []*originTemplate{&built.sha1, &built.sha256} {
		if origin.dir != "" && !removeTemplate(origin.dir) && code == 0 {
			code = 1
		}
	}
	return code
}

// buildTemplate runs testdata/origin.sh into dir, packs the origin's repository (server/o/r.git),
// and clones its o/r into dir/work, with the commands Clone runs, under dir/work-home as HOME, and
// answers the script's commits by name. The script leaves a file for each object and each ref it
// writes, which each NewOrigin would copy; the repository packed is a few files: one pack of every
// object, with no bitmap index, which a repack of a bare repository writes by default, and one
// file of packed refs. It serves the same commits under the same refs.
func buildTemplate(dir, format string) (map[string]string, error) {
	shas, err := buildOriginFormat(dir, format)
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
