package modelreplay

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCacheKeysExecutableContents(t *testing.T) {
	// Not parallel: these probes replace PATH, QUINT_HOME and the run's cache setting (t.Setenv below).
	// A replaced Quint fails as the process the test ran, and a replaced evaluator fails as
	// Quint reports its child, so each row holds the one failure the replacement may give.
	for _, tool := range []struct{ name, failure string }{
		{"Quint executable", "exit status 29"},
		{"Rust evaluator", "exited with code 29"},
	} {
		t.Run(tool.name, func(t *testing.T) {
			installed := Quint(t)
			var replaced string
			if tool.name == "Quint executable" {
				bin := t.TempDir()
				replaced = filepath.Join(bin, "quint")
				write(t, replaced, fmt.Sprintf("#!/bin/sh\nexec %q \"$@\"\n", installed.binary))
				if err := os.Chmod(replaced, 0o755); err != nil {
					t.Fatal(err)
				}
				t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			} else {
				home := t.TempDir()
				rel := filepath.Join("rust-evaluator-v"+installed.evaluator, "quint_evaluator")
				replaced = filepath.Join(home, rel)
				copyExecutable(t, filepath.Join(installed.home, rel), replaced)
				t.Setenv("QUINT_HOME", home)
			}
			opts := RunOptions{Main: "packages/envoy/modelreplay/testdata/counter.qnt", Seed: "0x1234", Traces: 1, Samples: 1, Steps: 4}
			t.Setenv(TraceCacheEnv, t.TempDir())
			first := Quint(t).Run(t, opts)
			if len(first) != 1 {
				t.Fatalf("initial tool produced %d traces, want one", len(first))
			}
			if tool.name == "Quint executable" {
				write(t, replaced, fmt.Sprintf("#!/bin/sh\n[ \"$1\" = run ] && exit 29\nexec %q \"$@\"\n", installed.binary))
			} else {
				write(t, replaced, "#!/bin/sh\nexit 29\n")
			}
			// Construct another runner: each runner snapshots tool identities once.
			changed := Quint(t)
			cachedFailure := runFailure(t, changed, opts)
			t.Setenv(TraceCacheEnv, "")
			freshFailure := runFailure(t, changed, opts)
			t.Logf("replacement %s: cached=%q fresh=%q", tool.name, cachedFailure, freshFailure)
			if !strings.Contains(cachedFailure, tool.failure) || !strings.Contains(freshFailure, tool.failure) {
				t.Fatalf("replacement %s was hidden by the cache: cached=%q fresh=%q, want each to report %q",
					tool.name, cachedFailure, freshFailure, tool.failure)
			}
		})
	}
}

func copyExecutable(t *testing.T, from, to string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		t.Fatal(err)
	}
	src, err := os.Open(from)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	dst, err := os.OpenFile(to, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		t.Fatal(err)
	}
	_, copied := io.Copy(dst, src)
	closed := dst.Close()
	if copied != nil || closed != nil {
		t.Fatalf("copy executable: %v; close: %v", copied, closed)
	}
}

// Quint(t) hashes 135 MB of Quint and 2.2 MB of its evaluator, and the consumer makes a runner
// at five places in every tree. A test binary reads an executable it has already read again
// only once the file has changed, which it is by the size or the moment of its last write.
func TestEachExecutableIsHashedOncePerProcess(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "tool")
	write(t, path, "#!/bin/sh\nexit 0\n")
	taken, err := executableDigest(path)
	if err != nil {
		t.Fatal(err)
	}
	written, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	// The same file, of the same size, last written at the same moment: the digest comes back
	// without a read, which these other contents would otherwise change.
	write(t, path, "#!/bin/sh\nexit 1\n")
	if err := os.Chtimes(path, written.ModTime(), written.ModTime()); err != nil {
		t.Fatal(err)
	}
	again, err := executableDigest(path)
	if err != nil || again != taken {
		t.Fatalf("a file of the same identity was hashed again: %s, want the remembered %s (%v)", again, taken, err)
	}
	// A file of another size is another file, and is read.
	write(t, path, "#!/bin/sh\nexit 11\n")
	changed, err := executableDigest(path)
	if err != nil || changed == taken {
		t.Fatalf("a replaced tool kept the digest %s (%v)", changed, err)
	}
}
