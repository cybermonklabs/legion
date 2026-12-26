package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/testkeys/internal/golist"
	"github.com/sjawhar/legion/tools/testkeys/internal/keys"
)

const subPath = "example.com/sub"

// subBinary is what the go command lists for a test of a package of one source and one test file.
func subBinary() *golist.Binary {
	own := &golist.Package{ID: subPath + " [" + subPath + ".test]", Path: subPath, Dir: "/r/pkg/sub", Own: true,
		GoFiles: []string{"/r/pkg/sub/sub.go", "/r/pkg/sub/sub_test.go"}}
	return &golist.Binary{Tests: []*golist.Package{own}, Packages: []*golist.Package{own}}
}

// unkeyed is why Bazel's build of the test's own package cannot be keyed, and empty where it can.
func unkeyed(view *bazelView, bin *golist.Binary) string {
	view.mark(bin, view.mismatches("/r", bin))
	return bin.Tests[0].Unknown
}

// A library of this repository names a group of sources and not its files. What a group holds is
// read, and what the graph does not show leaves the package with no key and is named, because a
// source that dropped out of sight would leave a key that says nothing of it.
func TestAGroupOfSourcesIsReadToItsFilesOrNamed(t *testing.T) {
	test := aRule("//pkg/sub:sub_test_inner", "go_test_binary", attrs{"srcs": []string{"//pkg/sub:sub_test.go"}, "embed": []string{"//pkg/sub:sub"}})
	library := aRule("//pkg/sub:sub", "go_library", attrs{"srcs": []string{"//pkg/sub:group"}, "importpath": subPath})
	for name, c := range map[string]struct {
		groups []fixtureRule
		reason string
	}{
		"a group of files":   {[]fixtureRule{aRule("//pkg/sub:group", "filegroup", attrs{"srcs": []string{"//pkg/sub:sub.go"}})}, ""},
		"a group of a group": {[]fixtureRule{aRule("//pkg/sub:group", "filegroup", attrs{"srcs": []string{"//pkg/sub:inner"}}), aRule("//pkg/sub:inner", "filegroup", attrs{"srcs": []string{"//pkg/sub:sub.go"}})}, ""},
		"a group that takes another rule's output group": {[]fixtureRule{aRule("//pkg/sub:group", "filegroup", attrs{"srcs": []string{"//pkg/sub:sub.go"}, "output_group": "patched"})}, "pkg/sub/group"},
		"a group beside its file that shows nothing":     {[]fixtureRule{aRule("//pkg/sub:group", "filegroup", attrs{"srcs": []string{"//pkg/sub:sub.go", "//pkg/sub:empty"}}), aRule("//pkg/sub:empty", "filegroup", attrs{"srcs": []string{}})}, "pkg/sub/empty"},
		"a group with a source of another rule":          {[]fixtureRule{aRule("//pkg/sub:group", "filegroup", attrs{"srcs": []string{"//pkg/sub:sub.go", "//pkg/sub:made"}}), aRule("//pkg/sub:made", "genrule", attrs{})}, "pkg/sub/made"},
		"a group the output does not hold":               {nil, "pkg/sub/group"},
	} {
		t.Run(name, func(t *testing.T) {
			reason := unkeyed(viewOfRules(t, append([]fixtureRule{library, test}, c.groups...)...), subBinary())
			if c.reason == "" && reason != "" || !strings.Contains(reason, c.reason) {
				t.Fatalf("the package has no key because %q, want a reason that holds %q", reason, c.reason)
			}
		})
	}
}

// A Go test rule need not name the path of its package: one with only an external test package names
// neither importpath nor embed, as 98 go_test rules of this repository do.
func TestATestRuleThatNamesNoPathIsTheTestsOwnPackage(t *testing.T) {
	view := viewOfRules(t,
		aRule("//pkg/sub:sub", "go_library", attrs{"srcs": []string{"//pkg/sub:sub.go"}, "importpath": subPath}),
		aRule("//pkg/sub:sub_test_inner", "go_test_binary", attrs{"srcs": []string{"//pkg/sub:sub_test.go"}, "deps": []string{"//pkg/sub:sub"}}))
	library := &golist.Package{ID: subPath, Path: subPath, Dir: "/r/pkg/sub", Own: true, GoFiles: []string{"/r/pkg/sub/sub.go"}}
	external := &golist.Package{ID: subPath + "_test [" + subPath + ".test]", Path: subPath + "_test", Dir: "/r/pkg/sub", Own: true, GoFiles: []string{"/r/pkg/sub/sub_test.go"}}
	bin := &golist.Binary{Tests: []*golist.Package{external}, Packages: []*golist.Package{library, external}}
	if differ := view.mismatches("/r", bin); len(differ) != 0 {
		t.Fatalf("Bazel builds the packages otherwise than the go command lists them: %v", differ)
	}
}

// A graph holds a library once for each configuration it is built in. The one that counts is the
// one the test binary links, whose edges say which it is.
func TestTheLibraryOfTheTestsOwnConfigurationIsRead(t *testing.T) {
	test := attrs{"srcs": []string{"//pkg/sub:sub_test.go"}, "embed": []string{"//pkg/sub:sub"}, "race": "on"}
	ours := attrs{"srcs": []string{"//pkg/sub:sub.go"}, "importpath": subPath, "x_defs": map[string]string{subPath + ".Mode": "race"}}
	other := attrs{"srcs": []string{"//pkg/sub:other.go"}, "importpath": subPath, "x_defs": map[string]string{subPath + ".Mode": "plain"}}
	for _, order := range [][]fixtureRule{
		{aRule("//pkg/sub:sub", "go_library", ours).in(2), aRule("//pkg/sub:sub", "go_library", other)},
		{aRule("//pkg/sub:sub", "go_library", other), aRule("//pkg/sub:sub", "go_library", ours).in(2)},
	} {
		view := viewOfRules(t, append(order, aRule("//pkg/sub:sub_test_inner", "go_test_binary", test).in(2))...)
		if reason := unkeyed(view, subBinary()); reason != "" {
			t.Errorf("the package has no key because %s, and the test links the library of its own configuration", reason)
		}
		if want := []string{"x_def " + subPath + ".Mode=race"}; !slices.Equal(view.settings, want) || !view.race {
			t.Errorf("the settings are %v (race: %t), want %v and the race detector", view.settings, view.race, want)
		}
	}
}

func TestATargetThatTheGraphDoesNotTellApartIsRefusedByName(t *testing.T) {
	binary := aRule("//pkg/sub:sub_test_inner", "go_test_binary", attrs{"srcs": []string{"//pkg/sub:sub_test.go"}})
	public := aRule(target, "sh_test", attrs{"data": []string{target + "_inner"}})
	for name, c := range map[string]struct {
		rules []fixtureRule
		want  string
	}{
		"the target in two configurations": {[]fixtureRule{binary, public.in(2)}, "holds " + target + " in 2 configurations"},
		"a target that runs two binaries": {[]fixtureRule{
			aRule("//pkg/sub:sub_test_inner", "filegroup", attrs{"srcs": []string{"//pkg/sub:one", "//pkg/sub:two"}}),
			aRule("//pkg/sub:one", "go_test_binary", attrs{}), aRule("//pkg/sub:two", "go_test_binary", attrs{}),
		}, "holds more than one Go test binary of " + target},
		"a target that runs no Go test": {[]fixtureRule{aRule("//pkg/sub:other", "go_library", attrs{})}, "holds no Go test binary of " + target},
	} {
		t.Run(name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "cquery.json")
			if err := os.WriteFile(file, []byte(cqueryOf(c.rules...)), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := readBazelCquery(file, target)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("the graph is read with the error %v, want one that holds %q", err, c.want)
			}
		})
	}
}

// The value of a link flag is in every key, so a change to it moves them all, and any flag that is
// not listed still leaves no key.
func TestALinkFlagJoinsTheKeyAndAnUnknownFlagIsRefused(t *testing.T) {
	read := func(flags ...string) *bazelRun {
		t.Helper()
		bep := filepath.Join(t.TempDir(), "bep.json")
		if err := os.WriteFile(bep, []byte(strings.Join(commandEvents(nil, flags), "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		run, err := readBEP(bep, target)
		if err != nil {
			t.Fatal(err)
		}
		return run
	}
	const link = "--@@rules_go+//go/config:gc_linkopts=[-extldflags, -nostdlib++]"
	if got := read(link); got.unknown != "" || !slices.Equal(got.options, []string{"bazel flag " + link}) {
		t.Errorf("%s gives the settings %v, refused because %q", link, got.options, got.unknown)
	}
	for _, flag := range []string{"--@@rules_go+//go/config:gc_linkopts_of_another_kind=x", "--@@rules_go+//go/config:gc_goopts=[-N]", "--//bazel/go:record=true"} {
		if got := read(link, flag); !strings.Contains(got.unknown, flag) {
			t.Errorf("%s is refused because %q, want it refused by name", flag, got.unknown)
		}
	}
}

// A report whose every test has no key says so and why before anything else, since a count alone
// reads like any other number.
func TestAReportWithNoKeyAtAllSaysSoFirst(t *testing.T) {
	first := func(r *report) string {
		t.Helper()
		for _, line := range strings.Split(r.markdown(), "\n") {
			if strings.HasPrefix(line, "|") || strings.HasPrefix(line, "**") {
				return line
			}
		}
		t.Fatal("the report holds no table and no statement")
		return ""
	}
	none := []keys.TestKey{{Name: "TestA", Unknown: "a | b"}, {Name: "TestB", Unknown: "a | b"}, {Name: "TestC", Unknown: "c"}}
	const said = "| **No test has a key, so none could be reused:** "
	if got, want := first(&report{target: target, keys: &keys.Result{Tests: none}}), said+`a \| b (and 1 more reason, below) | 3 |`; got != want {
		t.Errorf("the table starts with\n%s\nand not\n%s", got, want)
	}
	if got := first(&report{target: target, keys: &keys.Result{}}); !strings.HasPrefix(got, said+"the binary holds no test") {
		t.Errorf("the table of a binary with no test starts with\n%s", got)
	}
	some := append(slices.Clone(none), keys.TestKey{Name: "TestD", Key: "d"})
	if got, want := first(&report{target: target, keys: &keys.Result{Tests: some}}), "| Tests with no key (not reusable) | 3 |"; got != want {
		t.Errorf("the table of a target with one keyed test starts with\n%s\nand not\n%s", got, want)
	}
	if got := first(&report{target: target, err: os.ErrNotExist}); !strings.HasPrefix(got, "**No test has a key, so none could be reused:** file does not exist") {
		t.Errorf("the report of a build that could not be read starts with\n%s", got)
	}
}
