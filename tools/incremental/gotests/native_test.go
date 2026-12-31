package main

import (
	"math/bits"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"unsafe"
)

// withC gives the host a module of somebody else with this C code, which holds the function count.
func withC(code string) func(*host) {
	return func(h *host) {
		h.proxy("example.com/foreign", "v1.0.0", map[string]string{
			"go.mod":     "module example.com/foreign\n\ngo 1.24\n",
			"foreign.go": "package foreign\n\n/*\n#cgo CFLAGS: -D_GNU_SOURCE\n" + code + "*/\nimport \"C\"\n\nfunc Count() int { return int(C.count()) }\n",
		})
		h.write("go.mod", module+"\nrequire example.com/foreign v1.0.0\n")
	}
}

const (
	// processorsOfC counts the processors in a way that no recorder sees and Go's runtime does not tell.
	processorsOfC = "#include <sched.h>\nstatic int count(void) { cpu_set_t set; sched_getaffinity(0, sizeof set, &set); return CPU_COUNT(&set); }\n"
	readsItself   = "#include <fcntl.h>\n#include <unistd.h>\nstatic int size;\n__attribute__((constructor)) static void before(void) {\n" +
		"\tchar text[4096];\n\tint fd = open(\"/proc/self/exe\", O_RDONLY);\n\tsize = read(fd, text, sizeof text);\n\tclose(fd);\n}\nstatic int count(void) { return size; }\n"
)

var foreign = map[string]string{
	"p_test.go": "package project\n\nimport (\n\t\"testing\"\n\n\t\"example.com/foreign\"\n)\n\nfunc TestForeign(t *testing.T) {\n\tif foreign.Count() < want {\n\t\tt.Fatal(foreign.Count())\n\t}\n}\n\nconst want = 2\n",
}

func TestDoubtACodeOfCThatCountsTheProcessors(t *testing.T) {
	if runtime.NumCPU() < 2 {
		lacks(t, "it needs two processors, to take one away")
	}
	doubt{
		files: foreign,
		env:   []string{"CGO_ENABLED=1", "GOMAXPROCS=2"},
		make:  withC(processorsOfC),
		test:  "TestForeign",
		again: true,
		sees:  func(h *host) { h.edit("p_test.go", "want = 2", "want = 1 << 20") },
		miss: func(h *host) {
			// This thread, and what is started from it, may use one processor. It ends with the test.
			runtime.LockOSThread()
			var mask [128]uint64
			if _, _, no := syscall.RawSyscall(syscall.SYS_SCHED_GETAFFINITY, 0, unsafe.Sizeof(mask), uintptr(unsafe.Pointer(&mask[0]))); no != 0 {
				h.t.Fatal(no)
			}
			var one [128]uint64
			for i, word := range mask {
				if word != 0 {
					one[i] = 1 << bits.TrailingZeros64(word)
					break
				}
			}
			if _, _, no := syscall.RawSyscall(syscall.SYS_SCHED_SETAFFINITY, 0, unsafe.Sizeof(one), uintptr(unsafe.Pointer(&one[0]))); no != 0 {
				h.t.Fatal(no)
			}
		},
	}.run(t)
}

// The C of Go's own packages asks for no processors, and the race detector is C code too.
func onlyABinaryWithCodeOfCAsksForTheProcessorsOfTheMachine(t *testing.T, rows share) {
	t.Helper()
	plain := map[string]string{"p_test.go": "package project\n\nimport (\n\t\"net\"\n\t\"testing\"\n)\n\nfunc TestForeign(t *testing.T) { t.Log(net.ParseIP(\"::1\")) }\n"}
	for row, way := range []struct {
		name  string
		files map[string]string
		make  func(*host)
		args  []string
		want  bool
	}{
		{name: "the C of Go's own packages", files: plain},
		{name: "the race detector", files: plain, args: []string{"-race"}, want: true},
		{name: "somebody's C", files: foreign, make: withC(processorsOfC), want: true},
	} {
		if !rows.has(row) {
			continue
		}
		t.Run(way.name, func(t *testing.T) {
			h := only(t, way.files)
			h.env, h.args = append(h.env, "CGO_ENABLED=1"), append(way.args, h.args...)
			if way.make != nil {
				way.make(h)
			}
			unit := "example.com/project TestForeign"
			if slices.Contains(way.args, "-race") {
				unit = "example.com/project[race] TestForeign"
			}
			h.settle()
			if len(h.records[unit].facts) == 0 {
				t.Fatalf("there is no record of %s", unit)
			}
			if _, got := h.records[unit].facts[own(kindTotal, "")]; got != way.want {
				t.Errorf("it asks for the processors of the machine: %t, want %t", got, way.want)
			}
			if h.settle(); len(h.settle()) != 0 {
				t.Errorf("with no edit it is not kept: %s", h.records[unit].why)
			}
			engine, store, held := program(t), t.TempDir(), false
			for range 4 {
				held, _ = h.keptBy(engine, store, "TestForeign")
			}
			if !held {
				t.Error("with no edit the engine does not keep it")
			}
		})
	}
}

func TestOnlyABinaryWithCodeOfCAsksForTheProcessorsOfTheMachineFirst(t *testing.T) {
	onlyABinaryWithCodeOfCAsksForTheProcessorsOfTheMachine(t, share{0, 3})
}

func TestOnlyABinaryWithCodeOfCAsksForTheProcessorsOfTheMachineSecond(t *testing.T) {
	onlyABinaryWithCodeOfCAsksForTheProcessorsOfTheMachine(t, share{1, 3})
}

func TestOnlyABinaryWithCodeOfCAsksForTheProcessorsOfTheMachineThird(t *testing.T) {
	onlyABinaryWithCodeOfCAsksForTheProcessorsOfTheMachine(t, share{2, 3})
}

func TestATestIsNotKeptWhereCodeOfCRunsBeforeGo(t *testing.T) {
	h := only(t, foreign)
	h.env = append(h.env, "CGO_ENABLED=1")
	withC(readsItself)(h)
	if ended := h.settle()["TestForeign"]; ended != "done" {
		t.Fatalf("it ended with %q", ended)
	}
	const want = "a constructor of C code runs before Go does"
	record := h.records["example.com/project TestForeign"]
	if !strings.HasPrefix(record.why, want) {
		t.Errorf("it may not be kept because %q, want %q", record.why, want)
	}
	if record.parts {
		t.Error("the plug-in names a start, and code of C ran in it")
	}
	h = only(t, foreign)
	h.env = append(h.env, "CGO_ENABLED=1")
	withC(processorsOfC)(h)
	h.settle()
	if record := h.records["example.com/project TestForeign"]; record.why != "" || !record.parts {
		t.Errorf("without the constructor: it may not be kept because %q, a start is named: %v", record.why, record.parts)
	}
}

func TestWhatRunsInAProgramBeforeGo(t *testing.T) {
	dir := t.TempDir()
	run := func(command string, args ...string) {
		t.Helper()
		cmd := exec.Command(command, args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", command, err, out)
		}
	}
	for name, text := range map[string]string{
		"plain.c": "int main(void) { return 0; }\n",
		"early.c": "static int held;\n__attribute__((constructor)) static void before(void) { held = 1; }\nint main(void) { return held; }\n",
		"lib.c":   "int shared(void) { return 1; }\n",
		"uses.c":  "int shared(void);\nint main(void) { return shared(); }\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run("cc", "-shared", "-fPIC", "-o", "libshared.so", "lib.c")
	run("cc", "-no-pie", "-o", "uses", "uses.c", "-L.", "-lshared")
	for _, name := range []string{"plain", "early"} {
		run("cc", "-no-pie", "-o", name, name+".c")
		run("cc", "-no-pie", "-s", "-o", name+"-stripped", name+".c")
	}
	for name, want := range map[string]string{
		"plain": "", "early": "a constructor of C code", "uses": "the library libshared.so",
		// Without symbols nothing says what the first functions are.
		"plain-stripped": "a constructor of C code", "early-stripped": "a constructor of C code",
	} {
		if got, err := beforeGo(filepath.Join(dir, name)); err != nil || got != want {
			t.Errorf("%s: %q, %v, want %q", name, got, err, want)
		}
	}
}
