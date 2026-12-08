//go:build linux

package testnats

import (
	"os"
	"strings"
	"testing"
)

// The roots are real tmpfs and disk directories. Passing TEST_TMPDIR's value to the same start
// that the public helper calls keeps these rows from changing a parallel test's environment.
func TestTheMemoryStoreHonorsTheTestTmpdir(t *testing.T) {
	t.Parallel()
	tmpfsRoot, err := os.MkdirTemp(memoryRoot, "testnats-memory-")
	if err != nil {
		t.Fatalf("make the test's tmpfs root under %s: %v", memoryRoot, err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(tmpfsRoot); err != nil {
			t.Errorf("remove the test's tmpfs root %s: %v", tmpfsRoot, err)
		}
	})

	for _, row := range []struct {
		name        string
		root        string
		wantRoot    string
		wantFailure bool
	}{
		{
			name:     "TEST_TMPDIR on tmpfs",
			root:     tmpfsRoot,
			wantRoot: tmpfsRoot,
		},
		{
			name:        "TEST_TMPDIR on disk",
			root:        t.TempDir(),
			wantFailure: true,
		},
		{
			name:     "TEST_TMPDIR unset or empty",
			wantRoot: memoryRoot,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if row.wantFailure {
				recorder := &fatalRecorder{TB: t}
				returned := false
				done := make(chan struct{})
				go func() {
					defer close(done)
					startOnMemoryFilesystem(recorder, row.root)
					returned = true
				}()
				receive(t, boundOf(t), "the memory store's start on disk to fail", done)
				if returned || !strings.Contains(recorder.message, row.root) || !strings.Contains(recorder.message, "is on a filesystem of type") || !strings.Contains(recorder.message, "not tmpfs") {
					t.Fatalf("a start on disk returned (%t) and failed with %q, want no return and a failure naming root %s and its non-memory filesystem", returned, recorder.message, row.root)
				}
				entries, err := os.ReadDir(row.root)
				if err != nil {
					t.Fatalf("read the refused root %s: %v", row.root, err)
				}
				if len(entries) != 0 {
					t.Fatalf("the refused root %s contains %v, want no server directory", row.root, entries)
				}
				t.Logf("testnats: configured disk root refused before any server started: %s", recorder.message)
				return
			}

			server, _ := startOnMemoryFilesystem(t, row.root)
			if !under(server.StoreDir(), row.wantRoot) {
				t.Fatalf("the server's store is %s, want it under %s", server.StoreDir(), row.wantRoot)
			}
			info, err := os.Stat(server.StoreDir())
			if err != nil {
				t.Fatalf("read the running server's store %s: %v", server.StoreDir(), err)
			}
			if !info.IsDir() {
				t.Fatalf("the running server's store %s is not a directory", server.StoreDir())
			}
		})
	}
}
