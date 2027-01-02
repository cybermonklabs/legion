package testcheckout

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type stop struct{ kind, reason string }

type stopRecorder struct{ testing.TB }

func (stopRecorder) Helper() {}

func (stopRecorder) Skipf(format string, args ...any) {
	panic(stop{"skip", fmt.Sprintf(format, args...)})
}

func (stopRecorder) Fatalf(format string, args ...any) {
	panic(stop{"fatal", fmt.Sprintf(format, args...)})
}

func bazelBuiltStop(name, rel string) (path string, stopped stop) {
	defer func() {
		if r := recover(); r != nil {
			s, ok := r.(stop)
			if !ok {
				panic(r)
			}
			stopped = s
		}
	}()
	return BazelBuilt(stopRecorder{}, name, rel), stop{}
}

func TestBazelBuiltSkipsOutsideBazelAndFailsAtOnceUnderBazelWithoutAUsableValue(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv).
	const variable = "TESTCHECKOUT_BUILT_BUNDLE"
	runfiles := t.TempDir()
	entry := filepath.Join(runfiles, "_main", "pkg", "bundle")
	if err := os.MkdirAll(entry, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(entry, "cli.js"), []byte("built\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sibling := filepath.Join(filepath.Dir(entry), "sibling.js")
	if err := os.WriteFile(sibling, []byte("outside the bundle\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	artifact := filepath.Join(t.TempDir(), "artifact.js")
	if err := os.WriteFile(artifact, []byte("built\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(entry, "linked.js")
	if err := os.Symlink(artifact, link); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, srcdir, value, rel string
		kind, path               string
		reason                   []string
	}{
		{name: "outside Bazel", value: "_main/pkg/bundle", rel: "cli.js", kind: "skip", reason: []string{variable, "TEST_SRCDIR is unset", "--bazel"}},
		{name: "outside Bazel with the variable unset", rel: "cli.js", kind: "skip", reason: []string{variable, "--bazel"}},
		{name: "under Bazel with the variable unset", srcdir: runfiles, rel: "cli.js", kind: "fatal", reason: []string{variable + " is unset under Bazel"}},
		{name: "under Bazel with a path that leaves the runfiles", srcdir: runfiles, value: "../outside", rel: "cli.js", kind: "fatal", reason: []string{variable, "names no path inside TEST_SRCDIR"}},
		{name: "under Bazel with an absolute path", srcdir: runfiles, value: entry, rel: "cli.js", kind: "fatal", reason: []string{variable, "names no path inside TEST_SRCDIR"}},
		{name: "under Bazel with an entry at the runfiles root", srcdir: runfiles, value: ".", rel: "_main/pkg/bundle/cli.js", kind: "fatal", reason: []string{variable, "names no path inside TEST_SRCDIR"}},
		{name: "under Bazel with an absolute child path", srcdir: runfiles, value: "_main/pkg/bundle", rel: "/cli.js", kind: "fatal", reason: []string{variable, "relative to the runfiles entry"}},
		{name: "under Bazel with a child path outside its entry", srcdir: runfiles, value: "_main/pkg/bundle", rel: "../sibling.js", kind: "fatal", reason: []string{variable, "relative to the runfiles entry"}},
		{name: "under Bazel with an entry the runfiles lack", srcdir: runfiles, value: "_main/pkg/missing", rel: "cli.js", kind: "fatal", reason: []string{variable, "no such file or directory"}},
		{name: "under Bazel with an entry that lacks the file", srcdir: runfiles, value: "_main/pkg/bundle", rel: "other.js", kind: "fatal", reason: []string{variable, "other.js", "no such file or directory"}},
		{name: "under Bazel with the file in the entry", srcdir: runfiles, value: "_main/pkg/bundle", rel: "cli.js", path: filepath.Join(entry, "cli.js")},
		{name: "under Bazel with the entry itself a file", srcdir: runfiles, value: "_main/pkg/bundle/cli.js", path: filepath.Join(entry, "cli.js")},
		{name: "under Bazel with a runfiles symlink to a file", srcdir: runfiles, value: "_main/pkg/bundle", rel: "linked.js", path: link},
		{name: "under Bazel with the entry itself a directory", srcdir: runfiles, value: "_main/pkg/bundle", kind: "fatal", reason: []string{variable, "is not a regular file"}},
		{name: "under Bazel with the child a directory", srcdir: runfiles, value: "_main/pkg", rel: "bundle", kind: "fatal", reason: []string{variable, "is not a regular file"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Setenv("TEST_SRCDIR", row.srcdir)
			t.Setenv(variable, row.value)
			path, stopped := bazelBuiltStop(variable, row.rel)
			t.Logf("BazelBuilt(%s=%q, %q) with TEST_SRCDIR=%q: path %q, %s %q", variable, row.value, row.rel, row.srcdir, path, stopped.kind, stopped.reason)
			if stopped.kind != row.kind || path != row.path {
				t.Fatalf("BazelBuilt gave path %q and %q, want path %q and %q", path, stopped.kind, row.path, row.kind)
			}
			for _, part := range row.reason {
				if !strings.Contains(stopped.reason, part) {
					t.Errorf("the %s reason %q does not name %q", stopped.kind, stopped.reason, part)
				}
			}
		})
	}
}
