package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// sharedDir makes a directory that several tests share, in the memory that all processes of a machine share, as some tests keep their files there.
func sharedDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/dev/shm", "shared-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func put(t *testing.T, names ...string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(names...), nil, 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestAProcessRunsAgainForWhatItAskedOfADirectory has tests that each ask something else of one directory in which others make and remove names: all
// names, those that fit a pattern, one name, or nothing but to put something there. Each runs again for what it asked, and for nothing else.
func TestAProcessRunsAgainForWhatItAskedOfADirectory(t *testing.T) {
	dir := sharedDir(t)
	h := newHost(t, map[string]string{
		"go.mod": "module example.com/m\n\ngo 1.26\n",
		"m_test.go": strings.ReplaceAll(`package m

import (
	"net"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

const dir = "DIR"

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestLists(t *testing.T) { t.Log(os.ReadDir(dir)) }

// These two read the names by a call that nobody hears.
func read(t *testing.T, fd uintptr) {
	buf := make([]byte, 4096)
	n, _, _ := syscall.Syscall(syscall.SYS_GETDENTS64, fd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	t.Log(n)
}

func TestListsByNumber(t *testing.T) {
	f, err := os.Open(dir)
	must(t, err)
	defer f.Close()
	read(t, f.Fd())
}

func TestListsByItself(t *testing.T) {
	fd, err := syscall.Open(dir, syscall.O_RDONLY, 0)
	must(t, err)
	defer syscall.Close(fd)
	read(t, uintptr(fd))
}

func TestFits(t *testing.T) { t.Log(filepath.Glob(dir + "/one-*")) }

func TestLooks(t *testing.T) { _, err := os.Stat(dir + "/fixed"); t.Log(err) }

func TestOpens(t *testing.T) {
	f, err := os.Open(dir)
	must(t, err)
	must(t, f.Close())
	root, err := os.OpenRoot(dir)
	must(t, err)
	must(t, root.Close())
}

// This one makes a directory and gives it another name, puts a file there and below it, and removes all.
func TestMakes(t *testing.T) {
	from, err := os.MkdirTemp(dir, "new-")
	must(t, err)
	to := dir + "/old-" + filepath.Base(from)
	must(t, os.Rename(from, to))
	must(t, os.MkdirAll(to+"/a/b", 0o755))
	must(t, os.WriteFile(to+"/a/b/c", []byte("c"), 0o644))
	_, err = os.ReadDir(to + "/a")
	must(t, err)
	found, err := filepath.Glob(dir + "/old-" + filepath.Base(from) + "*")
	must(t, err)
	if len(found) != 1 {
		t.Fatal(found)
	}
	time.Sleep(200 * time.Millisecond)
	must(t, os.RemoveAll(to))
}

// And this one uses names that are always the same.
func TestPuts(t *testing.T) {
	must(t, os.WriteFile(dir+"/put", []byte("put"), 0o644))
	must(t, os.Symlink("put", dir+"/link"))
	must(t, os.Link(dir+"/put", dir+"/hard"))
	_ = os.Remove(dir + "/socket")
	l, err := net.Listen("unix", dir+"/socket")
	must(t, err)
	text, err := os.ReadFile(dir + "/hard")
	must(t, err)
	if string(text) != "put" {
		t.Fatal(string(text))
	}
	time.Sleep(200 * time.Millisecond)
	must(t, l.Close())
	for _, name := range []string{"put", "link", "hard"} {
		must(t, os.Remove(dir+"/"+name))
	}
}
`, "DIR", dir),
	})
	lists := []string{"m TestLists", "m TestListsByItself", "m TestListsByNumber"}
	and := func(more ...string) []string { return slices.Concat(lists, more) }
	h.expect("nothing was there", and("program m", "m TestFits", "m TestLooks", "m TestMakes", "m TestOpens", "m TestPuts")...)
	for _, one := range h.run() {
		if !slices.Contains(lists, one) {
			t.Errorf("without an edit %s ran, for which no name counts that another test made and removed", one)
		}
	}
	h.expect("no edit")
	put(t, dir, "other")
	h.expect("a name came that only a list shows", lists...)
	put(t, dir, "one-more")
	h.expect("a name came that fits the pattern", and("m TestFits")...)
	put(t, dir, "fixed")
	h.expect("the name came that one test looks for", and("m TestLooks")...)
	if err := os.Remove(filepath.Join(dir, "other")); err != nil {
		t.Fatal(err)
	}
	h.expect("a name went that only a list shows", lists...)
	put(t, dir, "hard")
	h.expect("a name came that one test makes itself", and("failed m TestPuts")...)
}

// TestAProcessThatMetWhatAnotherMadeRunsAgain has two tests that run side by side: one makes a name and removes it, and the other passes only where
// it finds that name. Its result says nothing of a run in which nobody is beside it.
func TestAProcessThatMetWhatAnotherMadeRunsAgain(t *testing.T) {
	dir := sharedDir(t)
	h := newHost(t, map[string]string{
		"go.mod": "module example.com/m\n\ngo 1.26\n",
		"m_test.go": strings.ReplaceAll(`package m

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestMakes(t *testing.T) {
	made, err := os.MkdirTemp("DIR", "one-")
	if err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat("DIR/met"); err == nil {
			break
		}
	}
	_ = os.Remove("DIR/met")
	if err := os.Remove(made); err != nil {
		t.Fatal(err)
	}
}

func TestMeets(t *testing.T) {
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if found, _ := filepath.Glob("DIR/one-*"); len(found) > 0 {
			if err := os.WriteFile("DIR/met", nil, 0o644); err != nil {
				t.Fatal(err)
			}
			return
		}
	}
	t.Fatal("nobody is here")
}
`, "DIR", dir),
	}, "-p=2")
	if ran := h.run(); !slices.Contains(ran, "m TestMeets") {
		t.Fatalf("the two did not meet, so this says nothing: %q", ran)
	}
	if ran := h.run(); !slices.Contains(ran, "failed m TestMeets") {
		t.Errorf("without the other test beside it these ran: %q", ran)
	}
}
