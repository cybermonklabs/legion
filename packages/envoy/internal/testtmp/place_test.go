package testtmp

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The tests of where Place and Dir put a directory. Each makes the bases it names under /tmp,
// where a base of its own is short whatever TMPDIR the run has, and removes them when it ends. A
// base that holds no directory is a regular file, never a base whose permissions a test changed.
// packages/envoy/internal/testtmp and packages/daemon/internal/testtmp keep this same file: change
// one and change the other.

// room is the caller's path these tests ask room for: 60 bytes, which a directory made under a
// shortBase leaves room for and one made under a longBase does not.
var room = strings.Repeat("s", 60)

func TestPlaceAnswersADirectoryDirectlyUnderAFirstBaseThatFits(t *testing.T) {
	first, fallback := shortBase(t), shortBase(t)
	placed, err := place(first, fallback, room)
	if err != nil {
		t.Fatalf("place: %v", err)
	}
	checkDir(t, placed.Dir, first)
	if placed.Fallback != "" {
		t.Errorf("Fallback = %q, want none from a first base that fits", placed.Fallback)
	}
	checkEmpty(t, fallback)
}

func TestPlaceFallsBackFromAFirstBaseTooLongAndRemovesTheDirectoryItMadeThere(t *testing.T) {
	first, fallback := longBase(t), shortBase(t)
	placed, err := place(first, fallback, room)
	if err != nil {
		t.Fatalf("place: %v", err)
	}
	checkDir(t, placed.Dir, fallback)
	size := matches(t, "Fallback", placed.Fallback, pastPattern(first, fallback))
	checkSize(t, first, size[0])
	checkEmpty(t, first)
}

func TestPlaceFallsBackFromAFirstBaseThatHoldsNoDirectory(t *testing.T) {
	first, fallback := fileBase(t), shortBase(t)
	placed, err := place(first, fallback, room)
	if err != nil {
		t.Fatalf("place: %v", err)
	}
	checkDir(t, placed.Dir, fallback)
	matches(t, "Fallback", placed.Fallback, noDirectoryPattern(first, fallback))
}

func TestPlaceFailsWhereBothBasesAreTooLongAndRemovesTheDirectoriesItMade(t *testing.T) {
	first, fallback := longBase(t), longBase(t)
	placed, err := place(first, fallback, room)
	if err == nil {
		t.Fatalf("place answered %s, want an error: neither base leaves room for %q", placed.Dir, room)
	}
	sizes := matches(t, "the error", err.Error(), failurePattern+
		regexp.QuoteMeta(first+" made one leaving a path of ")+`(\d+)`+
		regexp.QuoteMeta(" bytes; "+fallback+" made one leaving a path of ")+`(\d+)`+regexp.QuoteMeta(" bytes"))
	checkSize(t, first, sizes[0])
	checkSize(t, fallback, sizes[1])
	checkEmpty(t, first)
	checkEmpty(t, fallback)
	if placed.Dir != "" {
		t.Errorf("Dir = %q beside the error, want none", placed.Dir)
	}
	matches(t, "Fallback", placed.Fallback, pastPattern(first, fallback))
}

func TestPlaceFailsWhereTheFirstBaseHoldsNoDirectoryAndTheFallbackIsTooLong(t *testing.T) {
	first, fallback := fileBase(t), longBase(t)
	placed, err := place(first, fallback, room)
	if err == nil {
		t.Fatalf("place answered %s, want an error: neither base leaves room for %q", placed.Dir, room)
	}
	size := matches(t, "the error", err.Error(), failurePattern+
		regexp.QuoteMeta(first+" made no directory (")+mkdirRefusal(first)+
		regexp.QuoteMeta("); "+fallback+" made one leaving a path of ")+`(\d+)`+regexp.QuoteMeta(" bytes"))
	checkSize(t, fallback, size[0])
	checkEmpty(t, fallback)
	if placed.Dir != "" {
		t.Errorf("Dir = %q beside the error, want none", placed.Dir)
	}
	matches(t, "Fallback", placed.Fallback, noDirectoryPattern(first, fallback))
}

func TestPlaceMakesItsDirectoryUnderTMPDIR(t *testing.T) {
	base := shortBase(t)
	t.Setenv("TMPDIR", base)
	placed, err := Place(room)
	if err != nil {
		t.Fatalf("Place: %v", err)
	}
	checkDir(t, placed.Dir, base)
	if placed.Fallback != "" {
		t.Errorf("Fallback = %q, want none from a TMPDIR that fits", placed.Fallback)
	}
}

func TestDirRemovesItsDirectoryWhenItsTestEnds(t *testing.T) {
	base := shortBase(t)
	var dir string
	if !t.Run("Dir", func(t *testing.T) {
		t.Setenv("TMPDIR", base)
		dir = Dir(t, room)
		checkDir(t, dir, base)
	}) {
		return
	}
	checkGone(t, dir)
}

func TestDirFallsBackToTmpWhereTMPDIRHoldsNoDirectory(t *testing.T) {
	file := fileBase(t)
	var dir string
	if !t.Run("Dir", func(t *testing.T) {
		t.Setenv("TMPDIR", file)
		dir = Dir(t, room)
		checkDir(t, dir, "/tmp")
	}) {
		return
	}
	checkGone(t, dir)
}

// failurePattern is the start of place's error, up to the first base's outcome, as a pattern.
var failurePattern = regexp.QuoteMeta(fmt.Sprintf(
	"testtmp: no base leaves room for %q within the %d bytes a unix socket path holds: ", room, MaxSocketPath))

// pastPattern is the pattern of the Fallback line of a first base too long for room, whose one
// group is the byte count the line says.
func pastPattern(first, fallback string) string {
	return regexp.QuoteMeta(fmt.Sprintf("testtmp: %q under %s is ", room, first)) + `(\d+)` +
		regexp.QuoteMeta(fmt.Sprintf(" bytes, past the %d a unix socket path holds; falling back to %s", MaxSocketPath, fallback))
}

// noDirectoryPattern is the pattern of the Fallback line of a first base that is a regular file.
func noDirectoryPattern(file, fallback string) string {
	return regexp.QuoteMeta(fmt.Sprintf("testtmp: %s holds no directory of this test's own (", file)) + mkdirRefusal(file) +
		regexp.QuoteMeta("); falling back to "+fallback)
}

// mkdirRefusal is the pattern of the error os.MkdirTemp answers for a base that is a regular file:
// its mkdir of prefix and a random string under it, refused.
func mkdirRefusal(file string) string {
	return regexp.QuoteMeta("mkdir "+filepath.Join(file, prefix)) + `[^/:]*: not a directory`
}

// matches fails t unless line, which what names, is all of pattern, and answers its groups.
func matches(t *testing.T, what, line, pattern string) []string {
	t.Helper()
	found := regexp.MustCompile("^" + pattern + "$").FindStringSubmatch(line)
	if found == nil {
		t.Fatalf("%s is %q, want a match of %s", what, line, pattern)
	}
	return found[1:]
}

// checkSize fails t unless size, as a line spelled it, is past MaxSocketPath and at least room's
// path under base itself: the measure of a directory made under base that place had to reject.
func checkSize(t *testing.T, base, size string) {
	t.Helper()
	shortest := max(len(filepath.Join(base, room)), MaxSocketPath+1)
	if n, err := strconv.Atoi(size); err != nil || n < shortest {
		t.Errorf("the line says %s bytes under %s, want at least %d: room's path under a directory made there, past the %d a unix socket path holds",
			size, base, shortest, MaxSocketPath)
	}
}

// checkDir fails t unless dir is a directory directly under base with room under it for room.
func checkDir(t *testing.T, dir, base string) {
	t.Helper()
	if parent := filepath.Dir(dir); parent != base {
		t.Errorf("the directory is %q, under %s, want one directly under %s", dir, parent, base)
	}
	if info, err := os.Stat(dir); err != nil {
		t.Errorf("stat the directory: %v", err)
	} else if !info.IsDir() {
		t.Errorf("%s is a %v, want a directory", dir, info.Mode().Type())
	}
	if size := len(filepath.Join(dir, room)); size > MaxSocketPath {
		t.Errorf("%q under %s is %d bytes, past the %d a unix socket path holds", room, dir, size, MaxSocketPath)
	}
}

// checkEmpty fails t unless base holds no entry: place left no directory of its own there.
func checkEmpty(t *testing.T, base string) {
	t.Helper()
	entries, err := os.ReadDir(base)
	if err != nil {
		t.Fatalf("read %s: %v", base, err)
	}
	for _, entry := range entries {
		t.Errorf("%s holds %s, want no entry", base, entry.Name())
	}
}

// checkGone fails t unless dir no longer exists.
func checkGone(t *testing.T, dir string) {
	t.Helper()
	if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%s is still there after its test ended (stat: %v)", dir, err)
	}
}

// shortBase is a fresh directory under /tmp, removed when the test ends: at most 18 bytes, so that
// a directory made under it leaves room for room.
func shortBase(t *testing.T) string {
	t.Helper()
	base, err := os.MkdirTemp("/tmp", "lgt")
	if err != nil {
		t.Fatalf("make a base under /tmp: %v", err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(base); err != nil {
			t.Errorf("remove %s: %v", base, err)
		}
	})
	return base
}

// longBase is a directory nested under a fresh shortBase, long enough that room's path under any
// directory made in it is past MaxSocketPath.
func longBase(t *testing.T) string {
	t.Helper()
	base := filepath.Join(shortBase(t), strings.Repeat("d", 40))
	if err := os.Mkdir(base, 0o700); err != nil {
		t.Fatalf("make a long base: %v", err)
	}
	if size := len(filepath.Join(base, prefix+"0", room)); size <= MaxSocketPath {
		t.Fatalf("the long base %s leaves room's path %d bytes, within the %d it must pass", base, size, MaxSocketPath)
	}
	return base
}

// fileBase is a regular file in a fresh shortBase: a base that holds no directory.
func fileBase(t *testing.T) string {
	t.Helper()
	file := filepath.Join(shortBase(t), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatalf("make a regular file for a base: %v", err)
	}
	return file
}
