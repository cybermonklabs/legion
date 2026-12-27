package textcheck

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestEnvironmentReadsSupportPolicy(t *testing.T) {
	t.Parallel()
	const storeImport = `package probe
import _ "github.com/sjawhar/envoy/internal/dispatch/store/storetest"
`
	const rawRead = `package probe
import "os"
func probe() { _ = os.Getenv("DISPATCH_TEST") }
`
	for _, row := range []struct {
		name         string
		file         string
		source       string
		reads        []string
		wantImporter bool
	}{
		{
			name:   "benchtime may import storetest",
			file:   "packages/envoy/internal/dispatch/benchtime/probe.go",
			source: storeImport,
		},
		{
			name:   "processestest may import storetest",
			file:   "packages/envoy/internal/dispatch/processes/processestest/probe.go",
			source: storeImport,
		},
		{
			name:   "nested testlimits may import storetest",
			file:   "packages/envoy/internal/dispatch/testlimits/nested/probe.go",
			source: storeImport,
		},
		{
			name:   "tests3 may import storetest",
			file:   "packages/envoy/internal/tests3/probe.go",
			source: storeImport,
		},
		{
			name:         "production may not import storetest",
			file:         "packages/envoy/internal/dispatch/processes/probe.go",
			source:       storeImport,
			wantImporter: true,
		},
		{
			name: "production may not import telemetrytest",
			file: "packages/envoy/internal/dispatch/processes/probe.go",
			source: `package probe
import _ "github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
`,
			wantImporter: true,
		},
		{
			name: "production may not import xidwindowtest",
			file: "packages/envoy/internal/dispatch/processes/probe.go",
			source: `package probe
import _ "github.com/sjawhar/envoy/internal/dispatch/xidwindowtest"
`,
			wantImporter: true,
		},
		{
			name:         "benchtimeclient is production",
			file:         "packages/envoy/internal/dispatch/benchtimeclient/probe.go",
			source:       storeImport,
			wantImporter: true,
		},
		{
			name:         "processestests is production",
			file:         "packages/envoy/internal/dispatch/processes/processestests/probe.go",
			source:       storeImport,
			wantImporter: true,
		},
		{
			name: "benchtime os reads remain forbidden",
			file: "packages/envoy/internal/dispatch/benchtime/probe.go",
			source: `package probe
import env "os"
import _ "github.com/sjawhar/envoy/internal/dispatch/store/storetest"
func probe() {
	_ = env.Getenv("DISPATCH_TEST")
	_, _ = env.LookupEnv("DISPATCH_TEST")
	_ = env.Environ()
	_ = env.ExpandEnv("$DISPATCH_TEST")
}
`,
			reads: []string{"os.Getenv", "os.LookupEnv", "os.Environ", "os.ExpandEnv"},
		},
		{
			name: "processestest syscall reads remain forbidden",
			file: "packages/envoy/internal/dispatch/processes/processestest/probe.go",
			source: `package probe
import system "syscall"
func probe() {
	_, _ = system.Getenv("DISPATCH_TEST")
	_ = system.Environ()
}
`,
			reads: []string{"syscall.Getenv", "syscall.Environ"},
		},
		{
			name: "support dot imports remain forbidden",
			file: "packages/envoy/internal/dispatch/benchtime/probe.go",
			source: `package probe
import . "os"
func probe() { _ = Getenv("DISPATCH_TEST") }
`,
			reads: []string{"import . os"},
		},
		{
			name:   "similarly named reader is not exempt",
			file:   "packages/envoy/internal/dispatch/store/storetests/probe.go",
			source: rawRead,
			reads:  []string{"os.Getenv"},
		},
		{
			name:   "storetest keeps its reader exemption",
			file:   "packages/envoy/internal/dispatch/store/storetest/probe.go",
			source: rawRead,
		},
		{
			name:   "telemetrytest keeps its reader exemption",
			file:   "packages/envoy/internal/dispatch/telemetry/telemetrytest/probe.go",
			source: rawRead,
		},
		{
			name:   "xidwindowtest keeps its reader exemption",
			file:   "packages/envoy/internal/dispatch/xidwindowtest/probe.go",
			source: rawRead,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			repo := filepath.Join(t.TempDir(), "sandbox-test", "repo")
			checker := filepath.Join(repo, "packages/envoy/internal/textcheck")
			file := filepath.Join(repo, filepath.FromSlash(row.file))
			for _, dir := range []string{checker, filepath.Dir(file)} {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(file, []byte(row.source), 0o600); err != nil {
				t.Fatal(err)
			}
			cwd, err := os.Getwd()
			if err != nil {
				t.Fatal(err)
			}
			relative, err := filepath.Rel(cwd, repo)
			if err != nil {
				t.Fatal(err)
			}
			for _, walk := range []struct {
				name string
				root string
			}{
				{"relative walk", relative},
				{"absolute walk below test ancestor", repo},
			} {
				t.Run(walk.name, func(t *testing.T) {
					reads, importers, err := environmentReadsFrom(checker, walk.root)
					if err != nil {
						t.Fatal(err)
					}
					at := filepath.ToSlash(filepath.Join(walk.root, filepath.FromSlash(row.file)))
					var wantReads, wantImporters []string
					for _, read := range row.reads {
						wantReads = append(wantReads, at+" "+read)
					}
					if row.wantImporter {
						wantImporters = []string{at}
					}
					if !slices.Equal(reads, wantReads) {
						t.Errorf("environment reads = %q, want %q", reads, wantReads)
					}
					if !slices.Equal(importers, wantImporters) {
						t.Errorf("production support importers = %q, want %q", importers, wantImporters)
					}
				})
			}
		})
	}
}
