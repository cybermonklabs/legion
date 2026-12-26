package main

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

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
	"names/names_test.go": `package names

import (
	"fmt"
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

func TestSpace(t *testing.T) {
	t.Run("two words\tand a bell\a", func(t *testing.T) {})
}

func TestConstants(t *testing.T) {
	t.Run(string(chat)+" 1", func(t *testing.T) {})
	t.Run(helper.Name, func(t *testing.T) {})
}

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

func TestHelper(t *testing.T) {
	cases(t)
	cases(t)
	helper.Cases(t)
	rig{}.cases(t)
}

func cases(t *testing.T) {
	t.Run("from a helper", func(t *testing.T) {})
}

type rig struct{ t *testing.T }

func (rig) cases(t *testing.T) {
	t.Run("from a method", func(t *testing.T) {})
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
	t.Run("named", nothing) // named body
}

func nothing(t *testing.T) {}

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
	down(t)
}

func down(t *testing.T) { up(t) }

func up(t *testing.T) {
	t.Run("level", func(t *testing.T) {
		down(t) // recursion
	})
}

func FuzzSeeds(f *testing.F) { // fuzz
	f.Add("a")
	f.Fuzz(func(t *testing.T, s string) {})
}

func BenchmarkNothing(b *testing.B) {}

func Testlower(t *testing.T) {}

func Example() {
	fmt.Println("checked")
	// Output: checked
}

func Example_noOutput() {}

func unreached(t *testing.T) {
	t.Run("no test calls this", func(t *testing.T) {}) // unreached
}
`,
	"names/external_test.go": `package names_test

import "testing"

func TestExternal(t *testing.T) {
	t.Run("in the external package", func(t *testing.T) {})
}
`,
}

const around = "the subtest around it is refused: "

var cases = map[string][]string{
	"TestSiblings":    {"TestSiblings", "TestSiblings/first", "TestSiblings/second"},
	"TestNested":      {"TestNested", "TestNested/outer", "TestNested/outer/inner"},
	"TestDuplicate":   {"TestDuplicate", "TestDuplicate/same", "TestDuplicate/same#01", "TestDuplicate/same#01#01", "TestDuplicate/#00"},
	"TestSlash":       {"TestSlash", "TestSlash/a/b", "TestSlash/a", "TestSlash/a/b#01"},
	"TestSpace":       {"TestSpace", `TestSpace/two_words_and_a_bell\a`},
	"TestConstants":   {"TestConstants", "TestConstants/chat_1", "TestConstants/named_elsewhere"},
	"TestHelper":      {"TestHelper", "TestHelper/from_a_helper", "TestHelper/from_a_helper#01", "TestHelper/from_another_package", "TestHelper/from_a_method"},
	"TestOtherMethod": {"TestOtherMethod"},
	"TestClosure":     {"TestClosure", "TestClosure/in_a_closure", "TestClosure/sub", "TestClosure/sub/in_a_closure"},
	"TestShadow":      {"TestShadow", "TestShadow/a_subtest"},
	"TestExternal":    {"TestExternal", "TestExternal/in_the_external_package"},
	"Testlower":       nil,
	"Benchmark":       nil,
	"Example":         {"Example"},
	"TestLoop": {
		"TestLoop",
		"?TestLoop\t{loop}\ta loop decides how often it runs: name",
		"?TestLoop\t{in loop}\t" + around + `"inner"`,
		"?TestLoop\t{constant in loop}\ta loop decides how often it runs: \"twice\"",
		"?TestLoop\t{after loop}\ta refused subtest may have taken its name: \"twice\"",
	},
	"TestVariable": {"TestVariable", "?TestVariable\t{variable}\tits name is not a constant: name"},
	"TestInterface": {
		"TestInterface",
		"?TestInterface\t{interface}\tan interface method that can register subtests is called: cases",
	},
	"TestCondition": {
		"TestCondition",
		"?TestCondition\t{condition}\ta condition decides whether it runs: \"short\"",
		"TestCondition/always",
	},
	"TestField": {
		"TestField",
		"?TestField\t{field}\tthe test that r.t belongs to is not known: \"held in a field\"",
	},
	"TestNamedBody": {
		"TestNamedBody",
		"?TestNamedBody\t{named body}\tits body is not a function literal: \"named\"",
	},
	"TestLiteralValue": {
		"TestLiteralValue",
		"?TestLiteralValue\t{literal value}\tthe caller of a function value decides whether it runs: kind",
	},
	"TestFunctionValue": {
		"TestFunctionValue",
		"?TestFunctionValue\t{function value}\ta loop decides how often it runs: \"from a row\"",
	},
	"TestRecursion": {
		"TestRecursion",
		"TestRecursion/level",
		"?TestRecursion/level\t{recursion}\ta function that can register subtests calls itself: down",
	},
	"FuzzSeeds": {"FuzzSeeds", "?FuzzSeeds\t{fuzz}\tits seed corpus names its subtests: FuzzSeeds"},
	"\t":        {"?\t{unreached}\tno test that this program follows reaches it: \"no test calls this\""},
}

func TestNames(t *testing.T) {
	dir := checkout(t)
	got := scan(t, false, filepath.Join(dir, "names"))
	claimed := 0
	for test, want := range cases {
		t.Run(test, func(t *testing.T) {
			var lines []string
			for _, line := range got {
				if strings.HasPrefix(strings.TrimPrefix(line, "?"), test) {
					lines = append(lines, line)
				}
			}
			claimed += len(lines)
			for i := range want {
				want[i] = mark(dir, want[i])
			}
			if !slices.Equal(lines, want) {
				t.Errorf("the lines are\n\t%s\nwant\n\t%s", strings.Join(lines, "\n\t"), strings.Join(want, "\n\t"))
			}
		})
	}
	if claimed != len(got) {
		t.Errorf("the cases cover %d of the %d lines:\n%s", claimed, len(got), strings.Join(got, "\n"))
	}
}

func TestJSON(t *testing.T) {
	dir := checkout(t)
	names := filepath.Join(dir, "names")
	got := scan(t, true, names)
	for _, want := range []string{
		`{"dir":` + strconv.Quote(names) + `,"name":"TestSiblings/first"}`,
		`{"dir":` + strconv.Quote(names) + `,"parent":"TestVariable","where":` + strconv.Quote(mark(dir, "{variable}")) +
			`,"reason":"its name is not a constant: name"}`,
	} {
		if !slices.Contains(got, want) {
			t.Errorf("no line %s in\n%s", want, strings.Join(got, "\n"))
		}
	}
}

func TestADirectoryThatCannotBeReadFailsAndTheOthersPrint(t *testing.T) {
	dir := checkout(t)
	write(t, filepath.Join(dir, "broken/broken_test.go"), "package broken\n\nimport \"testing\"\n\nfunc TestBroken(t *testing.T) { missing() }\n")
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
				t.Errorf("run = %v with the error output %q, want an error and the name of %s", err, errs.String(), bad)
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
		write(t, filepath.Join(dir, name), text)
	}
	return dir
}

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func mark(dir, want string) string {
	before, rest, found := strings.Cut(want, "{")
	name, after, closed := strings.Cut(rest, "}")
	if !found || !closed {
		return want
	}
	for i, line := range strings.Split(fixture["names/names_test.go"], "\n") {
		if strings.HasSuffix(line, "// "+name) {
			return before + filepath.Join(dir, "names/names_test.go") + ":" + strconv.Itoa(i+1) + after
		}
	}
	return want
}

func scan(t *testing.T, asJSON bool, dir string) []string {
	t.Helper()
	var out, errs strings.Builder
	if err := run(&out, &errs, asJSON, []string{dir}); err != nil {
		t.Fatalf("run(%s) = %v, want no error; the error output:\n%s", dir, err, errs.String())
	}
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if !asJSON {
		for i := range lines {
			lines[i] = strings.TrimPrefix(lines[i], dir+"\t")
		}
	}
	return lines
}
