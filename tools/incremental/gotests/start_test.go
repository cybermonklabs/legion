package main

import (
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// A second independent reader found that a test was kept after an edit that broke it, in each of the ways below. Most are
// doubts (doubts_test.go) about a file that the test binary uses as it starts and that a test uses again: the binary itself,
// and the files that tell of the container.

const helped = "package project\n\nfunc Answer() string { return \"one\" }\n\nfunc Other() string { return \"x\" }\n"

const answers = `package project

import "testing"

func TestAnswer(t *testing.T) {
	if Answer() != "one" {
		t.Fatal(Answer())
	}
}
`

const reads = `package project

import (
	"os"
	"testing"
)

func TestWords(t *testing.T) {
	words, err := os.ReadFile("words.txt")
	if string(words) != "one" {
		t.Fatal(string(words), err)
	}
}
`

// parent is a test file whose TestParent starts a program that prints what Answer gives. The program is the test binary.
func parent(start, more string) string {
	return `package project

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

var _ = filepath.Base

func TestParent(t *testing.T) {
	` + start + `
	out, err := cmd.Output()
	if err != nil || string(out) != "one" || Other() != "x" {
		t.Fatalf("%v %q", err, out)
	}
}
` + more
}

const helper = `
func TestHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_HELPER_PROCESS") != "1" {
		return
	}
	fmt.Print(Answer())
	os.Exit(0)
}
`

// Many projects test a program so: the test starts its own binary, and one test of it, or its TestMain, is the program. What
// that process ran is in no mark where it ends in the middle of a test or has an environment of its own.
func TestDoubtATestThatStartsItsOwnBinary(t *testing.T) {
	for _, one := range []struct{ name, start, more string }{
		{"with an environment of its own", "cmd := exec.Command(os.Args[0], \"-test.run=^TestHelperProcess$\")\n\tcmd.Env = []string{\"GO_WANT_HELPER_PROCESS=1\"}", helper},
		{"that ends in the middle of a test", "cmd := exec.Command(os.Args[0], \"-test.run=^TestHelperProcess$\")\n\tcmd.Env = append(os.Environ(), \"GO_WANT_HELPER_PROCESS=1\")", helper},
		{"by the name that the kernel has for it", "cmd := exec.Command(\"/proc/self/exe\", \"-test.run=^TestHelperProcess$\")\n\tcmd.Env = []string{\"GO_WANT_HELPER_PROCESS=1\"}", helper},
		{"as a copy with another name", `self, err := os.ReadFile(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	command := filepath.Join(t.TempDir(), "answer")
	if err := os.WriteFile(command, self, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(command)
	cmd.Env = []string{"HOME=/no-home"}`, `
func TestMain(m *testing.M) {
	if filepath.Base(os.Args[0]) == "answer" {
		fmt.Print(Answer())
		os.Exit(0)
	}
	os.Exit(m.Run())
}
`},
	} {
		t.Run(one.name, func(t *testing.T) {
			fixed{
				files: map[string]string{"p.go": helped, "p_test.go": parent(one.start, one.more)},
				test:  "TestParent",
				sees:  editing("p.go", `return "x"`, `return "y"`),
				miss:  editing("p.go", `return "one"`, `return "two"`),
			}.run(t)
		})
	}
}

// A process that starts itself again in place, as one does to change a limit, keeps its number and its marks.
func TestDoubtATestBinaryThatStartsItselfAgainInPlace(t *testing.T) {
	fixed{
		files: map[string]string{
			"p.go": helped,
			"p_test.go": `package project

import (
	"os"
	"syscall"
	"testing"
)

func TestMain(m *testing.M) {
	if os.Getenv("AGAIN") == "" {
		panic(syscall.Exec("/proc/self/exe", os.Args, append(os.Environ(), "AGAIN=1")))
	}
	os.Exit(m.Run())
}

func TestAnswer(t *testing.T) {
	if Answer() != "one" || Other() != "x" {
		t.Fatal(Answer(), Other())
	}
}
`,
		},
		test: "TestAnswer",
		sees: editing("p_test.go", `Other() != "x"`, `Other() != "z"`),
		miss: editing("p.go", `return "one"`, `return "two"`),
	}.run(t)
}

// The declarations that ran stand for the binary only as far as it was used to start.
func TestDoubtATestThatReadsItsOwnBinary(t *testing.T) {
	for _, name := range []string{"os.Args[0]", `"/proc/self/exe"`, `must(os.Executable())`} {
		t.Run(name, func(t *testing.T) {
			fixed{
				files: map[string]string{
					"p.go": helped,
					"p_test.go": `package project

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

func must(name string, err error) string { return name }

func TestSelf(t *testing.T) {
	data, err := os.ReadFile(` + name + `)
	if err != nil || bytes.Contains(data, []byte(strings.Join([]string{"needle", "7431"}, "-"))) || Answer() != "one" {
		t.Fatal(err, "the binary holds it")
	}
}

func TestOther(t *testing.T) { t.Log(Other()) }
`,
				},
				test: "TestSelf",
				sees: editing("p.go", `return "one"`, `return "two"`),
				miss: editing("p.go", `return "x"`, `return "needle-7431"`),
			}.run(t)
		})
	}
}

// fixed is a doubt under the engine whose binary has one path in each build, as in the runfiles of a test action. Built from
// the sources it has another path each time, and then a test that uses its own binary runs in each build anyway.
type fixed struct {
	files      map[string]string
	test       string
	sees, miss func(*host)
}

func (f fixed) run(t *testing.T) {
	engine := program(t)
	for name, edit := range map[string]func(*host){"sees": f.sees, "misses": f.miss} {
		t.Run(name, func(t *testing.T) {
			h := only(t, f.files)
			h.t.Chdir(h.root)
			place, rewriter, store := t.TempDir(), h.args[1], t.TempDir()
			binary, analysis := filepath.Join(place, "test"), filepath.Join(place, "analysis")
			h.args = []string{"-binary", binary, "-analysis", analysis}
			build := func() {
				if err := prepare([]string{"-rewrite", rewriter, "-binary", binary, "-analysis", analysis, "."}); err != nil {
					t.Fatal(err)
				}
			}
			kept := func() (held bool) {
				held, _ = h.keptBy(engine, store, f.test)
				return held
			}
			build()
			if kept(); !kept() {
				t.Fatalf("with no edit %s is not kept", f.test)
			}
			if was := h.goTest(f.test); was != "PASS" {
				t.Fatalf("before the edit go test says %s", was)
			}
			edit(h)
			build()
			held, now := kept(), h.goTest(f.test)
			if now != "FAIL" {
				t.Fatalf("after the edit go test says %s, so this shows nothing", now)
			}
			if held {
				t.Error("WRONG KEEP: go test now says FAIL, and the engine keeps the test")
			}
		})
	}
}

// Each test but the first reads one file of the container, in a way of which Go's logger does not tell or tells another name.
// Nobody can write to such a file here, so the record itself has to name it.
func TestARecordNamesAFileOfTheContainerHoweverATestReadIt(t *testing.T) {
	w := watch(t, map[string]string{
		"p.go": helped,
		"p_test.go": `package project

import (
	"io/fs"
	"os"
	"syscall"
	"testing"

	"example.com/limits"
)

const file = "/sys/fs/cgroup/memory.max"

func check(t *testing.T, err error) {
	if err != nil {
		t.Fatal(err)
	}
}

func TestCount(t *testing.T) { t.Log(Answer()) }

func TestDirect(t *testing.T) {
	_, err := os.ReadFile(file)
	check(t, err)
}

func TestRoot(t *testing.T) {
	_, err := os.ReadFile("/proc/self/root" + file)
	check(t, err)
}

var open = syscall.Open

func TestVariable(t *testing.T) {
	fd, err := open(file, syscall.O_RDONLY, 0)
	check(t, err)
	syscall.Close(fd)
}

func TestModule(t *testing.T) { check(t, limits.Open(file)) }

func TestFS(t *testing.T) {
	_, err := fs.ReadFile(os.DirFS("/"), file[1:])
	check(t, err)
}
`,
	})
	w.proxy("example.com/limits", "v1.0.0", map[string]string{
		"go.mod":    "module example.com/limits\n\ngo 1.24\n",
		"limits.go": "package limits\n\nimport \"syscall\"\n\nfunc Open(name string) error {\n\tfd, err := syscall.Open(name, syscall.O_RDONLY, 0)\n\tif err == nil {\n\t\terr = syscall.Close(fd)\n\t}\n\treturn err\n}\n",
	})
	w.write("go.mod", module+"\nrequire example.com/limits v1.0.0\n")
	if _, err := os.Stat("/sys/fs/cgroup/memory.max"); err != nil {
		lacks(t, "this container has no such file")
	}
	w.settled()
	for _, test := range []string{"TestCount", "TestDirect", "TestRoot", "TestVariable", "TestModule", "TestFS"} {
		if got := strings.Contains(w.record(test), "/sys/fs/cgroup/memory.max"); got != (test != "TestCount") {
			t.Errorf("the record of %s names the file: %t", test, got)
		}
	}
}

// The Go runtime reads the container's limit of processors again each second while a program runs, and that is no use of the
// test. The number of processors stands for it.
func TestATestThatRunsForSecondsUsesNoFileOfTheContainer(t *testing.T) {
	w := watch(t, map[string]string{
		"p.go":      "package project\n",
		"p_test.go": "package project\n\nimport (\n\t\"runtime\"\n\t\"testing\"\n\t\"time\"\n)\n\nfunc TestLong(t *testing.T) {\n\twas := runtime.GOMAXPROCS(0)\n\tfor end := time.Now().Add(4 * time.Second); time.Now().Before(end); {\n\t\ttime.Sleep(time.Millisecond)\n\t}\n\tif now := runtime.GOMAXPROCS(0); now != was {\n\t\tt.Fatal(was, now)\n\t}\n}\n",
	})
	w.settled()
	said := w.record("TestLong")
	for _, name := range container {
		if strings.Contains(said, `{"file":"`+name) {
			t.Errorf("the record names %s", name)
		}
	}
	if !strings.Contains(said, `"processors"`) {
		t.Errorf("the record does not name the processors: %.600s", said)
	}
}

// record is what the engine shows of the newest record of a test.
func (w *watching) record(test string) string {
	w.t.Helper()
	out, err := exec.Command(w.program, "show", "--store", w.store, root+test).Output()
	if err != nil || len(out) == 0 {
		w.t.Fatalf("the engine shows no record of %s: %v", test, err)
	}
	return string(out)
}

// The compiler refuses more than go/types does. Then go test runs nothing at all.
func aFileThatOnlyTheCompilerRefuses(t *testing.T, rows share) {
	t.Helper()
	for name, text := range map[string]string{
		"an embedded file without the package embed": "//go:embed words.txt\nvar words string\n",
		"a function with no body":                    "func Later() int\n",
		"a directive in the wrong place":             "//go:noinline\nconst words = \"one\"\n",
	} {
		t.Run(name, func(t *testing.T) {
			doubt{
				files: map[string]string{"p.go": helped, "p_test.go": answers, "words.txt": "one"},
				// The stand-in host takes no build that fails.
				engine: true,
				test:   "TestAnswer",
				sees:   writing("q.go", "package project\n\nvar words int = \"one\"\n"),
				miss:   writing("q.go", "package project\n\n"+text),
			}.runs(t, rows)
		})
	}
}

func TestDoubtAFileThatOnlyTheCompilerRefusesSees(t *testing.T) {
	aFileThatOnlyTheCompilerRefuses(t, share{0, 2})
}

func TestDoubtAFileThatOnlyTheCompilerRefusesMisses(t *testing.T) {
	aFileThatOnlyTheCompilerRefuses(t, share{1, 2})
}

// The go command says where a package is, and another directory can hold the same package with other files beside it.
func TestDoubtAPackageThatIsInAnotherDirectory(t *testing.T) {
	doubt{
		files: map[string]string{
			"go.work":  "go 1.24\n\nuse ./a\n",
			"a/go.mod": module, "a/p.go": helped, "a/p_test.go": reads, "a/words.txt": "one",
			"b/go.mod": module, "b/p.go": helped, "b/p_test.go": reads, "b/words.txt": "two",
		},
		make: func(h *host) {
			h.remove("go.mod")
			h.unset, h.env = append(h.unset, "GOWORK", "GOFLAGS"), nil
			h.args, h.of = append(h.args, "example.com/project"), "example.com/project"
		},
		again: true,
		test:  "TestWords",
		sees:  editing("a/p_test.go", `!= "one"`, `!= "two"`),
		miss:  editing("go.work", "use ./a", "use ./b"),
	}.run(t)
}

// The plug-in starts the binary with flags of its own, so it refuses one that go test would give to the tests.
func TestAFlagOfTheTestsInGOFLAGSIsRefused(t *testing.T) {
	engine := program(t)
	for flags, refused := range map[string]string{
		"-mod=mod":                  "",
		"-mod=mod -count=1 -v":      "",
		"-mod=mod -short":           "-short",
		"-short=true -mod=mod":      "-short=true",
		"-mod=mod --timeout=5m":     "--timeout=5m",
		"'-run=TestOther' -mod=mod": "-run=TestOther",
	} {
		h := only(t, map[string]string{"p.go": helped, "p_test.go": answers})
		h.env = append(h.env, "GOFLAGS="+flags)
		lines, said, err := h.try("run", engine, t.TempDir())
		if (err == nil) != (refused == "") || !strings.Contains(said, refused) {
			t.Errorf("with GOFLAGS=%s the engine says %q and ends with %v:\n%s", flags, lines, err, said)
		}
	}
}

// A test can find out how it was started. The README names each thing that is otherwise than under go test, and no other one.
func TestATestIsStartedAsGoTestStartsItButForWhatTheReadmeNames(t *testing.T) {
	to := filepath.Join(t.TempDir(), "said")
	h := only(t, map[string]string{"p.go": helped, "p_test.go": `package project

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestSays(t *testing.T) {
	said := map[string]string{"os.Args[0]": os.Args[0], "the name of the binary": filepath.Base(os.Args[0])}
	for _, one := range append(os.Args[1:], os.Environ()...) {
		name, value, _ := strings.Cut(one, "=")
		said[name] = value
	}
	said["the directory"], _ = os.Getwd()
	said["the standard input"], _ = os.Readlink("/proc/self/fd/0")
	// By their numbers: with -test.v=test2json the package testing sets os.Stderr to os.Stdout, whatever the process was given.
	var output, errors syscall.Stat_t
	if err := syscall.Fstat(1, &output); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Fstat(2, &errors); err != nil {
		t.Fatal(err)
	}
	said["the two outputs"] = fmt.Sprintf("%o and %o, one file: %t", output.Mode&syscall.S_IFMT, errors.Mode&syscall.S_IFMT, output.Dev == errors.Dev && output.Ino == errors.Ino)
	for fd := range 64 {
		if flags, _, gone := syscall.RawSyscall(syscall.SYS_FCNTL, uintptr(fd), syscall.F_GETFD, 0); gone == 0 && flags&syscall.FD_CLOEXEC == 0 {
			said["the open files"] += fmt.Sprint(fd, " ")
		}
	}
	mask := syscall.Umask(0)
	syscall.Umask(mask)
	said["the mask of permissions"] = fmt.Sprintf("%o", mask)
	for _, line := range strings.Split(read(t, "/proc/self/status"), "\n") {
		if name, value, _ := strings.Cut(line, ":"); strings.HasPrefix(name, "Sig") && name != "SigQ" || strings.HasPrefix(name, "Cap") || name == "NoNewPrivs" || name == "Seccomp_filters" {
			said[name] = value
		}
	}
	for name, kind := range map[string]int{"files": syscall.RLIMIT_NOFILE, "stack": syscall.RLIMIT_STACK, "core": syscall.RLIMIT_CORE} {
		var limit syscall.Rlimit
		if err := syscall.Getrlimit(kind, &limit); err != nil {
			t.Fatal(err)
		}
		said["the limit of "+name] = fmt.Sprint(limit)
	}
	data, err := json.Marshal(said)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(` + strconv.Quote(to) + `, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, name string) string {
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
`})
	// A go command that is a bash script sets SHLVL where it is not set, and leaves it as it is where it is.
	environ := append(h.environ(), "GOTESTS_PLUGIN=1", "SHLVL=1")
	said := func(what string, args ...string) (all map[string]string) {
		t.Helper()
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Dir, cmd.Env = h.root, environ
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", what, err, out)
		}
		data, err := os.ReadFile(to)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, &all); err != nil {
			t.Fatal(err)
		}
		return all
	}
	// The engine hands over what it is told to, and here that is all.
	engine := []string{program(t), "run", "--watch", "--store", t.TempDir(), "--root", h.root, "--accept", "plug-in"}
	for _, one := range environ {
		name, _, _ := strings.Cut(one, "=")
		engine = append(engine, "--give", name)
	}
	plain := said("go test", "go", "test", ".")
	ours := said("the engine", slices.Concat(engine, []string{"--", os.Args[0]}, h.args, []string{"."})...)
	if len(plain) < 25 {
		t.Fatalf("UNKNOWN: under go test the test says only %v", plain)
	}
	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	_, section, ok := strings.Cut(string(readme), "\n## How a test is started\n")
	section, _, _ = strings.Cut(section, "\n## ")
	if !ok {
		t.Fatal("the README has no such section")
	}
	named := map[string]bool{}
	for _, line := range strings.Split(section, "\n") {
		if first, found := strings.CutPrefix(line, "| `"); found {
			name, _, _ := strings.Cut(first, "`")
			named[name] = true
		}
	}
	all := maps.Clone(plain)
	maps.Copy(all, ours)
	for name := range all {
		was, before := plain[name]
		is, now := ours[name]
		if before == now && was == is {
			if named[name] {
				t.Errorf("%s is the same as under go test, and the README names it", name)
			}
		} else if !named[name] {
			t.Errorf("%s is %q (%t), and under go test it is %q (%t)", name, is, now, was, before)
		}
		delete(named, name)
	}
	for name := range named {
		t.Errorf("the README names %s, and neither of the two has it", name)
	}
}

// A test can ask how long it has, and how many tests run beside each other.
func TestDoubtAnotherLimit(t *testing.T) {
	engine := program(t)
	for flag, way := range map[string]struct{ holds, fails, file string }{
		"-timeout": {"5m", "30s", `package project

import (
	"testing"
	"time"
)

func TestLimit(t *testing.T) {
	if end, ok := t.Deadline(); ok && time.Until(end) < time.Minute {
		t.Fatal(end)
	}
}
`},
		"-parallel": {"3", "2", `package project

import (
	"flag"
	"testing"
)

func TestLimit(t *testing.T) {
	if n := flag.Lookup("test.parallel").Value.String(); n != "3" {
		t.Fatal(n)
	}
}
`},
	} {
		t.Run(flag, func(t *testing.T) {
			h := only(t, map[string]string{"p.go": helped, "p_test.go": way.file})
			args, store := h.args, t.TempDir()
			with := func(limit string) (held bool) {
				h.args = append(args[:len(args):len(args)], flag, limit)
				held, _ = h.keptBy(engine, store, "TestLimit")
				return held
			}
			with(way.holds)
			if with(way.holds); !with(way.holds) {
				t.Fatal("with no change the test is never kept")
			}
			if with(way.fails) {
				t.Errorf("WRONG KEEP: with %s %s the test fails, and the engine keeps it", flag, way.fails)
			}
		})
	}
}

// -dir says where the tests of a prepared binary run.
func TestDoubtAPreparedBinaryInAnotherDirectory(t *testing.T) {
	engine, store := program(t), t.TempDir()
	h := only(t, map[string]string{"p.go": helped, "p_test.go": reads, "words.txt": "one", "a/words.txt": "one", "b/words.txt": "two"})
	h.prepared()
	args := h.args
	in := func(dir string) (held bool) {
		h.args = append(args[:len(args):len(args)], "-dir", filepath.Join(h.root, dir))
		held, _ = h.keptBy(engine, store, "TestWords")
		return held
	}
	in("a")
	if !in("a") {
		t.Fatal("with no change the test is never kept")
	}
	if in("b") {
		t.Error("WRONG KEEP: in the other directory the test fails, and the engine keeps it")
	}
}

// A file can be another one while the compiler reads it, and the same again before the end, as with git stash and git stash
// pop. The rewriter here is a script that holds the other text in place while it works. Then the binary is of one text and
// the analysis of the other, and prepare must not hand them out as a pair.
func TestAnEditThatIsTakenBackWhileABinaryIsPreparedIsRefused(t *testing.T) {
	h := only(t, map[string]string{"p.go": helped, "p_test.go": answers})
	h.t.Chdir(h.root)
	dir, rewriter := t.TempDir(), h.args[1]
	script := filepath.Join(dir, "rewrite")
	for name, text := range map[string]string{
		"other": strings.Replace(helped, "one", "two", 1),
		"rewrite": `#!/bin/sh
case "$*" in *lib_rec*) ;; *) exec '` + rewriter + `' "$@";; esac
[ -e '` + dir + `/swap' ] || exec '` + rewriter + `' "$@"
cp '` + h.root + `/p.go' '` + dir + `/now'
cp '` + dir + `/other' '` + h.root + `/p.go'
'` + rewriter + `' "$@"
code=$?
cp '` + dir + `/now' '` + h.root + `/p.go'
exit $code
`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	make := func() error {
		return prepare([]string{"-rewrite", script, "-binary", filepath.Join(dir, "test"), "-analysis", filepath.Join(dir, "analysis"), "."})
	}
	if err := make(); err != nil {
		t.Fatalf("with nothing taken back: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "swap"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := make(); err == nil || !strings.Contains(err.Error(), "changed while it was built") {
		t.Errorf("an edit that was there while the rewriter read the file, and is gone again: prepare says %v", err)
	}
}
