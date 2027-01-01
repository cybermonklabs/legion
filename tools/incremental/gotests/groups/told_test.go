package groups_test

import (
	"archive/zip"
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/incremental/gotests/flags"
	"github.com/sjawhar/legion/tools/incremental/gotests/groups"
)

// outside is a module that no program here holds itself.
var outside = map[string]string{
	"go.mod": "module example.org/outside\n\ngo 1.26\n",
	"outside.go": `package outside

import "runtime"

// Line is the line of its caller.
func Line() int {
	var calls [1]uintptr
	runtime.Callers(2, calls[:])
	frame, _ := runtime.CallersFrames(calls[:]).Next()
	return frame.Line
}

// Calls calls what it gets and asks nothing.
func Calls(f func() any) any { return f() }
`,
}

// serveOutside makes a module proxy of a directory, with that one module in it.
func serveOutside(t *testing.T) {
	t.Helper()
	proxy := t.TempDir()
	at := filepath.Join(proxy, "example.org", "outside", "@v")
	var packed bytes.Buffer
	z := zip.NewWriter(&packed)
	for name, text := range outside {
		f, err := z.Create("example.org/outside@v1.0.0/" + name)
		if err == nil {
			_, err = f.Write([]byte(text))
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(z.Close(), os.MkdirAll(at, 0o755)); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		"list": "v1.0.0\n", "v1.0.0.info": `{"Version":"v1.0.0","Time":"2026-01-01T00:00:00Z"}`, "v1.0.0.mod": outside["go.mod"], "v1.0.0.zip": packed.String(),
	} {
		if err := os.WriteFile(filepath.Join(at, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("GOPROXY", "file://"+proxy)
	t.Setenv("GOSUMDB", "off")
	t.Setenv("GOMODCACHE", t.TempDir())
	t.Setenv("GOFLAGS", "-mod=mod -modcacherw")
}

const needsOutside = "module example.com/c\n\ngo 1.26\n\nrequire example.org/outside v1.0.0\n"

// before puts something in front of the code of a file, behind its imports.
func before(files map[string]string, name, text string) map[string]string {
	out := map[string]string{}
	for file, source := range files {
		if file == name {
			source = strings.Replace(source, "// here\n", text, 1)
		}
		out[file] = source
	}
	return out
}

// lower is a program whose code of c.go stands a line lower after the edit.
func lower(imports, code string) startCase {
	files := map[string]string{"c.go": "package c\n\nimport (" + imports + ")\n\n// here\n" + code}
	if strings.Contains(imports, "example.org") {
		files["go.mod"] = needsOutside
	}
	return startCase{before(files, "c.go", "// here\n"), before(files, "c.go", "// here\n\n")}
}

// literal is a program that says the name of a function without a name, and after the edit another one stands before that.
func literal(one, says string) startCase {
	files := map[string]string{"c.go": "package c\n\nimport (\"reflect\"; \"runtime\")\n\n// here\n" + one +
		"\n\nfunc nameOf(f any) string { return runtime.FuncForPC(reflect.ValueOf(f).Pointer()).Name() }\n\nfunc Says() any { return " + says + " }\n"}
	return startCase{before(files, "c.go", ""), before(files, "c.go", "var Other = func() {}\n\n")}
}

// own gives the line of the first frame of c.go in a text with stacks.
const own = `

func own(text []byte) string {
	for _, line := range strings.Split(string(text), "\n") {
		if strings.Contains(line, "/c.go:") {
			return line
		}
	}
	return "no line"
}
`

// toldCases are programs that are told of a place which the edit changes.
var toldCases = map[string]startCase{
	"the line from Caller":         lower(`"runtime"`, "func Says() any {\n\t_, _, line, _ := runtime.Caller(0)\n\treturn line\n}\n"),
	"the line of a caller":         lower(`"runtime"`, "func Says() any {\n\treturn where()\n}\n\nfunc where() int {\n\t_, _, line, _ := runtime.Caller(1)\n\treturn line\n}\n"),
	"the line from Callers":        lower(`"runtime"`, "func Says() any {\n\tvar calls [1]uintptr\n\truntime.Callers(1, calls[:])\n\tframe, _ := runtime.CallersFrames(calls[:]).Next()\n\treturn frame.Line\n}\n"),
	"the line from FileLine":       lower(`"reflect"; "runtime"`, "func Says() any {\n\tpc := reflect.ValueOf(Says).Pointer()\n\t_, line := runtime.FuncForPC(pc).FileLine(pc)\n\treturn line\n}\n"),
	"a stack":                      lower(`"runtime/debug"; "strings"`, "func Says() any { return own(debug.Stack()) }\n"+own),
	"the stacks of all goroutines": lower(`"runtime"; "strings"`, "func Says() any {\n\tbuf := make([]byte, 1<<16)\n\treturn own(buf[:runtime.Stack(buf, true)])\n}\n"+own),
	"where a goroutine was started": lower(`"runtime/debug"; "strings"`, "func Says() any {\n\tsaid := make(chan string)\n\tgo func() { said <- last(debug.Stack()) }()\n\treturn <-said\n}\n\n"+
		"func last(text []byte) string {\n\tlines := strings.Split(strings.TrimSpace(string(text)), \"\\n\")\n\treturn lines[len(lines)-1]\n}\n"),
	"the line that log writes": lower(`"log"; "strings"`, "func Says() any {\n\tvar text strings.Builder\n\tlog.New(&text, \"\", log.Lshortfile).Print(\"x\")\n\treturn text.String()\n}\n"),
	"the line that slog writes": lower(`"context"; "log/slog"; "strings"; "time"`, "func Says() any {\n\tvar text strings.Builder\n\t"+
		"h := slog.NewTextHandler(&text, &slog.HandlerOptions{AddSource: true, ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {\n\t\tif a.Key == slog.TimeKey {\n\t\t\treturn slog.Time(a.Key, time.Unix(0, 0))\n\t\t}\n\t\treturn a\n\t}})\n\t"+
		"slog.New(h).InfoContext(context.Background(), \"x\")\n\treturn text.String()\n}\n"),
	"a line that another module asks for": lower(`"example.org/outside"`, "func Says() any { return outside.Line() }\n"),
	"a line told at the start":            lower(`"runtime"`, "var At = where()\n\nfunc where() int {\n\t_, _, line, _ := runtime.Caller(1)\n\treturn line\n}\n\nfunc Says() any { return At }\n"),
	"the number of a literal":             literal("var F = func() {}", "nameOf(F)"),
	"the number of one in a struct":       literal("var F = struct{ f func() }{func() {}}", "nameOf(F.f)"),
	"the number of one that runs":         literal("var F = func() string {\n\tpc, _, _, _ := runtime.Caller(0)\n\treturn runtime.FuncForPC(pc).Name()\n}", "F()"),
	"two literals swapped": {
		map[string]string{"c.go": "package c\n\nimport (\n\t\"reflect\"\n\t\"runtime\"\n)\n\nvar Other = func() {}\nvar F = func() {}\n\nfunc Says() any { return runtime.FuncForPC(reflect.ValueOf(F).Pointer()).Name() }\n"},
		map[string]string{"c.go": "package c\n\nimport (\n\t\"reflect\"\n\t\"runtime\"\n)\n\nvar F = func() {}\nvar Other = func() {}\n\nfunc Says() any { return runtime.FuncForPC(reflect.ValueOf(F).Pointer()).Name() }\n"},
	},
	"a literal in another file": {
		map[string]string{"b.go": "package c\n", "c.go": "package c\n\nimport (\n\t\"reflect\"\n\t\"runtime\"\n)\n\nvar F = func() {}\n\nfunc Says() any { return runtime.FuncForPC(reflect.ValueOf(F).Pointer()).Name() }\n"},
		map[string]string{"b.go": "package c\n\nvar Other = func() {}\n", "c.go": "package c\n\nimport (\n\t\"reflect\"\n\t\"runtime\"\n)\n\nvar F = func() {}\n\nfunc Says() any { return runtime.FuncForPC(reflect.ValueOf(F).Pointer()).Name() }\n"},
	},
}

// untoldCases are programs in which the edit moves code that ran, and nobody was told of it.
var untoldCases = map[string]startCase{
	"nobody asks":                            lower("", "func Says() any { return 1 }\n"),
	"a stack for a panic that does not come": lower(`"runtime/debug"`, "func Says() any {\n\tdefer func() {\n\t\tif recover() != nil {\n\t\t\tprintln(string(debug.Stack()))\n\t\t}\n\t}()\n\treturn 1\n}\n"),
	"a logger without lines":                 lower(`"io"; "log"; "log/slog"`, "func Says() any {\n\tlog.New(io.Discard, \"\", 0).Print(\"x\")\n\tslog.New(slog.NewTextHandler(io.Discard, nil)).Info(\"x\")\n\treturn 1\n}\n"),
	"the number of the goroutine":            lower(`"runtime"`, "func Says() any {\n\tbuf := make([]byte, 64)\n\treturn string(buf[:runtime.Stack(buf, false)])[:10]\n}\n"),
	"another module that does not ask":       lower(`"example.org/outside"`, "func Says() any { return outside.Calls(func() any { return 1 }) }\n"),
	"a literal whose name nobody takes":      literal("var F = func() {}", "nameOf(Says)"),
	"a line of another function": func() startCase {
		files := map[string]string{"b.go": "package c\n\n// here\nfunc ran() int { return 1 }\n",
			"c.go": "package c\n\nimport \"runtime\"\n\nfunc Says() any {\n\tran()\n\t_, _, line, _ := runtime.Caller(0)\n\treturn line\n}\n"}
		return startCase{files, before(files, "b.go", "\n\n")}
	}(),
	"package testing writes the line": func() startCase {
		files := map[string]string{"c.go": "package c\n\nfunc Says() any { return 1 }\n",
			"c_test.go": "package c\n\nimport (\n\t\"fmt\"\n\t\"testing\"\n)\n\n// here\nfunc helps(t *testing.T) {\n\tt.Helper()\n\tt.Log(\"x\")\n}\n\nfunc TestSays(t *testing.T) {\n\thelps(t)\n\tt.Logf(\"%d\", 1)\n\tt.Run(\"sub\", func(t *testing.T) { helps(t) })\n\tfmt.Println(\"says\", Says())\n}\n"}
		return startCase{files, before(files, "c_test.go", "\n\n")}
	}(),
}

// TestOnlyThePlacesThatAProcessWasToldCount edits programs so that code of theirs only moves. Who was told of that place has to run again,
// and nobody else.
func TestOnlyThePlacesThatAProcessWasToldCount(t *testing.T) {
	t.Setenv("GOWORK", "off")
	serveOutside(t)
	dir, store := t.TempDir(), t.TempDir()
	all := map[string]startCase{}
	for name, c := range toldCases {
		all["told "+name] = c
	}
	for name, c := range untoldCases {
		all["untold "+name] = c
	}
	each(all, func(name string, c startCase) {
		see := seer(t, dir, store, name)
		was, record, before := see(c.before)
		now, _, after := see(c.after)
		if was == nil || now == nil || record == nil {
			return
		}
		told := strings.HasPrefix(name, "told ")
		if told != (before != after) {
			t.Errorf("%s: the test said %q and says %q", name, before, after)
		}
		if holds, why := record.Holds(was, groups.Rule{}); !holds {
			t.Errorf("%s: the process runs again though nothing changed: %s", name, why)
		}
		if holds, why := record.Holds(now, groups.Rule{}); holds == told {
			t.Errorf("%s: kept %t (%s), and its test said %q and says %q; it was told %v", name, holds, why, before, after, record.Places)
		}
	})
}

// TestWhatWasToldIsReadOrCountsAsAnything gives the reader files that processes can leave behind.
func TestWhatWasToldIsReadOrCountsAsAnything(t *testing.T) {
	head := func(size int, text string) []byte {
		return append([]byte{byte(size), byte(size >> 8), byte(size >> 16), 0, 0, 0, 0, 0}, text...)
	}
	for name, c := range map[string]struct {
		held     []byte
		told     int
		anything bool
		fails    bool
	}{
		"nobody began":             {head(0, ""), 0, false, true},
		"one began":                {head(2, "B\n"), 0, false, false},
		"two, and two places":      {head(22, "B\nL/c.go:7\nB\nN/c.go:3\n"), 2, false, false},
		"what nobody can read":     {head(9, "B\n?x:1:0\n"), 0, true, false},
		"a place without a line":   {head(8, "B\nL/c.g\n"), 0, true, false},
		"a process was killed":     {head(11, "B\nL/c.\x00\x00\x00\x00\x00"), 0, true, false},
		"more than the file holds": {head(1<<21, "B\n"), 0, true, false},
	} {
		dir := t.TempDir()
		f := filepath.Join(dir, "told")
		if err := errors.Join(flags.Ready(dir), os.WriteFile(f, c.held, 0o644), os.Truncate(f, 1<<20)); err != nil {
			t.Fatal(err)
		}
		said, err := (&flags.Tables{}).Read(dir)
		if (err != nil) != c.fails {
			t.Errorf("%s: %v", name, err)
		}
		if err == nil && (len(said.Told) != c.told || (said.Anything != "") != c.anything) {
			t.Errorf("%s: read %+v", name, said)
		}
	}
	if _, err := (&flags.Tables{Deaf: "another runtime"}).Read(t.TempDir()); err == nil || !strings.Contains(err.Error(), "another runtime") {
		t.Errorf("a program whose runtime says nothing leaves a record: %v", err)
	}
}
