package pmdoc

import (
	"encoding/json"
	"fmt"
	"os"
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
// those pmdoc searches a text with.
var countedStdPackages = []string{"bytes", "strings", "unicode/utf8"}

// countedStdReader is the file the counted build adds to pmdoc's tests to read the overlay's count.
// It is testdata, so no other build compiles it: no other has the function it links to.
const countedStdReader = "testdata/bytealgcount/counted_std_search_test.go"

// countedStdSearched reads the bytes the standard library's searches have read in this process.
// countedStdReader sets it in the counted build; in any other build it reads none.
var countedStdSearched = func() uint64 { return 0 }

// countedToolchain is the go command that builds the counted binary, and the overlay it builds
// with.
type countedToolchain struct {
	binary, overlay string
	env             []string
}

// countedStdToolchain generates, into dir, genbytealg's overlay of the internal/bytealg of the
// GOROOT that go reads in checkout, and returns that GOROOT's go command. go refuses an overlay of a
// file beneath GOMODCACHE, where GOTOOLCHAIN=auto installs a toolchain it downloads, so the build
// then names that GOROOT by a link in dir.
func countedStdToolchain(t *testing.T, checkout, dir string) (countedToolchain, error) {
	t.Helper()
	env, err := countedCommand(t, "read the go command's GOROOT", nil, checkout, "go", "env", "GOROOT", "GOVERSION", "GOMODCACHE")
	if err != nil {
		return countedToolchain{}, err
	}
	lines := strings.Split(strings.TrimSuffix(string(env), "\n"), "\n")
	if len(lines) != 3 {
		return countedToolchain{}, fmt.Errorf("go env GOROOT GOVERSION GOMODCACHE printed %q, want three lines", env)
	}
	goroot, version, modcache := lines[0], lines[1], lines[2]
	overlay, err := genbytealg.Generate(filepath.Join(goroot, "src", "internal", "bytealg"))
	if err != nil {
		return countedToolchain{}, fmt.Errorf("generate the counted build's internal/bytealg from %s's: %w", version, err)
	}
	root := goroot
	if within, err := filepath.Rel(modcache, goroot); err == nil && filepath.IsLocal(within) {
		root = filepath.Join(dir, "goroot")
		if err := os.Symlink(goroot, root); err != nil {
			return countedToolchain{}, err
		}
	}
	generated := filepath.Join(dir, "bytealg")
	if err := os.Mkdir(generated, 0o755); err != nil {
		return countedToolchain{}, err
	}
	bytealg := filepath.Join(root, "src", "internal", "bytealg")
	replace := map[string]string{filepath.Join(checkout, filepath.Base(countedStdReader)): filepath.Join(checkout, countedStdReader)}
	for name, content := range overlay.Files {
		path := filepath.Join(generated, name)
		if err := os.WriteFile(path, content, 0o644); err != nil {
			return countedToolchain{}, err
		}
		replace[filepath.Join(bytealg, name)] = path
	}
	for _, name := range overlay.Removed {
		replace[filepath.Join(bytealg, name)] = ""
	}
	encoded, err := json.Marshal(map[string]any{"Replace": replace})
	if err != nil {
		return countedToolchain{}, err
	}
	path := filepath.Join(dir, "overlay.json")
	if err := os.WriteFile(path, encoded, 0o644); err != nil {
		return countedToolchain{}, err
	}
	return countedToolchain{binary: filepath.Join(root, "bin", "go"), overlay: path, env: []string{"GOROOT=" + root, "GOTOOLCHAIN=local"}}, nil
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
// runs.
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
