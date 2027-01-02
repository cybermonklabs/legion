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

// repository is a checkout with two packages that a target reaches, one that it does not reach, and the setup of Bazel. MODULE.bazel names a file
// of this repository, a label of another one and a visibility.
func repository(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for name, text := range map[string]string{
		"MODULE.bazel": "bazel_dep(name = \"rules_go\")\nsingle_version_override(patches = [\"//patches:fix.patch\"])\n" +
			"bun = use_extension(\"@bun//:bun\")\nvisible = [\"//other:__subpackages__\"]\n",
		"BUILD.bazel":          "",
		"docs/guide.md":        "guide\n",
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
		{"the build file that gives that patch", func(t *testing.T, root string) {
			put(t, root, "patches/BUILD.bazel", "exports_files([\"fix.patch\"], visibility = [\"//visibility:public\"])\n")
		}, "--config=ci", labels},
		{"a new file beside that patch", func(t *testing.T, root string) { put(t, root, "patches/README.md", "notes\n") }, "--config=ci", nil},
		{"a new file in the package at the root, which only another repository's label names", func(t *testing.T, root string) {
			put(t, root, "docs/new.md", "new\n")
		}, "--config=ci", nil},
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

// An answer that holds files of a repository of this module rests on what Bazel noted that the repository read: files and directories of this
// repository, also through another such repository, files of the machine, and variables. Where nothing was noted, or something that nobody reads
// here, the answer is asked each time.
func TestAnAnswerRestsOnWhatTheRepositoriesOfThisModuleRead(t *testing.T) {
	root := repository(t)
	put(t, root, "conf/versions.json", "{}\n")
	put(t, root, "conf/with space.txt", "a space\n")
	put(t, root, "conf/list/a.txt", "a\n")
	markers := t.TempDir()
	put(t, markers, "@+_repo_rules+tools.marker", "0123\nFILE:@@//conf/versions.json 1\nENV:QD_TOOLS one\nREPO_MAPPING:+_repo_rules+tools,bazel_tools bazel_tools\n"+
		"FILE:@@rules_go+//go/def.bzl 4\nFILE:@@+data+list//BUILD.bazel 5\nFILE:@@//conf/with\\sspace.txt 6\n")
	put(t, markers, "@+data+list.marker", "4567\nDIRENTS:@@//conf/list 7\nFILE:/qd/absent/tool 8\n")
	t.Setenv("QD_TOOLS", "one")
	rests, unknown := outsideRests(markers, root, []string{"rules_go+", "+_repo_rules+tools"})
	want := []string{"file conf/list", "file conf/versions.json", "file conf/with space.txt", "host /qd/absent/tool", "variable QD_TOOLS"}
	if unknown != "" || !slices.Equal(rests, want) {
		t.Fatalf("the answer rests on %q (%s), want %q", rests, unknown, want)
	}
	if rests, unknown := outsideRests("", root, []string{"rules_go+", "go_sdk"}); rests != nil || unknown != "" {
		t.Errorf("repositories of other modules rest on %q (%s)", rests, unknown)
	}
	for name, marker := range map[string]string{
		"nothing was noted":       "",
		"what nobody reads":       "0\nWHATEVER:x 1\n",
		"a file that is not here": "0\nFILE:@@//conf/gone.txt 1\n",
		"all of this repository":  "0\nDIRTREE:@@// 1\n",
		"a place nobody knows":    "0\nFILE:conf/versions.json 1\n",
	} {
		odd := t.TempDir()
		if marker != "" {
			put(t, odd, "@+_repo_rules+odd.marker", marker)
		}
		if _, unknown := outsideRests(odd, root, []string{"+_repo_rules+odd"}); unknown == "" {
			t.Errorf("%s: what the repository read is known", name)
		}
	}
	if _, unknown := outsideRests("", root, []string{"+_repo_rules+tools"}); unknown == "" {
		t.Error("without the notes, what the repository read is known")
	}
	whole, err := global(root, "")
	if err != nil {
		t.Fatal(err)
	}
	fresh := map[string]said{"//app:t": {Built: "b", Outside: rests}, "//app:never": {Built: "n", Unkept: "nobody knows"}}
	kept, err := keep(fresh, nil, map[string][]string{"//app:t": {"app"}, "//app:never": {"app"}}, nil, root, whole)
	if err != nil {
		t.Fatal(err)
	}
	labels := []string{"//app:t", "//app:never"}
	if _, ask, why := kept.hold(root, whole, labels); !slices.Equal(ask, []string{"//app:never"}) || !strings.Contains(why["//app:never"], "never kept") {
		t.Fatalf("as it was, Bazel is asked about %q (%q)", ask, why)
	}
	for name, change := range map[string]func(){
		"a file that it read":      func() { put(t, root, "conf/versions.json", "{\"go\": 2}\n") },
		"a file with a space":      func() { put(t, root, "conf/with space.txt", "another\n") },
		"a directory that it read": func() { put(t, root, "conf/list/b.txt", "b\n") },
		"a variable":               func() { t.Setenv("QD_TOOLS", "two") },
		"a file of the machine":    func() { kept.Outside["host /qd/absent/tool"] = "was there" },
	} {
		was := map[string]string{}
		for _, name := range []string{"conf/versions.json", "conf/with space.txt"} {
			text, _ := os.ReadFile(filepath.Join(root, name))
			was[name] = string(text)
		}
		host := kept.Outside["host /qd/absent/tool"]
		change()
		_, ask, why := kept.hold(root, whole, labels)
		if !slices.Contains(ask, "//app:t") || !strings.Contains(why["//app:t"], "of a repository of this module") {
			t.Errorf("%s: Bazel is asked about %q (%q)", name, ask, why)
		}
		for name, text := range was {
			put(t, root, name, text)
		}
		_ = os.Remove(filepath.Join(root, "conf/list/b.txt"))
		t.Setenv("QD_TOOLS", "one")
		kept.Outside["host /qd/absent/tool"] = host
	}
	if _, ask, _ := kept.hold(root, whole, labels); slices.Contains(ask, "//app:t") {
		t.Error("the answer does not hold where all is as it was again")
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
