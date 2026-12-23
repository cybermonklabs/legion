package pmdoc

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The counted build compiles GOROOT's internal/bytealg from bytealgCountDir, which genbytealg
// writes: the Go form of each search the standard library writes in assembly, counting the bytes
// it reads. The coverage counters see the loops of pmdoc and its modules, not the bytes a search
// in the standard library reads, so this count is the one that sees such a search repeated over
// the rest of a text.
const (
	bytealgCountDir     = "testdata/bytealgcount"
	bytealgCountCommand = "go -C packages/envoy run ./internal/dispatch/pmdoc/genbytealg"
)

// countedStdSearched reads the bytes the standard library's searches have read in this process.
// The counted build's counted_std_search_test.go sets it; in any other build it reads none.
var countedStdSearched = func() uint64 { return 0 }

// bytealgCountManifest is genbytealg's manifest.json.
type bytealgCountManifest struct {
	Go      string            `json:"go"`
	Sources map[string]string `json:"sources"`
	Overlay map[string]string `json:"overlay"`
	Removed []string          `json:"removed"`
	Tests   map[string]string `json:"tests"`
}

// countedStdOverlay writes, into dir, the overlay that puts bytealgCountDir into the build go runs
// in checkout, and returns its path. It refuses a GOROOT whose internal/bytealg is not the one the
// directory was generated from, and a directory that does not hold what genbytealg wrote: the
// overlay replaces whole files of one Go release, so after an upgrade it would build an old search
// or none.
func countedStdOverlay(t *testing.T, checkout, dir string) (string, error) {
	t.Helper()
	env, err := countedCommand(t, "read the go command's GOROOT", nil, checkout, "go", "env", "GOROOT", "GOVERSION")
	if err != nil {
		return "", err
	}
	lines := strings.Split(strings.TrimSpace(string(env)), "\n")
	if len(lines) != 2 {
		return "", fmt.Errorf("go env GOROOT GOVERSION printed %q, want two lines", env)
	}
	bytealg, version := filepath.Join(lines[0], "src", "internal", "bytealg"), lines[1]
	generated := filepath.Join(checkout, bytealgCountDir)
	data, err := os.ReadFile(filepath.Join(generated, "manifest.json"))
	if err != nil {
		return "", err
	}
	var manifest bytealgCountManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return "", fmt.Errorf("%s/manifest.json: %w", bytealgCountDir, err)
	}
	sources, err := fileDigests(bytealg)
	if err != nil {
		return "", err
	}
	if differences := digestDifferences(manifest.Sources, sources); len(differences) != 0 {
		return "", fmt.Errorf("GOROOT's internal/bytealg (%s, %s) differs from the one %s was generated from (%s): %s. Generate it again from the repository's root: %s",
			version, bytealg, bytealgCountDir, manifest.Go, strings.Join(differences, "; "), bytealgCountCommand)
	}
	written, err := fileDigests(generated)
	if err != nil {
		return "", err
	}
	delete(written, "manifest.json")
	want := map[string]string{}
	maps.Copy(want, manifest.Overlay)
	maps.Copy(want, manifest.Tests)
	if differences := digestDifferences(want, written); len(differences) != 0 {
		return "", fmt.Errorf("%s does not hold what genbytealg wrote: %s. Generate it again from the repository's root: %s",
			bytealgCountDir, strings.Join(differences, "; "), bytealgCountCommand)
	}
	replace := map[string]string{}
	for name := range manifest.Overlay {
		replace[filepath.Join(bytealg, name)] = filepath.Join(generated, name)
	}
	for _, name := range manifest.Removed {
		replace[filepath.Join(bytealg, name)] = ""
	}
	for name := range manifest.Tests {
		replace[filepath.Join(checkout, name)] = filepath.Join(generated, name)
	}
	encoded, err := json.Marshal(map[string]any{"Replace": replace})
	if err != nil {
		return "", err
	}
	overlay := filepath.Join(dir, "overlay.json")
	return overlay, os.WriteFile(overlay, encoded, 0o644)
}

// fileDigests is the SHA-256 of each file in dir, by name.
func fileDigests(dir string) (map[string]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	digests := map[string]string{}
	for _, entry := range entries {
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(data)
		digests[entry.Name()] = hex.EncodeToString(sum[:])
	}
	return digests, nil
}

// digestDifferences names each file that was added, removed or changed from want to got.
func digestDifferences(want, got map[string]string) []string {
	var differences []string
	for _, name := range slices.Sorted(maps.Keys(want)) {
		switch digest, ok := got[name]; {
		case !ok:
			differences = append(differences, name+" is gone")
		case digest != want[name]:
			differences = append(differences, name+" changed")
		}
	}
	for _, name := range slices.Sorted(maps.Keys(got)) {
		if _, ok := want[name]; !ok {
			differences = append(differences, name+" was added")
		}
	}
	return differences
}

// stdCheckMode is the counted child that reports the bytes one strings.IndexByte of
// stdCheckBytes bytes reads.
const (
	stdCheckMode  = "std-check"
	stdCheckBytes = 1001
)

// TestTheCountedBuildCountsTheBytesStandardLibrarySearchesRead holds the count beside the
// counted build's statements: its GOROOT matches bytealgCountDir (countedStdOverlay, through
// countedBuildReady), and in the counted build a strings.IndexByte that reaches its match at the
// last of 1,001 bytes adds those bytes. A build the overlay did not reach would count none, and
// every counted leaf would then pass a search the standard library repeats.
func TestTheCountedBuildCountsTheBytesStandardLibrarySearchesRead(t *testing.T) {
	t.Parallel()
	if err := countedBuildReady(t); err != nil {
		t.Fatal(err)
	}
	measured, err := runCountedChild(t, countedBuild.binary, "the counted build's standard-library search", "", countedModeEnv+"="+stdCheckMode)
	if err != nil {
		t.Fatal(err)
	}
	if measured.Stages.Std < stdCheckBytes {
		t.Fatalf("the counted build counted %d bytes for a strings.IndexByte that read %d: its standard-library searches are not the ones %s holds", measured.Stages.Std, stdCheckBytes, bytealgCountDir)
	}
	t.Logf("the counted build counted %d bytes for a strings.IndexByte that read %d", measured.Stages.Std, stdCheckBytes)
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
	return countedMeasurement{Stages: countedStages{Std: end.Std - start.Std}}
}
