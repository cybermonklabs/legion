package modelreplay

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/testexec"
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
			var replaced, replacement string
			if tool.name == "Quint executable" {
				bin := t.TempDir()
				replaced = filepath.Join(bin, "quint")
				writeProgram(t, replaced, fmt.Sprintf("#!/bin/sh\nexec %q \"$@\"\n", installed.binary))
				t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
				replacement = fmt.Sprintf("#!/bin/sh\n[ \"$1\" = run ] && exit 29\nexec %q \"$@\"\n", installed.binary)
			} else {
				home := t.TempDir()
				rel := filepath.Join("rust-evaluator-v"+installed.evaluator, "quint_evaluator")
				replaced = filepath.Join(home, rel)
				copyExecutable(t, filepath.Join(installed.home, rel), replaced)
				t.Setenv("QUINT_HOME", home)
				replacement = "#!/bin/sh\nexit 29\n"
			}
			opts := RunOptions{Main: "packages/envoy/modelreplay/testdata/counter.qnt", Seed: "0x1234", Traces: 1, Samples: 1, Steps: 4}
			t.Setenv(TraceCacheEnv, t.TempDir())
			first := Quint(t).Run(t, opts)
			if len(first) != 1 {
				t.Fatalf("initial tool produced %d traces, want one", len(first))
			}
			writeProgram(t, replaced, replacement)
			// A replaced file has a new identity, so the next cached call hashes it again.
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

// copyExecutable copies a tool the test then runs, under the fork lock as writeProgram writes one.
func copyExecutable(t *testing.T, from, to string) {
	t.Helper()
	content, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := testexec.WriteFile(to, content, 0o755); err != nil {
		t.Fatalf("copy executable: %v", err)
	}
}

func TestWriteProgramReplacesARunningProgram(t *testing.T) {
	t.Parallel()
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Fatal(err)
	}
	// The copy is named sleep: a multi-call sleep (uutils, BusyBox) runs the program its name
	// names, and under another name it exits at once, which the probe below would read as a kernel
	// that opens a running program for writing.
	path := filepath.Join(t.TempDir(), "sleep")
	copyExecutable(t, sleep, path)
	running := exec.Command(path, "60")
	if err := running.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = running.Process.Kill()
		_ = running.Wait()
	})
	// The replacement can meet ETXTBSY only where the kernel refuses to open a running program for
	// writing; gVisor, for one, lets it open. CI's runners run Linux, which refuses, so there the
	// test fails rather than skip, since go test without -v shows no skip.
	if file, err := os.OpenFile(path, os.O_WRONLY, 0); err == nil {
		_ = file.Close()
		const blind = "this kernel opens a running program for writing, so no replacement here can meet ETXTBSY"
		if os.Getenv("GITHUB_ACTIONS") == "true" {
			t.Fatal(blind + "; CI's runners run Linux, which refuses it, so this runner is broken")
		}
		t.Skip(blind)
	} else if !errors.Is(err, syscall.ETXTBSY) {
		t.Fatal(err)
	}
	writeProgram(t, path, "#!/bin/sh\nexit 29\n")
	var exit *exec.ExitError
	if err := exec.Command(path).Run(); !errors.As(err, &exit) || exit.ExitCode() != 29 {
		t.Fatalf("the replacement at %s ran with %v, want exit status 29", path, err)
	}
}

// Quint is 135 MB and its evaluator 2.2 MB, so a test binary reads an executable it has already
// read again only once the file has changed, which it is by the size or the moment of its last write.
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

// Making a runner reads neither executable; only a cached call's key needs their digests.
func TestQuintWithoutTheCacheReadsNeitherExecutable(t *testing.T) {
	// Not parallel: it replaces PATH, QUINT_HOME and the cache setting (t.Setenv below).
	root, err := repoRoot()
	if err != nil {
		t.Fatal(err)
	}
	pinned, evaluator, err := readQuintPins(filepath.Join(root, pinsPath))
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	binary := filepath.Join(bin, "quint")
	writeProgram(t, binary, "#!/bin/sh\nprintf '%s\\n' '"+pinned+"'\n")
	home := t.TempDir()
	evaluatorPath := filepath.Join(home, "rust-evaluator-v"+evaluator, "quint_evaluator")
	writeProgram(t, evaluatorPath, "#!/bin/sh\nexit 0\n")
	t.Setenv("PATH", bin)
	t.Setenv("QUINT_HOME", home)
	t.Setenv(TraceCacheEnv, "")
	q := Quint(t)
	for _, path := range []string{binary, evaluatorPath} {
		if digested(path) {
			t.Fatalf("making a runner hashed %s, which only the trace cache needs", path)
		}
	}
	// The control: a cached call's digests read both.
	if _, err := q.withToolDigests(); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{binary, evaluatorPath} {
		if !digested(path) {
			t.Fatalf("the cache key's digests did not read %s", path)
		}
	}
}

func digested(path string) bool {
	found := false
	executableDigests.Range(func(key, _ any) bool {
		found = key.(executableIdentity).path == path
		return !found
	})
	return found
}
