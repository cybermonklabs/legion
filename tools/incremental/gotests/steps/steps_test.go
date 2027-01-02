package steps

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// step is a step of a made-up list. Inputs are names of files, and Out the name of the one that it makes.
type step struct {
	kind, label, out string
	inputs, args     []string
	contents, key    string
}

const (
	test   = "//app/bus:bus_test"
	inner  = "//app/bus:bus_test_inner"
	binary = "bazel-out/bin/app/bus/bus_test_inner_/bus_test_inner"
)

// target is a test with a wrapper, a tool of its own, a check of the code and one file that the test reads.
func target() []step {
	return []step{
		{kind: "GoCompilePkg", label: "//app/clock:clock", out: "bazel-out/bin/app/clock/clock.a", inputs: []string{"app/clock/clock.go", "external/go_sdk/bin/go"}, args: []string{"compilepkg", "-tags", "x", "-src", "app/clock/clock.go", "-p", "app/clock"}},
		{kind: "GoCompilePkg", label: "@@+_repo_rules3+lib//:lib", out: "bazel-out/bin/external/+_repo_rules3+lib/lib.a", inputs: []string{"external/+_repo_rules3+lib/lib.go", "external/go_sdk/bin/go"}, args: []string{"compilepkg", "-src", "external/+_repo_rules3+lib/lib.go"}},
		{kind: "GoTestGenTest", label: inner, out: "bazel-out/bin/app/bus/testmain.go", inputs: []string{"app/bus/bus_test.go"}, args: []string{"gentestmain", "-src", "app/bus/bus_test.go"}},
		{kind: "GoCompilePkg", label: inner, out: "bazel-out/bin/app/bus/bus_test_inner.a", inputs: []string{"app/bus/bus_test.go", "bazel-out/bin/app/bus/testmain.go", "bazel-out/bin/app/clock/clock.a", "external/go_sdk/bin/go"}, args: []string{"compilepkg", "-tags", "x", "-src", "app/bus/bus_test.go", "-arc", "app/clock=app/clock=clock.a"}},
		{kind: "GoLink", label: inner, out: binary, inputs: []string{"bazel-out/bin/app/bus/bus_test_inner.a", "bazel-out/bin/app/clock/clock.a", "bazel-out/bin/external/+_repo_rules3+lib/lib.a", "external/go_sdk/bin/go"}, args: []string{"link", "-arc", "app/clock=app/clock=clock.a", "--", "-extld", "cc"}},
		{kind: "GoCompilePkg", label: "//tools/names:names", out: "bazel-out/bin/tools/names/names.a", inputs: []string{"tools/names/names.go", "external/go_sdk/bin/go"}, args: []string{"compilepkg", "-src", "tools/names/names.go"}},
		{kind: "GoLink", label: "//tools/names:names", out: "bazel-out/bin/tools/names/names", inputs: []string{"bazel-out/bin/tools/names/names.a", "external/go_sdk/bin/go"}, args: []string{"link"}},
		{kind: "FileWrite", label: "//app/bus:bus_test_service", out: "bazel-out/bin/app/bus/specs.json", key: "k1"},
		{kind: "SourceSymlinkManifest", label: test, out: "bazel-out/bin/app/bus/bus_test.manifest", contents: "_main/app/bus/testdata/words.txt ROOT/app/bus/testdata/words.txt\n_main/bazel/wrapper.sh ROOT/bazel/wrapper.sh\n"},
		{kind: "SourceSymlinkManifest", label: inner, out: "bazel-out/bin/app/bus/bus_test_inner.manifest", contents: "_main/app/bus/testdata/words.txt ROOT/app/bus/testdata/words.txt\n_main/shared/words.json ROOT/shared/words.json\n"},
		{kind: "Middleman", label: test, out: "bazel-out/middlemen/bus_test", inputs: []string{binary, "shared/words.json", "bazel/limits.tsv", "app/start.conf", "bazel-out/bin/tools/names/names", "bazel-out/bin/app/bus/specs.json", "bazel-out/bin/app/bus/bus_test.manifest", "app/bus/testdata/words.txt", "bazel/wrapper.sh", "external/+_repo_rules3+lib/server"}},
		{kind: "RunNogo", label: inner, out: "bazel-out/bin/app/bus/nogo", inputs: []string{"app/bus/bus_test.go", "bazel/nogo.json"}, args: []string{"nogo"}},
		{kind: "TestRunner", label: test, out: "bazel-out/testlogs/app/bus/test.log", inputs: []string{"bazel-out/middlemen/bus_test", "external/bazel_tools/setup.sh"}, args: []string{"setup.sh", "app/bus/bus_test", "300", "--shard", "0", "4", "inner", "-test.skip", "^TestA$"}},
	}
}

var given = []string{"shared/words.json", "bazel/limits.tsv", "app/start.conf", "app/clock/clock.go", "app/bus/bus_test.go", "app/bus/testdata/words.txt", "bazel/wrapper.sh", "bazel/nogo.json", "tools/names/names.go", "external/go_sdk/bin/go", "external/+_repo_rules3+lib/lib.go",
	"external/+_repo_rules3+lib/server", "external/bazel_tools/setup.sh"}

// ask writes the list as Bazel does, and the files, and reads it.
func ask(t *testing.T, steps []step, edit map[string]string) *Answer {
	t.Helper()
	text, tree := write(t, steps, edit)
	out, err := Read(strings.NewReader(text), test, tree)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func write(t *testing.T, steps []step, edit map[string]string) (string, Tree) {
	t.Helper()
	tree := Tree{Root: filepath.Join(t.TempDir(), "root"), Base: filepath.Join(t.TempDir(), "base"), Runner: regexp.MustCompile(`^bazel/limits\.tsv$`)}
	files := map[string]string{}
	for _, name := range given {
		files[name] = "as it was: " + name
	}
	for name, text := range edit {
		files[name] = text
	}
	for name, text := range files {
		at := filepath.Join(tree.Root, name)
		if outside(name) {
			at = filepath.Join(tree.Base, name)
		}
		if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(at, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	type m = map[string]any
	var artifacts, sets, targets, fragments, actions []m
	parts, arts, labels := map[string]int{}, map[string]int{}, map[string]int{}
	var part func(name string) int
	part = func(name string) int {
		if id, ok := parts[name]; ok {
			return id
		}
		f := m{"label": filepath.Base(name)}
		if dir := filepath.Dir(name); dir != "." {
			f["parentId"] = part(dir)
		}
		id := len(parts) + 1
		parts[name], f["id"] = id, id
		fragments = append(fragments, f)
		return id
	}
	artifact := func(name string) int {
		if arts[name] == 0 {
			arts[name] = len(arts) + 1
			artifacts = append(artifacts, m{"id": arts[name], "pathFragmentId": part(name)})
		}
		return arts[name]
	}
	for _, s := range steps {
		if labels[s.label] == 0 {
			labels[s.label] = len(labels) + 1
			targets = append(targets, m{"id": labels[s.label], "label": s.label})
		}
		var direct []int
		for _, name := range s.inputs {
			direct = append(direct, artifact(name))
		}
		id := len(sets) + 1
		// The files are one set below another one.
		sets = append(sets, m{"id": id, "directArtifactIds": direct}, m{"id": id + 1, "transitiveDepSetIds": []int{id}})
		a := m{"targetId": labels[s.label], "actionKey": s.key, "mnemonic": s.kind, "configurationId": len(actions), "inputDepSetIds": []int{id + 1}, "outputIds": []int{artifact(s.out)}, "primaryOutputId": artifact(s.out),
			"environmentVariables": []m{{"key": "GOOS", "value": "linux"}}}
		if s.args != nil {
			a["arguments"] = s.args
		}
		if s.contents != "" {
			a["fileContents"] = strings.ReplaceAll(s.contents, "ROOT", tree.Root)
		}
		actions = append(actions, a)
	}
	text, err := json.Marshal(m{"artifacts": artifacts, "depSetOfFiles": sets, "targets": targets, "pathFragments": fragments, "actions": actions})
	if err != nil {
		t.Fatal(err)
	}
	return string(text), tree
}

func TestOnlyWhatTheCodeOfTheTestDoesNotSayCounts(t *testing.T) {
	was := ask(t, target(), nil)
	if want := []string{"app/bus/testdata/words.txt", "shared/words.json"}; !slices.Equal(was.Files, want) || was.Code != 4 {
		t.Errorf("only the tests read %q and %d steps make their program, want %q and 4", was.Files, was.Code, want)
	}
	find := func(steps []step, kind, label string) *step {
		i := slices.IndexFunc(steps, func(s step) bool { return s.kind == kind && s.label == label })
		return &steps[i]
	}
	for _, c := range []struct {
		name        string
		files       map[string]string
		edit        func(steps []step) []step
		steps, data bool
	}{
		{name: "nothing"},
		{name: "the source of the test", files: map[string]string{"app/bus/bus_test.go": "new"}},
		{name: "a new file of a package that the test imports", files: map[string]string{"app/clock/more.go": "new"}, edit: func(all []step) []step {
			s := find(all, "GoCompilePkg", "//app/clock:clock")
			s.inputs, s.args = append(s.inputs, "app/clock/more.go"), append(s.args, "-src", "app/clock/more.go")
			return all
		}},
		{name: "a new package", files: map[string]string{"app/new/new.go": "new"}, edit: func(all []step) []step {
			s := find(all, "GoCompilePkg", inner)
			s.inputs, s.args = append(s.inputs, "bazel-out/bin/app/new/new.a"), append(s.args, "-arc", "app/new=app/new=new.a")
			return append(all, step{kind: "GoCompilePkg", label: "//app/new:new", out: "bazel-out/bin/app/new/new.a", inputs: []string{"app/new/new.go", "external/go_sdk/bin/go"}, args: []string{"compilepkg", "-tags", "x", "-src", "app/new/new.go", "-p", "app/new"}})
		}},
		{name: "what only checks the code", files: map[string]string{"bazel/nogo.json": "new"}},
		{name: "which tests the target runs", edit: func(all []step) []step {
			s := find(all, "TestRunner", test)
			s.args = []string{"setup.sh", "app/bus/bus_test", "300", "--shard", "1", "5", "inner", "-test.skip", "^TestB$"}
			return all
		}},
		{name: "another number for the rules from outside", files: map[string]string{"external/+_repo_rules4+lib/lib.go": "as it was: external/+_repo_rules3+lib/lib.go", "external/+_repo_rules4+lib/server": "as it was: external/+_repo_rules3+lib/server"}, edit: func(all []step) []step {
			for i := range all {
				all[i].label, all[i].out = strings.ReplaceAll(all[i].label, "rules3", "rules4"), strings.ReplaceAll(all[i].out, "rules3", "rules4")
				for _, list := range [][]string{all[i].inputs, all[i].args} {
					for j := range list {
						list[j] = strings.ReplaceAll(list[j], "rules3", "rules4")
					}
				}
			}
			return all
		}},
		{name: "a file that the test reads", files: map[string]string{"app/bus/testdata/words.txt": "new"}, data: true},
		{name: "a file of another part of the repository that the test reads", files: map[string]string{"shared/words.json": "new"}, data: true},
		{name: "how long each test may take, which only the runner reads", files: map[string]string{"bazel/limits.tsv": "new"}},
		{name: "a file of the module that the rule around the test adds", files: map[string]string{"app/start.conf": "new"}, steps: true},
		{name: "one more file for the test", files: map[string]string{"app/bus/testdata/more.txt": "new"}, data: true, edit: func(all []step) []step {
			s := find(all, "Middleman", test)
			s.inputs = append(s.inputs, "app/bus/testdata/more.txt")
			for _, label := range []string{test, inner} {
				find(all, "SourceSymlinkManifest", label).contents += "_main/app/bus/testdata/more.txt ROOT/app/bus/testdata/more.txt\n"
			}
			return all
		}},
		{name: "how the code is compiled", steps: true, edit: func(all []step) []step {
			find(all, "GoCompilePkg", "//app/clock:clock").args[2] = "y"
			return all
		}},
		{name: "how the program is linked", steps: true, edit: func(all []step) []step {
			s := find(all, "GoLink", inner)
			s.args[len(s.args)-1] = "other-cc"
			return all
		}},
		{name: "the compiler", files: map[string]string{"external/go_sdk/bin/go": "new"}, steps: true},
		{name: "code from outside", files: map[string]string{"external/+_repo_rules3+lib/lib.go": "new"}, steps: true},
		{name: "the script that starts the test", files: map[string]string{"bazel/wrapper.sh": "new"}, steps: true},
		{name: "the code of a program beside the test", files: map[string]string{"tools/names/names.go": "new"}, steps: true},
		{name: "a step of which Bazel shows only its key", steps: true, edit: func(all []step) []step {
			find(all, "FileWrite", "//app/bus:bus_test_service").key = "k2"
			return all
		}},
		{name: "a file of the test of which somebody makes another one", files: map[string]string{"app/bus/testdata/words.txt": "new"}, data: true, steps: true, edit: func(all []step) []step {
			s := find(all, "GoLink", "//tools/names:names")
			s.inputs = append(s.inputs, "app/bus/testdata/words.txt")
			return all
		}},
		{name: "how long the test may take", steps: true, edit: func(all []step) []step {
			find(all, "TestRunner", test).args[2] = "600"
			return all
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			all := target()
			if c.edit != nil {
				all = c.edit(all)
			}
			now := ask(t, all, c.files)
			if steps, data := now.Steps != was.Steps, now.Data != was.Data; steps != c.steps || data != c.data {
				t.Errorf("the steps differ: %t, want %t; the files of the tests differ: %t, want %t", steps, c.steps, data, c.data)
				for _, line := range now.Lines {
					if !slices.Contains(was.Lines, line) {
						t.Log("new: " + line)
					}
				}
			}
		})
	}
}

// second is another test in another package, which shares the clock, the library and the tool with the first.
func second() (steps []step, files map[string]string) {
	other := strings.NewReplacer("app/bus", "app/kv", "bus_test", "kv_test", "-test.skip", "-test.run")
	for _, s := range target() {
		if !strings.HasPrefix(s.label, "//app/bus") {
			continue
		}
		s.label, s.out, s.contents, s.key = other.Replace(s.label), other.Replace(s.out), other.Replace(s.contents), other.Replace(s.key)
		s.inputs, s.args = slices.Clone(s.inputs), slices.Clone(s.args)
		for i := range s.inputs {
			s.inputs[i] = other.Replace(s.inputs[i])
		}
		for i := range s.args {
			s.args[i] = other.Replace(s.args[i])
		}
		steps = append(steps, s)
	}
	files = map[string]string{}
	for _, name := range given {
		if strings.HasPrefix(name, "app/bus") {
			files[other.Replace(name)] = "of the second: " + name
		}
	}
	return steps, files
}

func TestEachTargetOfALongListHasTheAnswerThatItHasAlone(t *testing.T) {
	const other = "//app/kv:kv_test"
	more, files := second()
	shared := slices.DeleteFunc(target(), func(s step) bool { return strings.HasPrefix(s.label, "//app/bus") })
	text, tree := write(t, slices.Concat(target(), more), files)
	all, err := ReadAll(strings.NewReader(text), []string{test, other}, tree)
	if err != nil || len(all) != 2 {
		t.Fatalf("%d answers, %v", len(all), err)
	}
	for label, steps := range map[string][]step{test: target(), other: slices.Concat(shared, more)} {
		text, tree := write(t, steps, files)
		alone, err := Read(strings.NewReader(text), label, tree)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(all[label], alone) {
			t.Errorf("in the list of both %s has\n%+v\nand alone\n%+v", label, all[label], alone)
		}
	}
	if all[test].Steps == all[other].Steps || all[test].Data == all[other].Data {
		t.Error("both targets have the same answer")
	}
	if want := "-test.run"; !slices.Contains(all[other].Starts, want) || slices.Contains(all[test].Starts, want) {
		t.Errorf("the arguments of the second are %q and of the first %q, and only the second has %s", all[other].Starts, all[test].Starts, want)
	}
}

// A package can be in the test program and in a tool that makes a file for the tests. An edit of it is another tool, and no other way to compile.
func TestAPackageOfTheTestAndOfAToolCountsForTheToolOnly(t *testing.T) {
	both := target()
	i := slices.IndexFunc(both, func(s step) bool { return s.kind == "GoCompilePkg" && s.label == "//tools/names:names" })
	both[i].inputs = append(both[i].inputs, "bazel-out/bin/app/clock/clock.a")
	split := func(a *Answer) (program, rest []string) {
		for _, line := range a.Lines {
			if strings.Contains(line, " of the test program ") {
				program = append(program, line)
			} else {
				rest = append(rest, line)
			}
		}
		return program, rest
	}
	apart, _ := split(ask(t, target(), nil))
	was, tool := split(ask(t, both, nil))
	now, edited := split(ask(t, both, map[string]string{"app/clock/clock.go": "new"}))
	if len(apart) == 0 || !slices.Equal(was, apart) || !slices.Equal(now, apart) {
		t.Errorf("the steps of the test program are\n%q\nwith the package in the tool\n%q\nand after its edit\n%q", apart, was, now)
	}
	// What the tool is made of stands in one line. A line of the package itself beside it would count its code for the test too.
	another := slices.DeleteFunc(slices.Clone(edited), func(line string) bool { return slices.Contains(tool, line) })
	if len(another) != 1 || !strings.HasPrefix(another[0], "made by //tools/names:names ") {
		t.Errorf("after an edit of a package of the tool these lines are new: %q, want the one of what the tool makes", another)
	}
}

// A part of a test is a target with a name of its own, which starts the program of the test that it is a part of.
func TestAPartOfATestIsReadLikeTheWhole(t *testing.T) {
	const part = "//app/bus:words_test"
	steps := target()
	for i, s := range steps {
		if s.label == test && s.kind != "GoLink" {
			steps[i].label = part
		}
	}
	text, tree := write(t, steps, nil)
	got, err := Read(strings.NewReader(text), part, tree)
	if err != nil {
		t.Fatal(err)
	}
	whole := ask(t, target(), nil)
	if !slices.Equal(got.Files, whole.Files) || got.Data != whole.Data {
		t.Errorf("the tests of the part read %q, and those of the whole %q", got.Files, whole.Files)
	}
	if want := "gentestmain"; !slices.Contains(got.Lists, want) {
		t.Errorf("the step that lists the tests has the arguments %q, and not %s", got.Lists, want)
	}
}

func TestATargetThatTheListDoesNotHoldIsAnErrorAndNoEmptyAnswer(t *testing.T) {
	const missing = "//app/bus:gone_test"
	text, tree := write(t, target(), nil)
	all, err := ReadAll(strings.NewReader(text), []string{missing, test}, tree)
	if err == nil || !strings.Contains(err.Error(), missing) {
		t.Errorf("the error does not name %s: %v", missing, err)
	}
	if _, has := all[missing]; has || all[test] == nil {
		t.Errorf("the missing target has an answer: %t; the other one has one: %t", has, all[test] != nil)
	}
}

func TestAListThatSaysTooLittleIsNoAnswer(t *testing.T) {
	for name, text := range map[string]string{
		"no step":       `{}`,
		"no such test":  `{"targets": [{"id": 1, "label": "//app/bus:other"}], "actions": [{"targetId": 1, "mnemonic": "TestRunner"}]}`,
		"no program":    `{"targets": [{"id": 1, "label": "//app/bus:bus_test"}], "actions": [{"targetId": 1, "mnemonic": "TestRunner"}]}`,
		"a broken path": `{"artifacts": [{"id": 1, "pathFragmentId": 7}]}`,
		"no list":       `bazel said something else`,
	} {
		if a, err := Read(strings.NewReader(text), test, Tree{}); err == nil {
			t.Errorf("%s: it gives %v", name, a)
		}
	}
}

// The stand-in for Bazel gives the made-up list. Where broken is there, it fails as a running Bazel does after a change of commits, until it is shut down.
const standIn = `#!/bin/sh
case "$1" in
info) [ "$2" = execution_root ] && echo "$BASE" || { echo "output_base: $BASE"; echo "workspace: $ROOT"; } ;;
shutdown) rm -f "$LIST.broken" ;;
build) [ ! -e "$LIST.fails" ] || { echo "it does not build" >&2; exit 1; }; echo "$*" >>"$LIST.builds" ;;
aquery) [ ! -e "$LIST.broken" ] || { echo "Inconsistent filesystem operations. bazel is no longer an existing directory." >&2; exit 1; }; cat "$LIST" ;;
cquery) case "$*" in *--output=files*) echo bazel-out/bin/tools/names/names ;; *) cat "$LIST.given" ;; esac ;;
esac
`

func TestTheAnswerHoldsTheVariablesAndTheSettingsToo(t *testing.T) {
	text, tree := write(t, target(), nil)
	at := t.TempDir()
	list := filepath.Join(at, "list")
	put := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(name, []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	put(filepath.Join(at, "bazel"), standIn)
	put(list, text)
	put(list+".given", "[[], []]")
	put(filepath.Join(tree.Root, ".bazelrc"), "# all\ntest --test_output=errors\n")
	t.Setenv("LIST", list)
	t.Setenv("BASE", tree.Base)
	t.Setenv("ROOT", tree.Root)
	// The output base is the directory of the build too here.
	names := filepath.Join(tree.Base, "bazel-out", "bin", "tools", "names", "names")
	if err := os.MkdirAll(filepath.Dir(names), 0o755); err != nil {
		t.Fatal(err)
	}
	put(names, "the program")
	get := func() *Answer {
		t.Helper()
		a, err := Ask(t.Context(), filepath.Join(tree.Root, "app"), test, Options{Command: []string{filepath.Join(at, "bazel")}, Keep: filepath.Join(at, "made"), Runner: tree.Runner})
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	was := get()
	if want := []string{"app/bus/testdata/words.txt", "shared/words.json"}; !slices.Equal(was.Files, want) {
		t.Errorf("only the tests read %q, want %q", was.Files, want)
	}
	put(filepath.Join(tree.Root, ".bazelrc"), "# every target\ntest --test_output=errors\n\n")
	if now := get(); now.Steps != was.Steps {
		t.Error("a comment in .bazelrc counts")
	}
	put(filepath.Join(tree.Root, ".bazelrc"), "test --test_output=errors --test_env=A=1\n")
	if now := get(); now.Steps == was.Steps {
		t.Error("another flag in .bazelrc does not count")
	}
	put(filepath.Join(tree.Root, ".bazelrc"), "test --test_output=errors\n")
	put(list+".given", `[[["WORD", "one"]], []]`)
	if now := get(); now.Steps == was.Steps {
		t.Error("a variable that the rule sets does not count")
	}
	put(list+".given", "[[], []]")
	put(list+".broken", "")
	if now := get(); now.Steps != was.Steps || now.Data != was.Data {
		t.Error("after Bazel was started anew it is another answer")
	}
	put(filepath.Join(tree.Root, "tools", "names", "names.go"), "another comment")
	if now := get(); now.Steps != was.Steps || now.Doubt != "" {
		t.Errorf("the program beside the test has other code and the same content, and it counts: %s", now.Doubt)
	}
	put(filepath.Join(tree.Root, "tools", "names", "names.go"), "another word")
	put(names, "another program")
	if now := get(); now.Steps == was.Steps {
		t.Error("another program beside the test does not count")
	}
	builds, err := os.ReadFile(list + ".builds")
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(builds), "//tools/names:names"); n != 3 {
		t.Errorf("Bazel was told to build %d times, want 3: %s", n, builds)
	}
	put(filepath.Join(tree.Root, "tools", "names", "names.go"), "a word too many")
	put(list+".fails", "")
	if now := get(); now.Steps == was.Steps || now.Doubt == "" {
		t.Error("what does not build is not in doubt")
	}
}

// A kept answer rests on the files in Read: each file of the repository whose content moves Steps is among them, and each of them moves it.
func TestReadNamesEachFileWhoseContentCounts(t *testing.T) {
	was := ask(t, target(), nil)
	if len(was.Read) == 0 {
		t.Fatal("nothing was read")
	}
	for _, name := range given {
		if outside(name) {
			continue
		}
		moved := ask(t, target(), map[string]string{name: "another"}).Steps != was.Steps
		if in := slices.Contains(was.Read, name); moved != in {
			t.Errorf("%s moves the steps: %t, and is among what was read: %t (%q)", name, moved, in, was.Read)
		}
	}
	if !slices.Contains(was.Read, "tools/names/names.go") {
		t.Errorf("the code of the program that makes a file for the tests is not among %q", was.Read)
	}
	if !slices.Contains(was.Repos, "+_repo_rules3+lib") || !slices.Contains(was.Repos, "bazel_tools") || slices.ContainsFunc(was.Repos, func(repo string) bool {
		return repo == "" || strings.Contains(repo, "/")
	}) {
		t.Errorf("the repositories outside this one are %q, want the one of the code from outside and the one that sets up the test", was.Repos)
	}
}
