//go:build linux

package tsbridge_test

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"syscall"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/testrepo"
	. "github.com/sjawhar/legion/tools/moves/internal/tsbridge"
)

type listings struct {
	t  *testing.T
	fd int
}

func watchListings(t *testing.T, dir string) *listings {
	t.Helper()
	fd, err := syscall.InotifyInit1(syscall.IN_NONBLOCK | syscall.IN_CLOEXEC)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Close(fd) })
	if _, err := syscall.InotifyAddWatch(fd, dir, syscall.IN_ACCESS); err != nil {
		t.Fatal(err)
	}
	return &listings{t: t, fd: fd}
}

func (l *listings) listed() bool {
	l.t.Helper()
	seen := false
	buf := make([]byte, 64<<10)
	for {
		n, err := syscall.Read(l.fd, buf)
		if errors.Is(err, syscall.EAGAIN) {
			return seen
		}
		if err != nil {
			l.t.Fatal(err)
		}
		for i := 0; i+syscall.SizeofInotifyEvent <= n; {
			mask := binary.NativeEndian.Uint32(buf[i+4:])
			name := int(binary.NativeEndian.Uint32(buf[i+12:]))
			if mask&syscall.IN_Q_OVERFLOW != 0 {
				l.t.Fatal("the inotify queue overflowed, so a listing can be lost")
			}
			if mask&syscall.IN_ACCESS != 0 && name == 0 {
				seen = true
			}
			i += syscall.SizeofInotifyEvent + name
		}
	}
}

func TestTheBridgeDoesNotListTheTemporaryDirectory(t *testing.T) {
	testrepo.RequireBun(t)
	bun, err := exec.LookPath("bun")
	if err != nil {
		t.Fatal(err)
	}
	parseOne(t, acquire(t, context.Background()), "a.ts", "export {};\n")
	tmp := t.TempDir()
	watch := watchListings(t, tmp)

	script := filepath.Join(tmp, "control", "control.ts")
	if err := os.MkdirAll(filepath.Dir(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(script, []byte("export {};\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	control := exec.Command(bun, "--no-install", script)
	control.Dir = "/"
	if out, err := control.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v\n%s", control, err, out)
	}
	if !watch.listed() {
		t.Fatalf("UNKNOWN: Bun ran %s and inotify saw no listing of %s, so this test cannot see one", script, tmp)
	}
	if err := os.RemoveAll(filepath.Dir(script)); err != nil {
		t.Fatal(err)
	}
	watch.listed()

	t.Setenv("TMPDIR", tmp)
	b, release, err := Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := release(); err != nil {
			t.Error(err)
		}
	})
	tree := writeTree(t, b, files("a.ts", "b.ts"))
	own := watchListings(t, b.Dir())
	got := resolveOne(t, b, tree, "a.ts", "./b", FormImport)
	if !slices.ContainsFunc(got.Targets, func(target Target) bool { return filepath.Base(target.Path) == "b.ts" }) {
		t.Fatalf("the bridge resolved ./b of a.ts to %+v, want b.ts", got.Targets)
	}
	if !own.listed() {
		t.Fatalf("UNKNOWN: the resolve listed no directory above its tree, not even the bridge's own %s, so this test cannot see a listing of TMPDIR", b.Dir())
	}
	if watch.listed() {
		t.Errorf("the bridge listed TMPDIR %s, whose list every program changes", tmp)
	}
}
