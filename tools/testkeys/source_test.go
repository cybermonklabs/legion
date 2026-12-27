package main

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/sjawhar/legion/tools/testkeys/internal/golist"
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
