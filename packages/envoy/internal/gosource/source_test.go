package gosource

import (
	"go/ast"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func writeSources(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for path, source := range files {
		path = filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(source), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestDirectoryModesPreserveCommentsAndBuildSelection(t *testing.T) {
	t.Parallel()
	root := writeSources(t, map[string]string{
		"main.go":      "package sample\n//go:embed words.txt\nvar words string\n",
		"other.go":     "//go:build ignore\n\npackage sample\nconst Other = true\n",
		"main_test.go": "package sample\nconst TestOnly = true\n",
	})
	for _, tc := range []struct {
		mode Mode
		want int
	}{{BuildSelected, 1}, {AllNonTest, 2}} {
		files, err := ParseDir(token.NewFileSet(), root, tc.mode)
		if err != nil {
			t.Fatal(err)
		}
		if len(files) != tc.want {
			t.Errorf("mode %d read %d files, want %d", tc.mode, len(files), tc.want)
		}
		if len(files[0].Comments) != 1 || files[0].Comments[0].List[0].Text != "//go:embed words.txt" {
			t.Errorf("mode %d lost the embed directive", tc.mode)
		}
	}
}

func TestSourceErrorsNameTheUnreadFile(t *testing.T) {
	t.Parallel()
	root := writeSources(t, map[string]string{"broken.go": "package sample\nfunc ("})
	if _, err := ParseDir(token.NewFileSet(), root, AllNonTest); err == nil || !strings.Contains(err.Error(), "broken.go") {
		t.Errorf("invalid source returned %v", err)
	}
	if _, err := ParseDir(token.NewFileSet(), filepath.Join(root, "absent"), AllNonTest); err == nil {
		t.Error("missing directory was accepted")
	}
	root = writeSources(t, map[string]string{"broken.go": "//go:build (\n\npackage sample\n"})
	if _, err := ParseDir(token.NewFileSet(), root, BuildSelected); err == nil || !strings.Contains(err.Error(), "broken.go") {
		t.Errorf("invalid build constraint returned %v", err)
	}
}

func TestStartClassesRemainSeparateAndFindNamedGoArguments(t *testing.T) {
	t.Parallel()
	root := writeSources(t, map[string]string{"main.go": `package main
func main() {
	// Boot fill.
	go fill()
	// Woken loop.
	start()
	wg.Go(pump)
	wg.Go(func() { defer cleanup(); drain() })
	go callbacks[name]()
}
`})
	for _, tc := range []struct {
		options StartOptions
		want    []string
	}{
		{StartOptions{Classes: []string{"Boot fill", "Boot pass"}}, []string{"main: fill"}},
		{StartOptions{Classes: []string{"Woken loop"}, Goroutines: true}, []string{"main: callbacks[name]", "main: drain", "main: fill", "main: pump", "main: start"}},
	} {
		fset := token.NewFileSet()
		files, err := ParseDir(fset, root, BuildSelected)
		if err != nil {
			t.Fatal(err)
		}
		starts, err := Starts(fset, files, tc.options)
		if err != nil {
			t.Fatal(err)
		}
		var keys []string
		for _, start := range starts {
			keys = append(keys, start.Key)
		}
		slices.Sort(keys)
		if !slices.Equal(keys, tc.want) {
			t.Errorf("starts = %q, want %q", keys, tc.want)
		}
	}
}

func TestUnresolvedStartsAreErrors(t *testing.T) {
	t.Parallel()
	for _, body := range []string{
		"// Boot fill.\nvar unused int",
		"wg.Go(func() {})",
		"wg.Go()",
	} {
		fset := token.NewFileSet()
		file, err := ParseFile(fset, "main.go", "package main\nfunc main() {\n"+body+"\n}\n")
		if err != nil {
			t.Fatal(err)
		}
		if starts, err := Starts(fset, []*ast.File{file}, StartOptions{Classes: []string{"Boot fill"}, Goroutines: true}); err == nil {
			t.Errorf("unresolved start %q returned %v without an error", body, starts)
		}
	}
}

func TestBackgroundStartsFollowModuleCallsAndDropOnlyProvenJoins(t *testing.T) {
	t.Parallel()
	root := writeSources(t, map[string]string{
		"cmd/server/main.go": `package main
import "example.test/app/internal/starter"
func main() {
	starter.Start(); starter.Indirect(); starter.Unrelated(); starter.Selected()
	starter.GroupJoined(); starter.DoneJoined(); starter.ChannelJoined()
}
`,
		"internal/starter/starter.go": `package starter
func Start() { wg.Go(pump) }
func Indirect() { Start() }
func Unrelated() { go pump(); <-ready }
func Selected() {
	done := make(chan struct{})
	go func() { close(done) }()
	select { case <-done: case <-stop: }
}
func GroupJoined() { wg.Go(pump); wg.Wait() }
func DoneJoined() { go func() { defer wg.Done(); pump() }(); wg.Wait() }
func ChannelJoined() { done := make(chan struct{}); go func() { close(done) }(); <-done }
func pump() {}
`,
	})
	starts, err := BackgroundStarts(root, "example.test/app", filepath.Join(root, "cmd/server"), nil)
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, start := range starts {
		keys = append(keys, start.Key)
		if start.Via == "" {
			t.Errorf("%s has no source of its background work", start.Key)
		}
	}
	slices.Sort(keys)
	if want := []string{"main: starter.Indirect", "main: starter.Selected", "main: starter.Start", "main: starter.Unrelated"}; !slices.Equal(keys, want) {
		t.Errorf("starts = %q, want %q", keys, want)
	}
}
