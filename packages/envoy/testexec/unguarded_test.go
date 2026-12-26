package testexec

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestUnguardedWriterOwnershipAcrossLayouts(t *testing.T) {
	t.Parallel()
	for _, layout := range []string{"workspace", "root module"} {
		t.Run(layout, func(t *testing.T) {
			root, envoy := unguardedLayout(t, layout)
			writeUnguardedFixture(t, envoy, "programfile/write.go", `package programfile

import "os"

func Write(path string, body []byte) error {
	return os.WriteFile(path, body, 0o755)
}

func Unlocked(path string, body []byte) error {
	return os.WriteFile(path, body, 0o755)
}
`)
			writeUnguardedFixture(t, envoy, "programfile/write_test.go", unguardedParallelTest)
			writeUnguardedFixture(t, envoy, "copy/programfile/write.go", `package programfile

import "os"

func Write(path string, body []byte) error {
	return os.WriteFile(path, body, 0o755)
}
`)
			module := "github.com/sjawhar/envoy"
			if layout == "root module" {
				module = "github.com/cybermonklabs/legion/packages/envoy"
			}
			writeUnguardedFixture(t, envoy, "guarded/guarded_test.go", `package guarded

import (
	"testing"
	"`+module+`/programfile"
)

func TestGuarded(t *testing.T) {
	t.Parallel()
	_ = programfile.Write("program", nil)
}
`)

			scans := []struct {
				name string
				root string
				want []string
			}{
				{
					name: "envoy source root",
					root: envoy,
					want: []string{"copy/programfile/write.go:6", "programfile/write.go:10", "programfile/write_test.go:10"},
				},
				{
					name: "writer package subtree",
					root: filepath.Join(envoy, "programfile"),
					want: []string{"write.go:10", "write_test.go:10"},
				},
			}
			if layout == "root module" {
				scans = append(scans, struct {
					name string
					root string
					want []string
				}{
					name: "repository module root",
					root: root,
					want: []string{
						"packages/envoy/copy/programfile/write.go:6",
						"packages/envoy/programfile/write.go:10",
						"packages/envoy/programfile/write_test.go:10",
					},
				})
			}
			for _, scan := range scans {
				t.Run(scan.name, func(t *testing.T) {
					got, err := Unguarded(scan.root)
					if err != nil {
						t.Fatal(err)
					}
					if !slices.Equal(got, scan.want) {
						t.Errorf("unguarded writes = %v, want %v", got, scan.want)
					}
				})
			}
		})
	}
}

func TestUnguardedKeepsRequestedScanBoundaries(t *testing.T) {
	t.Parallel()
	for _, layout := range []string{"workspace", "root module"} {
		t.Run(layout, func(t *testing.T) {
			root, envoy := unguardedLayout(t, layout)
			writeUnguardedFixture(t, envoy, "checked/write_test.go", unguardedParallelTest)
			for _, excluded := range []string{"node_modules", "vendor", "testdata", ".hidden", "infra"} {
				writeUnguardedFixture(t, envoy, excluded+"/broken_test.go", "this is not Go source\n")
			}
			writeUnguardedFixture(t, envoy, "infra/go.mod", "module example.com/separate\n\ngo 1.27.3\n")
			writeUnguardedFixture(t, root, "packages/outside/broken_test.go", "this is not Go source\n")

			got, err := Unguarded(envoy)
			if err != nil {
				t.Fatal(err)
			}
			if want := []string{"checked/write_test.go:10"}; !slices.Equal(got, want) {
				t.Errorf("unguarded writes = %v, want %v", got, want)
			}
		})
	}
}

func TestUnguardedRejectsAnEmptyScan(t *testing.T) {
	t.Parallel()
	for _, layout := range []string{"workspace", "root module"} {
		t.Run(layout, func(t *testing.T) {
			root, envoy := unguardedLayout(t, layout)
			writeUnguardedFixture(t, envoy, "source.go", "package example\n")
			writeUnguardedFixture(t, envoy, "testdata/ignored_test.go", unguardedParallelTest)
			writeUnguardedFixture(t, envoy, "infra/go.mod", "module example.com/separate\n\ngo 1.27.3\n")
			writeUnguardedFixture(t, envoy, "infra/ignored_test.go", unguardedParallelTest)
			writeUnguardedFixture(t, root, "packages/outside/outside_test.go", unguardedParallelTest)

			if got, err := Unguarded(envoy); err == nil {
				t.Fatalf("scan with no in-scope test files returned %v without an error", got)
			}
		})
	}
}

func TestUnguardedRejectsMissingOrInvalidModule(t *testing.T) {
	t.Parallel()
	for _, metadata := range []struct {
		name string
		body string
	}{
		{name: "missing"},
		{name: "invalid nearest module", body: "go 1.27.3\n"},
	} {
		t.Run(metadata.name, func(t *testing.T) {
			root := t.TempDir()
			scan := root
			if metadata.body != "" {
				writeUnguardedFixture(t, root, "go.mod", "module github.com/cybermonklabs/legion\n\ngo 1.27.3\n")
				scan = filepath.Join(root, "nested")
				writeUnguardedFixture(t, scan, "go.mod", metadata.body)
			}
			writeUnguardedFixture(t, scan, "write_test.go", unguardedParallelTest)

			if got, err := Unguarded(scan); err == nil {
				t.Fatalf("scan without valid owning metadata returned %v without an error", got)
			}
		})
	}
}

func TestUnguardedDoesNotExemptAnUnrelatedProgramfilePackage(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeUnguardedFixture(t, root, "go.mod", "module example.com/unrelated\n\ngo 1.27.3\n")
	writeUnguardedFixture(t, root, "scan_test.go", "package scan\n\nimport \"testing\"\n\nfunc TestScan(t *testing.T) {}\n")
	for _, directory := range []string{"programfile", "packages/envoy/programfile"} {
		writeUnguardedFixture(t, root, directory+"/write.go", `package programfile

import "os"

func Write(path string, body []byte) error {
	return os.WriteFile(path, body, 0o755)
}
`)
	}

	got, err := Unguarded(root)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"packages/envoy/programfile/write.go:6", "programfile/write.go:6"}
	if !slices.Equal(got, want) {
		t.Errorf("unguarded writes = %v, want %v", got, want)
	}
}

const unguardedParallelTest = `package programfile_test

import (
	"os"
	"testing"
)

func TestUnlocked(t *testing.T) {
	t.Parallel()
	_ = os.WriteFile("program", nil, 0o755)
}
`

func unguardedLayout(t *testing.T, layout string) (string, string) {
	t.Helper()
	root := t.TempDir()
	envoy := filepath.Join(root, "packages", "envoy")
	if layout == "workspace" {
		writeUnguardedFixture(t, root, "go.work", "go 1.27.3\n\nuse ./packages/envoy\n")
		writeUnguardedFixture(t, envoy, "go.mod", "module github.com/sjawhar/envoy\n\ngo 1.27.3\n")
	} else {
		writeUnguardedFixture(t, root, "go.mod", "module github.com/cybermonklabs/legion\n\ngo 1.27.3\n")
	}
	return root, envoy
}

func writeUnguardedFixture(t *testing.T, root, relative, body string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(relative))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}
