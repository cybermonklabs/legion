package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestATestThatFailsInEachRunIsPartedFromItsNeighbours has two tests that share a process. One fails as long as a variable is missing, or
// where the other one left something behind.
func TestATestThatFailsInEachRunIsPartedFromItsNeighbours(t *testing.T) {
	h := newHost(t, map[string]string{
		"go.mod": "module example.com/m\n\ngo 1.26\n",
		"m_test.go": `package m

import (
	"os"
	"testing"
)

var left = false

func TestGood(t *testing.T) { left = os.Getenv("LEAVES") != "" }

func TestNeeds(t *testing.T) {
	if os.Getenv("TOOL") == "" || left {
		t.Fatal("there is no tool, or something was left")
	}
}
`,
	}, "-size=1000000")
	h.expect("nothing was there", "program m", "failed m TestGood")
	h.expect("one failure", "failed m TestGood")
	h.expect("two failures after each other", "m TestGood", "failed m TestNeeds alone")
	h.expect("no edit", "failed m TestNeeds alone")
	env := h.env
	h.env = append(env[:len(env):len(env)], "TOOL=here")
	h.expect("the tool is there", "m TestNeeds alone")
	h.expect("it shares the process again", "m TestGood")
	h.expect("no edit, once more")

	// A test that only its neighbours let fail must not look healed because it runs alone.
	h.env = append(h.env, "LEAVES=1")
	h.expect("something is left", "failed m TestGood")
	h.expect("something is left again", "failed m TestGood")
	h.expect("the two are parted", "m TestGood", "failed m TestNeeds alone")
	if !strings.Contains(h.said, "TestNeeds passes alone, and not in one process with its neighbours") {
		t.Error("nobody says that the test passes alone")
	}
	h.expect("no edit while it fails", "failed m TestNeeds alone")
	h.env = append(env[:len(env):len(env)], "TOOL=here")
	h.expect("nothing is left any more, and both have a result from before")
}

// TestOneThatIsRepairedPassesBesideOneThatStillFails repairs one of two tests that fail for reasons of their own.
func TestOneThatIsRepairedPassesBesideOneThatStillFails(t *testing.T) {
	h := newHost(t, map[string]string{
		"go.mod": "module example.com/m\n\ngo 1.26\n",
		"m_test.go": `package m

import (
	"os"
	"testing"
)

func needs(t *testing.T, name string) {
	if os.Getenv(name) == "" {
		t.Fatal("there is no", name)
	}
}

func TestGood(t *testing.T) {}
func TestOne(t *testing.T)  { needs(t, "ONE") }
func TestTwo(t *testing.T)  { needs(t, "TWO") }
`,
	}, "-size=1000000")
	h.expect("nothing was there", "program m", "failed m TestGood")
	h.expect("one failure", "failed m TestGood")
	h.expect("two failures after each other", "m TestGood", "failed m TestOne alone", "failed m TestTwo alone")
	h.env = append(h.env, "ONE=here")
	h.expect("one of them has what it needs", "m TestOne alone", "failed m TestTwo alone")
	h.expect("it shares the process again", "m TestGood", "failed m TestTwo alone")
	h.expect("no edit", "failed m TestTwo alone")
	h.env = append(h.env, "TWO=here")
	h.expect("the other one has it too", "m TestTwo alone")
	h.expect("all share the process again", "m TestGood")
	h.expect("no edit, once more")
}

// TestAProcessThatEndedEarlyPartsNobody has a test that ends the process. Nobody knows then how the others would have ended.
func TestAProcessThatEndedEarlyPartsNobody(t *testing.T) {
	h := newHost(t, map[string]string{
		"go.mod":    "module example.com/m\n\ngo 1.26\n",
		"m_test.go": "package m\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestFails(t *testing.T) { t.Error(1) }\n\nfunc TestEnds(t *testing.T) { os.Exit(1) }\n\nfunc TestGood(t *testing.T) {}\n",
	}, "-size=1000000")
	h.expect("nothing was there", "program m", "failed m TestFails")
	for range 3 {
		h.expect("the same again", "failed m TestFails")
	}
}

func TestAVariableOfOnePackage(t *testing.T) {
	tools := t.TempDir()
	if err := os.WriteFile(filepath.Join(tools, "thetool"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	test := func(name, wants string) string {
		return "package " + name + "\n\nimport (\n\t\"os\"\n\t\"os/exec\"\n\t\"testing\"\n)\n\nfunc TestTool(t *testing.T) {\n" +
			"\tif _, err := exec.LookPath(\"thetool\"); (err == nil) != " + wants + " || (os.Getenv(\"TOOL\") != \"\") != " + wants + " {\n\t\tt.Fatal(err, os.Getenv(\"TOOL\"))\n\t}\n}\n"
	}
	h := newHost(t, map[string]string{
		"go.mod":      "module example.com/m\n\ngo 1.26\n",
		"a/a_test.go": test("a", "true"),
		"b/b_test.go": test("b", "false"),
	})
	h.pattern = "./..."
	args := h.args
	with := func(more ...string) { h.args = append(args[:len(args):len(args)], more...) }
	path := "-set=example.com/m/a=PATH=" + tools
	h.expect("no variable is set", "program m/a", "program m/b", "failed m/a TestTool", "m/b TestTool")
	with(path, "-set=example.com/m/a=TOOL=one")
	h.expect("the tool is set", "m/a TestTool")
	h.expect("no edit")
	with(path, "-set=example.com/m/a=TOOL=two")
	h.expect("another value", "m/a TestTool")
	with(path)
	h.expect("one variable less", "failed m/a TestTool")
	with(path, "-set=example.com/m/a=TOOL=two", "-where=TOOL")
	h.expect("a variable that is left out", "m/a TestTool")
	with(path, "-set=example.com/m/a=TOOL=three", "-where=TOOL")
	h.expect("another value of a variable that is left out")
}

func TestWhatSetRefuses(t *testing.T) {
	p := &plugin{set: map[string][]variable{}}
	if err := p.setFlag("a/b=NAME=x=y"); err != nil || p.setFor("a/b") != "NAME=x=y" || p.setFor("a") != false {
		t.Error(err, p.set)
	}
	for _, text := range []string{"", "a/b", "a/b=NAME", "=NAME=x", "a/b==x", "a/b=NAME=again", "a/b=TMPDIR=/x", "a/b=PWD=/x"} {
		if p.setFlag(text) == nil {
			t.Errorf("%q is taken", text)
		}
	}
}

// TestAnArgumentOfOnePackage has a test that writes a file unless a flag tells it to compare, and one in a package that does not know that flag.
func TestAnArgumentOfOnePackage(t *testing.T) {
	h := newHost(t, map[string]string{
		"go.mod":      "module example.com/m\n\ngo 1.26\n",
		"a/a_test.go": "package a\n\nimport (\n\t\"flag\"\n\t\"testing\"\n)\n\nvar check = flag.Bool(\"check\", false, \"\")\n\nfunc TestFlag(t *testing.T) {\n\tif !*check {\n\t\tt.Fatal(flag.Args())\n\t}\n}\n",
		"b/b_test.go": "package b\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestNone(t *testing.T) { t.Log(len(os.Args)) }\n",
	})
	h.pattern = "./..."
	args := h.args
	with := func(more ...string) { h.args = append(args[:len(args):len(args)], more...) }
	h.expect("no argument", "program m/a", "program m/b", "failed m/a TestFlag", "m/b TestNone")
	with("-arg=example.com/m/a=-check")
	h.expect("the flag", "m/a TestFlag")
	h.expect("no edit")
	with("-arg=example.com/m/a=-check", "-arg=example.com/m/a=more")
	h.expect("another argument", "m/a TestFlag")
	with()
	h.expect("no argument again", "failed m/a TestFlag")
}
