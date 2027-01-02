package groups_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/incremental/gotests/flags"
	"github.com/sjawhar/legion/tools/incremental/gotests/groups"
	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/analysis"
)

// The server and its test are in one package, as where a harness starts a program that has tests of its own.
var server = map[string]string{
	"go.mod": "module example.com/s\n\ngo 1.26\n",
	"cmd/server/main.go": `package main

import (
	"fmt"
	"os"

	"example.com/s/low"
)

var greeting = low.Greeting()

func main() {
	if len(os.Args) > 1 {
		rare()
		return
	}
	usual()
}

func usual() { fmt.Println(greeting, len(os.Args)) }
func rare()  { fmt.Println("rare", low.Rare(len(os.Args))) }
`,
	"cmd/server/main_test.go": "package main\n\nimport \"testing\"\n\nfunc TestUsual(t *testing.T) { usual() }\n",
	"low/low.go": `package low

func Greeting() string { return "hello" }

//go:noinline
func Rare(n int) int { return n * 3 }
`,
}

func plain(t *testing.T, dir string) (*analysis.Binary, *groups.Program, string, *flags.Tables) {
	t.Helper()
	b, err := analysis.Load(context.Background(), dir, "./cmd/server", analysis.Options{Program: true})
	if err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	overlay, tables, err := flags.Write(out, b)
	if err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(out, "server")
	name, env := tables.Go()
	cmd := exec.Command(name, append([]string{"build", "-buildvcs=false", "-work", "-overlay=" + overlay, "-o", program}, append(tables.Compile("", dir), "./cmd/server")...)...)
	cmd.Dir, cmd.Env = dir, append(os.Environ(), env...)
	comes, err := left(cmd, program, b)
	if err == nil {
		err = linked(tables, program, b, comes)
	}
	if err != nil {
		t.Fatal(err)
	}
	started, err := groups.Started(program)
	if err != nil {
		t.Fatal(err)
	}
	p, err := groups.Of(b, started, comes)
	if err != nil {
		t.Fatal(err)
	}
	if p.Unknown != "" {
		t.Fatal(p.Unknown)
	}
	return b, p, program, tables
}

// TestAProgramHoldsWhileNothingItRanMoved starts a plain program, as a harness does, and then changes it. The go command compiles its package
// under the name main alone.
func TestAProgramHoldsWhileNothingItRanMoved(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOWORK", "off")
	t.Setenv("GOFLAGS", "-mod=mod")
	for name, text := range server {
		write(t, dir, name, text)
	}
	_, before, program, tables := plain(t, dir)
	ran := ready(t)
	// Two processes share one directory, as two servers of one test do.
	for range 2 {
		cmd := exec.Command(program)
		cmd.Env = append(os.Environ(), flags.DirVariable+"="+ran)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
	}
	said, err := tables.Read(ran)
	if err != nil {
		t.Fatal(err)
	}
	r, err := before.Record(nil, said)
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]bool{
		"example.com/s/cmd/server.main": true, "example.com/s/cmd/server.usual": true, "example.com/s/cmd/server.rare": false,
		"example.com/s/low.Greeting": true, "example.com/s/low.Rare": false,
	} {
		if _, ok := r.Ran[id]; ok != want {
			t.Errorf("%s ran: %v, want %v", id, ok, want)
		}
	}
	for _, c := range []struct {
		name, file, old, new string
		want                 bool
	}{
		{"nothing", "cmd/server/main.go", "package main", "package main // a comment", true},
		{"a function of the main package that ran", "cmd/server/main.go", "Println(greeting,", "Println(greeting, 1,", false},
		{"a function of the main package that did not run", "cmd/server/main.go", `Println("rare"`, `Println("seldom"`, true},
		{"a function of another package that ran", "low/low.go", `"hello"`, `"good day"`, false},
		{"a function of another package that did not run", "low/low.go", "n * 3", "n * 4", true},
		{"what the main package runs at its start", "cmd/server/main.go", "= low.Greeting()", `= low.Greeting() + "!"`, false},
		{"a new init function of the main package", "cmd/server/main.go", "func main()", "func init() { greeting = \"\" }\n\nfunc main()", false},
		{"a test of the main package", "cmd/server/main_test.go", "{ usual() }", "{ rare() }", true},
	} {
		if strings.Count(server[c.file], c.old) != 1 {
			t.Fatalf("%s: %s does not hold %q once", c.name, c.file, c.old)
		}
		write(t, dir, c.file, strings.Replace(server[c.file], c.old, c.new, 1))
		_, now, _, _ := plain(t, dir)
		if holds, why := r.Holds(now); holds != c.want {
			t.Errorf("%s: holds %v (%s), want %v", c.name, holds, why, c.want)
		}
		write(t, dir, c.file, server[c.file])
	}
}

// A package that is no program gives no answer.
func TestALibraryIsNoProgram(t *testing.T) {
	if _, err := analysis.Load(context.Background(), module(t), "./low", analysis.Options{Program: true}); err == nil || !strings.Contains(err.Error(), "no program") {
		t.Fatalf("a library was taken for a program: %v", err)
	}
}
