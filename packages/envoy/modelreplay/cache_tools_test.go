package modelreplay

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// Not parallel: these probes replace PATH/QUINT_HOME and the run's cache setting.
func TestCacheKeysExecutableContents(t *testing.T) {
	for _, tool := range []string{"Quint executable", "Rust evaluator"} {
		t.Run(tool, func(t *testing.T) {
			installed := Quint(t)
			var replaced string
			if tool == "Quint executable" {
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
			if tool == "Quint executable" {
				write(t, replaced, fmt.Sprintf("#!/bin/sh\n[ \"$1\" = run ] && exit 29\nexec %q \"$@\"\n", installed.binary))
			} else {
				write(t, replaced, "#!/bin/sh\nexit 29\n")
			}
			// Construct another runner: each runner snapshots tool identities once.
			changed := Quint(t)
			cachedFailure := runFailure(t, changed, opts)
			t.Setenv(TraceCacheEnv, "")
			freshFailure := runFailure(t, changed, opts)
			t.Logf("replacement %s: cached=%q fresh=%q", tool, cachedFailure, freshFailure)
			if !strings.Contains(cachedFailure, "29") || !strings.Contains(freshFailure, "29") {
				t.Fatalf("replacement %s was hidden by the cache: cached=%q fresh=%q", tool, cachedFailure, freshFailure)
			}
		})
	}
}

func runFailure(t *testing.T, q QuintRunner, opts RunOptions) string {
	t.Helper()
	tb := &failingTB{t: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		q.Run(tb, opts)
	}()
	testwait.Receive(t, "model replay result", done)
	return tb.failed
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
