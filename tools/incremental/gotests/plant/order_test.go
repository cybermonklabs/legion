package main

import (
	"context"
	"fmt"
	"io/fs"
	"maps"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/analysis"
)

var saysLine = regexp.MustCompile(`(?m)^says (\w+) (.*)$`)

// Each prepared variable has its value, and its change takes the value of this one away and of no other.
func TestAChangeOfThePreparedOrderTakesOneValueAway(t *testing.T) {
	t.Setenv("GOWORK", "off")
	t.Setenv("GOFLAGS", "-mod=mod")
	dir := t.TempDir()
	low, tests := "package low\n\nimport \"errors\"\n\ntype point struct{ X int }\n\n", "package s\n\nimport (\n\t\"fmt\"\n\t\"testing\"\n\n\t\"example.com/s/internal/low\"\n)\n\n"
	each := (len(forms()) + 1) / 2
	for i := range each {
		low += fmt.Sprintf("var M%d = map[string]int{\"m\": %[1]d + 1}\n\nvar (\n\tE%[1]d = errors.New(\"e%[1]d\")\n\tS%[1]d = point{%[1]d + 1}\n\tP%[1]d = &point{%[1]d + 1}\n)\n\n", i)
		for _, name := range []string{"M", "E", "S", "P"} {
			tests += fmt.Sprintf("func Test%s%d(t *testing.T) { fmt.Println(\"says %[1]s%[2]d\", low.%[1]s%[2]d) }\n\n", name, i)
		}
	}
	if err := os.MkdirAll(filepath.Join(dir, "internal", "low"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"go.mod": "module example.com/s\n\ngo 1.26\n", "internal/low/low.go": low, "s.go": "package s\n", "s_test.go": tests} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	says := func() map[string]string {
		t.Helper()
		cmd := exec.Command("go", "test", "-count=1", "-vet=off", "-v", ".")
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		said := map[string]string{}
		for _, m := range saysLine.FindAllStringSubmatch(string(out), -1) {
			said[m[1]] = m[2]
		}
		if len(said) != each*4 {
			t.Fatalf("the program said %d things\n%s", len(said), out)
		}
		return said
	}
	files := func() map[string]string {
		held := map[string]string{}
		if err := filepath.WalkDir(dir, func(at string, e fs.DirEntry, err error) error {
			if err == nil && !e.IsDir() {
				var data []byte
				data, err = os.ReadFile(at)
				held[at] = string(data)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return held
	}
	written, plain := files(), says()
	b, err := analysis.Load(context.Background(), dir, ".", analysis.Options{Store: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	p, err := prepare(b, rand.New(rand.NewPCG(1, 1)), 2*len(forms()))
	if err != nil {
		t.Fatal(err)
	}
	restore, err := p.lay(dir, []string{dir})
	if err != nil {
		t.Fatal(err)
	}
	before := says()
	if !maps.Equal(before, plain) {
		t.Fatalf("the prepared program says\n%v\nand the plain one\n%v", before, plain)
	}
	for _, c := range p.changes {
		undo, err := c.write()
		if err != nil {
			t.Fatal(err)
		}
		after, name := says(), c.decl[strings.LastIndex(c.decl, ".")+1:]
		for what, was := range before {
			if got := after[what]; (got != was) != (what == name) {
				t.Errorf("%s of %s: %s was %s and is %s", c.kind, name, what, was, got)
			}
		}
		if err := undo(); err != nil {
			t.Fatal(err)
		}
	}
	if err := restore(); err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(files(), written) {
		t.Error("the checkout is not what it was")
	}
}
