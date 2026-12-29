package main

import (
	"cmp"
	"crypto/sha256"
	"embed"
	"fmt"
	"iter"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/sjawhar/legion/tools/incremental/gotests/marks"
	"github.com/sjawhar/legion/tools/testkeys/analysis"
)

// A program can ask the Go runtime about itself: where in the source a call stands, what is on a stack, how much memory was
// used. It can ask how many processors the machine has as well. No mark of a declaration shows that, and the source does not
// say it either, because code can come to such a function through a value, an interface or another module. So the recorded
// test binary runs on a changed runtime, which says itself what it was asked:
//
//	place  the file and the line of a call or a function. The test depends on where the declaration that stands there has
//	       its lines (kindPlace), and on the directories that the paths begin with (kindPaths)
//	text   the text of a stack or a profile of one, which holds other goroutines and offsets into the machine code
//	amount how much memory or time something took
//	total  the processors of the machine, and "mask" those that the process may use
//	child  a program was started, which can ask for anything of the machine, and "uncounted" where a go command there would
//	       not count itself where this plug-in looks (home.results)
//	whole  a whole path that the os package or the syscall package gave to the kernel, and "raw" where somebody else gave it one
//
// Of text and amount the test depends on the whole binary (kindWhole), and of total, mask and child on the processors of the
// machine (kindTotal). For child, whole and raw see knowsPlace.
//
//go:embed asked
var askedFiles embed.FS

// knownGo are the versions of Go whose runtime was read for this, and asked/go1.27.txt has the files that count, as they are in
// Go 1.27.3: those that are changed, the one of runtime.Caller, which asks through them, and those that use the number of the
// machine's processors. A Go that has them otherwise can have other ways to the same answers. With it no test is kept until somebody has gone through the steps in README.md.
var knownGo = regexp.MustCompile(`^go1\.27(\.[0-9]+)?$`)

//go:embed asked/go1.27.txt
var known string

// unknownGo says why nobody can tell what a test asks the runtime of this Go, and is empty where that is known.
func unknownGo(goroot, version string) string {
	const cannot = ", and cannot say what a test asks it (tools/incremental/gotests/asked.go)"
	if !knownGo.MatchString(version) {
		return "gotests does not know the runtime of " + version + cannot
	}
	for file, sum := range knownSums() {
		text, err := os.ReadFile(filepath.Join(goroot, "src", filepath.FromSlash(file)))
		if err != nil {
			return err.Error()
		}
		if fmt.Sprintf("%x", sha256.Sum256(text)) != sum {
			return "gotests does not know " + file + " of the " + version + " in " + goroot + cannot
		}
	}
	return ""
}

// knownSums gives the hash of each file that counts, by its name below GOROOT/src, in the order of the list.
func knownSums() iter.Seq2[string, string] {
	return func(yield func(file, sum string) bool) {
		for line := range strings.Lines(known) {
			if sum, file, _ := strings.Cut(strings.TrimSpace(line), "  "); !yield(file, sum) {
				return
			}
		}
	}
}

// told are the functions of Go that say that they were called, by their file.
var told = []struct{ file, call, functions string }{
	{"runtime/mprof.go", `legionAsked("text", "", 0)`, `Stack GoroutineProfile pprof_goroutineProfileWithLabels
		pprof_goroutineLeakProfileWithLabels ThreadCreateProfile pprof_threadCreateInternal`},
	{"runtime/heapdump.go", `legionAsked("text", "", 0); legionAsked("total", "", 0)`, `runtime_debug_WriteHeapDump`},
	{"runtime/symtab.go", `legionEntry()`, `Func.Entry`},
	{"runtime/mprof.go", `legionAsked("amount", "", 0)`, `MemProfile pprof_memProfileInternal BlockProfile pprof_blockProfileInternal
		MutexProfile pprof_mutexProfileInternal`},
	{"runtime/mstats.go", `legionAsked("amount", "", 0)`, `ReadMemStats readGCStats`},
	{"runtime/metrics.go", `legionAsked("amount", "", 0)`, `readMetrics`},
	{"runtime/cpuprof.go", `legionAsked("amount", "", 0)`, `SetCPUProfileRate`},
	{"runtime/trace.go", `legionAsked("amount", "", 0)`, `StartTrace`},
	{"runtime/debug.go", `legionAsked("total", "", 0)`, `NumCPU`},
	{"runtime/symtab.go", `legionPlace(pc)`, `FuncForPC`},
	{"runtime/symtab.go", `legionFileLine(f, pc); defer func() { legionAsked("place", file, line) }()`, `Func.FileLine`},
	{"runtime/symtab.go", `defer func() { legionAsked("place", frame.File, frame.Line) }()`, `Frames.Next`},
	{"syscall/exec_unix.go", `if attr == nil { legionStarts(nil) } else { legionStarts(attr.Env) }`, `forkExec`},
	{"syscall/exec_unix.go", `legionStarts(envv)`, `Exec`},
	{"syscall/syscall.go", `legionWhole(s)`, `ByteSliceFromString`},
	{"syscall/syscall_linux.go", `if trap == SYS_SCHED_GETAFFINITY { runtime.LegionMask() }; runtime.LegionCall(trap, a1, a2, a3, a4, a5)`, `RawSyscall6`},
}

// opening matches the line that opens a function, whose calls go to the end of it: so no line of the file moves.
func opening(function string) *regexp.Regexp {
	of, method, is := strings.Cut(function, ".")
	if !is {
		return regexp.MustCompile(`(?m)^func ` + of + `\(.*\{$`)
	}
	return regexp.MustCompile(`(?m)^func \(\w+ \*` + of + `\) ` + method + `\(.*\{$`)
}

// tellAll puts the changed files of Go into work and names them in replace.
func tellAll(goroot, work string, replace map[string]string) error {
	changed := map[string]string{}
	for _, t := range told {
		file := filepath.Join(goroot, "src", filepath.FromSlash(t.file))
		if changed[file] == "" {
			data, err := os.ReadFile(file)
			if err != nil {
				return err
			}
			changed[file] = string(data)
		}
		for _, function := range strings.Fields(t.functions) {
			line := opening(function)
			if n := len(line.FindAllString(changed[file], -1)); n != 1 {
				return fmt.Errorf("%s has %d functions %s, and gotests has to change one", file, n, function)
			}
			changed[file] = line.ReplaceAllStringFunc(changed[file], func(l string) string { return l + " " + t.call })
		}
	}
	into := filepath.Join(work, "go")
	for file, text := range changed {
		name := filepath.Join(into, filepath.Base(filepath.Dir(file))+"_"+filepath.Base(file))
		if err := put(name, text); err != nil {
			return err
		}
		replace[file] = name
	}
	for file, place := range map[string]string{"runtime.go.txt": "runtime/legion.go", "syscall.go.txt": "syscall/legion.go", "early.go.txt": "0legionearly/told.go", "hook.go.txt": hook + "/told.go"} {
		data, err := askedFiles.ReadFile("asked/" + file)
		if err != nil {
			return err
		}
		name := filepath.Join(into, file[:len(file)-len(".txt")])
		if err := put(name, strings.NewReplacer("HOOK", hook, "PACKAGE", hook).Replace(string(data))); err != nil {
			return err
		}
		replace[filepath.Join(goroot, "src", filepath.FromSlash(place))] = name
	}
	return nil
}

// readsEntry names a package of a module in the module cache that reads the field Entry of a runtime.Frame, or gives nothing.
// With it a program can tell how far into a function's machine code a call stands, and the runtime sees no such read. The
// packages of the project say so themselves (analysis.Use).
func readsEntry(packages []*analysis.Package) (string, error) {
	for _, p := range packages {
		if p.Own || p.Std {
			continue
		}
		key := p.Path + "\n" + p.Dir
		found, known := entries.Load(key)
		if !known {
			frame, field := false, false
			for _, file := range p.GoFiles {
				text, err := os.ReadFile(file)
				if err != nil {
					return "", err
				}
				frame, field = frame || frames.Match(text), field || entry.Match(text)
			}
			found = frame && field
			entries.Store(key, found)
		}
		if found.(bool) {
			return p.Path, nil
		}
	}
	return "", nil
}

var (
	entries sync.Map
	frames  = regexp.MustCompile(`\bruntime\.Frame|\.CallersFrames\b`)
	entry   = regexp.MustCompile(`\.Entry\b`)
)

// standing finds the declarations of the project by a place in its source.
type standing struct {
	b    *analysis.Binary
	at   map[string][]int32
	ours map[string][]string
}

func standingIn(b *analysis.Binary) standing {
	s := standing{b: b, at: map[string][]int32{}, ours: map[string][]string{}}
	for i, u := range b.Uses {
		if u.Place != nil {
			s.at[u.Place.File] = append(s.at[u.Place.File], int32(i))
		}
	}
	for path, dir := range b.Dirs {
		s.ours[dir] = append(s.ours[dir], path)
	}
	return s
}

// find gives the declarations that stand at a place, and says whether all that the place depends on is known: the declarations
// of the project, or a file that the version of a module or of Go fixes.
func (s standing) find(place string) (ids []int32, known bool) {
	colon := strings.LastIndexByte(place, ':')
	line, err := strconv.Atoi(place[colon+1:])
	if colon < 0 || err != nil {
		return nil, false
	}
	file := place[:colon]
	if file == "" || file == "<autogenerated>" {
		return nil, true
	}
	paths := s.ours[filepath.Dir(file)]
	names := []string{file} // as a //line directive can name it
	if !filepath.IsAbs(file) {
		// With -trimpath a file goes by the path of its package.
		of := filepath.Dir(file)
		paths, names = s.ours[cmp.Or(s.b.Dirs[of], s.b.Dirs[of+"_test"])], nil
	}
	for _, path := range paths {
		names = append(names, path+"/"+filepath.Base(file))
	}
	for _, name := range names {
		for _, i := range s.at[name] {
			if at := s.b.Uses[i].Place; at.From <= line && line <= at.To {
				ids = append(ids, i)
			}
		}
	}
	if len(ids) > 0 || len(paths) > 0 {
		return ids, len(ids) > 0
	}
	if !filepath.IsAbs(file) {
		return nil, file != "_testmain.go"
	}
	fixed := strings.Split(s.b.Paths, "\n")
	return nil, slices.ContainsFunc(fixed[1:], func(dir string) bool { return strings.HasPrefix(file, dir+"/") })
}

// leadsBelow says whether a whole path leads below the root, also through a link.
func leadsBelow(root, path string) bool {
	for {
		// What is gone by now was below the directory that is still there.
		if real, err := filepath.EvalSymlinks(path); err == nil {
			return real == root || strings.HasPrefix(real, root+"/")
		}
		path = filepath.Dir(path)
	}
}

// knowsPlace says whether these looks show that a test can know where the project is. The record names what it read there by the
// path from the root, and in another checkout that is another file. Nobody can tell where the whole path of a raw call led, or
// whether a started program used one, so those always count.
func knowsPlace(root string, looks []marks.Seen) bool {
	return slices.ContainsFunc(looks, func(one marks.Seen) bool {
		switch one[0] {
		case "child", "raw":
			return true
		case "getenv":
			return one[1] == "PWD"
		}
		return one[0] == "whole" && leadsBelow(root, one[1])
	})
}

// asked gives the questions that stand for what these looks show of the program and the machine.
func (s standing) asked(looks []marks.Seen) []question {
	var out []question
	for _, one := range looks {
		switch one[0] {
		case "place":
			out = append(out, own(kindPaths, s.b.Name))
			ids, known := s.find(one[1])
			for _, i := range ids {
				out = append(out, own(kindPlace, s.b.Uses[i].ID))
			}
			if !known {
				out = append(out, own(kindWhole, s.b.Name))
			}
		case "text":
			out = append(out, own(kindPaths, s.b.Name), own(kindWhole, s.b.Name))
		case "amount":
			out = append(out, own(kindWhole, s.b.Name))
		case "total", "mask", "child":
			out = append(out, own(kindTotal, ""))
		}
	}
	slices.SortFunc(out, func(x, y question) int { return strings.Compare(x.of+" "+x.name, y.of+" "+y.name) })
	return slices.Compact(out)
}

// readers are the questions of a test that ran one of these declarations and may have seen the entry of a frame there.
func (s standing) readers(ran []int32) []question {
	if slices.ContainsFunc(ran, func(i int32) bool { return s.b.Uses[i].Entry }) {
		return []question{own(kindWhole, s.b.Name)}
	}
	return nil
}
