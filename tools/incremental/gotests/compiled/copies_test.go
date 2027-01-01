package compiled

import (
	"bytes"
	"debug/elf"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// Each package that needs a generic function of another makes a copy for itself, and the linker takes one of them. Here one package makes them without
// putting any code in the place of a call, so they differ. Where the program has one of them, this package has to take the same.
func TestTheCopyOfAFunctionThatTheLinkerTakesCounts(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the program is no ELF file")
	}
	const uses = `
import (
	"maps"
	"slices"
	"strings"
	"sync"
)

var held sync.Map

func Use(m map[string]int) int {
	keys := slices.Sorted(maps.Keys(m))
	slices.SortFunc(keys, strings.Compare)
	held.Store(len(keys), m)
	if _, found := held.LoadOrStore(1, keys); found {
		return slices.Index(keys, "x")
	}
	return len(slices.Max(keys))
}
`
	dir := t.TempDir()
	t.Setenv("GOWORK", "off")
	for name, text := range map[string]string{
		"go.mod": "module ex\n\ngo 1.27\n", "a/a.go": "package a\n" + uses, "b/b.go": "package b\n" + uses,
		"ex.go":      "package ex\n\nimport (\n\t\"ex/a\"\n\t\"ex/b\"\n)\n\nfunc Both(m map[string]int) int { return a.Use(m) + b.Use(m) }\n",
		"ex_test.go": "package ex\n\nimport \"testing\"\n\nfunc TestBoth(t *testing.T) { Both(map[string]int{\"x\": 1}) }\n",
	} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	seen, other := 0, 0
	for _, plain := range []string{"ex/a", "ex/b"} {
		work := t.TempDir()
		program := filepath.Join(work, "ex.test")
		cmd := exec.Command("go", "test", "-c", "-vet=off", "-work", "-gcflags="+plain+"=-l", "-o", program, ".")
		cmd.Dir = dir
		cmd.Env = append(cmd.Environ(), "GOTMPDIR="+work)
		if text, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, text)
		}
		p, err := Left(work, "ex.test", func(pkg string) bool { return pkg == "ex" || strings.HasPrefix(pkg, "ex/") })
		if err != nil || p == nil {
			t.Fatal("nothing can be read:", err)
		}
		code, copies, takes := textOf(t, program), map[string][]int{}, map[string][]int{}
		for _, o := range p.objects {
			for i := o.starts[3]; i < o.defined(); i++ {
				name := o.name(i)
				if _, is := code[name]; !is || !o.isText(i) || !o.oneOfMany(i) || o.version(i) == staticABI {
					continue
				}
				copies[name] = append(copies[name], o.first+i)
				if took := int(o.used[i-o.starts[3]]); !slices.Contains(takes[name], took) {
					takes[name] = append(takes[name], took)
				}
			}
		}
		for name, all := range copies {
			is := func(node int) bool {
				o, i := p.at(node)
				return sameCode(o, i, code[name])
			}
			if !slices.ContainsFunc(all, is) {
				continue // Go's own packages make copies too, and here the program has one of those. It changes with their version alone.
			}
			seen++
			if len(takes[name]) != 1 || !is(takes[name][0]) {
				t.Errorf("without inlining in %s: of %d copies of %s the one that counts is not that in the program, which has %d bytes", plain, len(all), name, len(code[name]))
			}
			if !is(all[0]) {
				other++
			}
		}
	}
	if seen == 0 || other == 0 {
		t.Errorf("of %d functions with copies here, %d have another one in the program than the first, so this shows nothing", seen, other)
	}
}

// textOf gives the code of each function of a program.
func textOf(t *testing.T, program string) map[string][]byte {
	f, err := elf.Open(program)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	symbols, err := f.Symbols()
	if err != nil {
		t.Fatal(err)
	}
	all, read := map[string][]byte{}, map[elf.SectionIndex][]byte{}
	for _, s := range symbols {
		if elf.ST_TYPE(s.Info) != elf.STT_FUNC || int(s.Section) >= len(f.Sections) {
			continue
		}
		section := f.Sections[s.Section]
		if read[s.Section] == nil {
			if read[s.Section], err = section.Data(); err != nil {
				t.Fatal(err)
			}
		}
		all[s.Name] = read[s.Section][s.Value-section.Addr:][:s.Size]
	}
	return all
}

// sameCode compares a function of the compiler with one in the program, without the places that the linker fills in.
func sameCode(o *object, i int, stands []byte) bool {
	made := bytes.Clone(o.content(i))
	if int(o.size(i)) != len(stands) || len(made) != len(stands) {
		return false
	}
	stands = bytes.Clone(stands)
	for what := range o.lines(i) {
		if len(what) == 1 {
			continue
		}
		from := int(binary.LittleEndian.Uint32(what))
		clear(made[from:][:what[4]])
		clear(stands[from:][:what[4]])
	}
	return bytes.Equal(made, stands)
}
