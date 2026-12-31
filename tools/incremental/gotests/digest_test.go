package main

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"runtime/pprof"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/analysis"
)

// A test that reads its binary is kept while Binary.Bytes and Binary.Paths are the same. So nothing may change the bytes and leave both as they are. What
// they depend on is in the go command's own keys (buildActionID and linkActionID in cmd/go/internal/work/exec.go), and each step here
// changes one of these, but for the settings that go env lists: testkeys has a test for them.
func TestTheDigestOfABinaryChangesWithItsBytes(t *testing.T) {
	const code = "package main\n\nimport (\n\t_ \"embed\"\n\t\"strings\"\n)\n\n//go:embed words.txt\nvar words string\n\ntype pair struct {\n\tOne int `json:\"one\"`\n}\n\nconst limit = \"3\"\n\n//go:noinline\nfunc loud(s string) string {\n\tupper := strings.ToUpper(s)\n\treturn upper + limit + words // all of it\n}\n\nfunc idle() int { return 1 }\n\nfunc main() { println(loud(\"x\"), pair{}.One) }\n"
	const test = "package main\n\nimport \"testing\"\n\nfunc TestLoud(t *testing.T) { t.Log(loud(\"y\"), pair{}) }\n"
	h := only(t, map[string]string{"p.go": code, "words.txt": "one", "p_test.go": test})
	t.Setenv("GOWORK", "off")
	t.Chdir(h.root)
	keep := t.TempDir()
	build := func() (sum, says string) {
		file := filepath.Join(t.TempDir(), "p.test")
		if _, err := command(t.Context(), h.root, "go", "test", "-c", "-vet=off", "-o", file, "."); err != nil {
			t.Fatal(err)
		}
		sum, err := digestOf(file)
		if err != nil {
			t.Fatal(err)
		}
		b, err := analyse(t.Context(), h.root, "example.com/project", keep, flags{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return sum, b.Bytes() + b.Paths + b.Unknown
	}
	edit := func(old, new string) func() { return func() { h.edit("p.go", old, new) } }
	set := func(name, value string) func() { return func() { t.Setenv(name, value) } }
	sum, says := build()
	if again, same := build(); again != sum || same != says {
		t.Fatal("two builds of the same sources differ, or what is said of them does, so this shows nothing")
	}
	for _, one := range []struct {
		what string
		do   func()
	}{
		{"a comment at the end of the file", edit("pair{}.One) }\n", "pair{}.One) }\n\n// The end.\n")},
		{"a comment in a line", edit("// all of it", "// every bit of it")},
		{"a blank line", edit("const limit", "\nconst limit")},
		{"the name of a variable in a function", func() { h.edit("p.go", "upper := ", "high := "); h.edit("p.go", "return upper", "return high") }},
		{"a function that nobody calls", edit("return 1 }", "return 2 }")},
		{"a new function that nobody calls", edit("func idle", "func still() int { return 3 }\n\nfunc idle")},
		{"a constant", edit("limit = \"3\"", "limit = \"4\"")},
		{"the tag of a field", edit("json:\"one\"", "json:\"two\"")},
		{"a word for the compiler", edit("//go:noinline\n", "")},
		{"an embedded file", func() { h.write("words.txt", "two") }},
		{"the name of a file", func() {
			if err := os.Rename("p.go", "q.go"); err != nil {
				t.Fatal(err)
			}
		}},
		{"the language's version", func() { h.write("go.mod", "module example.com/project\n\ngo 1.26\n") }},
		{"a setting of the runtime", func() { h.write("p_test.go", "//go:debug panicnil=1\n"+test) }},
		{"a profile for the compiler", func() { h.write("default.pgo", profile(t)) }},
		{"a flag of the linker", set("GOFLAGS", "-ldflags=-X=main.words=three")},
		{"the linker", set("GO_EXTLINK_ENABLED", "0")},
		{"what the compiler is told for a fault", set("GOCOMPILEDEBUG", "l=4")},
	} {
		one.do()
		newSum, newSays := build()
		if newSum == sum {
			t.Errorf("%s left the bytes of the binary as they were, so this shows nothing", one.what)
		} else if newSays == says {
			t.Errorf("%s changes the bytes of the binary, and what stands for them is the same", one.what)
		}
		sum, says = newSum, newSays
	}
}

// go env does not list some variables that the go command puts into its keys. Its source names them.
func TestEachVariableInAKeyOfTheGoCommandIsASetting(t *testing.T) {
	settings, err := settingsOf(t.Context(), ".")
	if err != nil {
		t.Fatal(err)
	}
	source, err := os.ReadFile(filepath.Join(settings["GOROOT"], "src", "cmd", "go", "internal", "work", "exec.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range analysis.Unlisted {
		if _, ok := settings[name]; ok {
			t.Errorf("go env lists %s", name)
		}
		settings[name] = ""
	}
	seen := map[string]bool{}
	for _, function := range []string{"buildActionID", "linkActionID", "printLinkerConfig"} {
		_, body, ok := strings.Cut(string(source), "\nfunc (b *Builder) "+function+"(")
		if !ok {
			t.Fatalf("UNKNOWN: this Go has no %s", function)
		}
		body, _, _ = strings.Cut(body, "\n}\n")
		for _, found := range regexp.MustCompile(`"(GO[A-Z_]+|FC|CGO_\w+)[="]`).FindAllStringSubmatch(body, -1) {
			seen[found[1]] = true
		}
	}
	if len(seen) < 6 {
		t.Fatalf("UNKNOWN: only %v were found", seen)
	}
	for name := range seen {
		if _, ok := settings[name]; !ok {
			t.Errorf("the go command has %s in a key, and nobody here asks for it", name)
		}
	}
}

// profile is what the compiler reads as default.pgo.
func profile(t *testing.T) string {
	t.Helper()
	var out bytes.Buffer
	if err := pprof.StartCPUProfile(&out); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(500 * time.Millisecond); time.Now().Before(end); {
		_ = strings.ToUpper(strings.Repeat("words ", 99))
	}
	pprof.StopCPUProfile()
	return out.String()
}
