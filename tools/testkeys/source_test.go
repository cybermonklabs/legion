package main

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/tools/testkeys/internal/golist"
)

// A compiled Go file that the test gets is in every key by its content too where the test's own package can
// read it as text: a declaration that no test uses can then change a result.
func TestAGoFileThatTheTestCanReadAsTextIsInEveryKey(t *testing.T) {
	const rooms, bus, other = "envoy/bus/rooms.go", "envoy/bus/bus.go", "envoy/other/other.go"
	every := []string{bus, rooms, other}
	for body, want := range map[string][]string{
		`import "go/parser"; var _ = parser.ParseFile`:                                     every,
		`import "go/build"; var _ = build.Default`:                                         every,
		`import p "golang.org/x/tools/go/packages"; var _ = p.Load`:                        every,
		`import "path/filepath"; var _, _ = filepath.Glob("*.go")`:                         every,
		`import "strings"; var _ = strings.HasSuffix("x", ".go")`:                          every,
		`import "strings"; var _ = strings.HasSuffix("x", "_test.go")`:                     every,
		`import "fmt"; var _ = fmt.Sprintf("%s.go", "x")`:                                  every,
		`import "fmt"; var _ = fmt.Sprintf("%s/%-3q.go", "x", "y")`:                        every,
		`import "fmt"; var _ = fmt.Sprintf("room%s.go", "s")`:                              {rooms},
		`import "fmt"; var _ = fmt.Sprintf("f%03d.go", 1)`:                                 nil,
		`import "fmt"; var _ = fmt.Sprintf("%d.go", 1)`:                                    nil,
		`import "fmt"; var _ = fmt.Errorf("rooms.go names the path %q, want rooms.go", 1)`: nil,
		"import \"regexp\"; var _ = regexp.MustCompile(`\\.go$`)":                          every,
		`this is no Go`: every,
		`import "os"; var _, _ = os.ReadFile("rooms.go")`:                             {rooms},
		`import "os"; var _, _ = os.ReadFile("../other/other.go")`:                    {other},
		"import \"os\"; var _, _ = os.ReadFile(`envoy/bus/bus.go`)":                   {bus},
		`import "os"; var _, _ = os.ReadFile("x_rooms.go")`:                           nil,
		`import "os"; var _, _ = os.ReadFile("rooms.golden")`:                         nil,
		`import "go/token"; var _ = token.NewFileSet`:                                 nil,
		`import "testing"; func TestX(t *testing.T) { t.Log("go/parser and rooms") }`: nil,
	} {
		dir := t.TempDir()
		put(t, dir, "bus_test.go", "package bus\n"+body+"\n")
		view := &bazelView{compiled: slices.Clone(every)}
		got := view.readAsText(&golist.Binary{Tests: []*golist.Package{{GoFiles: []string{filepath.Join(dir, "bus_test.go")}}}})
		if slices.Sort(got); !slices.Equal(slices.Compact(got), want) {
			t.Errorf("with %s, the keys hold the text of %q, want %q", body, got, want)
		}
	}
}

// A test that gets the go command can run it over its own package, as with go list -deps, with no word of a
// source file.
func TestTheGoCommandReadsEveryCompiledFileThatTheTestGets(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "bus_test.go", "package bus\n\nimport \"os/exec\"\n\nvar _ = exec.Command(\"go\", \"list\", \"-deps\", \".\")\n")
	bin := &golist.Binary{Tests: []*golist.Package{{GoFiles: []string{filepath.Join(dir, "bus_test.go")}}}}
	for tool, want := range map[string][]string{"": nil, "@@rules_go++go_sdk+main//:bin/go": {"envoy/bus/bus.go"}, "@@rules_go++go_sdk+main//:bin/gofmt": nil} {
		c := capture(t, clockTest)
		if tool != "" {
			c.gives("source", tool)
		}
		view := c.view()
		view.compiled = []string{"envoy/bus/bus.go"}
		if got := view.readAsText(bin); !slices.Equal(got, want) {
			t.Errorf("with %q among its files, the keys hold the text of %q, want %q", tool, got, want)
		}
	}
}

func TestTheBuildConstraintsOfOurFilesAreInEveryKey(t *testing.T) {
	root := t.TempDir()
	put(t, root, "a/a.go", "// Copyright\n\n//go:build linux && cgo\n\n// Package a is one.\npackage a\n\n//go:build other\n")
	put(t, root, "a/b.go", "package a\n")
	own := &golist.Package{Own: true, GoFiles: []string{filepath.Join(root, "a", "a.go"), filepath.Join(root, "a", "b.go")}}
	third := &golist.Package{GoFiles: []string{filepath.Join(root, "missing.go")}}
	got, why := constraints(root, &golist.Binary{Packages: []*golist.Package{own, third, own}})
	if want := []string{"constraint a/a.go //go:build linux && cgo"}; why != "" || !slices.Equal(got, want) {
		t.Errorf("the constraints are %q (%s), want %q", got, why, want)
	}
	third.Own = true
	if got, why := constraints(root, &golist.Binary{Packages: []*golist.Package{own, third}}); got != nil || why == "" {
		t.Errorf("a source that cannot be read gives the constraints %q and no reason", got)
	}
}
