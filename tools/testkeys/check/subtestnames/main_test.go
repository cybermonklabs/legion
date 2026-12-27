package main

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const testFile = "names/names_test.go"

var fixture = map[string]string{
	"go.mod": "module example.com/fixture\n\ngo 1.27\n",
	"helper/helper.go": `package helper

import "testing"

const Name = "named elsewhere"

func Cases(t *testing.T) {
	t.Run("from another package", func(t *testing.T) {})
}
`,
	"names/names.go": "package names\n",
	"names/external_test.go": `package names_test

import "testing"

func TestExternal(t *testing.T) {
	t.Run("in the external package", func(t *testing.T) {})
}
`,
	testFile: `package names

import (
	"fmt"
	"os"
	"testing"

	"example.com/fixture/helper"
)

type kind string

const chat kind = "chat"

func TestSiblings(t *testing.T) {
	t.Run("first", func(t *testing.T) {})
	t.Run("second", func(t *testing.T) {})
}

func TestNested(t *testing.T) {
	t.Run("outer", func(t *testing.T) {
		t.Run("inner", func(t *testing.T) {})
	})
}

func TestDuplicate(t *testing.T) {
	t.Run("same", func(t *testing.T) {})
	t.Run("same", func(t *testing.T) {})
	t.Run("same#01", func(t *testing.T) {})
	t.Run("", func(t *testing.T) {})
}

func TestSlash(t *testing.T) {
	t.Run("a/b", func(t *testing.T) {})
	t.Run("a", func(t *testing.T) {
		t.Run("b", func(t *testing.T) {})
	})
}

func TestSlashReversed(t *testing.T) {
	t.Run("a", func(t *testing.T) {
		t.Run("b", func(t *testing.T) {})
	})
	t.Run("a/b", func(t *testing.T) {})
}

func TestCrossPoison(t *testing.T) {
	t.Run("a", func(t *testing.T) {
		for _, n := range []string{"b"} {
			t.Run(n, func(t *testing.T) {}) // cross
		}
	})
	t.Run("a/b", func(t *testing.T) {}) // crossed
}

func TestEmptyElement(t *testing.T) {
	t.Run("/b", func(t *testing.T) {
		t.Run("c", func(t *testing.T) {})
	})
	t.Run("a/", func(t *testing.T) {})
	t.Run("a/", func(t *testing.T) {})
}

func TestNumberSuffix(t *testing.T) {
	t.Run("n", func(t *testing.T) {})
	t.Run("n", func(t *testing.T) {})
	t.Run("n#+1", func(t *testing.T) {})
}

func TestSpace(t *testing.T) {
	t.Run("two words\tand a bell\a", func(t *testing.T) {})
}

func TestConstants(t *testing.T) {
	t.Run(string(chat)+" 1", func(t *testing.T) {})
	t.Run(helper.Name, func(t *testing.T) {})
}

func TestHelper(t *testing.T) {
	cases(t)
	cases(t)
	helper.Cases(t)
	rig{}.register(t)
}

func cases(t *testing.T) {
	t.Run("from a helper", func(t *testing.T) {})
}

type rig struct{ t *testing.T }

func (rig) register(t *testing.T) {
	t.Run("from a method", func(t *testing.T) {})
}

func (rig) cases(t *testing.T) {
	t.Run("from an interface", func(t *testing.T) {}) // interface body
}

type other struct{}

func (other) cases(t *testing.T) { t.Log("registers nothing") }

func TestOtherMethod(t *testing.T) {
	other{}.cases(t)
}

func TestInterface(t *testing.T) {
	var c interface{ cases(*testing.T) } = rig{}
	c.cases(t) // interface
}

func TestAlias(t *testing.T) {
	u := t
	u.Run("through another name", func(t *testing.T) {})
}

func TestClosure(t *testing.T) {
	check := func(t *testing.T) {
		t.Run("in a closure", func(t *testing.T) {})
	}
	check(t)
	t.Run("sub", func(t *testing.T) { check(t) })
}

func TestCondition(t *testing.T) {
	if testing.Short() {
		t.Run("short", func(t *testing.T) {}) // condition
	}
	if !t.Run("always", func(t *testing.T) {}) {
		return
	}
}

type command struct{}

func (command) Run(string) {}

func TestShadow(t *testing.T) {
	{
		t := command{}
		t.Run("a command")
	}
	t.Run("a subtest", func(t *testing.T) {})
}

func TestField(t *testing.T) {
	r := rig{t}
	r.t.Run("held in a field", func(t *testing.T) {}) // field
}

func TestNamedBody(t *testing.T) {
	t.Run("named", nothing)
	t.Run("from a value", bodies[0])
}

func nothing(t *testing.T) {}

var bodies = []func(*testing.T){nothing}

func TestLoop(t *testing.T) {
	for _, name := range []string{"x", "y"} {
		t.Run(name, func(t *testing.T) { // loop
			t.Run("inner", func(t *testing.T) {}) // in loop
		})
	}
	for range 2 {
		t.Run("twice", func(t *testing.T) {}) // constant in loop
	}
	t.Run("twice", func(t *testing.T) {}) // after loop
}

func TestVariable(t *testing.T) {
	name := fmt.Sprint("chosen")
	t.Run(name, func(t *testing.T) {}) // variable
}

func TestLiteralValue(t *testing.T) {
	eachKind(t, func(t *testing.T, kind string) {
		t.Run(kind, func(t *testing.T) {}) // literal value
	})
}

func eachKind(t *testing.T, f func(*testing.T, string)) {
	for _, kind := range []string{"first kind", "second kind"} {
		f(t, kind)
	}
}

func TestFunctionValue(t *testing.T) {
	for _, row := range rows {
		row(t)
	}
}

var rows = []func(*testing.T){fromRow}

func fromRow(t *testing.T) {
	t.Run("from a row", func(t *testing.T) {}) // function value
}

func TestRecursion(t *testing.T) {
	down(t, 2)
}

func down(t *testing.T, n int) { up(t, n) }

func up(t *testing.T, n int) {
	t.Run("level", func(t *testing.T) {
		if n > 0 {
			down(t, n-1) // recursion
		}
	})
}

func FuzzSeeds(f *testing.F) { // fuzz
	f.Add("a")
	f.Fuzz(func(t *testing.T, s string) {})
}

func BenchmarkNothing(b *testing.B) {}

func Testing(s string) string { return s }

func TestMain(m *testing.M) { os.Exit(m.Run()) }

func Example() {
	fmt.Println("checked")
	// Output: checked
}

func Example_noOutput() {}

func unreached(t *testing.T) {
	t.Run("no test calls this", func(t *testing.T) {}) // unreached
}
`,
}

// Each case holds every line the program prints for one test, in order, under the name of that
// test; the empty name holds the lines that belong to no test. The binary of the fixture reports
// the names in the comment beside each case, which a run of go test -v names.
var cases = map[string][]string{
	// TestSiblings, TestSiblings/first, TestSiblings/second
	"TestSiblings": {"TestSiblings", "TestSiblings/first", "TestSiblings/second"},
	// TestNested, TestNested/outer, TestNested/outer/inner
	"TestNested": {"TestNested", "TestNested/outer", "TestNested/outer/inner"},
	// TestDuplicate/same, TestDuplicate/same#01, TestDuplicate/same#01#01, TestDuplicate/#00
	"TestDuplicate": {"TestDuplicate", "TestDuplicate/same", "TestDuplicate/same#01", "TestDuplicate/same#01#01", "TestDuplicate/#00"},
	// TestSlash/a/b, TestSlash/a, TestSlash/a/b#01
	"TestSlash": {"TestSlash", "TestSlash/a/b", "TestSlash/a", "TestSlash/a/b#01"},
	// TestSlashReversed/a, TestSlashReversed/a/b, TestSlashReversed/a/b#01
	"TestSlashReversed": {"TestSlashReversed", "TestSlashReversed/a", "TestSlashReversed/a/b", "TestSlashReversed/a/b#01"},
	// TestCrossPoison/a, TestCrossPoison/a/b from the loop, TestCrossPoison/a/b#01 from the literal
	"TestCrossPoison": {"TestCrossPoison", "TestCrossPoison/a",
		"?TestCrossPoison/a\t{cross}\ta loop decides how often it runs: n",
		"?TestCrossPoison\t{crossed}\ta refused subtest may have taken its name: \"a/b\""},
	// TestEmptyElement//b, TestEmptyElement//b/c, TestEmptyElement/a/, TestEmptyElement/a/#01
	"TestEmptyElement": {"TestEmptyElement", "TestEmptyElement//b", "TestEmptyElement//b/c",
		"TestEmptyElement/a/", "TestEmptyElement/a/#01"},
	// TestNumberSuffix/n, TestNumberSuffix/n#01, TestNumberSuffix/n#+1#01
	"TestNumberSuffix": {"TestNumberSuffix", "TestNumberSuffix/n", "TestNumberSuffix/n#01", "TestNumberSuffix/n#+1#01"},
	// TestSpace/two_words_and_a_bell\a
	"TestSpace": {"TestSpace", `TestSpace/two_words_and_a_bell\a`},
	// TestConstants/chat_1, TestConstants/named_elsewhere
	"TestConstants": {"TestConstants", "TestConstants/chat_1", "TestConstants/named_elsewhere"},
	// TestHelper/from_a_helper, TestHelper/from_a_helper#01, TestHelper/from_another_package, TestHelper/from_a_method
	"TestHelper": {"TestHelper", "TestHelper/from_a_helper", "TestHelper/from_a_helper#01",
		"TestHelper/from_another_package", "TestHelper/from_a_method"},
	// TestOtherMethod, which registers nothing
	"TestOtherMethod": {"TestOtherMethod"},
	// TestInterface/from_an_interface, which this program cannot name: rig and other both have cases
	"TestInterface": {"TestInterface",
		"?TestInterface\t{interface}\tan interface method that can register subtests is called: cases"},
	// TestAlias/through_another_name
	"TestAlias": {"TestAlias", "TestAlias/through_another_name"},
	// TestClosure/in_a_closure, TestClosure/sub, TestClosure/sub/in_a_closure
	"TestClosure": {"TestClosure", "TestClosure/in_a_closure", "TestClosure/sub", "TestClosure/sub/in_a_closure"},
	// TestCondition/always; the short run would also report TestCondition/short
	"TestCondition": {"TestCondition",
		"?TestCondition\t{condition}\ta condition decides whether it runs: \"short\"",
		"TestCondition/always"},
	// TestShadow/a_subtest, where another t holds no test
	"TestShadow": {"TestShadow", "TestShadow/a_subtest"},
	// TestField/held_in_a_field, whose *testing.T comes out of a field
	"TestField": {"TestField",
		"?TestField\t{field}\tthe test that r.t belongs to is not known: \"held in a field\""},
	// TestNamedBody/named, TestNamedBody/from_a_value
	"TestNamedBody": {"TestNamedBody", "TestNamedBody/named", "TestNamedBody/from_a_value"},
	// TestLoop/x, TestLoop/x/inner, TestLoop/y, TestLoop/y/inner, TestLoop/twice, TestLoop/twice#01, TestLoop/twice#02
	"TestLoop": {"TestLoop",
		"?TestLoop\t{loop}\ta loop decides how often it runs: name",
		"?TestLoop\t{in loop}\tthe subtest around it is refused: \"inner\"",
		"?TestLoop\t{constant in loop}\ta loop decides how often it runs: \"twice\"",
		"?TestLoop\t{after loop}\ta refused subtest may have taken its name: \"twice\""},
	// TestVariable/chosen
	"TestVariable": {"TestVariable", "?TestVariable\t{variable}\tits name is not a constant: name"},
	// TestLiteralValue/first_kind, TestLiteralValue/second_kind
	"TestLiteralValue": {"TestLiteralValue",
		"?TestLiteralValue\t{literal value}\tthe caller of a function value decides whether it runs: kind"},
	// TestFunctionValue/from_a_row
	"TestFunctionValue": {"TestFunctionValue",
		"?TestFunctionValue\t{function value}\ta loop decides how often it runs: \"from a row\""},
	// TestRecursion/level, TestRecursion/level/level, TestRecursion/level/level/level
	"TestRecursion": {"TestRecursion", "TestRecursion/level",
		"?TestRecursion/level\t{recursion}\ta function that can register subtests calls itself: down"},
	// TestExternal/in_the_external_package, of the external test package
	"TestExternal": {"TestExternal", "TestExternal/in_the_external_package"},
	// FuzzSeeds, FuzzSeeds/seed#0
	"FuzzSeeds": {"FuzzSeeds", "?FuzzSeeds\t{fuzz}\tits seed corpus names its subtests: FuzzSeeds"},
	// Example, which states its output
	"Example": {"Example"},
	// no test calls rig.cases or unreached, so the names they register are unknown
	"": {"?\t{interface body}\tno test that this program follows reaches it: \"from an interface\"",
		"?\t{unreached}\tno test that this program follows reaches it: \"no test calls this\""},
	// TestMain is no test, Testing is no test, and neither BenchmarkNothing nor Example_noOutput runs
	"TestMain": nil, "Testing": nil, "BenchmarkNothing": nil, "Example_noOutput": nil,
}

func TestNames(t *testing.T) {
	dir := checkout(t)
	got := scan(t, false, filepath.Join(dir, "names"))
	claimed := 0
	for test, want := range cases {
		t.Run(test, func(t *testing.T) {
			var lines []string
			for _, line := range got {
				name, _, _ := strings.Cut(strings.TrimPrefix(line, "?"), "\t")
				if name == test || strings.HasPrefix(name, test+"/") {
					lines = append(lines, line)
				}
			}
			claimed += len(lines)
			for i := range want {
				want[i] = marked(dir, want[i])
			}
			if !slices.Equal(lines, want) {
				t.Errorf("the lines of %s are\n\t%s\nwant\n\t%s", test,
					strings.Join(lines, "\n\t"), strings.Join(want, "\n\t"))
			}
		})
	}
	if claimed != len(got) {
		t.Errorf("the cases claim %d of the %d lines printed:\n%s", claimed, len(got), strings.Join(got, "\n"))
	}
}

func TestJSON(t *testing.T) {
	dir := checkout(t)
	names := filepath.Join(dir, "names")
	got := scan(t, true, names)
	for _, want := range []string{
		`{"dir":` + strconv.Quote(names) + `,"name":"TestSiblings/first"}`,
		`{"dir":` + strconv.Quote(names) + `,"parent":"TestVariable","where":` +
			strconv.Quote(strings.TrimSuffix(marked(dir, "{variable}"), "\t")) +
			`,"reason":"its name is not a constant: name"}`,
	} {
		if !slices.Contains(got, want) {
			t.Errorf("no line\n\t%s\nin\n%s", want, strings.Join(got, "\n"))
		}
	}
}

func TestADirectoryThatCannotBeReadIsNamedAndTheRestPrint(t *testing.T) {
	dir := checkout(t)
	writeFile(t, filepath.Join(dir, "broken/broken_test.go"),
		"package broken\n\nimport \"testing\"\n\nfunc TestBroken(t *testing.T) { missing() }\n")
	for name, bad := range map[string]string{
		"a package that does not type-check": filepath.Join(dir, "broken"),
		"a directory that does not exist":    filepath.Join(dir, "absent"),
		"a directory with no Go file":        dir,
		"a directory in no module":           t.TempDir(),
	} {
		t.Run(name, func(t *testing.T) {
			var out, errs strings.Builder
			err := run(&out, &errs, false, []string{bad, filepath.Join(dir, "names")})
			if err == nil || !strings.Contains(errs.String(), bad) {
				t.Errorf("run = %v and wrote %q, want an error naming %s", err, errs.String(), bad)
			}
			if !strings.Contains(out.String(), "\tTestSiblings/first\n") {
				t.Errorf("the directory that can be read printed\n%s", out.String())
			}
		})
	}
}

func checkout(t *testing.T) string {
	t.Helper()
	dir, cache := t.TempDir(), t.TempDir()
	for name, value := range map[string]string{
		"GOWORK": "off", "GOFLAGS": "", "GOPROXY": "off", "GOTOOLCHAIN": "local", "GOENV": "off",
		"GOCACHE": filepath.Join(cache, "build"), "GOPATH": filepath.Join(cache, "path"),
	} {
		t.Setenv(name, value)
	}
	for name, text := range fixture {
		writeFile(t, filepath.Join(dir, name), text)
	}
	return dir
}

func writeFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// marked replaces {a marker} with the file and line of the line that ends in that comment.
func marked(dir, want string) string {
	before, rest, found := strings.Cut(want, "{")
	marker, after, closed := strings.Cut(rest, "}")
	if !found || !closed {
		return want
	}
	for i, line := range strings.Split(fixture[testFile], "\n") {
		if strings.HasSuffix(line, "// "+marker) {
			return before + filepath.Join(dir, testFile) + ":" + strconv.Itoa(i+1) + after
		}
	}
	return want + " (no line ends in // " + marker + ")"
}

func scan(t *testing.T, asJSON bool, dir string) []string {
	t.Helper()
	var out, errs strings.Builder
	if err := run(&out, &errs, asJSON, []string{dir}); err != nil {
		t.Fatalf("run(%s) = %v, want no error; it wrote\n%s", dir, err, errs.String())
	}
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if !asJSON {
		for i := range lines {
			lines[i] = strings.TrimPrefix(lines[i], dir+"\t")
		}
	}
	return lines
}
