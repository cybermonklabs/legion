package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// repository is a checkout with two packages that a target reaches, one that it does not reach, and the setup of Bazel.
func repository(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for name, text := range map[string]string{
		"MODULE.bazel":         "bazel_dep(name = \"rules_go\")\nsingle_version_override(patches = [\"//patches:fix.patch\"])\n",
		".bazelrc":             "build --action_env=TAKEN\nbuild --downloader_config=conf/downloader.cfg\n",
		"conf/downloader.cfg":  "rewrite a b\n",
		"patches/BUILD.bazel":  "exports_files([\"fix.patch\"])\n",
		"patches/fix.patch":    "a patch\n",
		"rules/defs.bzl":       "def go_test(**kw): pass\n",
		"app/BUILD.bazel":      "go_test(name = \"t\", data = glob([\"testdata/**\"]))\n",
		"app/app_test.go":      "package app\n",
		"app/testdata/one.txt": "one\n",
		"app/sub/notes.txt":    "notes\n",
		"tool/BUILD.bazel":     "sh_binary(name = \"tool\", srcs = [\"tool.sh\"])\n",
		"tool/tool.sh":         "echo tool\n",
		"other/BUILD.bazel":    "filegroup(name = \"other\")\n",
		"other/other.txt":      "other\n",
	} {
		put(t, root, name, text)
	}
	if out, err := exec.Command("git", "-C", root, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	return root
}

func put(t *testing.T, root, name, text string) {
	t.Helper()
	at := filepath.Join(root, name)
	if err := errors.Join(os.MkdirAll(filepath.Dir(at), 0o755), os.WriteFile(at, []byte(text), 0o644)); err != nil {
		t.Fatal(err)
	}
}

// keptHere is the answer for one target that reaches app and tool, and whose steps hold the content of tool/tool.sh.
func keptHere(t *testing.T, root, flags string) *answer {
	t.Helper()
	whole, err := global(root, flags)
	if err != nil {
		t.Fatal(err)
	}
	fresh := map[string]said{"//app:t": {Built: "b", Lists: []string{"-pkgname", "m/app"}}, "//app:gofmt": {None: "no Go test"}}
	reached := map[string][]string{"//app:t": {"app", "tool"}, "//app:gofmt": {"app"}}
	a, err := keep(fresh, map[string][]string{"//app:t": {"tool/tool.sh"}}, reached, nil, root, whole)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// An answer holds until something that it rests on changes: a build file, a name of a file in a package that it reaches, a file whose content it
// holds, or what counts for all targets. An edit that it does not rest on leaves it as it was.
func TestAKeptAnswerHoldsUntilWhatItRestsOnChanges(t *testing.T) {
	labels := []string{"//app:t", "//app:gofmt"}
	for _, c := range []struct {
		name  string
		edit  func(t *testing.T, root string)
		flags string
		asks  []string
	}{
		{"nothing changes", func(*testing.T, string) {}, "--config=ci", nil},
		{"the code of the test", func(t *testing.T, root string) { put(t, root, "app/app_test.go", "package app // another\n") }, "--config=ci", nil},
		{"a file that a glob takes changes its content", func(t *testing.T, root string) { put(t, root, "app/testdata/one.txt", "two\n") }, "--config=ci", nil},
		{"a package that it does not reach", func(t *testing.T, root string) { put(t, root, "other/new.txt", "new\n") }, "--config=ci", nil},
		{"the build file", func(t *testing.T, root string) {
			put(t, root, "app/BUILD.bazel", "go_test(name = \"t\", env = {\"A\": \"1\"})\n")
		}, "--config=ci", labels},
		{"a new file", func(t *testing.T, root string) { put(t, root, "app/new_test.go", "package app\n") }, "--config=ci", labels},
		{"a new file in a directory below", func(t *testing.T, root string) { put(t, root, "app/testdata/two.txt", "two\n") }, "--config=ci", labels},
		{"a new package below", func(t *testing.T, root string) { put(t, root, "app/sub/BUILD.bazel", "") }, "--config=ci", labels},
		{"a file whose content the answer holds", func(t *testing.T, root string) { put(t, root, "tool/tool.sh", "echo other\n") }, "--config=ci", []string{"//app:t"}},
		{"another name in the package of that file", func(t *testing.T, root string) { put(t, root, "tool/more.sh", "") }, "--config=ci", []string{"//app:t"}},
		{"a file of the setup", func(t *testing.T, root string) { put(t, root, "rules/defs.bzl", "def go_test(**kw): fail()\n") }, "--config=ci", labels},
		{"a new file of the setup", func(t *testing.T, root string) { put(t, root, "app/more.bzl", "") }, "--config=ci", labels},
		{"a go.sum", func(t *testing.T, root string) { put(t, root, "app/go.sum", "x v1 h1:\n") }, "--config=ci", labels},
		{"the flags", func(*testing.T, string) {}, "--config=race", labels},
		{"a patch that MODULE.bazel names", func(t *testing.T, root string) { put(t, root, "patches/fix.patch", "another patch\n") }, "--config=ci", labels},
		{"a file that .bazelrc names", func(t *testing.T, root string) { put(t, root, "conf/downloader.cfg", "rewrite c d\n") }, "--config=ci", labels},
		{"a variable that Bazel takes from outside", func(t *testing.T, _ string) { t.Setenv("TAKEN", "now") }, "--config=ci", labels},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := repository(t)
			kept := keptHere(t, root, "--config=ci")
			c.edit(t, root)
			whole, err := global(root, c.flags)
			if err != nil {
				t.Fatal(err)
			}
			held, ask, why := kept.hold(root, whole, labels)
			if !slices.Equal(ask, c.asks) {
				t.Errorf("Bazel is asked about %q, want %q (%v)", ask, c.asks, why)
			}
			if len(held.Targets)+len(ask) != len(labels) {
				t.Errorf("%d held and %d asked of %d", len(held.Targets), len(ask), len(labels))
			}
			if s, ok := held.Targets["//app:t"]; ok && (s.Built != "b" || !slices.Equal(s.Packages, []string{"app", "tool"}) || held.Files["tool/tool.sh"] == "") {
				t.Errorf("the held answer is %+v with files %v", s, held.Files)
			}
		})
	}
}

// A label that the kept answer does not have is asked, and so is every one where the answer can't be read at all.
func TestALabelWithoutAKeptAnswerIsAsked(t *testing.T) {
	root := repository(t)
	kept := keptHere(t, root, "")
	whole, err := global(root, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, ask, _ := kept.hold(root, whole, []string{"//app:t", "//app:new"}); !slices.Equal(ask, []string{"//app:new"}) {
		t.Errorf("asked %q", ask)
	}
	if _, ask, _ := (&answer{}).hold(root, whole, []string{"//app:t"}); !slices.Equal(ask, []string{"//app:t"}) {
		t.Errorf("with no answer asked %q", ask)
	}
}

// What is written and read again is the same answer, and a new answer keeps the held ones beside it.
func TestAKeptAnswerIsWrittenAndReadAgain(t *testing.T) {
	root := repository(t)
	kept := keptHere(t, root, "")
	name := filepath.Join(t.TempDir(), "answer.json")
	if err := writeAnswer(name, kept); err != nil {
		t.Fatal(err)
	}
	again, err := readAnswer(name)
	if err != nil || !reflect.DeepEqual(again, kept) {
		t.Fatalf("read %+v (%v), want %+v", again, err, kept)
	}
	whole, err := global(root, "")
	if err != nil {
		t.Fatal(err)
	}
	both, err := keep(map[string]said{"//other:t": {Built: "o"}}, nil, map[string][]string{"//other:t": {"other"}}, kept, root, whole)
	if err != nil {
		t.Fatal(err)
	}
	if len(both.Targets) != 3 || both.Packages["other"] == "" || both.Packages["tool"] != kept.Packages["tool"] || both.Files["tool/tool.sh"] != kept.Files["tool/tool.sh"] {
		t.Errorf("the new answer is %+v", both)
	}
	if _, err := keep(map[string]said{"//other:t": {}}, nil, nil, nil, root, whole); err == nil {
		t.Error("an answer that nobody knows the packages of is kept")
	}
}

// Each label reaches the packages of all rules and files below it, through the rules that make a file too, and no package outside the repository.
func TestTheClosureFollowsRulesAndTheRulesThatMakeFiles(t *testing.T) {
	text := strings.Join([]string{
		`{"type":"RULE","rule":{"name":"//app:t","ruleClass":"go_test","ruleInput":["//app:app_test.go","//lib:lib","//gen:made.txt","@@rules_go+//go:def"]}}`,
		`{"type":"SOURCE_FILE","sourceFile":{"name":"//app:app_test.go"}}`,
		`{"type":"RULE","rule":{"name":"//lib:lib","ruleClass":"go_library","ruleInput":["//lib:deep/lib.go","@@//base:base"]}}`,
		`{"type":"RULE","rule":{"name":"//base:base","ruleClass":"go_library"}}`,
		`{"type":"GENERATED_FILE","generatedFile":{"name":"//gen:made.txt","generatingRule":"//gen:make"}}`,
		`{"type":"RULE","rule":{"name":"//gen:make","ruleClass":"genrule","ruleInput":["//tool:tool"]}}`,
		`{"type":"RULE","rule":{"name":"//tool:tool","ruleClass":"sh_binary"}}`,
		`{"type":"RULE","rule":{"name":"//alone:t","ruleClass":"go_test","ruleInput":["//base:base"]}}`,
		`{"type":"RULE","rule":{"name":"@@rules_go+//go:def","ruleClass":"alias"}}`,
		"",
	}, "\n")
	got, err := closures(strings.NewReader(text), []string{"//app:t", "@@//alone:t"})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{"//app:t": {"app", "base", "gen", "lib", "tool"}, "@@//alone:t": {"alone", "base"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the packages are %q, want %q", got, want)
	}
	if _, err := closures(strings.NewReader(text), []string{"//gone:t"}); err == nil {
		t.Error("a label that the query does not name reaches nothing")
	}
	if _, err := closures(strings.NewReader(""), nil); err == nil {
		t.Error("a query that said nothing is read")
	}
}
