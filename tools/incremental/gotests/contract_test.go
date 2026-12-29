package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The cases of the engine's contract that another language's plug-in found first: what stands behind a name changes and
// the name does not, a path can no longer be opened, another reason why a file is missing, a whole path into another
// checkout, and a change that is taken back while a run goes on.

// madeCompiler makes the C compiler that CC names: it says this version, and defines WORD for all that it compiles.
type madeCompiler struct{ file, version, word string }

const realCompiler = "/usr/bin/cc"

// starter is that compiler, a program that starts the real one. Then is what it does once it has linked a test binary.
const starter = `#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/wait.h>
#include <unistd.h>

int main(int n, char **given) {
	int links = 0, how = 0;
	char **args = calloc(n + 2, sizeof *args);
	args[0] = REAL;
	args[1] = "-DWORD=" WORD_OF;
	for (int i = 1; i < n; i++) {
		size_t long_is = strlen(given[i]), name = strlen("/project.test");
		if (strcmp(given[i], "-###") == 0) fprintf(stderr, "our cc version " VERSION_OF "\n");
		if (long_is > name && strcmp(given[i] + long_is - name, "/project.test") == 0) links = 1;
		args[i + 1] = given[i];
	}
	pid_t child = fork();
	if (child == 0) {
		execv(args[0], args);
		_exit(127);
	}
	waitpid(child, &how, 0);
	if (links && system(THEN) != 0) return 126;
	return WIFEXITED(how) ? WEXITSTATUS(how) : 125;
}
`

// put makes the program at that file, as another file in place of an older one, since one that runs cannot be written to.
func (c madeCompiler) put(h *host, file, then string) { c.start(h.t, realCompiler, file, then) }

func (c madeCompiler) start(t *testing.T, real, file, then string) {
	t.Helper()
	source := filepath.Join(t.TempDir(), "starter.c")
	if err := os.WriteFile(source, []byte(starter), 0o644); err != nil {
		t.Fatal(err)
	}
	args := []string{"-o", file + ".new", source}
	for name, text := range map[string]string{"REAL": real, "VERSION_OF": c.version, "WORD_OF": c.word, "THEN": then + ":"} {
		args = append(args, fmt.Sprintf("-D%s=%q", name, text))
	}
	if out, err := exec.Command(realCompiler, args...).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if err := os.Rename(file+".new", file); err != nil {
		t.Fatal(err)
	}
}

// program writes a program as another file in place of an older one, since one that runs cannot be written to.
func (h *host) program(file, text string) {
	h.t.Helper()
	if err := os.WriteFile(file+".new", []byte(text), 0o755); err != nil {
		h.t.Fatal(err)
	}
	if err := os.Rename(file+".new", file); err != nil {
		h.t.Fatal(err)
	}
}

func needsCompiler(t *testing.T) {
	t.Helper()
	if _, err := os.Stat(realCompiler); err != nil {
		t.Skip("it needs a C compiler:", err)
	}
}

const returnsWord = "static int count(void) { return WORD; }\n"

// withCompiler gives the host this compiler, and the module of withC, whose function returns the compiler's word.
func withCompiler(c *madeCompiler, version, word string) func(*host) {
	return func(h *host) {
		*c = madeCompiler{filepath.Join(h.t.TempDir(), "cc"), version, word}
		c.put(h, c.file, "")
		h.env = append(h.env, "CC="+c.file)
		withC(returnsWord)(h)
	}
}

// Number 34: the compiler behind CC is another program, and the text of CC is the same.
func TestDoubtAnotherCompilerBehindTheSameName(t *testing.T) {
	needsCompiler(t)
	var cc madeCompiler
	doubt{
		files: foreign,
		env:   []string{"CGO_ENABLED=1"},
		make:  withCompiler(&cc, "1.2", "2"),
		test:  "TestForeign",
		again: true,
		sees:  editing("p_test.go", "want = 2", "want = 1 << 20"),
		miss:  func(h *host) { madeCompiler{cc.file, "1.1", "1"}.put(h, cc.file, "") },
	}.run(t)
}

// The same where only Go's own packages hold C: the analysis then rests on a list of files that is complete.
func TestDoubtACompilerOfGosOwnPackagesThatFails(t *testing.T) {
	needsCompiler(t)
	var cc madeCompiler
	doubt{
		files: map[string]string{"p_test.go": "package project\n\nimport (\n\t\"net\"\n\t\"testing\"\n)\n\nfunc TestForeign(t *testing.T) {\n\tif net.ParseIP(\"::1\") == nil {\n\t\tt.Fatal(1)\n\t}\n}\n"},
		env:   []string{"CGO_ENABLED=1"},
		make:  withCompiler(&cc, "1.2", "2"),
		test:  "TestForeign",
		sees:  editing("p_test.go", "== nil", "!= nil"),
		miss:  func(h *host) { h.program(cc.file, "#!/bin/sh\necho broken >&2\nexit 1\n") },
	}.run(t)
}

// Where CGO_ENABLED and CC are not set, the go command compiles C if it finds a compiler.
func TestDoubtACompilerThatComes(t *testing.T) {
	needsCompiler(t)
	var programs string
	doubt{
		files: map[string]string{
			"with.go":    "//go:build cgo\n\npackage project\n\nconst with = true\n",
			"without.go": "//go:build !cgo\n\npackage project\n\nconst with = false\n",
			"p_test.go":  "package project\n\nimport \"testing\"\n\nfunc TestWithout(t *testing.T) {\n\tif with {\n\t\tt.Fatal(with)\n\t}\n}\n",
		},
		make: func(h *host) {
			h.unset = append(h.unset, "CGO_ENABLED", "CC")
			programs = h.t.TempDir()
			for _, name := range []string{"go", "git", "sh"} {
				at, err := exec.LookPath(name)
				if err == nil {
					err = os.Symlink(at, filepath.Join(programs, name))
				}
				if err != nil {
					h.t.Fatal(err)
				}
			}
			h.env = append(h.env, "PATH="+programs)
		},
		test: "TestWithout",
		sees: editing("without.go", "false", "true"),
		miss: func(h *host) {
			for _, name := range []string{"gcc", "clang", "cc"} {
				if err := os.Symlink(realCompiler, filepath.Join(programs, name)); err != nil {
					h.t.Fatal(err)
				}
			}
		},
	}.run(t)
}

// The go command knows a compiler by the version that it says. So with another compiler of the same version go test gives
// its older result, and only one that begins from nothing gives the new one. The test runs here all the same.
func TestAnotherCompilerOfTheSameVersionRunsTheTest(t *testing.T) {
	needsCompiler(t)
	var cc madeCompiler
	w := watch(t, foreign)
	// A cache of its own: Go knows a compiler by its version alone, so in the one that all tests share, what go test says
	// below would depend on which test compiled first.
	w.env = append(w.env, "CGO_ENABLED=1", "GOCACHE="+t.TempDir())
	withCompiler(&cc, "1.2", "2")(w.host)
	w.settled()
	madeCompiler{cc.file, "1.2", "1"}.put(w.host, cc.file, "")
	if lines, _, _ := w.try("run", w.program, w.store); !strings.HasPrefix(lines[0], "failed ") {
		t.Errorf("the test fails with another compiler that says the same version, and the engine says %q", lines)
	}
	was := w.goTest("TestForeign")
	w.env = append(w.env, "GOCACHE="+t.TempDir())
	if now := w.goTest("TestForeign"); was != "PASS" || now != "FAIL" {
		t.Errorf("go test says %s, and %s from an empty cache; want PASS and FAIL", was, now)
	}
}

// Number 34 for what a program loads as it runs: a library comes that is found before the one that was loaded.
func TestDoubtALibraryThatIsFoundFirst(t *testing.T) {
	needsCompiler(t)
	dir := ""
	library := func(h *host, place, word string) {
		h.write("word.c", "int word(void) { return "+word+"; }\n")
		if out, err := exec.Command(realCompiler, "-shared", "-fPIC", "-o", filepath.Join(dir, place, "libword.so"), filepath.Join(h.root, "word.c")).CombinedOutput(); err != nil {
			h.t.Fatalf("%v\n%s", err, out)
		}
		h.remove("word.c")
	}
	doubt{
		files: foreign,
		env:   []string{"CGO_ENABLED=1"},
		make: func(h *host) {
			dir = h.t.TempDir()
			for _, place := range []string{"first", "second"} {
				if err := os.Mkdir(filepath.Join(dir, place), 0o755); err != nil {
					h.t.Fatal(err)
				}
			}
			library(h, "second", "2")
			h.env = append(h.env, "LD_LIBRARY_PATH="+filepath.Join(dir, "first")+":"+filepath.Join(dir, "second"))
			withC("#cgo LDFLAGS: -ldl\n#include <dlfcn.h>\nstatic int count(void) {\n\tvoid *all = dlopen(\"libword.so\", RTLD_NOW);\n\tint (*word)(void) = all ? (int (*)(void))dlsym(all, \"word\") : 0;\n\treturn word ? word() : 0;\n}\n")(h)
		},
		test:   "TestForeign",
		again:  true,
		engine: true,
		sees:   func(h *host) { library(h, "second", "1") },
		miss:   func(h *host) { library(h, "first", "1") },
	}.run(t)
}

func needsRights(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("this user may open everything")
	}
}

// allow sets what may be done with a path of the project, until the test ends.
func (h *host) allow(name string, mode os.FileMode) {
	h.t.Helper()
	at := filepath.Join(h.root, name)
	if err := os.Chmod(at, mode); err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { _ = os.Chmod(at, 0o755) })
}

const opens = `package project

import (
	"errors"
	"os"
	"syscall"
	"testing"
)

func TestWrites(t *testing.T) {
	f, err := os.OpenFile("data.txt", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
}

func TestLists(t *testing.T) {
	if _, err := os.ReadDir("dir"); err != nil {
		t.Fatal(err)
	}
}

func TestMissing(t *testing.T) {
	if _, err := os.Stat("dir/sub/x.txt"); !errors.Is(err, syscall.ENOENT) {
		t.Fatal(err)
	}
}
`

// Number 42: a file that was opened to write is there with the same content, and may no longer be written to.
func TestDoubtAFileThatMayNoLongerBeWritten(t *testing.T) {
	needsRights(t)
	doubt{
		files:  map[string]string{"p_test.go": opens, "data.txt": "one", "dir/a.txt": "a"},
		test:   "TestWrites",
		engine: true,
		sees:   func(h *host) { h.remove("data.txt") },
		miss:   func(h *host) { h.allow("data.txt", 0o444) },
	}.run(t)
}

// Number 42 for a directory: its names are the same, and nobody may list them.
func TestDoubtADirectoryThatMayNoLongerBeListed(t *testing.T) {
	needsRights(t)
	doubt{
		files:  map[string]string{"p_test.go": opens, "data.txt": "one", "dir/a.txt": "a"},
		test:   "TestLists",
		engine: true,
		sees:   func(h *host) { h.remove("dir/a.txt"); h.remove("dir") },
		miss:   func(h *host) { h.allow("dir", 0o311) },
	}.run(t)
}

// Number 43: the file is missing as before, and now for another reason, which is another error.
func TestDoubtAFileThatIsMissingForAnotherReason(t *testing.T) {
	doubt{
		files:  map[string]string{"p_test.go": opens, "data.txt": "one", "dir/a.txt": "a"},
		test:   "TestMissing",
		engine: true,
		sees:   writing("dir/sub/x.txt", "x"),
		miss:   writing("dir/sub", "a file where a directory would be"),
	}.run(t)
}

// Number 44: the test reads by a whole path that a file gives it. In a second checkout with the same store that path
// still leads into the first one, whose file is another by now.
func TestDoubtAWholePathIntoAnotherCheckout(t *testing.T) {
	doubt{
		files: map[string]string{
			"p_test.go": "package project\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestWhole(t *testing.T) {\n\tat, err := os.ReadFile(\"where.txt\")\n\tif err != nil {\n\t\tt.Fatal(err)\n\t}\n\tif data, err := os.ReadFile(string(at)); string(data) != \"one\" {\n\t\tt.Fatal(string(data), err)\n\t}\n}\n",
			"data.txt":  "one",
		},
		make:   func(h *host) { h.write("where.txt", filepath.Join(h.root, "data.txt")) },
		test:   "TestWhole",
		engine: true,
		sees:   writing("data.txt", "two"),
		miss: func(h *host) {
			second := h.t.TempDir()
			if err := os.CopyFS(second, os.DirFS(h.root)); err != nil {
				h.t.Fatal(err)
			}
			h.write("data.txt", "two")
			h.root = second
		},
	}.run(t)
}

// meanwhile makes a script run once in the next build, after the analysis of the test binary and before it is compiled:
// the plug-in then calls the rewriter, here through a program that does this first. It says whether the script has run.
func (h *host) meanwhile() (arm func(script string), done func() bool) {
	h.t.Helper()
	dir := h.t.TempDir()
	at, once := filepath.Join(dir, "rewrite"), filepath.Join(dir, "once")
	real := h.args[1]
	h.args[1] = at
	h.program(at, fmt.Sprintf("#!/bin/sh\nif mkdir '%s.lock' 2>/dev/null; then\n\t[ ! -e '%s' ] || { . '%s' && mv '%s' '%s.done'; }\n\t'%s' \"$@\"\n\tcode=$?\n\t[ ! -e '%s.after' ] || { . '%s.after' && rm '%s.after'; }\n\trmdir '%s.lock'\n\texit $code\nfi\nwhile [ -e '%s.lock' ]; do sleep 0.02; done\nexec \"$0\" \"$@\"\n",
		once, once, once, once, once, real, once, once, once, once, once))
	arm = func(script string) {
		during, after, _ := strings.Cut(script, "\n---\n")
		h.program(once, during+"\n")
		if after != "" {
			h.program(once+".after", after+"\n")
		}
	}
	return arm, func() bool { _, err := os.Stat(once + ".done"); return err == nil }
}

// Number 45: another compiler is there while the test binary is built, and the first one again afterwards. With the first
// one the test fails, and with the other it passes. What passed is not kept for the first.
func TestACompilerThatIsAnotherOneOnlyWhileTheTestIsBuilt(t *testing.T) {
	needsCompiler(t)
	for _, way := range []struct {
		name string
		// again says that the compiler puts the first one back itself, once it has linked the binary.
		again bool
	}{{"until the run has ended", false}, {"until the binary is linked", true}} {
		t.Run(way.name, func(t *testing.T) {
			var first madeCompiler
			h := only(t, foreign)
			h.env = append(h.env, "CGO_ENABLED=1")
			withCompiler(&first, "1.1", "1")(h)
			arm, done := h.meanwhile()
			engine, store := program(t), t.TempDir()
			back, then := filepath.Join(t.TempDir(), "back"), ""
			first.put(h, back, "")
			if way.again {
				then = fmt.Sprintf("cp -p '%s' '%s.back' && mv '%s.back' '%s';", back, first.file, first.file, first.file)
			}
			other := madeCompiler{first.file, "1.2", "2"}
			other.put(h, back+".other", then)
			arm(fmt.Sprintf("cp -p '%s.other' '%s.new' && mv '%s.new' '%s'", back, first.file, first.file, first.file))
			lines, said, err := h.try("run", engine, store)
			if err != nil || !done() || !strings.HasPrefix(lines[0], "ran ") {
				t.Fatalf("the test did not pass with the other compiler (it was there: %t): %v\n%s\n%s", done(), err, strings.Join(lines, "\n"), said)
			}
			first.put(h, first.file, "")
			if now := h.goTest("TestForeign"); now != "FAIL" {
				t.Fatalf("with the first compiler go test says %s, want FAIL", now)
			}
			if held, _ := h.keptBy(engine, store, "TestForeign"); held {
				t.Error("WRONG KEEP: the test passed with a compiler that is not there any more, and is kept")
			}
		})
	}
}

// The same with a source file: the binary is built from an edit that is taken back before the build ends.
func TestAnEditThatIsTakenBackWhileTheTestIsBuilt(t *testing.T) {
	h := only(t, map[string]string{
		"p.go":      "package project\n\nfunc Word() int { return 1 }\n",
		"p_test.go": "package project\n\nimport \"testing\"\n\nfunc TestWord(t *testing.T) {\n\tif Word() != 2 {\n\t\tt.Fatal(Word())\n\t}\n}\n",
	})
	arm, done := h.meanwhile()
	engine, store := program(t), t.TempDir()
	file := filepath.Join(h.root, "p.go")
	arm(fmt.Sprintf("sed -i 's/return 1/return 2/' '%s'\n---\nsed -i 's/return 2/return 1/' '%s'", file, file))
	lines, said, err := h.try("run", engine, store)
	if !done() {
		t.Fatalf("nothing was edited: %v\n%s\n%s", err, strings.Join(lines, "\n"), said)
	}
	if !strings.HasPrefix(lines[0], "ran ") {
		t.Skipf("the edit did not reach the binary: %s", lines)
	}
	if now := h.goTest("TestWord"); now != "FAIL" {
		t.Fatalf("go test says %s, want FAIL", now)
	}
	if held, _ := h.keptBy(engine, store, "TestWord"); held {
		t.Error("WRONG KEEP: the test passed with an edit that is not there any more, and is kept")
	}
}

// ways are a test that takes one of two ways by chance.
var ways = map[string]string{
	"p.go": "package project\n\nfunc A() int { return 1 }\n\nfunc B() int { return 1 }\n\nfunc Unused() int { return 1 }\n\nfunc Each() int { return 0 }\n",
	"p_test.go": "package project\n\nimport (\n\t\"math/rand/v2\"\n\t\"testing\"\n)\n\nfunc TestWay(t *testing.T) {\n\tway := Each()\n\t" +
		"if rand.IntN(2) == 0 {\n\t\tway += A()\n\t} else {\n\t\tway += B()\n\t}\n\tif way < 1 {\n\t\tt.Fatal(way)\n\t}\n}\n",
}

// way tells which way the last run of the test took, from its record.
func (h *host) way(program, store string) string {
	h.t.Helper()
	out, err := exec.Command(program, "show", "--store", store, "example.com/project TestWay").Output()
	if err != nil {
		h.t.Fatal(err)
	}
	var newest struct{ Asked [][2]json.RawMessage }
	if err := json.NewDecoder(strings.NewReader(string(out))).Decode(&newest); err != nil {
		h.t.Fatalf("%v: %s", err, out)
	}
	var took []string
	for _, one := range newest.Asked {
		for _, way := range []string{"A", "B"} {
			if string(one[0]) == fmt.Sprintf(`{"own":["%s","example.com/project.%s"]}`, kindCode, way) {
				took = append(took, way)
			}
		}
	}
	if len(took) != 1 {
		h.t.Fatalf("the record names the ways %v, want one: %s", took, out)
	}
	return took[0]
}

// A test that takes another way from run to run rests on what its earlier runs used too.
func TestATestThatTookAnotherWayRunsForAnEditOfTheOther(t *testing.T) {
	engine := program(t)
	h := only(t, ways)
	store := t.TempDir()
	h.engine(engine, store)
	before := h.way(engine, store)
	last := before
	for i := 1; last == before; i++ {
		if i > 30 {
			t.Fatalf("it took way %s in each of %d runs", before, i)
		}
		h.edit("p.go", fmt.Sprintf("Each() int { return %d }", i-1), fmt.Sprintf("Each() int { return %d }", i))
		if ran, _ := h.engine(engine, store); len(ran) != 1 {
			t.Fatalf("after an edit of what each run uses these ran: %v", ran)
		}
		before, last = last, h.way(engine, store)
	}
	h.edit("p.go", "Unused() int { return 1 }", "Unused() int { return 2 }")
	if ran, _ := h.engine(engine, store); len(ran) != 0 {
		t.Errorf("after an edit of what no run used these ran: %v", ran)
	}
	h.edit("p.go", before+"() int { return 1 }", before+"() int { return 2 }")
	if ran, _ := h.engine(engine, store); len(ran) != 1 {
		t.Errorf("its last run took way %s and the one before it way %s, and an edit of %s ran nothing", last, before, before)
	}
}
