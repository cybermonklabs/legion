package textcheck

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// workspaceModules is the directory of each module the root go.work uses, from this directory: a
// check that holds every Go module of the repository walks these, so a module go.work gains is
// walked with no edit to the check.
func workspaceModules(t *testing.T) []string {
	t.Helper()
	return useDirectories(t, filepath.Join("..", "..", "..", "..", "go.work"))
}

// useDirectories is the directory of each module the go.work at work uses, joined to work's
// directory. A use directive names one path or opens a block of them, one to a line, each path
// quoted or not and a comment after it. A use line of any other shape fails the test rather than
// being passed over, and so does a go.work that uses no module, since a check over a module it
// did not read would pass having read nothing there.
func useDirectories(t testing.TB, work string) []string {
	t.Helper()
	text, err := os.ReadFile(work)
	if err != nil {
		t.Fatalf("read %s, which names the modules this check walks: %v", work, err)
	}
	var directories []string
	add := func(number int, line, rest string) {
		path, ok := usePath(rest)
		if !ok {
			t.Fatalf("%s:%d: %q is a use line of no shape this check reads", work, number, line)
		}
		directories = append(directories, filepath.Join(filepath.Dir(work), filepath.FromSlash(path)))
	}
	block := false
	for i, raw := range strings.Split(string(text), "\n") {
		number, line := i+1, strings.TrimSpace(raw)
		switch {
		case line == "" || strings.HasPrefix(line, "//"):
		case block && strings.HasPrefix(line, ")"):
			if !onlyComment(line[1:]) {
				t.Fatalf("%s:%d: %q is a use line of no shape this check reads", work, number, line)
			}
			block = false
		case block:
			add(number, line, line)
		case line == "use" || strings.HasPrefix(line, "use ") || strings.HasPrefix(line, "use\t") || strings.HasPrefix(line, "use("):
			rest := strings.TrimSpace(line[len("use"):])
			if strings.HasPrefix(rest, "(") {
				if !onlyComment(rest[1:]) {
					t.Fatalf("%s:%d: %q is a use line of no shape this check reads", work, number, line)
				}
				block = true
				continue
			}
			add(number, line, rest)
		}
	}
	if block {
		t.Fatalf("%s: a use block opens and never closes", work)
	}
	if len(directories) == 0 {
		t.Fatalf("%s uses no module, so this check would read nothing", work)
	}
	return directories
}

// usePath is the one path rest names, quoted with either quote or bare, and whether nothing but
// a comment follows it.
func usePath(rest string) (string, bool) {
	rest = strings.TrimSpace(rest)
	if rest == "" {
		return "", false
	}
	var path string
	if rest[0] == '"' || rest[0] == '`' {
		quoted, err := strconv.QuotedPrefix(rest)
		if err != nil {
			return "", false
		}
		if path, err = strconv.Unquote(quoted); err != nil {
			return "", false
		}
		rest = rest[len(quoted):]
	} else {
		end := strings.IndexAny(rest, " \t")
		if end < 0 {
			end = len(rest)
		}
		path, rest = rest[:end], rest[end:]
	}
	return path, path != "" && onlyComment(rest)
}

// onlyComment is whether s holds nothing but blanks and a // comment.
func onlyComment(s string) bool {
	s = strings.TrimSpace(s)
	return s == "" || strings.HasPrefix(s, "//")
}

// Each form of a use directive is read, a comment is not, and the directories are the go.work's
// own: a module named in a block, on a line of its own, quoted with either quote and with a blank
// in its path, or with a comment after it.
func TestTheWorkspaceReaderReadsEachUseDirective(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	work := filepath.Join(dir, "go.work")
	text := strings.Join([]string{
		"go 1.27",
		"",
		"// use ./commented",
		"use (",
		"\t./packages/a",
		"\t\"./packages/quoted\" // a comment after the path",
		"\t\"./packages/a module\"",
		")",
		"",
		"use ./tools",
		"use `./raw path`",
		"",
		"replace example.com/x => example.com/y v1.0.0",
	}, "\n")
	if err := os.WriteFile(work, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	want := []string{
		filepath.Join(dir, "packages/a"), filepath.Join(dir, "packages/quoted"), filepath.Join(dir, "packages/a module"),
		filepath.Join(dir, "tools"), filepath.Join(dir, "raw path"),
	}
	if got := useDirectories(t, work); !slices.Equal(got, want) {
		t.Errorf("useDirectories read %q, want %q", got, want)
	}
}

// A use line the reader cannot read fails the check, naming its line, rather than leaving a
// module out of every check that walks the workspace.
func TestTheWorkspaceReaderRefusesAUseLineItCannotRead(t *testing.T) {
	t.Parallel()
	for name, lines := range map[string][]string{
		"two paths on one line":   {"use ./a ./b"},
		"an unclosed quote":       {"use \"./a"},
		"a block left open":       {"use (", "\t./a"},
		"text after a block path": {"use (", "\t./a ./b", ")"},
		"no module at all":        {"go 1.27"},
	} {
		work := filepath.Join(t.TempDir(), "go.work")
		if err := os.WriteFile(work, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		recorder := &fatalRecorder{TB: t}
		var done sync.WaitGroup
		done.Go(func() { useDirectories(recorder, work) })
		done.Wait()
		if recorder.message == "" {
			t.Errorf("%s: the reader accepted %q", name, lines)
		}
	}
}

// fatalRecorder keeps a fatal message and ends the goroutine, as a test's Fatalf does, without
// failing the test it wraps.
type fatalRecorder struct {
	testing.TB
	message string
}

func (r *fatalRecorder) Helper() {}

func (r *fatalRecorder) Fatalf(format string, args ...any) {
	r.message = fmt.Sprintf(format, args...)
	runtime.Goexit()
}
