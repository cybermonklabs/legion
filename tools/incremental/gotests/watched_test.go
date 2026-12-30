package main

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Here the engine watches each test (--watch), and nobody vouches for anything. So whatever is kept is kept for what
// the engine saw and for the declarations that the plug-in names.

const root = "example.com/project "

// watching is the engine with its recorder over a project of these files.
type watching struct {
	*host
	program, store string
}

func watch(t *testing.T, files map[string]string) *watching {
	t.Helper()
	return &watching{host: only(t, files), program: program(t), store: t.TempDir()}
}

// run gives each test with the line that the engine says of it.
func (w *watching) run() map[string]string {
	w.t.Helper()
	lines, _ := w.lines(w.program, w.store)
	return byTest(lines)
}

// byTest gives what these lines of the engine say of each test, in whichever package it is.
func byTest(lines []string) map[string]string {
	out := map[string]string{}
	for _, line := range lines {
		word, rest, _ := strings.Cut(line, " ")
		_, rest, _ = strings.Cut(rest, strings.TrimSpace(root))
		_, rest, _ = strings.Cut(rest, " ")
		test, why, _ := strings.Cut(rest, " ")
		if test = strings.TrimSuffix(test, ":"); test == "" || out[test] != "" {
			panic("no test, or a second one of its name: " + line)
		}
		out[test] = word + " " + why
	}
	return out
}

func (w *watching) ran() []string {
	w.t.Helper()
	return thatRan(w.run())
}

func thatRan(all map[string]string) (out []string) {
	for test, said := range all {
		if !strings.HasPrefix(said, "kept ") {
			out = append(out, test)
		}
	}
	slices.Sort(out)
	return out
}

// settled runs the engine until it keeps all, so that a later run is one for the edit.
func (w *watching) settled() {
	w.t.Helper()
	var said map[string]string
	for range 4 {
		if said = w.run(); !slices.ContainsFunc(w.words(said), func(s string) bool { return !strings.HasPrefix(s, "kept ") }) {
			return
		}
	}
	_, warned, _ := w.try("run", w.program, w.store)
	w.t.Fatalf("with no edit the engine does not keep all:\n%s\n%s", strings.Join(w.words(said), "\n"), warned)
}

func (w *watching) words(said map[string]string) (out []string) {
	for test, one := range said {
		out = append(out, one+"   ("+test+")")
	}
	slices.Sort(out)
	return out
}

func (w *watching) expect(what string, tests ...string) {
	w.t.Helper()
	said := w.run()
	if ran := thatRan(said); !slices.Equal(ran, tests) {
		w.t.Errorf("after %s these ran: %v, want %v\n%s", what, ran, tests, strings.Join(w.words(said), "\n"))
	}
}

const lookers = `package project

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
)

func TestDouble(t *testing.T) { t.Log(Double(2)) }

func TestTriple(t *testing.T) { t.Log(Triple(2)) }

func TestProgram(t *testing.T) {
	out, err := exec.Command("/bin/cat", "program.txt").Output()
	if err != nil {
		t.Fatal(err)
	}
	t.Log(string(out))
}

func TestLink(t *testing.T) {
	to, err := os.Readlink("link")
	if err != nil {
		t.Fatal(err)
	}
	t.Log(to)
}

func TestRaw(t *testing.T) {
	fd, err := syscall.Open("raw.txt", syscall.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(fd)
	data := make([]byte, 100)
	n, err := syscall.Read(fd, data)
	t.Log(string(data[:n]), err)
}

func TestTemporary(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "x"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadDir(dir); err != nil {
		t.Fatal(err)
	}
}
`

// lookersIn is a project whose tests each use one thing, most of them in a way of which Go's logger says nothing.
func lookersIn(t *testing.T) *watching {
	t.Helper()
	w := watch(t, map[string]string{
		"p.go":        "package project\n\nfunc Double(n int) int { return 2 * n }\n\nfunc Triple(n int) int { return 3 * n }\n",
		"p_test.go":   lookers,
		"program.txt": "one", "raw.txt": "one", "one.txt": "1", "two.txt": "2",
	})
	if err := os.Symlink("one.txt", filepath.Join(w.root, "link")); err != nil {
		t.Fatal(err)
	}
	return w
}

func TestTheEngineSeesWhatNoLoggerOfGoTells(t *testing.T) {
	t.Parallel()
	w := lookersIn(t)
	link := filepath.Join(w.root, "link")
	w.settled()
	w.expect("no edit")

	w.edit("p.go", "2 * n", "n + n")
	w.expect("an edit to a function that one test runs", "TestDouble")
	w.write("program.txt", "two")
	w.expect("an edit to a file that a started program reads", "TestProgram")
	w.write("raw.txt", "two")
	w.expect("an edit to a file that a test reads by a raw call", "TestRaw")
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("two.txt", link); err != nil {
		t.Fatal(err)
	}
	w.expect("another target of a link", "TestLink")
	w.expect("no further edit")
}

// A test that starts a program finds that the kernel refuses it, and passes. Then the one thing changes on which that rested, and
// the same start would do something else.
func TestARefusedStartOfAProgramCountsByWhyItWasRefused(t *testing.T) {
	t.Parallel()
	const works = "#!/bin/sh\necho it runs\n"
	w := watch(t, map[string]string{
		"p.go": "package project\n",
		"p_test.go": `package project

import (
	"os"
	"os/exec"
	"testing"
)

func start(t *testing.T, name string) {
	out, err := exec.Command(name).CombinedOutput()
	t.Logf("%s %v", out, err)
}

func TestNoRight(t *testing.T) { start(t, "./no-right") }

func TestShut(t *testing.T) { start(t, "./shut/tool") }

func TestNotThere(t *testing.T) { start(t, "./late") }

func TestNoInterpreter(t *testing.T) { start(t, "./script") }

func TestSearched(t *testing.T) {
	here, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", here+"/one:"+here+"/two")
	start(t, "searched")
}
`,
		"no-right": works, "shut/tool": works, "one/searched": "#!/bin/sh\necho the first one\n", "two/searched": works,
	})
	at := func(name string) string { return filepath.Join(w.root, name) }
	may := func(name string, mode os.FileMode) {
		t.Helper()
		if err := os.Chmod(at(name), mode); err != nil {
			t.Fatal(err)
		}
	}
	w.write("script", "#!"+at("interpreter")+"\n")
	may("script", 0o755)
	may("shut/tool", 0o755)
	may("two/searched", 0o755)
	may("shut", 0o600)
	t.Cleanup(func() { may("shut", 0o755) })
	w.settled()
	w.expect("no edit")

	may("no-right", 0o755)
	w.expect("the right to run the program", "TestNoRight")
	may("shut", 0o755)
	w.expect("a way into the directory of the program", "TestShut")
	w.write("late", works)
	w.expect("a program where none was", "TestNotThere")
	if err := os.Symlink("/bin/true", at("interpreter")); err != nil {
		t.Fatal(err)
	}
	w.expect("the interpreter of the script", "TestNoInterpreter")
	may("one/searched", 0o755)
	w.expect("the right to run the first one of its name in PATH", "TestSearched")
	w.expect("no further edit")
}

// A run that is not watched, and in which nobody vouches, makes no record, and uses those of the watched runs.
func TestARunThatIsNotWatchedUsesTheRecordsOfWatchedOnes(t *testing.T) {
	t.Parallel()
	w := lookersIn(t)
	w.settled()
	w.blind = true
	if said := w.run(); slices.ContainsFunc(w.words(said), func(s string) bool { return !strings.HasPrefix(s, "kept ") }) {
		t.Errorf("with no edit and nobody watching:\n%s", strings.Join(w.words(said), "\n"))
	}
	w.write("raw.txt", "two")
	for range 2 {
		w.expect("an edit that nobody sees tested", "TestRaw")
	}
}

// The plug-in gets only the variables that the client gives. So where the list grows, the go command can build another
// binary, though the engine itself had the same variables all the time.
func TestAVariableThatIsNewlyGivenBuildsAnotherBinary(t *testing.T) {
	t.Parallel()
	w := watch(t, map[string]string{
		"p.go":       "package project\n\nfunc Name() string { return name }\n",
		"plain.go":   "//go:build !special\n\npackage project\n\nconst name = \"plain\"\n",
		"special.go": "//go:build special\n\npackage project\n\nconst name = \"special\"\n",
		"p_test.go":  "package project\n\nimport \"testing\"\n\nfunc TestName(t *testing.T) {\n\tif Name() != \"plain\" {\n\t\tt.Fatal(Name())\n\t}\n}\n",
	})
	w.unset = append(w.unset, "GOFLAGS")
	w.env = append(w.env, "GOFLAGS=-tags=special")
	w.withheld = "GOFLAGS"
	w.settled()
	w.withheld = ""
	if lines, _, _ := w.try("run", w.program, w.store); !strings.HasPrefix(lines[0], "failed ") {
		t.Errorf("GOFLAGS now reaches the go command, the test fails with it, and the engine says %q", lines)
	}
}

// In one process nobody can tell which test used what, so each use counts for all.
func TestAWatchedProcessOfManyTestsSharesWhatItUsed(t *testing.T) {
	t.Parallel()
	w := lookersIn(t)
	w.args = append(w.args, "-together")
	w.settled()
	w.edit("p.go", "2 * n", "n + n")
	w.expect("an edit to a function that one test runs", "TestDouble")
	w.settled()
	w.write("raw.txt", "two")
	if ran := w.ran(); !slices.Contains(ran, "TestRaw") {
		t.Errorf("after an edit to a file that one test reads %v ran", ran)
	}
}

// The first is the example of tools/incremental/observer/README.md.
func TestTheNameInAMarkIsWrittenAsTheRecorderReadsIt(t *testing.T) {
	t.Parallel()
	for unit, want := range map[string]string{
		"//pkg:target":          "/marks/begin/%2F%2Fpkg%3Atarget",
		"a.b/c_d-e[race] TestÜ": "/marks/begin/a.b%2Fc_d-e%5Brace%5D%20Test%C3%9C",
		"%2F":                   "/marks/begin/%252F",
	} {
		if got := markAt("/marks", "begin", unit); got != want {
			t.Errorf("the mark of %q is %s, want %s", unit, got, want)
		}
	}
}

// What a named pipe gives is in no record, so a test that opens one always runs.
func TestATestThatOpensAPipeIsNotKept(t *testing.T) {
	t.Parallel()
	w := watch(t, map[string]string{
		"p.go":      "package project\n",
		"p_test.go": "package project\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestPipe(t *testing.T) {\n\tfile, err := os.OpenFile(\"pipe\", os.O_RDWR, 0)\n\tif err != nil {\n\t\tt.Fatal(err)\n\t}\n\tfile.Close()\n}\n\nfunc TestNoPipe(t *testing.T) {}\n",
	})
	if err := syscall.Mkfifo(filepath.Join(w.root, "pipe"), 0o644); err != nil {
		t.Fatal(err)
	}
	w.run()
	for range 2 {
		w.expect("no edit", "TestPipe")
	}
}

// The free space of the disk is in no record, and the plug-in does not answer for it.
func TestATestThatAsksForFreeSpaceIsNotKept(t *testing.T) {
	t.Parallel()
	w := watch(t, map[string]string{
		"p.go": "package project\n",
		"p_test.go": `package project

import (
	"syscall"
	"testing"
)

func TestSpace(t *testing.T) {
	var s syscall.Statfs_t
	if err := syscall.Statfs(t.TempDir(), &s); err != nil {
		t.Fatal(err)
	}
	t.Log(s.Bavail)
}
`,
	})
	w.run()
	w.run()
	if said := w.run()["TestSpace"]; strings.HasPrefix(said, "kept ") || !strings.Contains(said, "space") {
		t.Errorf("the engine says %q", said)
	}
}

// The Go runtime counts the processors of its container from files that are other ones in each container. The count is
// what matters to a test, and with the files in it no record would hold on another machine. A test that read one of them
// itself has that one in its record.
func TestARecordNamesTheCountOfProcessorsAndNotTheContainer(t *testing.T) {
	t.Parallel()
	w := watch(t, map[string]string{
		"p.go": "package project\n",
		"p_test.go": `package project

import (
	"os"
	"os/exec"
	"runtime"
	"syscall"
	"testing"
)

const file = "/proc/self/mountinfo"

func TestCount(t *testing.T) {
	// Another file of the same place is nothing to these.
	_, err := os.ReadFile("/proc/self/stat")
	t.Log(runtime.GOMAXPROCS(0), err)
}

func TestReads(t *testing.T) {
	if _, err := os.ReadFile(file); err != nil {
		t.Fatal(err)
	}
}

func TestStarts(t *testing.T) {
	if err := exec.Command("/bin/cat", file).Run(); err != nil {
		t.Fatal(err)
	}
}

func TestCalls(t *testing.T) {
	fd, err := syscall.Open(file, syscall.O_RDONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(fd)
	if _, err := syscall.Read(fd, make([]byte, 10)); err != nil {
		t.Fatal(err)
	}
}
`,
	})
	w.settled()
	for test, reads := range map[string]bool{"TestCount": false, "TestReads": true, "TestStarts": true, "TestCalls": true} {
		out, err := exec.Command(w.program, "show", "--store", w.store, root+test).Output()
		if err != nil || !strings.Contains(string(out), `"processors"`) {
			t.Fatalf("the record of %s does not name the processors: %v\n%s", test, err, out)
		}
		for _, name := range []string{"/proc/self/cgroup", "/proc/self/mountinfo", "/sys/fs/cgroup/"} {
			want := reads && name == "/proc/self/mountinfo"
			if got := strings.Contains(string(out), `{"file":"`+name); got != want {
				t.Errorf("the record of %s names %s: %t, want %t", test, name, got, want)
			}
		}
	}
}

// Some libraries read those files as the program starts, before the recorder's hook is there, and count for themselves.
// A package of the project is rewritten and starts after the hook, so only one of another module can do that.
func TestARecordNamesTheContainerWhereAPackageReadItAtTheStart(t *testing.T) {
	t.Parallel()
	w := watch(t, map[string]string{
		"p.go":      "package project\n\nimport \"example.com/early\"\n\nfunc Limit() int { return early.Limit }\n",
		"p_test.go": "package project\n\nimport \"testing\"\n\nfunc TestLimit(t *testing.T) { t.Log(Limit()) }\n",
	})
	w.proxy("example.com/early", "v1.0.0", map[string]string{
		"go.mod":   "module example.com/early\n\ngo 1.24\n",
		"early.go": "package early\n\nimport \"os\"\n\nvar Limit = read()\n\nfunc read() int {\n\tdata, _ := os.ReadFile(\"/proc/self/mountinfo\")\n\treturn len(data)\n}\n",
	})
	w.write("go.mod", module+"\nrequire example.com/early v1.0.0\n")
	w.settled()
	out, err := exec.Command(w.program, "show", "--store", w.store, root+"TestLimit").Output()
	if err != nil || !strings.Contains(string(out), `{"file":"/proc/self/mountinfo`) {
		t.Errorf("the record does not name what the package read: %v\n%.600s", err, out)
	}
}

// A ".." after a link leads to the parent of what the link names, and not to where the text says.
func TestAPathThroughALinkNamesTheFileThatWasRead(t *testing.T) {
	t.Parallel()
	w := watch(t, map[string]string{
		"p.go":         "package project\n",
		"p_test.go":    "package project\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestThroughALink(t *testing.T) {\n\tdata, err := os.ReadFile(\"link/../said.txt\")\n\tif err != nil {\n\t\tt.Fatal(err)\n\t}\n\tt.Log(string(data))\n}\n",
		"far/deep/x":   "x",
		"far/said.txt": "one",
		"said.txt":     "another file",
	})
	if err := os.Symlink(filepath.Join("far", "deep"), filepath.Join(w.root, "link")); err != nil {
		t.Fatal(err)
	}
	w.settled()
	w.write("said.txt", "still another file")
	w.expect("an edit to a file that the test did not read")
	w.write("far/said.txt", "two")
	w.expect("an edit to the file that it read", "TestThroughALink")
}

// A process makes such a value once, and the marks of that are the first test's alone.
func TestAValueThatIsMadeOnceCountsForEachTestThatIsGivenIt(t *testing.T) {
	t.Parallel()
	w := watch(t, map[string]string{
		"once.go":      "package project\n\nimport (\n\t\"os\"\n\t\"sync\"\n)\n\nvar said = sync.OnceValue(func() string { return load() })\n\nfunc load() string {\n\tdata, _ := os.ReadFile(\"said.txt\")\n\treturn \"said \" + string(data)\n}\n\nfunc Said() string { return said() }\n",
		"once_test.go": "package project\n\nimport \"testing\"\n\nfunc TestFirst(t *testing.T) { t.Log(Said()) }\n\nfunc TestSecond(t *testing.T) { t.Log(Said()) }\n",
		"said.txt":     "one",
	})
	w.args = append(w.args, "-together")
	w.settled()
	w.edit("once.go", `return "said "`, `return "it said "`)
	w.expect("an edit to the function that makes the value", "TestFirst", "TestSecond")
	w.settled()
	w.write("said.txt", "two")
	w.expect("an edit to the file that it is made from", "TestFirst", "TestSecond")
}

// A package can have external tests and nothing else. Its directory has no package of that name then.
func TestATestStartsInTheDirectoryOfItsPackage(t *testing.T) {
	t.Parallel()
	reads := "import (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestReads%s(t *testing.T) {\n\ttext, err := os.ReadFile(\"said.txt\")\n\tif err != nil {\n\t\tt.Fatal(err)\n\t}\n\tt.Log(string(text), os.Getenv(\"PWD\"))\n}\n"
	w := watch(t, map[string]string{
		"p.go":            "package project\n",
		"in/in_test.go":   "package in\n\n" + fmt.Sprintf(reads, "In"),
		"in/said.txt":     "one",
		"out/out_test.go": "package out_test\n\n" + fmt.Sprintf(reads, "Out"),
		"out/said.txt":    "one",
	})
	w.args = append(w.args, "./in", "./out")
	w.settled()
	w.write("out/said.txt", "two")
	w.expect("an edit to a file beside the external test", "TestReadsOut")
	w.write("in/said.txt", "two")
	w.expect("an edit to a file beside the other test", "TestReadsIn")
}

// Many programs share the directory for temporary files, and what they do there is nothing to a test that only makes a
// directory of its own in it and asks where that is.
func TestATestThatResolvesItsTemporaryDirectoryIsKept(t *testing.T) {
	t.Parallel()
	w := watch(t, map[string]string{
		"p.go":      "package project\n",
		"p_test.go": "package project\n\nimport (\n\t\"os\"\n\t\"path/filepath\"\n\t\"testing\"\n)\n\nfunc TestResolves(t *testing.T) {\n\tdir, err := filepath.EvalSymlinks(t.TempDir())\n\tif err != nil {\n\t\tt.Fatal(err)\n\t}\n\tif _, err := os.Stat(filepath.Dir(filepath.Dir(dir))); err != nil {\n\t\tt.Fatal(err)\n\t}\n}\n",
	})
	temporary := t.TempDir()
	w.env = append(w.env, "TMPDIR="+temporary)
	w.settled()
	if err := os.WriteFile(filepath.Join(temporary, "another program's"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	w.expect("a file of another program in the directory for temporary files")
}

// Some programs list each directory above the one they work in, as Bun does, and what another test or another run has there
// is nothing to them. Where the directory of the user's cache is not the plug-in's, the place is in the directory for
// temporary files, and there such a program sees what another run made.
func TestATestThatListsWhatIsAboveItsTemporaryDirectoryIsKept(t *testing.T) {
	t.Parallel()
	for _, cached := range []bool{true, false} {
		t.Run(map[bool]string{true: "place in the cache", false: "place in the directory for temporary files"}[cached], func(t *testing.T) {
			t.Parallel()
			w := watch(t, map[string]string{
				"p.go":        "package project\n",
				"p_test.go":   "package project\n\nimport (\n\t\"os\"\n\t\"path/filepath\"\n\t\"testing\"\n)\n\nfunc TestLists(t *testing.T) {\n\tfor at := os.TempDir(); at != filepath.Dir(at); at = filepath.Dir(at) {\n\t\t_, err := os.ReadDir(at)\n\t\tt.Log(at, err)\n\t\tif at == os.Getenv(\"PROJECT_ROOT\") {\n\t\t\treturn\n\t\t}\n\t}\n\tt.Fatal(\"no directory above was PROJECT_ROOT\")\n}\n",
				"b/b_test.go": "package b\n\nimport \"testing\"\n\nfunc TestOne(t *testing.T) {}\n",
			})
			w.args = append(w.args, ".", "./b")
			top := t.TempDir()
			temporary := filepath.Join(top, "tmp")
			w.cache = filepath.Join(top, "cache")
			t.Cleanup(func() { openPlaces(w.cache); openPlaces(temporary) })
			if err := os.Mkdir(temporary, 0o755); err != nil {
				t.Fatal(err)
			}
			if !cached {
				if err := os.MkdirAll(filepath.Join(w.cache, "gotests"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			w.env = append(w.env, "TMPDIR="+temporary, "PROJECT_ROOT="+top)
			w.settled()
			w.write("b/b_test.go", "package b\n\nimport \"testing\"\n\nfunc TestTwo(t *testing.T) {}\n")
			if lines, _ := w.lines(w.program, w.store); !strings.HasPrefix(byTest(lines)["TestLists"], "kept ") {
				t.Errorf("another test has a directory of its own:\n%s", strings.Join(lines, "\n"))
			}
			if err := os.WriteFile(filepath.Join(temporary, "another run's"), nil, 0o644); err != nil {
				t.Fatal(err)
			}
			if said := w.run()["TestLists"]; strings.HasPrefix(said, "kept ") != cached {
				t.Errorf("with a new file of another run in the directory for temporary files: %s", said)
			}
		})
	}
}

// Each go command counts itself in files that all go commands of the user share.
func TestATestThatStartsTheGoCommandIsKept(t *testing.T) {
	t.Parallel()
	w := watch(t, map[string]string{
		"p.go": "package project\n",
		"p_test.go": `package project

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestStartsGo(t *testing.T) {
	if out, err := exec.Command("go", "list", "-deps", ".").CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
}

func TestReadsTheCounters(t *testing.T) {
	files, err := filepath.Glob(filepath.Join(os.Getenv("HOME"), ".config/go/telemetry/local/go@*.count"))
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		if _, err := os.ReadFile(file); err != nil {
			t.Fatal(err)
		}
	}
}
`,
	})
	home := t.TempDir()
	w.unset = append(w.unset, "XDG_CONFIG_HOME")
	for _, name := range []string{"GOCACHE", "GOMODCACHE"} {
		out, err := exec.Command("go", "env", name).Output()
		if err != nil {
			t.Fatal(err)
		}
		w.env = append(w.env, name+"="+strings.TrimSpace(string(out)))
	}
	w.env = append(w.env, "HOME="+home)
	if ran := w.ran(); len(ran) != 2 {
		t.Fatalf("at first these ran: %v", ran)
	}
	// The plug-in starts the go command itself and counts there. So the second test may run each time, and the first not.
	if said := w.run()["TestStartsGo"]; !strings.HasPrefix(said, "kept ") {
		t.Errorf("a test that starts the go command: %s", said)
	}
	cmd := exec.Command("go", "version")
	cmd.Env = append(os.Environ(), "HOME="+home, "XDG_CONFIG_HOME=")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	if counted, err := filepath.Glob(filepath.Join(home, ".config/go/telemetry/local/go@*.count")); err != nil || len(counted) == 0 {
		t.Fatalf("the go command did not count itself: %v, %v", counted, err)
	}
	said := w.run()
	if !strings.HasPrefix(said["TestStartsGo"], "kept ") {
		t.Errorf("somebody else started the go command: %s", said["TestStartsGo"])
	}
	if strings.HasPrefix(said["TestReadsTheCounters"], "kept ") {
		t.Errorf("another counter in a file that it reads: %s", said["TestReadsTheCounters"])
	}
}

// goes gives what the go command says in the project.
func (h *host) goes(args ...string) string {
	h.t.Helper()
	cmd := exec.Command("go", args...)
	cmd.Dir, cmd.Env = h.root, h.environ()
	out, err := cmd.CombinedOutput()
	if err != nil {
		h.t.Fatal(args, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

// The build cache is the go command's own memory. A link writes into it each time, and no test runs for that. What another program
// reads there is an input as any other file.
func TestTheBuildCacheIsAnInputOnlyOfWhatIsNotTheGoCommand(t *testing.T) {
	t.Parallel()
	w := watch(t, map[string]string{
		"p.go":         "package project\n",
		"lib/lib.go":   "package lib\n\nconst Name = \"lib\"\n",
		"part/part.go": "package part\n\nfunc Name() string { return \"part\" }\n",
		"tool/main.go": "package main\n\nimport \"example.com/project/part\"\n\nfunc main() { println(\"one\", part.Name()) }\n",
		"p_test.go": `package project

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func run(t *testing.T, name string, args ...string) string {
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		t.Fatal(name, args, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func TestLinks(t *testing.T) {
	program := filepath.Join(t.TempDir(), "tool")
	run(t, "go", "build", "-o", program, "./tool")
	t.Log(run(t, program))
}

func TestReadsAnEntry(t *testing.T) {
	if _, err := os.ReadFile(run(t, "go", "list", "-export", "-f", "{{.Export}}", "./lib")); err != nil {
		t.Fatal(err)
	}
}

func TestStartsAScript(t *testing.T) {
	run(t, "/bin/sh", "-c", "read x < $(go list -export -f '{{.Export}}' ./lib)")
}

func TestHasItsOwnCache(t *testing.T) {
	t.Setenv("GOCACHE", os.Getenv("OWN_CACHE"))
	run(t, "go", "build", "internal/goarch")
}
`,
	})
	// A file has two names where a link is on the way to it.
	own, link := t.TempDir(), filepath.Join(t.TempDir(), "cache")
	if err := os.Symlink(w.goes("env", "GOCACHE"), link); err != nil {
		t.Fatal(err)
	}
	w.unset = append(w.unset, "GOCACHE")
	w.env = append(w.env, "OWN_CACHE="+own, "GOCACHE="+link)
	links := func() { w.goes("build", "-o", filepath.Join(t.TempDir(), "tool"), "./tool") }
	// So the test finds each entry there.
	links()
	w.settled()
	links()
	w.expect("somebody else linked the same program")
	if err := os.Remove(w.goes("list", "-export", "-f", "{{.Export}}", "./part")); err != nil {
		t.Fatal(err)
	}
	w.expect("an entry is gone that the linker read")
	w.edit("tool/main.go", `"one"`, `"two"`)
	w.expect("an edit to the program", "TestLinks")

	entry := w.goes("list", "-export", "-f", "{{.Export}}", "./lib")
	was, err := os.ReadFile(entry)
	if err != nil {
		t.Fatal(err)
	}
	// Of another size, the go command would not take it and would make the entry again.
	other := slices.Clone(was)
	other[len(other)-1]++
	if err := os.WriteFile(entry, other, 0o644); err != nil {
		t.Fatal(err)
	}
	w.expect("another text in an entry that two tests read", "TestReadsAnEntry", "TestStartsAScript")
	if err := os.WriteFile(entry, was, 0o644); err != nil {
		t.Fatal(err)
	}

	w.settled()
	if err := filepath.WalkDir(own, func(name string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		return os.Remove(name)
	}); err != nil {
		t.Fatal(err)
	}
	w.expect("an empty cache of its own", "TestHasItsOwnCache")
}

// In some places a script has the name of the go command and starts the program beside it.
func TestTheGoCommandIsKnownByWhatItIs(t *testing.T) {
	t.Parallel()
	settings, err := settingsOf(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	known := func() (commands, tools []string) {
		for _, one := range cachesOf(settings, func(string) bool { return true }) {
			for _, program := range one.By {
				if filepath.Dir(program) == filepath.Join(settings["GOROOT"], "bin") {
					commands = append(commands, program)
				} else {
					tools = append(tools, filepath.Base(program))
				}
			}
		}
		return commands, tools
	}
	here, tools := known()
	if len(here) != 1 || !slices.Contains(tools, "link") || !slices.Contains(tools, "compile") {
		t.Fatalf("of this Go the commands %v and the tools %v are known", here, tools)
	}
	goroot := t.TempDir()
	bin := filepath.Join(goroot, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte("#!/bin/sh\nexec go.real \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Somebody can install a program of his own there.
	for name, from := range map[string]string{"go.real": here[0], "installed": os.Args[0]} {
		if err := os.Symlink(from, filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	settings["GOROOT"] = goroot
	if there, _ := known(); !slices.Equal(there, []string{filepath.Join(bin, "go.real")}) {
		t.Errorf("beside a script and another program these are known as the go command: %v", there)
	}
}

// Where go test takes a result from its cache, the test does not run, and nobody sees what it would use. So nothing of the cache is
// left out for a test below which any go test was, however that was started and whatever else it was told.
func TestAResultThatGoTestTakesFromItsCacheCounts(t *testing.T) {
	t.Parallel()
	// These stand for directories that each way has for itself.
	const cache, own, kept, built = "<cache>", "<own>", "<kept>", "<built>"
	program := cacheProgram(t)
	goroot := madeUpGo(t, func(text []byte) []byte { return text })
	path := filepath.Dir(goroot)
	if err := os.WriteFile(filepath.Join(path, "go1.99.0"), []byte("#!/bin/sh\nunset GOTOOLCHAIN_INTERNAL_SWITCH_VERSION GOTOOLCHAIN_INTERNAL_SWITCH_COUNT\n"+
		"GOROOT='"+goroot+"' GOTOOLCHAIN=local exec '"+goroot+"/bin/go' \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	const script = `exec.Command("/bin/sh", "-c", `
	for _, way := range []struct {
		name string
		// inner starts the test of in, and the record then names this file, or one below this directory.
		inner, names string
		// telemetry is what the user chose, and local where it is empty.
		telemetry string
		// cache is where go test keeps the result, and nothing where the test really runs.
		cache string
	}{
		{name: "from the test", inner: `exec.Command("go", "test", "./in")`, names: filepath.Join(cache, expiry), cache: cache},
		{name: "counted nowhere", inner: script + "`unset TEST_TELEMETRY_DIR; exec go test ./in`)", names: filepath.Join(cache, expiry), telemetry: "off", cache: cache},
		{name: "from another home", inner: script + "`unset TEST_TELEMETRY_DIR; HOME=$0 exec go test ./in`, t.TempDir())", names: filepath.Join(cache, expiry), cache: cache},
		{name: "in a cache of its own", inner: script + "`GOCACHE='" + own + "' exec go test ./in`)", names: filepath.Join(own, expiry), cache: own},
		{name: "in the cache of a program", inner: script + "`GOCACHEPROG='" + program + " " + kept + "' exec go test ./in`)", names: kept + "/", cache: cache},
		{name: "by another toolchain", inner: script + "`cd in && PATH='" + path + "':$PATH GOTOOLCHAIN=path exec go test .`)", names: filepath.Join(goroot, "bin", "go"), cache: cache},
		// It links once and leaves the program there. With a new program each time it would run each time.
		{name: "built first", inner: script + "`go test -c -o '" + built + "/in.test' ./in && cd in && exec '" + built + "/in.test'`)", names: filepath.Join(cache, expiry)},
	} {
		t.Run(way.name, func(t *testing.T) {
			t.Parallel()
			// The results of the user's own tests stay as they are.
			cache, own := ownCache(t), ownCache(t)
			at := strings.NewReplacer("<cache>", cache, "<own>", own, "<kept>", t.TempDir(), "<built>", t.TempDir())
			way.inner, way.names, way.cache = at.Replace(way.inner), at.Replace(way.names), at.Replace(way.cache)
			w := watch(t, map[string]string{
				"p.go":     "package project\n",
				"in/in.go": "package in\n",
				"in/in_test.go": `package in

import (
	"os/exec"
	"testing"
)

func TestIn(t *testing.T) {
	// Go's logger does not hear of this file, so the go command does not know it either.
	if out, err := exec.Command("/bin/cat", "said.txt").Output(); err != nil || string(out) != "good" {
		t.Fatal(string(out), err)
	}
}
`,
				"in/said.txt": "good",
				"p_test.go": `package project

import (
	"os/exec"
	"testing"
)

func TestOuter(t *testing.T) {
	for _, cmd := range []*exec.Cmd{exec.Command("go", "build", "."), ` + way.inner + `} {
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatal(err, string(out))
		}
	}
}
`,
			})
			if way.name == "by another toolchain" {
				w.write("in/go.mod", "module in\n\ngo 1.24\n\ntoolchain go1.99.0\n")
			}
			w.args = append(w.args, ".")
			modules, home := w.goes("env", "GOMODCACHE"), t.TempDir()
			telemetry := cmp.Or(way.telemetry, "local")
			w.unset = append(w.unset, "GOCACHE", "GOMODCACHE", "HOME", "XDG_CONFIG_HOME")
			w.env = append(w.env, "GOCACHE="+cache, "GOMODCACHE="+modules, "HOME="+home, "OWN_CACHE="+own)
			w.goes("telemetry", telemetry)
			if said := w.goes("env", "GOTELEMETRY"); said != telemetry {
				t.Fatalf("the telemetry is %s, want %s, so this shows nothing", said, telemetry)
			}
			w.settled()
			out, err := exec.Command(w.program, "show", "--store", w.store, root+"TestOuter").Output()
			_, line, found := strings.Cut(string(out), `[{"file":"`+way.names)
			if err != nil || !found {
				t.Errorf("the record does not name %s, so something else counts here or this shows another way: %v\n%.2000s", way.names, err, out)
			}
			t.Logf("the record has: [{\"file\":\"%s%.180s", way.names, line)
			w.write("in/said.txt", "bad")
			if way.cache != "" {
				// The inner test has its result in the cache from the run before, so the outer one passes.
				w.expect("an edit to what the inner test reads", "TestOuter")
				w.settled()
				clean := exec.Command("go", "clean", "-testcache")
				clean.Dir, clean.Env = w.root, append(w.environ(), "GOCACHE="+way.cache)
				if out, err := clean.CombinedOutput(); err != nil {
					t.Fatal(err, string(out))
				}
			}
			if lines, _, _ := w.try("run", w.program, w.store); !strings.HasPrefix(lines[0], "failed ") {
				t.Errorf("WRONG KEEP: the inner test now runs and fails, and the engine says %q", lines)
			}
		})
	}
}

// A go test in a directory with a new name looks for entries that nobody can have made, and makes them. That they are there now is no
// reason to run it again. The file that says from when on a result counts is one: it was not there, and somebody writes it.
func TestAGoTestInANewDirectoryIsKeptUntilSomebodyClearsTheResults(t *testing.T) {
	t.Parallel()
	w := watch(t, map[string]string{"p.go": "package project\n", "p_test.go": `package project

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestOuter(t *testing.T) {
	dir := t.TempDir()
	for name, text := range map[string]string{"go.mod": "module in\n\ngo 1.24\n", "in_test.go": "package in\n\nimport \"testing\"\n\nfunc TestIn(t *testing.T) {}\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("go", "test", ".")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
}
`})
	cache := ownCache(t) // Another test does not lose its results.
	w.unset = append(w.unset, "GOCACHE")
	w.env = append(w.env, "GOCACHE="+cache)
	w.args = append(w.args, ".")
	w.expect("nothing is there at first", "TestOuter")
	w.expect("it filled the cache itself")
	w.goes("clean", "-testcache")
	if _, err := os.Stat(filepath.Join(cache, expiry)); err != nil {
		t.Fatal("UNKNOWN: ", err)
	}
	w.expect("somebody cleared the results of tests", "TestOuter")
	w.expect("nothing changed since then")
}

// cacheProgram builds a program for GOCACHEPROG that keeps its entries in the directory that it is given.
func cacheProgram(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(`package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

func main() {
	in, out := json.NewDecoder(os.Stdin), json.NewEncoder(os.Stdout)
	out.Encode(map[string]any{"ID": 0, "KnownCommands": []string{"get", "put", "close"}})
	for {
		var asked struct {
			ID                 int64
			Command            string
			ActionID, OutputID []byte
			BodySize           int64
		}
		if in.Decode(&asked) != nil {
			return
		}
		answer := map[string]any{"ID": asked.ID}
		entry := filepath.Join(os.Args[1], fmt.Sprintf("%x", asked.ActionID))
		switch asked.Command {
		case "put":
			var body []byte
			if asked.BodySize > 0 {
				in.Decode(&body)
			}
			file := filepath.Join(os.Args[1], fmt.Sprintf("out-%x", asked.OutputID))
			os.WriteFile(file, body, 0o644)
			os.WriteFile(entry, asked.OutputID, 0o644)
			answer["DiskPath"] = file
		case "get":
			output, _ := os.ReadFile(entry)
			file := filepath.Join(os.Args[1], fmt.Sprintf("out-%x", output))
			if at, err := os.Stat(file); err != nil {
				answer["Miss"] = true
			} else {
				answer["OutputID"], answer["Size"], answer["Time"], answer["DiskPath"] = output, at.Size(), at.ModTime(), file
			}
		case "close":
			out.Encode(answer)
			return
		}
		out.Encode(answer)
	}
}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(dir, "program")
	if out, err := exec.Command("go", "build", "-o", program, filepath.Join(dir, "main.go")).CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	return program
}

// madeUpGo gives a GOROOT whose go command is the installed one with another text, in a file of its own.
func madeUpGo(t *testing.T, change func([]byte) []byte) (goroot string) {
	t.Helper()
	settings, err := settingsOf(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var commands []string
	cachesOf(settings, func(command string) bool { commands = append(commands, command); return true })
	if len(commands) != 1 {
		t.Fatalf("of this Go the commands %v are known", commands)
	}
	text, err := os.ReadFile(commands[0])
	if err != nil {
		t.Fatal(err)
	}
	goroot = filepath.Join(t.TempDir(), "goroot")
	if err := os.MkdirAll(filepath.Join(goroot, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(goroot, "bin", "go"), change(text), 0o755); err != nil {
		t.Fatal(err)
	}
	there, err := os.ReadDir(settings["GOROOT"])
	for _, e := range there {
		if e.Name() != "bin" {
			err = errors.Join(err, os.Symlink(filepath.Join(settings["GOROOT"], e.Name()), filepath.Join(goroot, e.Name())))
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	return goroot
}

// Another version of Go can look elsewhere before it takes a result, and then nobody sees that it did.
func TestTheCacheCountsWhereTheGoCommandLooksElsewhere(t *testing.T) {
	t.Parallel()
	other := "testexpirX.txt"
	for _, way := range []struct {
		name string
		text string
		kept bool
	}{{"as it is", expiry, true}, {"elsewhere", other, false}} {
		t.Run(way.name, func(t *testing.T) {
			t.Parallel()
			goroot := madeUpGo(t, func(text []byte) []byte {
				if n := bytes.Count(text, []byte(expiry)); n != 1 {
					t.Fatalf("this go command names %s %d times, so this changes something else too", expiry, n)
				}
				return bytes.Replace(text, []byte(expiry), []byte(way.text), 1)
			})
			w := watch(t, map[string]string{
				"p.go":         "package project\n",
				"tool/main.go": "package main\n\nfunc main() {}\n",
				"p_test.go":    "package project\n\nimport (\n\t\"os/exec\"\n\t\"path/filepath\"\n\t\"testing\"\n)\n\nfunc TestLinks(t *testing.T) {\n\tif out, err := exec.Command(\"go\", \"build\", \"-o\", filepath.Join(t.TempDir(), \"tool\"), \"./tool\").CombinedOutput(); err != nil {\n\t\tt.Fatal(err, string(out))\n\t}\n}\n",
			})
			w.unset = append(w.unset, "GOROOT")
			w.env = append(w.env, "GOROOT="+goroot, "PATH="+filepath.Join(goroot, "bin")+":"+os.Getenv("PATH"))
			var kept bool
			var said string
			for range 4 {
				lines, warned, err := w.try("run", w.program, w.store)
				if err != nil {
					t.Fatal(err, lines, warned)
				}
				kept, said = strings.HasPrefix(lines[0], "kept "), said+warned
			}
			const why = "did not look at " + expiry
			if kept != way.kept || strings.Contains(said, why) == way.kept {
				t.Errorf("a test that links is kept: %t, want %t, and the plug-in says:\n%s", kept, way.kept, said)
			}
		})
	}
}

// What a go command does shows only as it runs. These scripts stand for other versions of it, and what is known of the one here
// is said of none of them.
func TestWhatAGoCommandDoesInItsCacheIsFoundOut(t *testing.T) {
	t.Parallel()
	real, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	settings, err := settingsOf(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	elsewhere := t.TempDir()
	for _, way := range []struct {
		name, script string
		want         proof
		why          string
	}{
		{"it hides where it looks", `[ "$1" != test ] || GOCACHE='` + elsewhere + `'`, proof{}, ""},
		{"it takes no result", `[ "$1" != test ] || set -- "$@" -count=1`, proof{Results: true}, "took nothing from its cache"},
		{"it looks each time", `[ ! -e "$GOCACHE/testexpire.txt" ] || read -r line < "$GOCACHE/testexpire.txt"`, proof{Results: true, Builds: true}, ""},
	} {
		t.Run(way.name, func(t *testing.T) {
			t.Parallel()
			runs := filepath.Join(t.TempDir(), "runs")
			command := filepath.Join(t.TempDir(), "go")
			if err := os.WriteFile(command, []byte("#!/bin/sh\necho >> '"+runs+"'\n"+way.script+"\nexec '"+real+"' \"$@\"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			if way.why != "" {
				if got, err := prove(t.Context(), command, settings["GOROOT"], "proof "+way.name); got != way.want || err == nil || !strings.Contains(err.Error(), way.why) {
					t.Errorf("found %+v and the error %v, want %+v and %q", got, err, way.want, way.why)
				}
				return
			}
			name, err := proofOf(command)
			if err != nil {
				t.Fatal(err)
			}
			keep, before := t.TempDir(), 0
			proven(t, keep)
			// What was found once is not looked for again.
			for range 2 {
				if does := new(proofs).looks(t.Context(), command, settings["GOROOT"], keep); does != way.want.Results {
					t.Errorf("it looks: %t, want %t", does, way.want.Results)
				}
				var got proof
				data, _ := os.ReadFile(filepath.Join(keep, name))
				if err := json.Unmarshal(data, &got); err != nil || got != way.want {
					t.Errorf("found %+v and the error %v, want %+v", got, err, way.want)
				}
				said, err := os.ReadFile(runs)
				if err != nil {
					t.Fatalf("this go command never ran, so what was found is of another one: %v", err)
				}
				if before != 0 && len(said) != before {
					t.Error("the go command ran again")
				}
				before = len(said)
			}
		})
	}
}

// What a go command runs besides its own tools must not use the cache, or such a test runs each time. With another version of Go
// that can be another program.
func TestNoGoCommandLeavesAFileOfTheCacheInARecord(t *testing.T) {
	t.Parallel()
	w := watch(t, map[string]string{
		"p.go":         "package project\n",
		"lib/lib.go":   "package lib\n\nfunc One() int { return 1 }\n",
		"tool/main.go": "package main\n\nimport \"example.com/project/lib\"\n\nfunc main() { println(lib.One()) }\n",
		"c/main.go":    "package main\n\n// #include <stdio.h>\n// static int two(void) { return 2; }\nimport \"C\"\n\nfunc main() { println(C.two()) }\n",
		"p_test.go": `package project

import (
	"os/exec"
	"path/filepath"
	"testing"
)

func run(t *testing.T, args ...string) {
	if out, err := exec.Command("go", args...).CombinedOutput(); err != nil {
		t.Fatal(args, err, string(out))
	}
}

func TestVet(t *testing.T) { run(t, "vet", "./tool") }

func TestFix(t *testing.T) { run(t, "fix", "-diff", "./tool") }

func TestRun(t *testing.T) { run(t, "run", "./tool") }

func TestDoc(t *testing.T) { run(t, "doc", "./lib") }

func TestList(t *testing.T) { run(t, "list", "-export", "-deps", "./tool") }

func TestTool(t *testing.T) {
	program := filepath.Join(t.TempDir(), "tool")
	run(t, "build", "-o", program, "./tool")
	run(t, "tool", "nm", program)
}

func TestC(t *testing.T) {
	if _, err := exec.LookPath("gcc"); err != nil {
		t.Skip(err)
	}
	run(t, "build", "-o", filepath.Join(t.TempDir(), "c"), "./c")
	run(t, "run", "./c")
}
`,
	})
	w.args = append(w.args, ".")
	w.unset, w.env = append(w.unset, "CGO_ENABLED"), append(w.env, "CGO_ENABLED=1")
	w.settled()
	cache, err := filepath.EvalSymlinks(w.goes("env", "GOCACHE"))
	if err != nil {
		t.Fatal(err)
	}
	for test := range w.run() {
		out, err := exec.Command(w.program, "show", "--store", w.store, root+test).Output()
		if err != nil || !strings.Contains(string(out), "/bin/go") {
			t.Fatalf("the record of %s does not name the go command: %v\n%.600s", test, err, out)
		}
		if _, file, found := strings.Cut(string(out), `{"file":"`+cache+"/"); found {
			t.Errorf("the record of %s names a file of the cache: %.90s", test, file)
		}
	}
}

func TestATestThatSkipsItselfIsKeptUntilWhatMadeItSkipChanges(t *testing.T) {
	t.Parallel()
	w := watch(t, map[string]string{
		"p.go": "package project\n",
		"p_test.go": `package project

import (
	"os"
	"testing"
)

func TestSkips(t *testing.T) {
	if _, err := os.Stat("wanted.txt"); err != nil {
		t.Skip(err)
	}
}

func TestSkipsWithoutAName(t *testing.T) {
	if os.Getenv("PROJECT_NAME") == "" {
		t.Skip("no name")
	}
}
`,
	})
	w.unset = append(w.unset, "PROJECT_NAME")
	w.settled()
	for test, said := range w.run() {
		if !strings.HasPrefix(said, "kept (skip)") {
			t.Errorf("%s was kept and skipped itself: %q", test, said)
		}
	}
	w.write("wanted.txt", "")
	w.expect("the file is there that it looks for", "TestSkips")
	if said := w.run()["TestSkips"]; !strings.HasPrefix(said, "kept ") || strings.Contains(said, "skip") {
		t.Errorf("a test that no longer skips itself: %q", said)
	}
	w.env = append(w.env, "PROJECT_NAME=one")
	// Nobody sees which test reads a variable, so each runs.
	w.expect("the variable is there that the other one looks for", "TestSkips", "TestSkipsWithoutAName")
	if said := w.run()["TestSkipsWithoutAName"]; !strings.HasPrefix(said, "kept ") || strings.Contains(said, "skip") {
		t.Errorf("a test that no longer skips itself: %q", said)
	}
	w.store, w.blind = t.TempDir(), true
	if err := os.Remove(filepath.Join(w.root, "wanted.txt")); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		w.expect("a run that nobody watched", "TestSkips", "TestSkipsWithoutAName")
	}
}

// An earlier record counts only if it holds each question that a later run asked. So nothing that this plug-in does for a
// test may ask of a name that is new in each run.
func TestAnEditThatIsTakenBackKeepsTheTests(t *testing.T) {
	t.Parallel()
	w := lookersIn(t)
	w.settled()
	w.write("program.txt", "two")
	w.write("raw.txt", "two")
	if ran := w.ran(); !slices.Contains(ran, "TestProgram") || !slices.Contains(ran, "TestRaw") {
		t.Fatalf("after an edit to the files that two tests read %v ran", ran)
	}
	w.write("program.txt", "one")
	w.write("raw.txt", "one")
	w.expect("the edit was taken back")
}

func TestTwoProcessesOfOneTestHaveTwoHomes(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	cache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cache)
	t.Cleanup(func() { openPlaces(cache) })
	units := []string{"example.com/project TestOne"}
	first, leave, err := claim(units)
	if err != nil {
		t.Fatal(err)
	}
	if err := first.make(); err != nil {
		t.Fatal(err)
	}
	second, leaveSecond, err := claim(units)
	if err != nil {
		t.Fatal(err)
	}
	if first == second || !first.holds(first.temp()) || first.holds(string(second)) {
		t.Errorf("while one process has %s, another gets %s", first, second)
	}
	if _, err := os.Stat(first.temp()); err != nil {
		t.Errorf("the second took what the first has: %v", err)
	}
	if where := filepath.Dir(string(first)); where != filepath.Join(cache, "gotests", "0") {
		t.Errorf("the place is %s, want %s", where, filepath.Join(cache, "gotests", "0"))
	}
	if at, err := os.Lstat(filepath.Join(cache, "gotests")); err != nil || at.Mode().Perm() != 0o311 {
		t.Errorf("the directory above the place can be listed: %v, %v", at, err)
	}
	leaveSecond()
	leave()
	// As after a process that was killed.
	if err := os.MkdirAll(first.marks(), 0o755); err != nil {
		t.Fatal(err)
	}
	third, leave, err := claim(units)
	if err != nil {
		t.Fatal(err)
	}
	if third != first {
		t.Errorf("the first run has %s, and a later one %s", first, third)
	}
	if err := third.make(); err != nil {
		t.Errorf("what a killed process left is in the way: %v", err)
	}
	leave()
	// The place itself stays. Nobody can list it, so that is changed here first.
	where := filepath.Dir(string(first))
	if err := os.Chmod(where, 0o700); err != nil {
		t.Fatal(err)
	}
	if left, err := os.ReadDir(where); err != nil || len(left) != 1 || left[0].Name() != "locks" {
		t.Errorf("left behind: %v, %v", left, err)
	}
	if left, err := os.ReadDir(filepath.Join(where, "locks")); err != nil || len(left) > 0 {
		t.Errorf("locks left behind: %v, %v", left, err)
	}
}

// At its next start the plug-in takes away the home that a killed process left, and not the home of a process that runs.
func TestTheStartAfterAKilledRunTakesAwayWhatItLeft(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	cache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cache)
	t.Cleanup(func() { openPlaces(cache) })
	living, leave, err := claim([]string{"example.com/project TestLiving"})
	if err != nil {
		t.Fatal(err)
	}
	defer leave()
	if err := living.make(); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), "AGAIN=claim")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(out).ReadString('\n')
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	killed := home(strings.TrimSpace(line))
	if err != nil || !strings.HasPrefix(string(killed), cache+"/") {
		t.Fatalf("the process to kill said %q: %v", line, err)
	}
	lockOf := func(h home) string {
		return filepath.Join(filepath.Dir(string(h)), "locks", filepath.Base(string(h))+".lock")
	}
	if _, err := os.Stat(filepath.Join(killed.temp(), "left")); err != nil {
		t.Fatalf("UNKNOWN: the killed process left nothing, so there is nothing to take away: %v", err)
	}
	if _, err := os.Stat(lockOf(killed)); err != nil {
		t.Fatalf("UNKNOWN: the killed process left no lock: %v", err)
	}
	if err := clearLeft(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(string(killed)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the home of the killed process stays: %v", err)
	}
	if _, err := os.Lstat(lockOf(killed)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the lock of the killed process stays: %v", err)
	}
	if _, err := os.Stat(living.temp()); err != nil {
		t.Errorf("the start took the home of a process that runs: %v", err)
	}
	if _, err := os.Stat(lockOf(living)); err != nil {
		t.Errorf("the start took the lock of a process that runs: %v", err)
	}
}

func init() {
	if os.Getenv("AGAIN") != "claim" {
		return
	}
	h, _, err := claim([]string{"example.com/project TestKilled"})
	if err == nil {
		err = h.make()
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(h.temp(), "left"), nil, 0o644)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println(h)
	time.Sleep(time.Minute)
	os.Exit(0)
}

// Once a day the go command starts a process that looks for counters to send, and does not wait for it. A new directory for
// the counters looks like a new day.
func TestAGoCommandLeavesNothingRunning(t *testing.T) {
	t.Parallel()
	h := home(filepath.Join(t.TempDir(), "home"))
	if err := h.make(); err != nil {
		t.Fatal(err)
	}
	// Where this directory is there, the go command opens a log in it for the process that it is about to start.
	log := filepath.Join(h.counters(), "debug", "sidecar.log")
	if err := os.Mkdir(filepath.Dir(log), 0o755); err != nil {
		t.Fatal(err)
	}
	starts := func() bool {
		t.Helper()
		cmd := exec.Command("go", "version")
		cmd.Env = append(os.Environ(), counters+"="+h.counters())
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatal(err, string(out))
		}
		_, err := os.Stat(log)
		return err == nil
	}
	if starts() {
		t.Error("the go command started a process that it does not wait for")
	}
	if err := os.Remove(filepath.Join(h.counters(), "local", "upload.token")); err != nil {
		t.Fatal(err)
	}
	if !starts() {
		t.Error("without a token it started none either, so this shows nothing")
	}
}

// The binary has another path in each build, so what it is made from stands for it.
func TestATestThatUsesItsOwnBinaryIsKeptUntilTheBinaryIsAnotherOne(t *testing.T) {
	t.Parallel()
	w := watch(t, map[string]string{
		"p.go": "package project\n\nfunc Used() int { return 1 }\n\nfunc Unused() int { return 1 }\n",
		"p_test.go": `package project

import (
	"os"
	"os/exec"
	"testing"
)

func TestPlain(t *testing.T) { t.Log(Used()) }

func TestReads(t *testing.T) {
	if _, err := os.ReadFile(os.Args[0]); err != nil {
		t.Fatal(err)
	}
}

func TestStarts(t *testing.T) {
	if out, err := exec.Command(os.Args[0], "-test.run=^TestPlain$").CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
}

func TestHands(t *testing.T) {
	if out, err := exec.Command("cat", os.Args[0]).Output(); err != nil || len(out) == 0 {
		t.Fatal(err, len(out))
	}
}

func TestOther(t *testing.T) { t.Log(Unused()) }
`,
	})
	w.settled()
	w.edit("p.go", "Unused() int { return 1 }", "Unused() int { return 2 }")
	w.expect("an edit to code that none of the three ran", "TestHands", "TestOther", "TestReads", "TestStarts")
	w.expect("no further edit")
	w.edit("p.go", "Unused() int { return 2 }", "Unused() int { return 1 }")
	w.expect("the edit was taken back")
	w.edit("p.go", "Used() int { return 1 }\n\n", "Used() int { return 1 } // a word\n\n")
	w.expect("an edit of a comment, whose hash is in the binary", "TestHands", "TestReads", "TestStarts")
}

// A process whose own parent has ended goes on for the test. What it uses counts for that test alone, and it is gone once it
// has ended, as it is where init is its parent then.
func TestWhatAnOrphanUsesCountsForTheTestThatStartedIt(t *testing.T) {
	t.Parallel()
	w := watch(t, map[string]string{
		"p.go":     "package project\n",
		"late.txt": "one",
		"p_test.go": `package project

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestOrphan(t *testing.T) {
	first, to := filepath.Join(t.TempDir(), "first"), filepath.Join(t.TempDir(), "to")
	if err := syscall.Mkfifo(first, 0o600); err != nil {
		t.Fatal(err)
	}
	said, err := exec.Command("sh", "-c", "cat \"$1\" late.txt >\"$2\" 2>&1 & echo $!", "sh", first, to).Output()
	if err != nil {
		t.Fatal(err)
	}
	number, err := strconv.Atoi(strings.TrimSpace(string(said)))
	if err != nil {
		t.Fatal(err)
	}
	// Its parent has ended, and it waits for this.
	if err := os.WriteFile(first, []byte("and "), 0o600); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if text, _ := os.ReadFile(to); syscall.Kill(number, 0) == syscall.ESRCH {
			t.Log(string(text))
			return
		}
	}
	t.Fatal("the program that this test started is still there")
}

func TestAfter(t *testing.T) {}
`,
	})
	w.settled()
	w.write("late.txt", "two")
	w.expect("an edit to what a process reads whose parent has ended", "TestOrphan")
}

// elsewhere goes on in another checkout of the same commit, which has this name. The first one stays as it is.
func (w *watching) elsewhere(name string) {
	w.t.Helper()
	second := filepath.Join(w.t.TempDir(), name)
	if err := os.CopyFS(second, os.DirFS(w.root)); err != nil {
		w.t.Fatal(err)
	}
	w.root = second
}

// Each test below fails in a checkout with this name if it can tell the name.
const another = "another-checkout"

const placed = `package project

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"syscall"
	"testing"
	"unsafe"
)

func learned(t *testing.T, said string, err error) {
	t.Helper()
	if err != nil || strings.Contains(said, "another-checkout") {
		t.Fatal(said, err)
	}
}

func reads(t *testing.T, name string) {
	t.Helper()
	data, err := os.ReadFile(name)
	learned(t, string(data), err)
}

func starts(t *testing.T, name string, args ...string) {
	t.Helper()
	out, err := exec.Command(name, args...).Output()
	learned(t, string(out), err)
}

// The program gets no variable of the test's process.
func startsAlone(t *testing.T, name string, args ...string) {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Env = []string{"ALONE=1"}
	out, err := cmd.Output()
	learned(t, string(out), err)
}

func TestGetwd(t *testing.T)          { at, err := os.Getwd(); learned(t, at, err) }
func TestSyscallGetwd(t *testing.T)   { at, err := syscall.Getwd(); learned(t, at, err) }
func TestAbs(t *testing.T)            { at, err := filepath.Abs("."); learned(t, at, err) }
func TestReadlinkCwd(t *testing.T)    { at, err := os.Readlink("/proc/self/cwd"); learned(t, at, err) }
func TestGetenv(t *testing.T)         { learned(t, os.Getenv("PWD"), nil) }
func TestLookupEnv(t *testing.T)      { at, _ := os.LookupEnv("PWD"); learned(t, at, nil) }
func TestExpandEnv(t *testing.T)      { learned(t, os.ExpandEnv("$PWD"), nil) }
func TestSyscallGetenv(t *testing.T)  { at, _ := syscall.Getenv("PWD"); learned(t, at, nil) }
func TestEnviron(t *testing.T)        { learned(t, strings.Join(os.Environ(), " "), nil) }
func TestSyscallEnviron(t *testing.T) { learned(t, strings.Join(syscall.Environ(), " "), nil) }
func TestProcEnviron(t *testing.T)    { reads(t, "/proc/self/environ") }
func TestThreadEnviron(t *testing.T)  { reads(t, "/proc/thread-self/environ") }
func TestNumberEnviron(t *testing.T)  { reads(t, fmt.Sprintf("/proc/%d/environ", os.Getpid())) }
func TestCaller(t *testing.T)         { _, at, _, _ := runtime.Caller(0); learned(t, at, nil) }

func TestWholePath(t *testing.T) {
	at, err := filepath.Abs("data.txt")
	learned(t, "", err)
	_, err = os.ReadFile(at)
	learned(t, at, err)
}

// go test runs these tests in one process, so a test that moves goes back.
func moves(t *testing.T, dir string) {
	here, err := os.Open(".")
	learned(t, "", err)
	t.Cleanup(func() {
		learned(t, "", here.Chdir())
		here.Close()
	})
	learned(t, "", os.Chdir(dir))
}

func TestNearEnviron(t *testing.T) {
	moves(t, "/proc/self")
	reads(t, "environ")
}

func TestRawEnviron(t *testing.T) {
	name, here := []byte("/proc/self/environ\x00"), -100
	fd, _, wrong := syscall.Syscall6(syscall.SYS_OPENAT, uintptr(here), uintptr(unsafe.Pointer(&name[0])), 0, 0, 0, 0)
	if wrong != 0 {
		t.Fatal(wrong)
	}
	data := make([]byte, 1<<16)
	size, err := syscall.Read(int(fd), data)
	learned(t, string(data[:max(size, 0)]), err)
}

func TestOpenFile(t *testing.T) {
	f, err := os.Open("data.txt")
	learned(t, "", err)
	defer f.Close()
	at, err := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", f.Fd()))
	learned(t, at, err)
}

func TestMapped(t *testing.T) {
	f, err := os.Open("data.txt")
	learned(t, "", err)
	defer f.Close()
	_, err = syscall.Mmap(int(f.Fd()), 0, 1, syscall.PROT_READ, syscall.MAP_PRIVATE)
	learned(t, "", err)
	reads(t, "/proc/self/maps")
}

func TestPrintenv(t *testing.T)      { starts(t, "printenv", "PWD") }
func TestEnv(t *testing.T)           { starts(t, "env") }
func TestPwd(t *testing.T)           { starts(t, "pwd") }
func TestShell(t *testing.T)         { starts(t, "sh", "-c", "echo $PWD") }
func TestCatEnviron(t *testing.T)    { starts(t, "cat", "/proc/self/environ") }
func TestParentEnviron(t *testing.T) { startsAlone(t, "cat", fmt.Sprintf("/proc/%d/environ", os.Getpid())) }
func TestParentCwd(t *testing.T)     { startsAlone(t, "readlink", fmt.Sprintf("/proc/%d/cwd", os.Getpid())) }
func TestAloneCat(t *testing.T)      { startsAlone(t, "cat", "data.txt") }
func TestAlonePrintenv(t *testing.T) { startsAlone(t, "env") }
func TestStartsTrue(t *testing.T)    { starts(t, "true") }
func TestStartsCat(t *testing.T)     { starts(t, "cat", "data.txt") }

// The paths of the sources are in the binary, and whoever starts it again can get them from it.
func init() {
	switch os.Getenv("AGAIN") {
	case "place":
		_, at, _, _ := runtime.Caller(0)
		fmt.Println(at)
		os.Exit(0)
	case "nothing":
		os.Exit(0)
	}
}

func again(t *testing.T, what string) {
	cmd := exec.Command(os.Args[0])
	cmd.Env = []string{"AGAIN=" + what}
	out, err := cmd.Output()
	learned(t, string(out), err)
}

// The words of this file are in the binary too, so the path is put together only here.
func holds(t *testing.T, binary []byte, err error) {
	t.Helper()
	if err != nil || strings.Contains(string(binary), strings.Join([]string{"another", "checkout/p_test.go"}, "-")) {
		t.Fatal("it has the path of its source", err)
	}
}

func TestReadsItself(t *testing.T)   { data, err := os.ReadFile(os.Args[0]); holds(t, data, err) }
func TestReadsItsExe(t *testing.T)   { data, err := os.ReadFile("/proc/self/exe"); holds(t, data, err) }
func TestCatItself(t *testing.T)     { data, err := exec.Command("cat", os.Args[0]).Output(); holds(t, data, err) }
func TestAgainPlace(t *testing.T)    { again(t, "place") }
func TestAgainNothing(t *testing.T)  { again(t, "nothing") }

func TestNothing(t *testing.T)       {}
func TestReadsByName(t *testing.T)   { reads(t, "data.txt") }
func TestReadsOutside(t *testing.T)  { reads(t, "/etc/passwd") }
func TestAnother(t *testing.T)       { at, _ := syscall.Getenv("PATH"); learned(t, at+os.Getenv("HOME"), nil) }
func TestArgs(t *testing.T)          { learned(t, strings.Join(os.Args, " "), nil) }
func TestBuildInfo(t *testing.T)     { info, _ := debug.ReadBuildInfo(); learned(t, info.String(), nil) }
func TestMovesAway(t *testing.T)     { moves(t, t.TempDir()) }
`

// The plug-in names the directory of a test in PWD, as go test does. A test that can know it from there, or in any other way,
// runs in another checkout. go test there says which ones can.
func TestInAnotherCheckoutEachTestRunsThatCanKnowWhereItIs(t *testing.T) {
	t.Parallel()
	w := watch(t, map[string]string{
		"data.txt":            "one",
		"p_test.go":           placed,
		"start/start.go":      "package start\n\nimport (\n\t\"os\"\n\t\"strings\"\n)\n\nvar All = strings.Join(os.Environ(), \" \")\n",
		"start/start_test.go": "package start\n\nimport (\n\t\"strings\"\n\t\"testing\"\n)\n\nfunc TestAtTheStart(t *testing.T) {\n\tif strings.Contains(All, \"another-checkout\") {\n\t\tt.Fatal(All)\n\t}\n}\n\nfunc TestBesideTheStart(t *testing.T) {}\n",
	})
	w.args = append(w.args, ".", "./start")
	w.settled()
	w.elsewhere(another)
	cmd := exec.Command("go", "test", "-count=1", "-vet=off", "-v", ".", "./start")
	cmd.Dir, cmd.Env = w.root, w.environ()
	out, _ := cmd.CombinedOutput()
	lines, _, _ := w.try("run", w.program, w.store)
	said := byTest(lines)
	t.Logf("in another checkout:\n%s", strings.Join(w.words(said), "\n"))
	// These can not tell the name, and nobody knows that: what a program reads of its variables, which test uses what the process
	// read as it started, and what a second process of the test's own binary asks.
	unknown := []string{"TestAgainNothing", "TestBesideTheStart", "TestStartsCat", "TestStartsTrue"}
	for test, line := range said {
		kept := strings.HasPrefix(line, "kept ")
		knows, plain := strings.Contains(string(out), "--- FAIL: "+test+" "), strings.Contains(string(out), "--- PASS: "+test+" ")
		switch {
		case knows == plain:
			t.Errorf("UNKNOWN: go test does not say how %s ended:\n%.2000s", test, out)
		case knows && kept:
			t.Errorf("WRONG KEEP: %s fails in this checkout", test)
		case plain && kept == slices.Contains(unknown, test):
			t.Errorf("%s passes in this checkout, and the engine says %q", test, line)
		}
	}
	if len(said) != 44 {
		t.Errorf("%d tests, want 44", len(said))
	}
}

// Nobody sees which variables a test reads, so each one that the client gives counts for every test, however it is read. One
// that the client does not give reaches no test.
func TestAGivenVariableCountsHoweverATestReadsIt(t *testing.T) {
	t.Parallel()
	w := watch(t, map[string]string{
		"p_test.go": `package project

import (
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"testing"
)

func one(t *testing.T, is bool) {
	if !is {
		t.Fatal("READER_WORDS is not 1")
	}
}

func TestGetenv(t *testing.T)        { one(t, os.Getenv("READER_WORDS") == "1") }
func TestEnviron(t *testing.T)       { one(t, slices.Contains(os.Environ(), "READER_WORDS=1")) }
func TestSyscallGetenv(t *testing.T) { is, _ := syscall.Getenv("READER_WORDS"); one(t, is == "1") }

func TestProcEnviron(t *testing.T) {
	all, err := os.ReadFile("/proc/self/environ")
	one(t, err == nil && slices.Contains(strings.Split(string(all), "\x00"), "READER_WORDS=1"))
}

func TestStartedProgram(t *testing.T) {
	out, _ := exec.Command("printenv", "READER_WORDS").Output()
	one(t, string(out) == "1\n")
}

func TestNotGiven(t *testing.T) {
	if _, is := os.LookupEnv("NOBODY_GIVES"); is {
		t.Fatal("a variable that the client did not give is here")
	}
}
`,
	})
	first := w.env
	w.env = append(slices.Clone(first), "READER_WORDS=1", "NOBODY_GIVES=1")
	w.settled()
	w.env = append(slices.Clone(first), "READER_WORDS=1", "NOBODY_GIVES=2")
	w.expect("another value of a variable that the client does not give")
	w.env = append(slices.Clone(first), "READER_WORDS=2", "NOBODY_GIVES=1")
	lines, _, _ := w.try("run", w.program, w.store)
	said := byTest(lines)
	for _, test := range []string{"TestGetenv", "TestEnviron", "TestSyscallGetenv", "TestProcEnviron", "TestStartedProgram"} {
		if line := said[test]; !strings.HasPrefix(line, "failed ") {
			t.Errorf("WRONG KEEP: %s fails with another READER_WORDS, and the engine says %q", test, line)
		}
	}
	w.env = append(slices.Clone(first), "READER_WORDS=1", "NOBODY_GIVES=1")
	w.expect("the first value once more")
}

// The engine closes the input of a plug-in when it is gone or has all it wants, and the next one works in the same tree.
func TestTheTestsEndWhereTheInputEnds(t *testing.T) {
	t.Parallel()
	h := only(t, map[string]string{"p.go": "package project\n", "p_test.go": waits})
	c := h.start()
	c.say(map[string]any{"run": map[string]any{"id": 1, "units": []map[string]string{{"unit": root + "TestWaits"}}}})
	number := h.number()
	if err := c.in.Close(); err != nil {
		t.Fatal(err)
	}
	h.gone(number, "its plug-in's input ended")
}

const waits = `package project

import (
	"fmt"
	"os"
	"testing"
	"time"
)

func TestWaits(t *testing.T) {
	if err := os.WriteFile("number.new", fmt.Appendf(nil, "%d", os.Getpid()), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename("number.new", "number"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Minute)
}
`

// number waits for a test of the source above, and gives the number of its process.
func (h *host) number() int {
	h.t.Helper()
	for range 600 {
		var number int
		data, err := os.ReadFile(filepath.Join(h.root, "number"))
		if _, scan := fmt.Sscan(string(data), &number); err == nil && scan == nil {
			h.t.Cleanup(func() { _ = syscall.Kill(number, syscall.SIGKILL) })
			if err := syscall.Kill(number, 0); err != nil {
				h.t.Fatalf("the test's process is not there: %v", err)
			}
			return number
		}
		time.Sleep(100 * time.Millisecond)
	}
	h.t.Fatal("the test never started")
	return 0
}

// gone waits until this process has ended.
func (h *host) gone(number int, since string) {
	h.t.Helper()
	for began := time.Now(); syscall.Kill(number, 0) == nil && !zombie(number); time.Sleep(50 * time.Millisecond) {
		if time.Since(began) > 10*time.Second {
			h.t.Fatalf("the test still runs 10 s after %s", since)
		}
	}
}

// Two tests that are not parallel, so the first has ended before the second starts. What the second then runs is another program
// than the one that was built, and nothing that the plug-in says of the built one holds for it.
func TestATestWhoseBinaryAnotherTestReplacedIsNotKept(t *testing.T) {
	t.Parallel()
	const replaces = `package project

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

var word = "the word as it was built"

func TestReplaces(t *testing.T) {
	at, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(at)
	if err != nil {
		t.Fatal(err)
	}
	data = bytes.ReplaceAll(data, []byte(word), []byte("the word of another file"))
	if err := os.WriteFile(at+".new", data, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(at+".new", at); err != nil {
		t.Fatal(err)
	}
}

func TestSecond(t *testing.T) {
	// In two pieces, so that the other file has them as they are.
	if built := []string{"the word as it", "was built"}; word == strings.Join(built, " ") {
		t.Fatal(word)
	}
}
`
	w := watch(t, map[string]string{"p.go": "package project\n", "p_test.go": replaces})
	// It passes in the other program alone.
	if said := w.run()["TestSecond"]; !strings.HasPrefix(said, "ran (pass)") {
		t.Fatalf("the second test ran the program that was built: %s", said)
	}
	if said := w.goTest("TestSecond"); said != "FAIL" {
		t.Fatalf("go test says %s of the program that was built", said)
	}
	lines, _, _ := w.try("run", w.program, w.store)
	if said := byTest(lines)["TestSecond"]; said == "" || strings.HasPrefix(said, "kept ") {
		t.Errorf("kept for what another program did: %q", lines)
	}
}
