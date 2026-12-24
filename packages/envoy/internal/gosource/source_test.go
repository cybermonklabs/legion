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

func TestGoroutineStartsFindNamedGoArguments(t *testing.T) {
	t.Parallel()
	root := writeSources(t, map[string]string{"main.go": `package main
func main() {
	go fill()
	start()
	wg.Go(pump)
	wg.Go(func() { defer cleanup(); drain() })
	go callbacks[name]()
}
`})
	fset := token.NewFileSet()
	files, err := ParseDir(fset, root, BuildSelected)
	if err != nil {
		t.Fatal(err)
	}
	starts, err := Starts(fset, files, StartOptions{Goroutines: true})
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, start := range starts {
		keys = append(keys, start.Key)
	}
	slices.Sort(keys)
	if want := []string{"main: callbacks[name]", "main: drain", "main: fill", "main: pump"}; !slices.Equal(keys, want) {
		t.Errorf("starts = %q, want %q", keys, want)
	}
}

func TestUnresolvedStartsAreErrors(t *testing.T) {
	t.Parallel()
	for _, body := range []string{
		"wg.Go(func() {})",
		"wg.Go()",
	} {
		fset := token.NewFileSet()
		file, err := ParseFile(fset, "main.go", "package main\nfunc main() {\n"+body+"\n}\n")
		if err != nil {
			t.Fatal(err)
		}
		if starts, err := Starts(fset, []*ast.File{file}, StartOptions{Goroutines: true}); err == nil {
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
	starts, err := BackgroundStarts(root, "example.test/app", filepath.Join(root, "cmd/server"))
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

func TestReachingFindsEachCallThatReachesATargetThroughTheModule(t *testing.T) {
	t.Parallel()
	root := writeSources(t, map[string]string{
		"cmd/server/main.go": `package main
import (
	"example.test/app/internal/fills"
	"example.test/app/internal/other"
)
func main() {
	go fills.RunNamed()
	go func() {
		fills.RunDeep()
		other.Relay()
	}()
	wg.Go(fills.RunNamed)
	go fills.RunSweep()
	go fills.RunStarted()
	fills.Loop()
}
`,
		"internal/fills/fills.go": `package fills
func RunNamed() { Loop() }
func RunDeep() { deeper() }
func deeper() { if err := Loop(); err != nil { return } }
func RunSweep() { for { sweep() } }
func RunStarted() { go sweep() }
func sweep() {}
`,
		"internal/other/other.go": `package other
import "example.test/app/internal/fills"
func Relay() { fills.RunDeep() }
`,
	})
	starts, err := Reaching(root, "example.test/app", filepath.Join(root, "cmd/server"), []string{"example.test/app/internal/fills.Loop"})
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, start := range starts {
		found = append(found, start.Key+" reaching "+start.Via)
	}
	slices.Sort(found)
	want := []string{
		"main: fills.Loop reaching Loop",
		"main: fills.RunDeep reaching Loop via deeper via RunDeep",
		"main: fills.RunNamed reaching Loop via RunNamed",
		"main: fills.RunNamed reaching Loop via RunNamed",
		"main: other.Relay reaching Loop via deeper via RunDeep via Relay",
	}
	if !slices.Equal(found, want) {
		t.Errorf("Reaching found %q, want %q", found, want)
	}
	for _, target := range []string{"Loop", "example.test/elsewhere.Loop"} {
		if starts, err := Reaching(root, "example.test/app", filepath.Join(root, "cmd/server"), []string{target}); err == nil {
			t.Errorf("the target %q, which names no function of the module, returned %v without an error", target, starts)
		}
	}
}
