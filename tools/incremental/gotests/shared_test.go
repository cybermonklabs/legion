package main

import (
	"fmt"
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
// it finds that name. Its result says nothing of a run in which nobody is beside it. So it is kept only as go test keeps it, while the program is the
// same file, and where nobody changed since the end of the run what it looked at.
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
		"else_test.go": elseSays("one"),
	}, "-p=2")
	if ran := h.run(); !slices.Contains(ran, "m TestMeets") {
		t.Fatalf("the two did not meet, so this says nothing: %q", ran)
	}
	h.expect("no edit")
	if want := "kept as go test does, with something that nobody knows, 1: what it looked at outside of the project changed while the run went on: " + dir + "/one-*"; !strings.Contains(h.said, want) {
		t.Errorf("the run does not say %q", want)
	}
	h.write("else_test.go", elseSays("two"))
	if ran := h.run(); !runs(ran, "TestElse") || !runs(ran, "TestMeets") {
		t.Errorf("after an edit of another test these ran: %q", ran)
	}
	put(t, dir, "one-by-somebody")
	h.expect("somebody made a name that fits", "m TestMeets")
}

// elseSays is a file with a test that has nothing to do with the others, so that an edit in it makes only the program another file.
func elseSays(word string) string {
	return fmt.Sprintf("package m\n\nimport \"testing\"\n\nfunc TestElse(t *testing.T) { t.Log(%q) }\n", word)
}

// runs says whether a test is among what ran, whether it passed or not.
func runs(ran []string, test string) bool {
	return slices.Contains(ran, "m "+test) || slices.Contains(ran, "failed m "+test)
}

// TestAProcessThatFoundWhatDidNotStayRunsAgain has a test that makes two files beside the others and takes them away when they have found them. One
// looks until it finds the first, and one looks only once, when it is there. The third makes the second file itself and takes it away before the
// other one makes it. Of each of them nothing is left to see after the run. The fourth reads back what it made itself, by all the ways to make it, so
// it is kept for all edits but one of itself. The fifth cleans what somebody left. The others are kept only as go test keeps them.
func TestAProcessThatFoundWhatDidNotStayRunsAgain(t *testing.T) {
	dir := sharedDir(t)
	h := newHost(t, map[string]string{
		"go.mod": "module example.com/m\n\ngo 1.26\n",
		"m_test.go": strings.ReplaceAll(`package m

import (
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func put(t *testing.T, name string) {
	if err := os.WriteFile(name, []byte("one"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func there(name string) bool { _, err := os.Stat(name); return err == nil }

func waits(t *testing.T, name string) {
	for end := time.Now().Add(20 * time.Second); !there(name); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("nobody made " + name)
		}
	}
}

func TestMakes(t *testing.T) {
	put(t, "DIR/first")
	waits(t, "DIR/gone")
	put(t, "DIR/second")
	for _, name := range []string{"DIR/looked", "DIR/once", "DIR/again"} {
		waits(t, name)
		os.Remove(name)
	}
	os.Remove("DIR/gone")
	os.Remove("DIR/first")
	os.Remove("DIR/second")
}

func TestLooks(t *testing.T) { waits(t, "DIR/first"); put(t, "DIR/looked") }

func TestOnce(t *testing.T) {
	time.Sleep(2 * time.Second)
	if !there("DIR/first") {
		t.Fatal("nobody is here")
	}
	put(t, "DIR/once")
}

func TestAgain(t *testing.T) {
	put(t, "DIR/second")
	os.Remove("DIR/second")
	put(t, "DIR/gone")
	waits(t, "DIR/second")
	put(t, "DIR/again")
}

func TestOwn(t *testing.T) {
	here, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	put(t, "own.txt")
	os.Symlink("own.txt", "link.txt")
	os.Link("own.txt", here+"/hard.txt")
	l, err := net.Listen("unix", "DIR/own")
	if err != nil {
		t.Fatal(err)
	}
	put(t, "DIR/new")
	os.Rename("DIR/new", "DIR/renamed")
	for _, name := range []string{here + "/own.txt", "own.txt", "link.txt", "hard.txt", "DIR/own", "DIR/renamed"} {
		if !there(name) {
			t.Error("it is not there: " + name)
		}
	}
	time.Sleep(200 * time.Millisecond)
	l.Close()
	for _, name := range []string{"own.txt", filepath.Join(here, "link.txt"), "hard.txt", "DIR/renamed"} {
		if err := os.Remove(name); err != nil {
			t.Error(err)
		}
	}
}

func TestCleans(t *testing.T) {
	if there("DIR/stale") {
		os.Remove("DIR/stale")
	}
}
`, "DIR", dir),
		"else_test.go": elseSays("one"),
	}, "-p=6")
	put(t, dir, "stale")
	h.expect("nothing was there", "program m", "m TestMakes", "m TestLooks", "m TestOnce", "m TestAgain", "m TestOwn", "m TestCleans", "m TestElse")
	h.expect("no edit")
	h.write("else_test.go", elseSays("two"))
	h.expect("an edit of another test", "program m", "m TestMakes", "m TestLooks", "m TestOnce", "m TestAgain", "m TestCleans", "m TestElse")
	put(t, dir, "stale")
	h.expect("somebody left something again", "m TestCleans")
}
