package modelreplay

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Not parallel: the cache location is a process-wide test input.
func TestCacheValidatesEveryTraceBeforePublishing(t *testing.T) {
	quint := fakeQuint(t)
	pinned, err := exec.LookPath("quint")
	if err != nil {
		t.Fatal(err)
	}
	itf, err := filepath.Abs("testdata/trace.itf.json")
	if err != nil {
		t.Fatal(err)
	}
	write(t, quint.binary, fmt.Sprintf(`#!/bin/sh
if [ "$1" = parse ]; then exec %q "$@"; fi
for a in "$@"; do case "$a" in --out-itf=*) out="${a#--out-itf=}";; esac; done
echo run >> %q
cp %q "$(printf '%%s' "$out" | sed 's/{seq}/0/')"
if [ -e %q ]; then printf '{' > "$(printf '%%s' "$out" | sed 's/{seq}/1/')"; fi
`, pinned, quint.count, itf, quint.fail))
	q := QuintRunner{root: cacheRoot(t), binary: quint.binary, home: t.TempDir()}
	cache := t.TempDir()
	t.Setenv(TraceCacheEnv, cache)
	write(t, quint.fail, "")
	failure := runFailure(t, q, cacheOpts)
	if !strings.Contains(failure, "trace_1.itf.json") || !strings.Contains(failure, "unexpected EOF") {
		t.Fatalf("expected the second trace's malformed JSON, got %q", failure)
	}
	entries, err := os.ReadDir(cache)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".lock") {
			t.Errorf("a malformed successful command published or left staging: %s", entry.Name())
		}
	}
	if err := os.Remove(quint.fail); err != nil {
		t.Fatal(err)
	}
	retry := runFailure(t, q, cacheOpts)
	t.Logf("malformed output: first=%q retry=%q; successful replacement runs=%d", failure, retry, runs(t, quint.count)-1)
	if retry != "" || runs(t, quint.count) != 2 {
		t.Fatalf("valid replacement did not run: failure=%q total runs=%d", retry, runs(t, quint.count))
	}
}
