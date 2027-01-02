package main

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/incremental/gotests/steps"
)

// wrapper.sh leaves out tests only where nothing else chooses them, so a target that chooses its tests otherwise runs whole.
func TestATargetThatChoosesItsTestsOtherwiseRunsWhole(t *testing.T) {
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"setup.sh", "wrapper.sh", "app/bus_inner", "-test.paniconexit0"}, ""},
		{[]string{"setup.sh", "wrapper.sh", "--shard", "0", "2", "app/bus_inner"}, ""},
		{[]string{"setup.sh", "wrapper.sh", "app/bus_inner", "-test.skip", "^(TestA|TestB)$"}, ""},
		{[]string{"setup.sh", "wrapper.sh", "app/bus_inner", "-test.skip=^(TestA)$"}, ""},
		{[]string{"setup.sh", "wrapper.sh", "--check", "check.sh", "app/bus_inner"}, "its check reads the tests that ran"},
		{[]string{"setup.sh", "wrapper.sh", "--tagged", "tagged", "smoke", "app", "app/bus_inner"}, "it runs the tests of a tag"},
		{[]string{"setup.sh", "wrapper.sh", "app/bus_inner", "-test.run", "^TestA$"}, "its tests are chosen by name"},
		{[]string{"setup.sh", "wrapper.sh", "app/bus_inner", "-test.skip", "^TestA"}, "its own -test.skip is no list of names"},
		{[]string{"setup.sh", "wrapper.sh", "app/bus_inner", "-test.skip=^(A)$", "-test.skip=^(B)$"}, "it has more than one -test.skip"},
	} {
		if got := whole(c.args); got != c.want {
			t.Errorf("%q: %q, want %q", c.args, got, c.want)
		}
	}
	got := targetOf(&steps.Answer{Starts: []string{"setup.sh", "wrapper.sh", "--check", "check.sh", "app/bus_inner"}, Lists: []string{"-pkgname", "app/bus"}}, "", nil, map[string][]string{"app/bus": {"TestA"}})
	if got.Whole != "its check reads the tests that ran" {
		t.Errorf("the target says %q of why it runs whole", got.Whole)
	}
}

// The same patterns as go test has to choose the same tests: what is below a test stands behind a slash, and brackets hold both signs back.
func TestTheArgumentsChooseWhatGoTestChooses(t *testing.T) {
	all := []string{"TestA", "TestAB", "TestB", "ExampleC"}
	for _, c := range []struct {
		name string
		args []string
		want []string
	}{
		{"nothing is said", []string{"setup.sh", "app/bus_test"}, all},
		{"an empty pattern", []string{"-test.run="}, all},
		{"a part of a name", []string{"-test.run", "A"}, []string{"TestA", "TestAB"}},
		{"a whole name", []string{"-test.run=^TestA$"}, []string{"TestA"}},
		{"one of two", []string{"-test.run", "^TestB$|^ExampleC$"}, []string{"TestB", "ExampleC"}},
		{"one of two in brackets", []string{"-test.run", "^(TestB|ExampleC)$"}, []string{"TestB", "ExampleC"}},
		{"what is below a test, or another test", []string{"-test.run", "^TestA$/one|^TestB$"}, []string{"TestA", "TestB"}},
		{"a slash among signs", []string{"-test.run", "^Test[/A]$"}, []string{"TestA"}},
		{"without one", []string{"-test.skip", "^TestA$"}, []string{"TestAB", "TestB", "ExampleC"}},
		{"without what is below one", []string{"-test.skip", "^TestA$/one"}, all},
		{"some without one of them", []string{"-test.run=Test", "-test.skip=B$", "-test.v", "-test.paniconexit0", "-test.timeout=5s"}, []string{"TestA"}},
		{"a shard counts as the whole", []string{"--shard", "2", "5", "-test.run", "B"}, []string{"TestAB", "TestB"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := targetOf(&steps.Answer{Starts: c.args, Lists: []string{"-pkgname", "app/bus"}}, "", nil, map[string][]string{"app/bus": all})
			var want []string
			for _, test := range c.want {
				want = append(want, "app/bus "+test)
			}
			if got.Unknown != "" || !slices.Equal(got.Tests, want) {
				t.Errorf("%q chooses %q (%s), want %q", c.args, got.Tests, got.Unknown, want)
			}
		})
	}
}

func TestATargetThatNobodyCanReadSaysWhy(t *testing.T) {
	tests := map[string][]string{"app/bus": {"TestA"}, "app/bus[race,tags=testhooks]": {"TestA"}}
	for _, c := range []struct {
		name          string
		starts, lists []string
		says          string
	}{
		{"another flag", []string{"-test.short"}, []string{"-pkgname", "app/bus"}, "the recorded run did not"},
		{"no pattern", []string{"-test.run", "("}, []string{"-pkgname", "app/bus"}, "nobody can read"},
		{"a flag without its value", []string{"-test.run"}, []string{"-pkgname", "app/bus"}, "no value"},
		{"no package", nil, []string{"gentestmain"}, "of which package"},
		{"a package that nobody listed", nil, []string{"-pkgname", "app/kv"}, "app/kv"},
		{"tags that nobody listed", nil, []string{"-tags", "testhooks", "-pkgname", "app/bus"}, "app/bus[tags=testhooks]"},
	} {
		got := targetOf(&steps.Answer{Starts: c.starts, Lists: c.lists}, "", nil, tests)
		if !strings.Contains(got.Unknown, c.says) || len(got.Tests) > 0 || got.Built != "" {
			t.Errorf("%s: it is %+v, and does not say %q", c.name, got, c.says)
		}
	}
	race := targetOf(&steps.Answer{Lists: []string{"-tags", "testhooks,race", "-pkgname", "app/bus"}}, "", nil, tests)
	if want := []string{"app/bus[race,tags=testhooks] TestA"}; !slices.Equal(race.Tests, want) {
		t.Errorf("with the race detector and a tag it runs %q (%s), want %q", race.Tests, race.Unknown, want)
	}
}

func TestThePackagesToListStandWithTheirOptions(t *testing.T) {
	got := programs(map[string]*steps.Answer{
		"//a:one":   {Lists: []string{"-tags", "testhooks", "-pkgname", "m/a"}},
		"//a:two":   {Lists: []string{"-tags", "testhooks", "-pkgname", "m/a"}},
		"//a:three": {Lists: []string{"-tags", "testhooks,race", "-pkgname", "m/a"}},
		"//b:one":   {Lists: []string{"-tags", "testhooks", "-pkgname", "m/b"}},
		"//c:one":   {Lists: []string{"-pkgname", "m/c"}},
		"//d:one":   {Lists: []string{"gentestmain"}},
	})
	want := map[string][]string{"-tags=testhooks": {"m/a", "m/b"}, "-race -tags=testhooks": {"m/a"}, "": {"m/c"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the packages are %q, want %q", got, want)
	}
}

func TestBuiltIsAnotherOneWhereAnythingIsThatNoRecordShows(t *testing.T) {
	tests := map[string][]string{"app": {"TestA"}}
	is := func(a steps.Answer, environment string, settings ...string) string {
		a.Lists = []string{"-pkgname", "app"}
		return targetOf(&a, environment, settings, tests).Built
	}
	was := is(steps.Answer{Steps: "s", Data: "d", Files: []string{"words.txt"}}, "HOME", "one", "two")
	for name, now := range map[string]string{
		"another step":     is(steps.Answer{Steps: "t", Data: "d", Files: []string{"words.txt"}}, "HOME", "one", "two"),
		"another variable": is(steps.Answer{Steps: "s", Data: "d", Files: []string{"words.txt"}}, "PATH", "one", "two"),
		"another setting":  is(steps.Answer{Steps: "s", Data: "d", Files: []string{"words.txt"}}, "HOME", "one"),
		"another file":     is(steps.Answer{Steps: "s", Data: "d"}, "HOME", "one", "two"),
	} {
		if now == was {
			t.Errorf("%s does not count", name)
		}
	}
	if is(steps.Answer{Steps: "s", Data: "e", Files: []string{"words.txt"}}, "HOME", "one", "two") != was {
		t.Error("what a file holds counts, though the record of each test that read it says so")
	}
}

func TestTheTestsOfAProgramAreThoseOfAllItsProcesses(t *testing.T) {
	got := testsIn("app/bus[tags=x] TestA: TestA TestB\nmaker app/bus[tags=x]: TestMakes\napp/kv TestC: TestC\n")
	want := map[string][]string{"app/bus[tags=x]": {"TestA", "TestB", "TestMakes"}, "app/kv": {"TestC"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the programs have %q, want %q", got, want)
	}
}
