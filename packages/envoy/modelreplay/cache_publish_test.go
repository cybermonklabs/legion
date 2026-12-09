package modelreplay

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCacheValidatesEveryTraceBeforePublishing(t *testing.T) {
	// Not parallel: the cache location is a process-wide test input (t.Setenv below).
	quint := fakeQuint(t)
	pinned, err := exec.LookPath("quint")
	if err != nil {
		t.Fatal(err)
	}
	itf, err := filepath.Abs("testdata/trace.itf.json")
	if err != nil {
		t.Fatal(err)
	}
	writeProgram(t, quint.binary, fmt.Sprintf(`#!/bin/sh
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
	for _, entry := range published(t, cache) {
		t.Errorf("a malformed successful command published or left staging: %s", entry)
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

// A Quint run that succeeds and writes no traces fails with Quint's own output, with or without
// the cache, since that output is where the reason no trace exists is.
//
//nolint:paralleltest // the cache location is a process-wide test input (t.Setenv below).
func TestASuccessfulRunWithNoTracesShowsQuintsOutput(t *testing.T) {
	quint := fakeQuint(t)
	pinned, err := exec.LookPath("quint")
	if err != nil {
		t.Fatal(err)
	}
	writeProgram(t, quint.binary, fmt.Sprintf("#!/bin/sh\nif [ \"$1\" = parse ]; then exec %q \"$@\"; fi\necho 'no trace reached the step bound'\n", pinned))
	q := QuintRunner{root: cacheRoot(t), binary: quint.binary, home: t.TempDir()}
	for _, cache := range []string{"", t.TempDir()} {
		t.Setenv(TraceCacheEnv, cache)
		failure := runFailure(t, q, cacheOpts)
		if !strings.Contains(failure, "wrote no ITF traces") || !strings.Contains(failure, "no trace reached the step bound") {
			t.Fatalf("cache %q: a successful run with no traces reported %q, want Quint's own output", cache, failure)
		}
	}
}
