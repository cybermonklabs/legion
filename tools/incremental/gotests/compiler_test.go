package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/analysis"
)

// copied copies a file to another place, with one more byte at its end where the copy is to be another file. A program and a
// library work as before with it.
func copied(t *testing.T, from, to, more string) {
	t.Helper()
	data, err := os.ReadFile(from)
	if err == nil {
		err = os.WriteFile(to+".new", append(data, more...), 0o755)
	}
	if err == nil {
		err = os.Rename(to+".new", to)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// Whatever the compiler runs or reads can change with the same version, and nothing else counts.
func TestACompilerIsKnownByAllThatItRunsAndReads(t *testing.T) {
	needsCompiler(t)
	dir := t.TempDir()
	at := func(name string) string { return filepath.Join(dir, name) }
	for _, name := range []string{"bin", "early/kernel", "include", "lib", "module", "own", "parts", "x86/kernel"} {
		if err := os.MkdirAll(at(name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// As Debian has /usr/include/x86_64-linux-gnu/asm, whose headers gcc names by the path behind the link.
	if err := os.Symlink("../x86/kernel", at("include/kernel")); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{"PATH": at("bin") + ":" + os.Getenv("PATH"), "C_INCLUDE_PATH": at("early") + ":" + at("include"), "COMPILER_PATH": at("own"), "LD_LIBRARY_PATH": at("lib"), "LIBRARY_PATH": at("parts")} {
		t.Setenv(name, value)
	}
	real, err := filepath.EvalSymlinks(realCompiler)
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(real, "-print-prog-name=cc1").Output()
	if err != nil {
		t.Fatal(err)
	}
	within, err := exec.Command(real, "-print-libgcc-file-name").Output()
	if err != nil {
		t.Fatal(err)
	}
	// A copy of gcc at another place finds its programs only with this.
	t.Setenv("GCC_EXEC_PREFIX", filepath.Join(filepath.Dir(string(within)), "..", "..")+"/")
	libraries, err := exec.Command("ldd", strings.TrimSpace(string(out))).Output()
	if err != nil {
		lacks(t, "ldd does not list the libraries of cc1:", err)
	}
	library := ""
	for _, word := range strings.Fields(string(libraries)) {
		if filepath.IsAbs(word) && strings.HasPrefix(filepath.Base(word), "libz.") {
			library = word
		}
	}
	linker, err := exec.LookPath("ld")
	if err != nil {
		t.Fatal(err)
	}
	// The compiler looks for what a program starts with in lib beside the directory of LIBRARY_PATH, before it does in its own directories.
	assembler, err := exec.LookPath("as")
	if err != nil {
		t.Fatal(err)
	}
	machine, err := exec.Command(real, "-dumpmachine").Output()
	if err != nil {
		t.Fatal(err)
	}
	begin, err := exec.Command(real, "-print-file-name=crt1.o").Output()
	if err != nil || !filepath.IsAbs(string(begin)) {
		t.Fatalf("the compiler says %q of where a program starts: %v", begin, err)
	}
	write := func(name, text string) func() {
		return func() {
			if err := os.WriteFile(at(name), []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	made := madeCompiler{at("ourcc"), "1.2", "1"}
	copied(t, real, at("real"), "")
	made.start(t, at("real"), made.file, "")
	write("include/count.h", "1")()
	write("x86/kernel/type.h", "1")()
	settings, err := settingsOf(t.Context(), at("module"))
	if err != nil {
		t.Fatal(err)
	}
	settings["CC"], settings["CGO_CPPFLAGS"], settings["CGO_CFLAGS"], settings["CGO_LDFLAGS"] = made.file, "", "-O2 -g", "-O2 -g"
	b := &analysis.Binary{Packages: []*analysis.Package{
		{Path: "runtime/cgo", Std: true, CgoFiles: []string{"cgo.go"}},
		{Path: "example.com/count", Dir: at("module"), CgoFiles: []string{"count.go"}, Reads: []string{at("include/count.h"), at("x86/kernel/type.h")}},
	}}
	keep := t.TempDir()
	look := func() *compiler {
		t.Helper()
		c, err := compilerOf(t.Context(), at("module"), keep, b, settings, flags{})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	steps := []struct {
		what   string
		change func()
		// seen says that the files show the change, and other that the binary can be another one.
		seen, other bool
	}{
		{"a file that nobody reads", write("module/other.h", "1"), false, false},
		{"another program of the same version behind CC", func() { madeCompiler{made.file, "1.2", "2"}.start(t, at("real"), made.file, "") }, true, true},
		{"another compiler that this program starts", func() { copied(t, real, at("real"), "x") }, true, true},
		{"a linker that comes earlier on PATH", func() { copied(t, linker, at("bin/ld"), "x") }, true, true},
		{"a file where a program starts, in an earlier directory", func() { copied(t, strings.TrimSpace(string(begin)), at("lib/crt1.o"), "x") }, true, true},
		{"another one of these", func() { copied(t, strings.TrimSpace(string(begin)), at("lib/crt1.o"), "y") }, true, true},
		{"a library of gcc in the directory where the go command runs", write("module/libgcc_s.so.1", "x"), true, true},
		{"an assembler with the name of the machine", func() { copied(t, assembler, at("bin/"+strings.TrimSpace(string(machine))+"-as"), "x") }, true, true},
		{"a file by which gcc does other things", write("lib/specs", ""), true, true},
		// Nobody but root can write to the one of these where gcc looks, /usr/lib/gcc/<machine>.
		{"such a file in a directory of its programs", write("own/specs", ""), true, true},
		{"another header", write("include/count.h", "2"), true, true},
		{"the header compiled beforehand", write("include/count.h.gch", "x"), true, true},
		{"another header behind a link", write("x86/kernel/type.h", "2"), true, true},
		{"that one compiled beforehand", write("x86/kernel/type.h.gch", "x"), true, true},
		// The next analysis asks the compiler which of the two it reads.
		{"a header of its name in a directory of the same name that comes earlier", write("early/kernel/type.h", "3"), true, false},
		{"a header of the same name in an earlier directory", write("early/count.h", "3"), true, false},
	}
	if library != "" {
		steps = append(steps, struct {
			what        string
			change      func()
			seen, other bool
		}{"another library that the compiler loads", func() { copied(t, library, at("lib/"+filepath.Base(library)), "x") }, true, true})
	}
	before := look()
	for _, step := range steps {
		if file := before.replaced(t.Context(), at("module")); file != "" {
			t.Fatalf("before %s, %s changed", step.what, file)
		}
		step.change()
		if file := before.replaced(t.Context(), at("module")); (file != "") != step.seen {
			t.Errorf("after %s the changed file is %q", step.what, file)
		}
		after := look()
		if other := after.digest() != before.digest(); other != step.other {
			t.Errorf("after %s it is another compiler: %t, want %t", step.what, other, step.other)
		}
		before = after
	}
	names := func(c *compiler, program string) bool {
		return slices.ContainsFunc(c.Rests, func(q question) bool { return strings.HasSuffix(q.of, "/"+program) })
	}
	if out, err := exec.Command(real, "-print-prog-name=lto1").Output(); err != nil || filepath.IsAbs(string(out)) && !names(before, "lto1") {
		t.Errorf("what compiles as the linker runs is not among the programs: %v", err)
	}
	copied(t, linker, at("bin/ld.bfd"), "")
	settings["CGO_LDFLAGS"] = "-fuse-ld=bfd"
	if names(before, "bin/ld.bfd") {
		t.Error("a linker that nobody chose is among the programs")
	}
	if c, err := compilerOf(t.Context(), at("module"), "", b, settings, flags{}); err != nil || !names(c, "bin/ld.bfd") {
		t.Errorf("a linker that CGO_LDFLAGS chooses is not among the programs: %v", err)
	}
}

// Nobody can tell what a script runs. A link to a program is none.
func TestACompilerThatIsAScriptHasNoDigest(t *testing.T) {
	needsCompiler(t)
	dir := t.TempDir()
	settings, err := settingsOf(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	b := &analysis.Binary{Packages: []*analysis.Package{{Path: "runtime/cgo", Std: true, CgoFiles: []string{"cgo.go"}}}}
	script, link := filepath.Join(dir, "script"), filepath.Join(dir, "link")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nexec "+realCompiler+" \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realCompiler, link); err != nil {
		t.Fatal(err)
	}
	settings["CC"] = link
	if _, err := compilerOf(t.Context(), dir, "", b, settings, flags{}); err != nil {
		t.Errorf("a link to the compiler: %v", err)
	}
	settings["CC"] = script
	if _, err := compilerOf(t.Context(), dir, "", b, settings, flags{}); err == nil || !strings.Contains(err.Error(), script+", a script") {
		t.Errorf("a script as the compiler: %v", err)
	}
}

func TestAScriptAsTheCompilerMakesEachTestRunAndIsNamed(t *testing.T) {
	needsCompiler(t)
	h := only(t, foreign)
	withC("static int count(void) { return 2; }\n")(h)
	script := filepath.Join(t.TempDir(), "cc")
	h.program(script, "#!/bin/sh\nexec "+realCompiler+" \"$@\"\n")
	h.env = append(h.env, "CGO_ENABLED=1", "CC="+script)
	engine, store := program(t), t.TempDir()
	for range 2 {
		lines, said, err := h.try("run", engine, store)
		if err != nil || !strings.HasPrefix(lines[0], "ran ") || !strings.Contains(said, script+", a script") {
			t.Fatalf("with a script as the compiler: %v\n%s\n%s", err, strings.Join(lines, "\n"), said)
		}
	}
}

// Only a build whose objects can be those of another compiler gets a define, so that all others share the cache of go test.
func TestOnlyWhereTheCacheCanHoldAnObjectOfAnotherCompilerIsCCompiledAgain(t *testing.T) {
	settings := map[string]string{"GOCACHE": t.TempDir(), "CGO_CPPFLAGS": "-DOURS"}
	of := func(version, programs, headers string) *compiler {
		return &compiler{Says: "cc: cc version " + version, Programs: programs, Packages: map[string]string{"net": headers}}
	}
	apart := func(what string, c *compiler, want bool) string {
		t.Helper()
		env, err := c.apart(settings)
		if err != nil {
			t.Fatal(err)
		}
		got := strings.Join(env, " ")
		if want != strings.HasPrefix(got, "CGO_CPPFLAGS=-DOURS -DGOTESTS_COMPILER_") || !want && got != "" {
			t.Errorf("%s: the build gets %q", what, got)
		}
		return got
	}
	apart("the first compiler", of("1", "a", "h"), false)
	apart("the same one", of("1", "a", "h"), false)
	other := apart("another one of the same version", of("1", "b", "h"), true)
	if again := apart("that one again", of("1", "b", "h"), true); again != other {
		t.Errorf("the define of one compiler is %q, and then %q", other, again)
	}
	if third := apart("the first one with another header", of("1", "a", "i"), true); third == other {
		t.Error("two compilers share a define")
	}
	apart("one of another version", of("2", "b", "h"), false)
	apart("the first one again", of("1", "a", "h"), false)
	if env, err := (*compiler)(nil).apart(settings); env != nil || err != nil {
		t.Errorf("a binary without C: %v, %v", env, err)
	}
	c := of("1", "a", "h")
	c.Rests, c.Stamps = []question{{kind: "file", of: "gone"}}, map[string]string{"/gone": "another"}
	if why, err := c.doubted(t.Context(), "/", settings); err != nil || !strings.HasPrefix(why, "/gone changed while") {
		t.Errorf("a program that changed during the build: %q, %v", why, err)
	}
	apart("after a build with an unknown compiler", of("1", "a", "h"), true)
	settings["GOCACHE"] = t.TempDir()
	if err := os.WriteFile(filepath.Join(settings["GOCACHE"], "gotests-compiled.json"), []byte(`{"plain":{"cc`), 0o644); err != nil {
		t.Fatal(err)
	}
	apart("after a write that was stopped in the middle", of("1", "a", "h"), true)
}
