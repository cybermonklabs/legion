package main

import (
	"os"
	"reflect"
	"strings"
	"testing"
)

func lineFinder(t *testing.T, path string) func(sub string, n int) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(data), "\n")
	return func(sub string, n int) int {
		count := 0
		for i, ln := range lines {
			if strings.Contains(ln, sub) {
				if count == n {
					return i + 1
				}
				count++
			}
		}
		t.Fatalf("substring %q occurrence %d not found in %s", sub, n, path)
		return 0
	}
}

func TestCensus(t *testing.T) {
	file := "testdata/census/a_test.go"
	ln := lineFinder(t, file)
	p := &program{cache: map[string]entry{}, matched: map[string]bool{}}
	got := p.answerFor(request{Label: "//census:census_test", Files: []string{file}, Arch: "amd64"})

	want := answer{
		Label: "//census:census_test",
		Files: []string{file},
		Subtests: []subtest{
			{Test: "TestNested", Path: []string{"outer"}, Name: "TestNested/outer", File: file, Line: ln(`t.Run("outer"`, 0)},
			{Test: "TestNested", Path: []string{"outer", "inner space"}, Name: "TestNested/outer/inner_space", File: file, Line: ln(`t.Run("inner space"`, 0)},
			{Test: "TestConst", Path: []string{"fromconst"}, Name: "TestConst/fromconst", File: file, Line: ln(`t.Run(subName`, 0)},
			{Test: "TestSiblings", Path: []string{"dup"}, Name: "TestSiblings/dup", File: file, Line: ln(`t.Run("dup"`, 0), Ambiguous: true},
			{Test: "TestSiblings", Path: []string{"dup"}, Name: "TestSiblings/dup", File: file, Line: ln(`t.Run("dup"`, 1), Ambiguous: true},
			{Test: "TestViaHelper", Path: []string{"helped"}, Name: "TestViaHelper/helped", File: file, Line: ln(`t.Run("helped"`, 0)},
			{Test: "TestSubSkip", Path: []string{"inner"}, Name: "TestSubSkip/inner", File: file, Line: ln(`t.Run("inner"`, 0)},
			{Test: "TestDeepSkip", Path: []string{"outer two"}, Name: "TestDeepSkip/outer_two", File: file, Line: ln(`t.Run("outer two"`, 0)},
			{Test: "TestDeepSkip", Path: []string{"outer two", "deep inner"}, Name: "TestDeepSkip/outer_two/deep_inner", File: file, Line: ln(`t.Run("deep inner"`, 0)},
			{Test: "TestSharedHelper", Path: []string{"one"}, Name: "TestSharedHelper/one", File: file, Line: ln(`t.Run("one"`, 0)},
			{Test: "TestSharedHelper", Path: []string{"two"}, Name: "TestSharedHelper/two", File: file, Line: ln(`t.Run("two"`, 0)},
		},
		Computed: []computed{
			{Test: "TestComputed", Path: []string{}, Expression: "row.name", File: file, Line: ln(`t.Run(row.name`, 0)},
			{Test: "TestComputedSkip", Path: []string{}, Expression: "row.name", File: file, Line: ln(`t.Run(row.name`, 1)},
		},
		Skips: []skipRow{
			{Test: "TestSkip", Name: "TestSkip", File: file, Line: ln(`t.Skip("needs COUNTED")`, 0),
				Expression: `os.Getenv("COUNTED") == ""`, Environment: []string{"COUNTED"}, EnvironmentExpressions: []string{}},
			{Test: "TestSubSkip", Name: "TestSubSkip/inner", File: file, Line: ln(`t.Skip("needs INNER")`, 0),
				Expression: `os.Getenv("INNER") == ""`, Environment: []string{"INNER"}, EnvironmentExpressions: []string{}},
			{Test: "TestDeepSkip", Name: "TestDeepSkip/outer_two/deep_inner", File: file, Line: ln(`t.Skip("always")`, 0),
				Environment: []string{}, EnvironmentExpressions: []string{}},
			{Test: "TestComputedSkip", Name: "", File: file, Line: ln(`t.Skip("computed")`, 0),
				Environment: []string{}, EnvironmentExpressions: []string{}},
			{Test: "TestSharedHelper", Name: "TestSharedHelper/one", File: file, Line: ln(`t.Skip("needs SHARED")`, 0),
				Expression: `os.Getenv("SHARED") == ""`, Environment: []string{"SHARED"}, EnvironmentExpressions: []string{}},
			{Test: "TestSharedHelper", Name: "TestSharedHelper/two", File: file, Line: ln(`t.Skip("needs SHARED")`, 0),
				Expression: `os.Getenv("SHARED") == ""`, Environment: []string{"SHARED"}, EnvironmentExpressions: []string{}},
		},
		Unknown: []string{},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("answer mismatch:\n got %#v\nwant %#v", got, want)
	}
}

func TestTagExclusion(t *testing.T) {
	p := &program{cache: map[string]entry{}, matched: map[string]bool{}}
	files := []string{"testdata/tagged/included_test.go", "testdata/tagged/excluded_test.go"}

	got := p.answerFor(request{Label: "//tagged:tagged_test", Files: files, Arch: "amd64"})
	wantFiles := []string{"testdata/tagged/included_test.go"}
	if !reflect.DeepEqual(got.Files, wantFiles) {
		t.Fatalf("Files = %v, want %v", got.Files, wantFiles)
	}
	if len(got.Subtests) != 1 || got.Subtests[0].Name != "TestIncluded/x" {
		t.Fatalf("Subtests = %+v, want only TestIncluded/x", got.Subtests)
	}

	got2 := p.answerFor(request{Label: "//tagged:tagged_test", Files: files, Arch: "amd64", Tags: []string{"special"}})
	if !reflect.DeepEqual(got2.Files, files) {
		t.Fatalf("tagged Files = %v, want %v", got2.Files, files)
	}
	var names []string
	for _, s := range got2.Subtests {
		names = append(names, s.Name)
	}
	wantNames := []string{"TestIncluded/x", "TestExcluded/y"}
	if !reflect.DeepEqual(names, wantNames) {
		t.Fatalf("tagged Subtests = %v, want %v", names, wantNames)
	}
}

func TestLocalEnvBinding(t *testing.T) {
	file := "testdata/binding/a_test.go"
	ln := lineFinder(t, file)
	p := &program{cache: map[string]entry{}, matched: map[string]bool{}}
	got := p.answerFor(request{Label: "//binding:binding_test", Files: []string{file}, Arch: "amd64"})

	skip := func(test, message, expression string, environment, expressions []string) skipRow {
		return skipRow{
			Test: test, Name: test, File: file, Line: ln(`t.Skip("`+message+`")`, 0),
			Expression: expression, Environment: environment, EnvironmentExpressions: expressions,
		}
	}
	none := []string{}
	want := []skipRow{
		skip("TestShort", "short", `databaseURL == ""`, []string{"DISPATCH_BENCH_DATABASE_URL"}, none),
		skip("TestVar", "var", `value == ""`, []string{"VAR"}, none),
		skip("TestLookup", "lookup", "!ok", []string{"LOOKUP"}, none),
		skip("TestWrapped", "wrapped", `value == ""`, []string{"WRAPPED"}, none),
		skip("TestConstName", "const name", `value == ""`, []string{"FROM_CONST"}, none),
		skip("TestComputedName", "computed name", `value == ""`, none, []string{"plain()"}),
		skip("TestPair", "pair", `second == ""`, []string{"SECOND"}, none),
		skip("TestIfInit", "if init", `value == ""`, []string{"IF_INIT"}, none),
		skip("TestSwitchInit", "switch init", `value == ""`, []string{"SWITCH_INIT"}, none),
		skip("TestAppended", "appended", `value == ""`, []string{"APPENDED"}, none),
		{Test: "TestSubtest", Name: "TestSubtest/inner", File: file, Line: ln(`t.Skip("subtest")`, 0),
			Expression: `value == ""`, Environment: []string{"SUBTEST"}, EnvironmentExpressions: none},
		skip("TestNoRead", "no read", `value == ""`, none, none),
		skip("TestReassigned", "reassigned", `value == ""`, none, none),
		skip("TestReassignedInBranch", "reassigned in a branch", `value == ""`, none, none),
		skip("TestDerived", "derived", `rows == 0`, none, none),
		skip("TestFunctionValue", "function value", `read("WRONG") == ""`, none, none),
		skip("TestOtherFunction", "other function, its own name", `local == ""`, none, none),
		skip("TestOtherFunction", "other function, its parameter", `value == ""`, none, none),
		skip("TestField", "field", `c.value == "" || c == (config{value: ""})`, none, none),
		skip("TestShadowedInCondition", "shadowed in the condition",
			`slices.ContainsFunc(nil, func(value string) bool { return value == "" })`, none, none),
		skip("TestShadowedByParameter", "shadowed by a parameter", `value == ""`, none, none),
		skip("TestShadowedByRange", "shadowed by a range", `value == ""`, none, none),
		skip("TestShadowedByLoop", "shadowed by a loop", `value == ""`, none, none),
		skip("TestShadowedByConst", "shadowed by a constant", `value == ""`, none, none),
		skip("TestShadowedByTypeSwitch", "shadowed by a type switch", `value == ""`, none, none),
		skip("TestShadowedByReceive", "shadowed by a receive", `value == ""`, none, none),
	}
	if !reflect.DeepEqual(got.Skips, want) {
		t.Fatalf("Skips mismatch:\n got %#v\nwant %#v", got.Skips, want)
	}
	if len(got.Unknown) != 0 {
		t.Fatalf("Unknown = %v, want none", got.Unknown)
	}
}

func TestMachineSkip(t *testing.T) {
	a, b, c := "testdata/machine/a_test.go", "testdata/machine/b_test.go", "testdata/machine/c_test.go"
	p := &program{cache: map[string]entry{}, matched: map[string]bool{}}
	got := p.answerFor(request{Label: "//machine:machine_test", Files: []string{a, b, c}, Arch: "amd64"})

	none := []string{}
	skip := func(test, name, file, why, expression string, environment []string) skipRow {
		return skipRow{
			Test: test, Name: name, File: file, Line: lineFinder(t, file)(`"`+why+`")`, 0),
			Expression: expression, Environment: environment, EnvironmentExpressions: none,
		}
	}
	want := []skipRow{
		skip("TestMarked", "TestMarked", a, "marked", `account == ""`, []string{"ACCOUNT"}),
		skip("TestMarkedSubtest", "TestMarkedSubtest/inner", a, "subtest", "os.Getuid() != 0", none),
		skip("TestMarkedInHelper", "TestMarkedInHelper", a, "helper", "os.Getuid() != 0", none),
		skip("TestRenamedImport", "TestRenamedImport", b, "renamed", "", none),
		skip("TestDotImport", "TestDotImport", c, "dot import", "", none),
	}
	if !reflect.DeepEqual(got.Skips, want) {
		t.Fatalf("Skips mismatch:\n got %#v\nwant %#v", got.Skips, want)
	}
	if len(got.Unknown) != 0 {
		t.Fatalf("Unknown = %v, want none", got.Unknown)
	}
}

func TestNoMatch(t *testing.T) {
	p := &program{cache: map[string]entry{}, matched: map[string]bool{}}
	got := p.answerFor(request{Label: "//tagged:only_excluded", Files: []string{"testdata/tagged/excluded_test.go"}, Arch: "amd64"})
	if len(got.Files) != 0 {
		t.Fatalf("Files = %v, want empty", got.Files)
	}
	if len(got.Unknown) == 0 {
		t.Fatal("Unknown is empty; want a no-match row")
	}
	if len(got.Subtests) != 0 || len(got.Computed) != 0 || len(got.Skips) != 0 {
		t.Fatalf("want no rows, got %+v", got)
	}
}

func TestTwoPackagesInOneRequest(t *testing.T) {
	p := &program{cache: map[string]entry{}, matched: map[string]bool{}}
	files := []string{"testdata/twopkg/a_test.go", "testdata/twopkg/b_test.go"}
	got := p.answerFor(request{Label: "//twopkg:twopkg_test", Files: files, Arch: "amd64"})
	var names []string
	for _, s := range got.Subtests {
		names = append(names, s.Name)
	}
	want := []string{
		"TestInternal/internal", "TestInternal/internal_helper",
		"TestExternal/external", "TestExternal/external_helper",
	}
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("Subtests = %v, want %v", names, want)
	}
	for _, s := range got.Subtests {
		wantFile := "testdata/twopkg/a_test.go"
		if strings.HasPrefix(s.Test, "TestExternal") {
			wantFile = "testdata/twopkg/b_test.go"
		}
		if s.File != wantFile {
			t.Errorf("%s declared in %s, want %s", s.Name, s.File, wantFile)
		}
	}
}

func TestRewrite(t *testing.T) {
	for _, tc := range []struct {
		in, want string
	}{
		{"inner space", "inner_space"},
		{"two  spaces", "two__spaces"},
		{"tab\tend", "tab_end"},
		{"bell\aend", `bell\aend`},
		{"plain", "plain"},
	} {
		if got := rewrite(tc.in); got != tc.want {
			t.Errorf("rewrite(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
