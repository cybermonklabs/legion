package textcheck

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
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
// directory, as the go command reads the file: a reader of its own would disagree with go's
// grammar somewhere and leave a module out of every check in silence. A go.work that uses no
// module fails the test, since a check over no module reads nothing.
func useDirectories(t testing.TB, work string) []string {
	t.Helper()
	cmd := exec.Command("go", "work", "edit", "-json", work)
	cmd.Env = append(os.Environ(), "GOTOOLCHAIN=local", "GOFLAGS=")
	out, err := cmd.Output()
	if err != nil {
		var stderr []byte
		if exit, ok := err.(*exec.ExitError); ok {
			stderr = exit.Stderr
		}
		t.Fatalf("go work edit -json %s, which names the modules this check walks: %v: %s", work, err, strings.TrimSpace(string(stderr)))
	}
	var parsed struct{ Use []struct{ DiskPath string } }
	if err := json.Unmarshal(out, &parsed); err != nil {
		t.Fatalf("read go work edit -json's answer for %s: %v", work, err)
	}
	var directories []string
	for _, use := range parsed.Use {
		directories = append(directories, filepath.Join(filepath.Dir(work), filepath.FromSlash(use.DiskPath)))
	}
	if len(directories) == 0 {
		t.Fatalf("%s uses no module, so this check would read nothing", work)
	}
	return directories
}

// The directories are the go.work's own, each joined to its directory: a module named in a block,
// on a line of its own, quoted with a blank in its path, or with a comment after it.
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
		"\t\"./packages/a module\" // a comment after the path",
		")",
		"",
		"use ./tools",
	}, "\n")
	if err := os.WriteFile(work, []byte(text+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	want := []string{filepath.Join(dir, "packages/a"), filepath.Join(dir, "packages/a module"), filepath.Join(dir, "tools")}
	if got := useDirectories(t, work); !slices.Equal(got, want) {
		t.Errorf("useDirectories read %q, want %q", got, want)
	}
}

// A go.work that uses no module fails the check that reads it, which would otherwise pass having
// walked nothing.
func TestTheWorkspaceReaderRefusesAWorkspaceOfNoModule(t *testing.T) {
	t.Parallel()
	work := filepath.Join(t.TempDir(), "go.work")
	if err := os.WriteFile(work, []byte("go 1.27\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	recorder := &fatalRecorder{TB: t}
	var done sync.WaitGroup
	done.Go(func() { useDirectories(recorder, work) })
	done.Wait()
	if !strings.Contains(recorder.message, "uses no module") {
		t.Errorf("a go.work of no module read as %q, want the refusal of a workspace of no module", recorder.message)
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
