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

type originTemplates struct {
	sha1, sha256 originTemplate
}

var templates *originTemplates

func (all *originTemplates) of(format string) *originTemplate {
	switch format {
	case "sha1":
		return &all.sha1
	case "sha256":
		return &all.sha256
	}
	return nil
}

func requireTemplate(t testing.TB, format string) *originTemplate {
	t.Helper()
	if templates == nil {
		t.Fatal("mergewindowtest: this test binary can build no origin: its TestMain runs the tests through neither mergewindowtest.Main nor mergewindowtest.Run")
	}
	built := templates.of(format)
	if built == nil {
		t.Fatalf("mergewindowtest: unsupported origin format %q", format)
	}
	built.build(format)
	if built.err != nil {
		t.Fatalf("mergewindowtest: %v", built.err)
	}
	return built
}

type originTemplate struct {
	once sync.Once
	dir  string
	shas map[string]string
	err  error
}

func (built *originTemplate) build(format string) {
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
}

// Main runs the package's tests with a shared origin per object format.
// A package whose tests call NewOrigin or NewHarness uses it as its TestMain:
// func TestMain(m *testing.M) { os.Exit(mergewindowtest.Main(m)) }.
func Main(m *testing.M) int { return Run(func() int { return testwait.Run(m) }) }

// Run owns origin templates for tests that also need another harness's lifecycle.
// Optional prepare formats ("sha1" or "sha256") overlap origin preparation with that
// harness's setup, so the first consumer does not pay for both fixture builds serially.
func Run(run func() int, prepare ...string) int {
	built := &originTemplates{}
	templates = built
	var building sync.WaitGroup
	for _, format := range prepare {
		origin := built.of(format)
		if origin == nil {
			panic(fmt.Sprintf("mergewindowtest: Run cannot build an origin of format %q", format))
		}
		building.Go(func() { origin.build(format) })
	}
	code := run()
	building.Wait()
	templates = nil
	for _, origin := range []*originTemplate{&built.sha1, &built.sha256} {
		if origin.dir != "" && !removeTemplate(origin.dir) && code == 0 {
			code = 1
		}
	}
	return code
}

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

func removeTemplate(dir string) bool {
	if err := os.RemoveAll(dir); err != nil {
		fmt.Fprintf(os.Stderr, "mergewindowtest: remove the template origin: %v\n", err)
		return false
	}
	return true
}
