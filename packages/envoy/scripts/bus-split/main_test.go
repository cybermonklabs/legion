package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestMain takes every variable that names a repository, git's configuration or a pod's own work
// out of the environment that git inherits, from the tests and from the program alike, and gives
// git a home and a configuration of the tests' own, with an identity to commit under
// (docs/testing/a-test-that-starts-jj-or-git-inherits-no-pods-environment.md). A TestMain has no
// testing.T to put the values back with, so it unsets them itself (internal/fixtureenv).
func TestMain(m *testing.M) {
	os.Exit(runTests(m))
}

func runTests(m *testing.M) int {
	for _, variable := range os.Environ() {
		name, _, _ := strings.Cut(variable, "=")
		if podVariable(name) {
			if err := os.Unsetenv(name); err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
		}
	}
	home, err := os.MkdirTemp("", "bus-split-test-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer os.RemoveAll(home)
	config := filepath.Join(home, "gitconfig")
	text := "[user]\n\tname = bus-split test\n\temail = bus-split@example.invalid\n[commit]\n\tgpgsign = false\n[init]\n\tdefaultBranch = main\n"
	if err := os.WriteFile(config, []byte(text), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	for name, value := range map[string]string{
		"HOME": home, "XDG_CONFIG_HOME": home, "GIT_CONFIG_GLOBAL": config, "GIT_CONFIG_NOSYSTEM": "1", "GIT_ALLOW_PROTOCOL": "file",
	} {
		if err := os.Setenv(name, value); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	return m.Run()
}

func podVariable(name string) bool {
	switch name {
	case "GITHUB_ACTIONS":
		return false
	case "SSH_AUTH_SOCK", "SSH_ASKPASS", "OMP_SESSION_SQL_DSN_FILE", "OMP_SESSION_STORAGE", "OMP_SESSION_SQL_DSN":
		return true
	}
	for _, prefix := range []string{"LEGION_", "GIT_", "JJ_", "GH_", "GITHUB_"} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

// minimalBuild is a BUILD.bazel of package bus whose go_library holds nats.go alone.
const minimalBuild = `load("//bazel/go:defs.bzl", "go_library")

go_library(
    name = "bus",
    srcs = ["nats.go"],
    importpath = "github.com/sjawhar/envoy/internal/bus",
)
`

func fixture(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", filepath.FromSlash(name)))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func shippedTable(t *testing.T) table {
	t.Helper()
	tab, err := readTable(splitJSON)
	if err != nil {
		t.Fatal(err)
	}
	return tab
}

// writeFiles writes files, each a path from root and its text, under root.
func writeFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, text := range files {
		file := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// splitCommand runs `bus-split split` on a tree that holds package bus's nats.go, src, and a
// BUILD.bazel, and returns what it printed and each Go file of the package after it.
func splitCommand(t *testing.T, src string) (string, map[string][]byte) {
	t.Helper()
	root := t.TempDir()
	writeFiles(t, root, map[string]string{busDir + "/nats.go": src, busDir + "/BUILD.bazel": minimalBuild})
	var out, errOut bytes.Buffer
	if code := run(root, []string{"split", root}, &out, &errOut); code != 0 {
		t.Fatalf("split exited %d: %s", code, errOut.String())
	}
	return out.String(), goFiles(t, filepath.Join(root, busDir))
}

// splitWith is splitCommand with tab for the table split.json holds.
func splitWith(t *testing.T, src string, tab table) (string, map[string][]byte) {
	t.Helper()
	root := t.TempDir()
	writeFiles(t, root, map[string]string{busDir + "/nats.go": src, busDir + "/BUILD.bazel": minimalBuild})
	var out bytes.Buffer
	if err := split(root, tab, &out); err != nil {
		t.Fatal(err)
	}
	return out.String(), goFiles(t, filepath.Join(root, busDir))
}

func goFiles(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	names, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{}
	for _, name := range names {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		files[filepath.Base(name)] = data
	}
	return files
}

// declarationImports is, for each declaration of g, the imports it names as its file writes them.
func declarationImports(g *goFile) ([]string, error) {
	uses, err := g.importUses()
	if err != nil {
		return nil, err
	}
	names := make([]string, len(g.declarations))
	for d := range g.declarations {
		var imports []string
		for i := range uses[d] {
			imports = append(imports, g.imports[i].identity())
		}
		slices.Sort(imports)
		names[d] = strings.Join(imports, " ")
	}
	return names, nil
}

// inventory is what is wrong with files, a split of src: a declaration of src in no file or in
// more than one, or in a file other than the one tab names for it (nats.go where it names none),
// or naming other imports than in src; a file that does not parse or holds an import none of its
// declarations names; a declaration src does not hold, its bytes included; and a comment of src
// after its imports that the files do not hold as often, which commentCounts reads apart from the
// split's own reading of a declaration's lines.
func inventory(src string, files map[string][]byte, tab table) []string {
	g, err := parseGo(sourceFile, []byte(src))
	if err != nil {
		return []string{err.Error()}
	}
	want, err := declarationImports(g)
	if err != nil {
		return []string{err.Error()}
	}
	type place struct{ file, imports string }
	found := map[string][]place{}
	var problems []string
	for _, name := range slices.Sorted(maps.Keys(files)) {
		out, err := parseGo(name, files[name])
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s does not parse: %v", name, err))
			continue
		}
		imports, err := declarationImports(out)
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", name, err))
			continue
		}
		for i, d := range out.declarations {
			found[d.key+"\x00"+d.text] = append(found[d.key+"\x00"+d.text], place{name, imports[i]})
		}
	}
	fileOf := tab.fileOf()
	for i, d := range g.declarations {
		id := d.key + "\x00" + d.text
		places := found[id]
		delete(found, id)
		file, ok := fileOf[d.key]
		if !ok {
			file = sourceFile
		}
		switch {
		case len(places) != 1:
			problems = append(problems, fmt.Sprintf("%s is in %d files", d.key, len(places)))
		case places[0].file != file:
			problems = append(problems, fmt.Sprintf("%s is in %s, not %s", d.key, places[0].file, file))
		case places[0].imports != want[i]:
			problems = append(problems, fmt.Sprintf("%s names the imports [%s] in %s, [%s] in nats.go", d.key, places[0].imports, places[0].file, want[i]))
		}
	}
	for id, places := range found {
		key, _, _ := strings.Cut(id, "\x00")
		problems = append(problems, fmt.Sprintf("%s in %s is no declaration of nats.go", key, places[0].file))
	}
	held := map[string]int{}
	for name, data := range files {
		for text, n := range commentCounts(name, data) {
			held[text] += n
		}
	}
	for text, n := range commentCounts(sourceFile, []byte(src)) {
		if held[text] != n {
			problems = append(problems, fmt.Sprintf("the comment %q is in the files %d times, in nats.go %d", text, held[text], n))
		}
		delete(held, text)
	}
	for text := range held {
		problems = append(problems, fmt.Sprintf("the comment %q is in no declaration of nats.go", text))
	}
	slices.Sort(problems)
	return problems
}

// commentCounts counts each comment of a Go file after its imports, as the parser reads it; a file
// that does not parse counts none.
func commentCounts(name string, src []byte) map[string]int {
	counts := map[string]int{}
	f, err := parser.ParseFile(token.NewFileSet(), name, src, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return counts
	}
	after := f.Name.End()
	for _, d := range f.Decls {
		if gen, ok := d.(*ast.GenDecl); ok && gen.Tok == token.IMPORT {
			after = gen.End()
		}
	}
	for _, group := range f.Comments {
		for _, c := range group.List {
			if c.Pos() > after {
				counts[c.Text]++
			}
		}
	}
	return counts
}

func declarationText(t *testing.T, src, key string) string {
	t.Helper()
	g, err := parseGo(sourceFile, []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range g.declarations {
		if d.key == key {
			return d.text
		}
	}
	t.Fatalf("no declaration %s", key)
	return ""
}

func replaceOnce(t *testing.T, text, old, replacement string) string {
	t.Helper()
	if n := strings.Count(text, old); n != 1 {
		t.Fatalf("%q is in the text %d times, not once", old, n)
	}
	return strings.Replace(text, old, replacement, 1)
}

func linesWith(text, prefix string) []string {
	var lines []string
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, prefix) {
			lines = append(lines, line)
		}
	}
	return lines
}

// TestSplitWritesEachDeclarationOnceWithItsBytes: the inventory row. Every top-level declaration
// of the fixture is in exactly one output file, the one split.json names, byte-equal with its
// comments and with the imports it names, and the outputs parse. Each control breaks one of those
// in a copy of the outputs, and the inventory names it.
func TestSplitWritesEachDeclarationOnceWithItsBytes(t *testing.T) {
	src := fixture(t, "split/nats.go")
	tab := shippedTable(t)
	printed, files := splitCommand(t, src)
	if lines := linesWith(printed, "unassigned "); len(lines) > 0 {
		t.Errorf("split printed %q for declarations split.json names", lines)
	}
	if problems := inventory(src, files, tab); len(problems) > 0 {
		t.Fatalf("the split is wrong:\n%s", strings.Join(problems, "\n"))
	}
	wantFiles := []string{"client_state.go", "deployed_subjects.go", "lifecycle.go", "nats.go", "options.go", "publish.go", "publish_refusals.go", "subscribe.go"}
	if got := slices.Sorted(maps.Keys(files)); !slices.Equal(got, wantFiles) {
		t.Errorf("split wrote %q, want %q", got, wantFiles)
	}
	if !strings.HasSuffix(string(files["nats.go"]), "\n// A comment after the last declaration stays at the end of nats.go.\n") {
		t.Errorf("nats.go lost the comment after its last declaration:\n%s", files["nats.go"])
	}
	closeText := declarationText(t, src, "Client.Close")
	checkSubject := declarationText(t, src, "checkSubject")
	for name, mutate := range map[string]func(map[string][]byte){
		"a declaration dropped": func(f map[string][]byte) {
			f["lifecycle.go"] = []byte(strings.Replace(string(f["lifecycle.go"]), closeText, "", 1))
		},
		"a declaration in two files": func(f map[string][]byte) {
			f["publish.go"] = append(f["publish.go"], "\n"+checkSubject...)
		},
		"a byte changed": func(f map[string][]byte) {
			f["lifecycle.go"] = []byte(strings.Replace(string(f["lifecycle.go"]), "bus: client stopped", "bus: client stoped", 1))
		},
		"a declaration in another file": func(f map[string][]byte) {
			f["publish_refusals.go"] = []byte(strings.Replace(string(f["publish_refusals.go"]), checkSubject, "", 1))
			f["publish.go"] = append(f["publish.go"], "\n"+checkSubject...)
		},
		"an import a declaration names dropped": func(f map[string][]byte) {
			f["subscribe.go"] = []byte(strings.Replace(string(f["subscribe.go"]), "\"github.com/nats-io/nats.go\"", "", 1))
		},
		"an import no declaration names": func(f map[string][]byte) {
			f["client_state.go"] = []byte(strings.Replace(string(f["client_state.go"]), "package bus\n", "package bus\n\nimport \"strings\"\n", 1))
		},
		"a file that does not parse": func(f map[string][]byte) {
			f["options.go"] = append(f["options.go"], "func {\n"...)
		},
	} {
		mutated := maps.Clone(files)
		mutate(mutated)
		if problems := inventory(src, mutated, tab); len(problems) == 0 {
			t.Errorf("control %q: the inventory found nothing wrong", name)
		}
	}
}

// TestSplitOfTheRepositorysNatsGoKeepsEveryDeclaration: the inventory on this checkout's
// internal/bus/nats.go, with the table the program embeds: every top-level declaration is in
// exactly one output file, byte-equal with its comments and its imports, and the outputs parse. A
// declaration split.json names no file for stays in nats.go by the split's own rule, so its
// unassigned line is logged, not failed: that split.json named a file for each declaration is the
// split commit's record. The control drops one declaration's bytes from a copy of the outputs, and
// the inventory names it.
func TestSplitOfTheRepositorysNatsGoKeepsEveryDeclaration(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "internal", "bus", "nats.go"))
	if err != nil {
		t.Fatal(err)
	}
	src := string(data)
	tab := shippedTable(t)
	printed, files := splitCommand(t, src)
	if lines := linesWith(printed, "unassigned "); len(lines) > 0 {
		t.Logf("split.json names no file for these declarations of nats.go, which stay in it:\n%s", strings.Join(lines, "\n"))
	}
	if problems := inventory(src, files, tab); len(problems) > 0 {
		t.Fatalf("the split is wrong:\n%s", strings.Join(problems, "\n"))
	}
	g, err := parseGo(sourceFile, data)
	if err != nil {
		t.Fatal(err)
	}
	first := g.declarations[0]
	file, ok := tab.fileOf()[first.key]
	if !ok {
		file = sourceFile
	}
	dropped := maps.Clone(files)
	dropped[file] = []byte(strings.Replace(string(files[file]), first.text, "", 1))
	if problems := inventory(src, dropped, tab); len(problems) == 0 {
		t.Errorf("control: with %s dropped from %s, the inventory found nothing wrong", first.key, file)
	}
}

// TestSplitLeavesAnUnnamedDeclarationInNatsGo: a declaration split.json does not name, a new one
// and a renamed one, stays in nats.go with its bytes and prints "unassigned <key>", and the old
// name prints "absent <key>". The control names both in a copy of the table, and they move.
func TestSplitLeavesAnUnnamedDeclarationInNatsGo(t *testing.T) {
	src := fixture(t, "split/nats.go")
	src = strings.ReplaceAll(src, "checkSubject", "validateSubject")
	src = replaceOnce(t, src, "// Publish publishes item on subject.\n",
		"// Flush waits until the server took what the client sent.\nfunc (c *Client) Flush() error { return c.conn.Flush() }\n\n// Publish publishes item on subject.\n")
	printed, files := splitCommand(t, src)
	for _, line := range []string{"unassigned validateSubject", "unassigned Client.Flush", "absent checkSubject"} {
		if !slices.Contains(strings.Split(printed, "\n"), line) {
			t.Errorf("split printed no line %q:\n%s", line, printed)
		}
	}
	if problems := inventory(src, files, shippedTable(t)); len(problems) > 0 {
		t.Fatalf("the split is wrong:\n%s", strings.Join(problems, "\n"))
	}
	named := maps.Clone(shippedTable(t))
	named["publish_refusals.go"] = append(slices.Clone(named["publish_refusals.go"]), "validateSubject")
	named["client_state.go"] = append(slices.Clone(named["client_state.go"]), "Client.Flush")
	printed, files = splitWith(t, src, named)
	if lines := linesWith(printed, "unassigned "); len(lines) > 0 {
		t.Errorf("with both named, split printed %q", lines)
	}
	if problems := inventory(src, files, named); len(problems) > 0 {
		t.Errorf("with both named, the split is wrong:\n%s", strings.Join(problems, "\n"))
	}
}

// TestSplitKeepsAHelperImportAndRestoresNoRemovedDeclaration: a nats.go whose untilStopped was
// replaced by serviceboot.FromStop splits as it is: split.json's key for untilStopped prints
// "absent", no file declares untilStopped, and the serviceboot import stands beside its caller in
// deployed_subjects.go alone. The control is the fixture before the replacement, which the same
// reading finds untilStopped in and no serviceboot import.
func TestSplitKeepsAHelperImportAndRestoresNoRemovedDeclaration(t *testing.T) {
	const serviceboot = "github.com/sjawhar/envoy/internal/serviceboot"
	reading := func(t *testing.T, files map[string][]byte) (declaring, importing []string) {
		t.Helper()
		for _, name := range slices.Sorted(maps.Keys(files)) {
			g, err := parseGo(name, files[name])
			if err != nil {
				t.Fatal(err)
			}
			for _, d := range g.declarations {
				if d.key == "Client.untilStopped" {
					declaring = append(declaring, name)
				}
			}
			for _, imp := range g.imports {
				if imp.path == serviceboot {
					importing = append(importing, name)
				}
			}
		}
		return declaring, importing
	}

	src := fixture(t, "split/nats-fromstop.go")
	printed, files := splitCommand(t, src)
	if !slices.Contains(strings.Split(printed, "\n"), "absent Client.untilStopped") {
		t.Errorf("split printed no line \"absent Client.untilStopped\":\n%s", printed)
	}
	if problems := inventory(src, files, shippedTable(t)); len(problems) > 0 {
		t.Fatalf("the split is wrong:\n%s", strings.Join(problems, "\n"))
	}
	if declaring, importing := reading(t, files); len(declaring) > 0 || !slices.Equal(importing, []string{"deployed_subjects.go"}) {
		t.Errorf("untilStopped declared in %q and serviceboot imported in %q, want in no file and in [deployed_subjects.go]", declaring, importing)
	}

	_, files = splitCommand(t, fixture(t, "split/nats.go"))
	if declaring, importing := reading(t, files); !slices.Equal(declaring, []string{"deployed_subjects.go"}) || len(importing) > 0 {
		t.Errorf("control: untilStopped declared in %q and serviceboot imported in %q", declaring, importing)
	}
}

// TestSplitWritesTheBuildFileAsGazelleWould: the srcs split writes equal Gazelle's. unsplit.bazel
// is package bus's BUILD.bazel as committed, which Gazelle wrote over unsplit-files.txt, the
// package's files; split.bazel holds those and the files split.json names, in Gazelle's order.
// The third case holds names a byte order sorts otherwise, a name the directory lacks, and two
// files with a build constraint, of which the srcs Gazelle wrote hold one.
func TestSplitWritesTheBuildFileAsGazelleWould(t *testing.T) {
	unsplit, splitBuild := fixture(t, "gazelle/unsplit.bazel"), fixture(t, "gazelle/split.bazel")
	names := strings.Fields(fixture(t, "gazelle/unsplit-files.txt"))
	splitNames := slices.Clone(names)
	for file := range shippedTable(t) {
		if !slices.Contains(splitNames, file) {
			splitNames = append(splitNames, file)
		}
	}
	tree := func(names []string) map[string]string {
		files := map[string]string{}
		for _, name := range names {
			files[name] = "package bus\n"
		}
		return files
	}
	small := func(srcs string) string {
		return "load(\"//bazel/go:defs.bzl\", \"go_library\")\n\ngo_library(\n    name = \"bus\",\n    srcs = [" + srcs + "],\n    importpath = \"github.com/sjawhar/envoy/internal/bus\",\n)\n"
	}
	for _, c := range []struct {
		name        string
		files       map[string]string
		build, want string
	}{
		{"the unsplit tree", tree(names), splitBuild, unsplit},
		{"the split tree", tree(splitNames), unsplit, splitBuild},
		{"names and constraints", map[string]string{
			"kv.go": "package bus\n", "kv-legacy.go": "package bus\n", "kv_x.go": "package bus\n", "kv_test.go": "package bus\n",
			"capture.go": "//go:build capture\n\npackage bus\n", "norace.go": "//go:build !race\n\npackage bus\n",
		}, small("\n        \"norace.go\",\n        \"old.go\",\n    "), small("\n        \"kv.go\",\n        \"kv-legacy.go\",\n        \"kv_x.go\",\n        \"norace.go\",\n    ")},
		{"one name", map[string]string{"nats.go": "package bus\n", "nats_test.go": "package bus\n"}, small("\n        \"a.go\",\n        \"b.go\",\n    "), small(`"nats.go"`)},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFiles(t, dir, c.files)
			held, err := readSrcs([]byte(c.build))
			if err != nil {
				t.Fatal(err)
			}
			srcs, err := librarySrcs(dir, held)
			if err != nil {
				t.Fatal(err)
			}
			got, err := writeSrcs([]byte(c.build), srcs)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != c.want {
				t.Errorf("BUILD.bazel:\n%s\nwant:\n%s", got, c.want)
			}
		})
	}
}

// gitIn runs git in dir, a repository the test made, and returns what it printed.
func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// newRepository makes a git repository of files and returns its directory and its commit.
func newRepository(t *testing.T, files map[string]string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	gitIn(t, dir, "init", "-q")
	return dir, commitFiles(t, dir, files, "base")
}

// commitFiles writes files into dir's checkout and commits them on what it has checked out.
func commitFiles(t *testing.T, dir string, files map[string]string, message string) string {
	t.Helper()
	writeFiles(t, dir, files)
	gitIn(t, dir, "add", "-A")
	gitIn(t, dir, "commit", "-q", "-m", message)
	return gitIn(t, dir, "rev-parse", "HEAD")
}

// commitOn commits files on commit.
func commitOn(t *testing.T, dir, commit string, files map[string]string, message string) string {
	t.Helper()
	gitIn(t, dir, "checkout", "-q", "--detach", commit)
	return commitFiles(t, dir, files, message)
}

// splitOn runs `bus-split split` in a checkout of commit and commits what it wrote.
func splitOn(t *testing.T, dir, commit string) string {
	t.Helper()
	gitIn(t, dir, "checkout", "-q", "--detach", commit)
	var out, errOut bytes.Buffer
	if code := run(dir, []string{"split", "."}, &out, &errOut); code != 0 {
		t.Fatalf("split exited %d: %s", code, errOut.String())
	}
	return commitFiles(t, dir, nil, "refactor: split nats.go")
}

func readAt(t *testing.T, dir, commit, file string) string {
	t.Helper()
	return gitIn(t, dir, "show", commit+":"+file) + "\n"
}

// runIn runs the program in dir and returns what it printed and its exit code.
func runIn(t *testing.T, dir string, args ...string) (string, int) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := run(dir, args, &out, &errOut)
	if errOut.Len() > 0 {
		t.Logf("bus-split %s: %s", strings.Join(args, " "), errOut.String())
	}
	return out.String(), code
}

// busFiles is a repository whose package bus holds nats.go, a BUILD.bazel and a test.
func busFiles(nats string) map[string]string {
	return map[string]string{
		busDir + "/nats.go":      nats,
		busDir + "/BUILD.bazel":  minimalBuild,
		busDir + "/nats_test.go": "package bus\n\nimport \"testing\"\n\nfunc TestNothing(t *testing.T) {}\n",
		"README.md":              "A repository of a test's.\n",
	}
}

// TestCheckFailsOnAChangedStatement: check prints "move only" for a split commit and its parent;
// one statement changed in one output file fails it, naming the declaration at both, and so does
// a changed test file of the package.
func TestCheckFailsOnAChangedStatement(t *testing.T) {
	dir, base := newRepository(t, busFiles(fixture(t, "split/nats.go")))
	moved := splitOn(t, dir, base)
	if out, code := runIn(t, dir, "check", base, moved); code != 0 || out != "move only\n" {
		t.Fatalf("check of the split exited %d:\n%s", code, out)
	}

	publish := readAt(t, dir, moved, busDir+"/publish.go")
	changed := commitOn(t, dir, moved, map[string]string{
		busDir + "/publish.go": replaceOnce(t, publish, "return c.conn.Publish(subject, []byte(item.ID))", "return c.conn.Publish(subject, nil)"),
	}, "change a statement")
	want := "only before: declaration Client.Publish in packages/envoy/internal/bus/nats.go\n" +
		"only after: declaration Client.Publish in packages/envoy/internal/bus/publish.go\n"
	if out, code := runIn(t, dir, "check", base, changed); code != exitDifferent || out != want {
		t.Errorf("check of a changed statement exited %d:\n%s\nwant 1:\n%s", code, out, want)
	}

	test := commitOn(t, dir, moved, map[string]string{
		busDir + "/nats_test.go": "package bus\n\nimport \"testing\"\n\nfunc TestSomething(t *testing.T) {}\n",
	}, "change a test")
	if out, code := runIn(t, dir, "check", base, test); code != exitDifferent || out != "changed: packages/envoy/internal/bus/nats_test.go\n" {
		t.Errorf("check of a changed test exited %d:\n%s", code, out)
	}
}

// withConnectTimeout is the option the replay tests' branch adds.
const withConnectTimeout = "// WithConnectTimeout bounds the connection's dial.\n" +
	"func WithConnectTimeout(timeout time.Duration) DialOption {\n" +
	"\treturn func(o *connectOpts) { o.connectTimeout = timeout }\n" +
	"}\n\n"

// branchHead is nats with the replay tests' branch change: an option, a connectOpts field, and a
// statement in a publish function that names a new import.
func branchHead(t *testing.T, nats string) string {
	t.Helper()
	nats = replaceOnce(t, nats, "\ttimeout time.Duration\n", "\ttimeout time.Duration\n\n\tconnectTimeout time.Duration\n")
	nats = replaceOnce(t, nats, "// The transports a subscription can take.\n", withConnectTimeout+"// The transports a subscription can take.\n")
	nats = replaceOnce(t, nats, "\t\treturn errStopped\n\t}\n", "\t\treturn errStopped\n\t}\n\tslog.Debug(\"publish\", \"subject\", subject)\n")
	return replaceOnce(t, nats, "\t\"fmt\"\n", "\t\"fmt\"\n\t\"log/slog\"\n")
}

// replayed are the commits T(B) and T(H) replay printed.
func replayed(t *testing.T, out string) (string, string) {
	t.Helper()
	var tb, th string
	for _, line := range strings.Split(out, "\n") {
		if commit, ok := strings.CutPrefix(line, "T(B) "); ok {
			tb = commit
		}
		if commit, ok := strings.CutPrefix(line, "T(H) "); ok {
			th = commit
		}
	}
	if tb == "" || th == "" {
		t.Fatalf("replay printed no T(B) or no T(H):\n%s", out)
	}
	return tb, th
}

// TestReplayKeepsABranchFeatureChange: a branch whose head adds an option, a connectOpts field
// and a statement in a publish function replays with "feature: kept": T(B) is the move-only split
// of B on B, T(H) is on T(B), and T(H) holds the option in nats.go, which split.json names no
// file for, and the statement in publish.go with the import it names.
func TestReplayKeepsABranchFeatureChange(t *testing.T) {
	nats := fixture(t, "split/nats.go")
	dir, base := newRepository(t, busFiles(nats))
	head := commitOn(t, dir, base, map[string]string{busDir + "/nats.go": branchHead(t, nats)}, "feat: bound the dial")
	out, code := runIn(t, dir, "replay", "--base", base, "--head", head)
	if code != 0 || !strings.HasSuffix(out, "\nfeature: kept\n") {
		t.Fatalf("replay exited %d:\n%s", code, out)
	}
	tb, th := replayed(t, out)
	if parent := gitIn(t, dir, "rev-parse", tb+"^"); parent != base {
		t.Errorf("T(B)'s parent is %s, not B %s", parent, base)
	}
	if parent := gitIn(t, dir, "rev-parse", th+"^"); parent != tb {
		t.Errorf("T(H)'s parent is %s, not T(B) %s", parent, tb)
	}
	if out, code := runIn(t, dir, "check", base, tb); code != 0 {
		t.Errorf("check of B and T(B) exited %d:\n%s", code, out)
	}
	if !strings.Contains(out, "\n  unassigned WithConnectTimeout\n") {
		t.Errorf("replay printed no unassigned line for the option:\n%s", out)
	}
	if natsGo := readAt(t, dir, th, busDir+"/nats.go"); !strings.Contains(natsGo, withConnectTimeout) {
		t.Errorf("T(H)'s nats.go holds no option:\n%s", natsGo)
	}
	if publish := readAt(t, dir, th, busDir+"/publish.go"); !strings.Contains(publish, "\tslog.Debug(\"publish\", \"subject\", subject)\n") || !strings.Contains(publish, "\t\"log/slog\"\n") {
		t.Errorf("T(H)'s publish.go holds no statement or no import:\n%s", publish)
	}
}

// TestReplayFailsWhenTheOutputLosesABranchDeclaration: the replay's comparison fails a T(H) that
// lost a declaration the branch added, and names it; the T(H) replay wrote passes it.
func TestReplayFailsWhenTheOutputLosesABranchDeclaration(t *testing.T) {
	nats := fixture(t, "split/nats.go")
	dir, base := newRepository(t, busFiles(nats))
	head := commitOn(t, dir, base, map[string]string{busDir + "/nats.go": branchHead(t, nats)}, "feat: bound the dial")
	out, code := runIn(t, dir, "replay", "--base", base, "--head", head)
	if code != 0 {
		t.Fatalf("replay exited %d:\n%s", code, out)
	}
	tb, th := replayed(t, out)
	r, tab := repository{dir: dir}, shippedTable(t)
	if differences, err := featureDifferences(r, [4]string{base, head, tb, th}, tab); err != nil || len(differences) > 0 {
		t.Fatalf("the T(H) replay wrote: %v %q", err, differences)
	}
	lost := commitOn(t, dir, th, map[string]string{
		busDir + "/nats.go": replaceOnce(t, readAt(t, dir, th, busDir+"/nats.go"), withConnectTimeout, ""),
	}, "lose the option")
	differences, err := featureDifferences(r, [4]string{base, head, tb, lost}, tab)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"declaration WithConnectTimeout: added from B to H, not from T(B) to T(H)"}; !slices.Equal(differences, want) {
		t.Errorf("differences %q, want %q", differences, want)
	}
}

func commitCount(t *testing.T, dir string) int {
	t.Helper()
	return strings.Count(gitIn(t, dir, "cat-file", "--batch-all-objects", "--batch-check=%(objecttype)")+"\n", "commit\n")
}

// TestReplayLeavesASemanticConflictForItsAuthor: where U, on the split, changed the statement of
// Publish that H changed, replay --onto lists publish.go, writes no merge commit and exits 2. The
// control is a U that changed another function, which merges into a commit with parents T(H) and U.
func TestReplayLeavesASemanticConflictForItsAuthor(t *testing.T) {
	nats := fixture(t, "split/nats.go")
	dir, base := newRepository(t, busFiles(nats))
	const statement = "\treturn c.conn.Publish(subject, []byte(item.ID))\n"
	head := commitOn(t, dir, base, map[string]string{
		busDir + "/nats.go": replaceOnce(t, nats, statement, "\treturn c.conn.Publish(subject+\".head\", []byte(item.ID))\n"),
	}, "head")
	moved := splitOn(t, dir, base)
	onto := commitOn(t, dir, moved, map[string]string{
		busDir + "/publish.go": replaceOnce(t, readAt(t, dir, moved, busDir+"/publish.go"), statement, "\treturn c.conn.Publish(subject+\".onto\", []byte(item.ID))\n"),
	}, "onto")
	before := commitCount(t, dir)
	out, code := runIn(t, dir, "replay", "--base", base, "--head", head, "--onto", onto)
	if code != exitConflict || !strings.HasSuffix(out, "\nfeature: kept\nconflict packages/envoy/internal/bus/publish.go\n") {
		t.Fatalf("replay --onto exited %d:\n%s", code, out)
	}
	if written := commitCount(t, dir) - before; written != 2 {
		t.Errorf("replay --onto wrote %d commits, want T(B) and T(H) alone", written)
	}

	clean := commitOn(t, dir, moved, map[string]string{
		busDir + "/client_state.go": replaceOnce(t, readAt(t, dir, moved, busDir+"/client_state.go"),
			"return c.conn != nil && c.conn.IsConnected()", "return c.conn != nil && c.conn.IsConnected() && !c.conn.IsDraining()"),
	}, "clean")
	out, code = runIn(t, dir, "replay", "--base", base, "--head", head, "--onto", clean)
	_, th := replayed(t, out)
	merge := linesWith(out, "merge ")
	if code != 0 || len(merge) != 1 {
		t.Fatalf("replay --onto a clean merge exited %d:\n%s", code, out)
	}
	commit := strings.TrimPrefix(merge[0], "merge ")
	if parents := gitIn(t, dir, "rev-list", "--parents", "-n", "1", commit); parents != commit+" "+th+" "+clean {
		t.Errorf("the merge is %s, want %s with parents T(H) %s and U %s", parents, commit, th, clean)
	}
}

// addedBase is a repository with package bus's Client, an envoybus room and a package that holds a
// Client.
func addedBase() map[string]string {
	return map[string]string{
		busDir + "/client.go":                    "package bus\n\nimport \"context\"\n\n// Client is a connection.\ntype Client struct{ name string }\n\n// Publish publishes on subject.\nfunc (c *Client) Publish(ctx context.Context, subject string) error { return nil }\n",
		envoybusDir + "/room.go":                 "package envoybus\n\n// Room is one document room.\ntype Room struct{}\n",
		envoyDir + "/internal/caller/service.go": "package caller\n\nimport \"github.com/sjawhar/envoy/internal/bus\"\n\n// Service holds a client.\ntype Service struct{ store *bus.Client }\n",
	}
}

// TestAddedNamesEachNewOperationWithItsCaller: added lists each exported declaration head adds to
// package bus with the file that uses it, a method called through a field another file declares
// and a type the file only holds a value of included, and prints that each has a caller.
func TestAddedNamesEachNewOperationWithItsCaller(t *testing.T) {
	dir, base := newRepository(t, addedBase())
	head := commitFiles(t, dir, map[string]string{
		busDir + "/store.go": "package bus\n\nimport \"context\"\n\n// PublicationID names one publication.\ntype PublicationID string\n\n" +
			"// StoredAck is the acknowledgement of a stored publication.\ntype StoredAck struct{ Sequence uint64 }\n\n" +
			"// Store stores a publication on subject.\nfunc (c *Client) Store(ctx context.Context, subject string, id PublicationID) (StoredAck, error) { return StoredAck{}, nil }\n",
		envoyDir + "/internal/caller/save.go": "package caller\n\nimport (\n\t\"context\"\n\n\t\"github.com/sjawhar/envoy/internal/bus\"\n)\n\n" +
			"func (s *Service) save(ctx context.Context) error {\n\tack, err := s.store.Store(ctx, \"subject\", bus.PublicationID(\"id\"))\n\t_ = ack.Sequence\n\treturn err\n}\n",
	}, "head")
	want := "bus Client.Store: packages/envoy/internal/caller/save.go\n" +
		"bus PublicationID: packages/envoy/internal/caller/save.go (not an operation)\n" +
		"bus StoredAck: packages/envoy/internal/caller/save.go (not an operation)\n" +
		"each added operation has a caller\n"
	if out, code := runIn(t, dir, "added", base, head); code != 0 || out != want {
		t.Errorf("added exited %d:\n%s\nwant 0:\n%s", code, out, want)
	}
}

// TestAddedFindsTheCallerFromTheModuleDirectory: run from packages/envoy, where the README runs
// it, added finds the same caller as from the repository's root, since every path it gives git is
// from the root.
func TestAddedFindsTheCallerFromTheModuleDirectory(t *testing.T) {
	dir, base := newRepository(t, addedBase())
	head := commitFiles(t, dir, map[string]string{
		busDir + "/tail.go": "package bus\n\nfunc (c *Client) TailEnvelopes() error { return nil }\n",
		envoyDir + "/cmd/natstail/main.go": "package main\n\nimport \"github.com/sjawhar/envoy/internal/bus\"\n\n" +
			"func tail(c *bus.Client) error { return c.TailEnvelopes() }\n",
	}, "add a tail operation and its caller")
	want := "bus Client.TailEnvelopes: packages/envoy/cmd/natstail/main.go\n" +
		"each added operation has a caller\n"
	for _, cwd := range []string{dir, filepath.Join(dir, filepath.FromSlash(envoyDir))} {
		t.Run(filepath.Base(cwd), func(t *testing.T) {
			if out, code := runIn(t, cwd, "added", base, head); code != 0 || out != want {
				t.Errorf("added from %s exited %d:\n%s\nwant 0:\n%s", cwd, code, out, want)
			}
		})
	}
}

func TestAddedListsANewErrorValueWithoutFailing(t *testing.T) {
	files := addedBase()
	dir, base := newRepository(t, files)
	head := commitFiles(t, dir, map[string]string{
		busDir + "/client.go": replaceOnce(t, files[busDir+"/client.go"], "error { return nil }", "error { return ErrNoStreamResponder }"),
		busDir + "/refusal.go": `package bus

type noStreamResponder struct{}

func (noStreamResponder) Error() string { return "no stream responder" }

func (*noStreamResponder) Unwrap() error { return nil }

func (*noStreamResponder) Is(target error) bool {
	_, ok := target.(*noStreamResponder)
	return ok
}

var ErrNoStreamResponder = &noStreamResponder{}
`,
	}, "return a new error value")
	want := "bus ErrNoStreamResponder: no caller (not an operation)\n" +
		"bus noStreamResponder.Error: no caller (not an operation)\n" +
		"bus noStreamResponder.Is: no caller (not an operation)\n" +
		"bus noStreamResponder.Unwrap: no caller (not an operation)\n" +
		"each added operation has a caller\n"
	if out, code := runIn(t, dir, "added", base, head); code != 0 || out != want {
		t.Errorf("added exited %d:\n%s\nwant 0:\n%s", code, out, want)
	}
}

func TestAddedListsUnusedTypesAndConstantsWithoutFailing(t *testing.T) {
	dir, base := newRepository(t, addedBase())
	head := commitFiles(t, dir, map[string]string{
		busDir + "/status.go": "package bus\n\ntype StreamState int\n\nconst StreamUnavailable StreamState = 1\n",
	}, "add result declarations")
	want := "bus StreamState: no caller (not an operation)\n" +
		"bus StreamUnavailable: no caller (not an operation)\n" +
		"each added operation has a caller\n"
	if out, code := runIn(t, dir, "added", base, head); code != 0 || out != want {
		t.Errorf("added exited %d:\n%s\nwant 0:\n%s", code, out, want)
	}
}

// TestAddedFailsOnAnOperationWithNoCaller: a bus operation that only bus itself, a package under
// internal/bus, a test and a method of the same name on another type call has no caller.
func TestAddedFailsOnAnOperationWithNoCaller(t *testing.T) {
	dir, base := newRepository(t, addedBase())
	head := commitFiles(t, dir, map[string]string{
		busDir + "/consume.go":                        "package bus\n\n// Consume takes each message.\nfunc (c *Client) Consume() error { return nil }\n\nfunc (c *Client) drain() error { return c.Consume() }\n",
		busDir + "/consume_options.go":                "package bus\n\ntype consumeOption func()\n\nfunc WithSlots(slots chan struct{}) consumeOption { return func() {} }\n",
		busDir + "/bustest/bustest.go":                "package bustest\n\nimport \"github.com/sjawhar/envoy/internal/bus\"\n\n// Drain consumes on c.\nfunc Drain(c *bus.Client) error { return c.Consume() }\n",
		envoyDir + "/internal/caller/service_test.go": "package caller\n\nimport \"testing\"\n\nfunc TestConsume(t *testing.T) { _ = (&Service{}).store.Consume() }\n",
		envoyDir + "/internal/caller/queue.go":        "package caller\n\ntype queue struct{}\n\nfunc (queue) Consume() error { return nil }\n\nfunc (s *Service) next() error { return queue{}.Consume() }\n",
	}, "head")
	if out, code := runIn(t, dir, "added", base, head); code != exitDifferent || out != "bus Client.Consume: no caller\nbus WithSlots: no caller\n" {
		t.Errorf("added exited %d:\n%s", code, out)
	}
}

// TestAddedFailsOnAnEnvoybusAddition: an exported declaration head adds to envoybus fails added,
// though a file calls it.
func TestAddedFailsOnAnEnvoybusAddition(t *testing.T) {
	dir, base := newRepository(t, addedBase())
	head := commitFiles(t, dir, map[string]string{
		envoybusDir + "/publish.go":           "package envoybus\n\n// Publish publishes in the room.\nfunc (r *Room) Publish() error { return nil }\n",
		envoyDir + "/internal/caller/room.go": "package caller\n\nimport \"github.com/sjawhar/envoy/envoybus\"\n\nfunc publish(r *envoybus.Room) error { return r.Publish() }\n",
	}, "head")
	if out, code := runIn(t, dir, "added", base, head); code != exitDifferent || out != "envoybus Room.Publish: added to envoybus\n" {
		t.Errorf("added exited %d:\n%s", code, out)
	}
}
