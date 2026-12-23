package pmdoc

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/genbytealg"
)

// The counted build counts the standard library's searches in two stages of their own, apart from
// the statements of pmdoc and its modules, so no leaf's recorded ceiling moves with them:
//   - Std, the bytes internal/bytealg's searches read. internal/bytealg writes them in assembly,
//     which no coverage counter sees, so the build compiles it from genbytealg's overlay: the Go
//     form of each search, which adds the bytes it read to one count.
//   - The statements of countedStdPackages, whose searches are Go loops, which coverage counts.
//
// The runtime's copies and comparisons (memmove, memequal) and the loops of the standard library's
// other packages stay uncounted.

// countedStdPackages are the standard-library packages whose statements the counted build counts:
// those pmdoc searches a text with. pmdoc_counted_binary's std_coverpkg names them again for
// Bazel's build, and countedStdLive refuses a binary whose coverage holds a different list.
var countedStdPackages = []string{"bytes", "strings", "unicode/utf8"}

// countedStdSearched reads the bytes the standard library's searches have read in this process.
// genbytealg.Reader sets it in the counted build; in any other build it reads none.
var countedStdSearched = func() uint64 { return 0 }

// countedToolchain is the go command that builds the counted binary, and the overlay it builds
// with.
type countedToolchain struct {
	binary, overlay string
	env             []string
}

// countedStdToolchain writes, into dir, genbytealg's overlay of the internal/bytealg of the GOROOT
// that go reads in this package's directory, and returns that GOROOT's go command. go refuses an
// overlay of a file beneath GOMODCACHE, where GOTOOLCHAIN=auto installs a toolchain it downloads,
// so the build then names that GOROOT by a link in dir.
func countedStdToolchain(t *testing.T, dir string) (countedToolchain, error) {
	t.Helper()
	env, err := countedCommand(t, "read the go command's GOROOT", nil, "go", "env", "GOROOT", "GOVERSION", "GOMODCACHE")
	if err != nil {
		return countedToolchain{}, err
	}
	lines := strings.Split(strings.TrimSuffix(string(env), "\n"), "\n")
	if len(lines) != 3 {
		return countedToolchain{}, fmt.Errorf("go env GOROOT GOVERSION GOMODCACHE printed %q, want three lines", env)
	}
	goroot, version, modcache := lines[0], lines[1], lines[2]
	root := goroot
	if within, err := filepath.Rel(modcache, goroot); err == nil && filepath.IsLocal(within) {
		root = filepath.Join(dir, "goroot")
		if err := os.Symlink(goroot, root); err != nil {
			return countedToolchain{}, err
		}
	}
	pmdoc, err := os.Getwd()
	if err != nil {
		return countedToolchain{}, err
	}
	generated := filepath.Join(dir, "bytealg")
	if err := os.Mkdir(generated, 0o755); err != nil {
		return countedToolchain{}, err
	}
	overlay := filepath.Join(generated, "overlay.json")
	if err := genbytealg.Write(goroot, root, pmdoc, overlay); err != nil {
		return countedToolchain{}, fmt.Errorf("generate the counted build's internal/bytealg from %s's: %w", version, err)
	}
	return countedToolchain{binary: filepath.Join(root, "bin", "go"), overlay: overlay, env: []string{"GOROOT=" + root, "GOTOOLCHAIN=local"}}, nil
}

// stdCheckMode is the counted child that runs a strings.IndexByte and a strings.LastIndexAny over
// stdCheckBytes bytes, and reports the bytes the first read.
const (
	stdCheckMode  = "std-check"
	stdCheckBytes = 1001
)

// countedStdLive refuses a counted build whose standard-library counts are dead: checkGrowth takes
// two zero readings for no work, so every counted leaf would then pass a search the standard
// library repeats. In binary, a strings.IndexByte that reaches its match at the last of
// stdCheckBytes bytes adds them to Std, and a strings.LastIndexAny that finds nothing in them runs a
// statement of strings for each, beside the statements of countedStdPackages the rest of the child
// runs. A profile names every block of each package the build counts, run or not, so it also
// refuses a binary that leaves out a package of countedStdPackages, as parseCountedProfile refuses
// one that counts a standard-library package beyond them.
func countedStdLive(t *testing.T, binary string) error {
	t.Helper()
	what := "the counted build's standard-library check"
	profile := filepath.Join(t.TempDir(), "profile.txt")
	measured, err := runCountedChild(t, binary, what, profile, countedModeEnv+"="+stdCheckMode)
	if err != nil {
		return err
	}
	counted, err := readCountedProfile(profile, what)
	if err != nil {
		return err
	}
	if measured.Stages.Std < stdCheckBytes {
		return fmt.Errorf("the counted build counted %d bytes for a strings.IndexByte that read %d: its internal/bytealg is not genbytealg's overlay",
			measured.Stages.Std, stdCheckBytes)
	}
	if counted.std < stdCheckBytes {
		return fmt.Errorf("the counted build counted %d statements of %s in a child whose strings.LastIndexAny read %d bytes: coverage does not count them",
			counted.std, strings.Join(countedStdPackages, ", "), stdCheckBytes)
	}
	held := make(map[string]bool)
	for _, block := range counted.blocks {
		if block.std {
			file, _, _ := strings.Cut(block.position, ":")
			held[path.Dir(file)] = true
		}
	}
	for _, pkg := range countedStdPackages {
		if !held[pkg] {
			return fmt.Errorf("the counted build's coverage holds no block of %s: its -coverpkg leaves it out", pkg)
		}
	}
	return nil
}

// stdCheck is the counted child of stdCheckMode.
func stdCheck(t *testing.T) countedMeasurement {
	t.Helper()
	text := strings.Repeat("a", stdCheckBytes-1) + ";"
	start := readCountedStages()
	found := strings.IndexByte(text, ';')
	end := readCountedStages()
	if found != stdCheckBytes-1 {
		t.Fatalf("strings.IndexByte found ';' at %d of %d bytes, want the last", found, len(text))
	}
	if found := strings.LastIndexAny(text, "#"); found >= 0 {
		t.Fatalf("strings.LastIndexAny found '#' at %d of %d bytes that hold none", found, len(text))
	}
	return countedMeasurement{Stages: countedStages{Std: end.Std - start.Std}}
}
