package flags

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"debug/elf"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/analysis"
)

// A function that stores into a byte costs more than one that does not, and the compiler builds only cheap ones into their callers. With a cost for
// our stores it would leave out four of ten that it takes for go test, and then a test that counts allocations or prints the name of a function
// would say something else here. Go's own counters for go test -cover had that problem too, so the compiler gives a store into a counter no cost
// (cmd/compile/internal/inline, isIndexingCoverageCounter). The file behind -coveragecfg says which variables are counters
// (cmd/compile/internal/coverage, Fixup). The linker puts all of them next to each other, as the last data of the program, and the race detector
// does not look at them (0-legion_race.go).
const (
	// marksPrefix begins the names of the variables that hold those bytes, and of no other one.
	marksPrefix = "__legionRan"
	freeFile    = "free.json"
	// In the mode testmain the compiler registers nothing with the runtime. MetaVar and PkgIdVar name variables that no package has.
	freeText = `{"MetaVar":"__legionNone","MetaHash":"00000000000000000000000000000000","CounterPrefix":"` + marksPrefix +
		`","PkgIdVar":"__legionNone","CounterMode":"testmain","CounterGranularity":"perfunc"}`
)

// marks is what it takes to build the program so that its stores have no cost, and to find its bytes again.
type marks struct {
	// free is the file for -coveragecfg, or empty where nobody lays a file under the bytes.
	free string
	own  []ownPackage
	// modules are those of the own packages, and others the packages that are not own and have a name in one of them.
	modules, others []string
	// symbols says which file of IDs goes with each variable, by its name in the program.
	symbols map[string]string
	// laid is where they are in the built program.
	laid *laid
	// unlaid says why nobody knows that.
	unlaid error
}

// ownPackage is one that is compiled with counters. tested is the one that the go command is asked for.
type ownPackage struct {
	path, dir string
	tested    bool
}

// laid is where a program has its bytes, by the file of IDs, and between which addresses its code and all its counters stand.
type laid struct {
	at                      map[string]uint64
	text, etext, begin, end uint64
}

// makeFree writes the file that tells the compiler of the counters. It has the same name for all programs of a user, because the go command knows a
// compiled package by the flags that made it.
func (t *Tables) makeFree(out string, b *analysis.Binary) error {
	name := filepath.Join(out, freeFile)
	if cache, err := os.UserCacheDir(); err == nil {
		name = filepath.Join(cache, "gotests", fmt.Sprintf("free-%.16x.json", sha256.Sum256([]byte(freeText))))
	}
	if was, err := os.ReadFile(name); err != nil || string(was) != freeText {
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			return err
		}
		// Another program can be reading it.
		f, err := os.CreateTemp(filepath.Dir(name), freeFile)
		if err != nil {
			return err
		}
		_, err = f.WriteString(freeText)
		if err = errors.Join(err, f.Chmod(0o644), f.Close()); err == nil {
			err = os.Rename(f.Name(), name)
		}
		if err != nil {
			return errors.Join(err, os.Remove(f.Name()))
		}
	}
	modules := map[string]bool{}
	for _, p := range b.Packages {
		if !p.Own {
			continue
		}
		module, _, _ := strings.Cut(p.Module, "@")
		if module == "" {
			return fmt.Errorf("%s stands in no module", p.Path)
		}
		modules[module] = true
		t.own = append(t.own, ownPackage{p.Path, p.Dir, p.Path == b.Path})
	}
	t.modules = slices.Sorted(maps.Keys(modules))
	for _, p := range b.Packages {
		if !p.Own && slices.ContainsFunc(t.modules, func(module string) bool { return p.Path == module || strings.HasPrefix(p.Path, module+"/") }) {
			t.others = append(t.others, p.Path)
		}
	}
	t.free = name
	return nil
}

// symbolOf is the name that a group's variable has in the program (cmd/internal/objabi, PathToPrefix). A plain program's own package is called main
// there, and as the package under test it is not.
func symbolOf(g group, b *analysis.Binary) string {
	if b.Program && g.path == b.Path {
		return "main." + g.variable
	}
	var name strings.Builder
	slash := strings.LastIndexByte(g.path, '/')
	for i := range len(g.path) {
		if c := g.path[i]; c <= ' ' || c == '.' && i > slash || c == '%' || c == '"' || c >= 0x7f {
			fmt.Fprintf(&name, "%%%02x", c)
		} else {
			name.WriteByte(c)
		}
	}
	return name.String() + "." + g.variable
}

// Linked looks up where the built program has its bytes. Without it, or where it finds something else than Write made, Read refuses each record.
func (t *Tables) Linked(program string) error {
	t.laid, t.unlaid = nil, nil
	if t.Deaf != "" {
		return nil
	}
	if t.laid, t.unlaid = t.look(program); t.unlaid != nil {
		t.unlaid = fmt.Errorf("nobody knows where %s says what it ran: %w", program, t.unlaid)
	}
	return t.unlaid
}

func (t *Tables) look(program string) (*laid, error) {
	f, err := elf.Open(program)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	table, texts := f.Section(".symtab"), f.Section(".strtab")
	if table == nil || texts == nil || f.Class != elf.ELFCLASS64 || f.ByteOrder != binary.LittleEndian {
		return nil, errors.New("it has no table of symbols that this plug-in can read")
	}
	symbols, err := table.Data()
	if err != nil {
		return nil, err
	}
	names, err := texts.Data()
	if err != nil {
		return nil, err
	}
	l := &laid{at: map[string]uint64{}}
	places := map[string]*uint64{"runtime.text": &l.text, "runtime.etext": &l.etext, "runtime.covctrs": &l.begin, "runtime.ecovctrs": &l.end}
	sizes := map[string]uint64{}
	for one := range slices.Chunk(symbols, elf.Sym64Size) {
		at := binary.LittleEndian.Uint32(one)
		if len(one) < elf.Sym64Size || uint64(at) >= uint64(len(names)) {
			return nil, errors.New("its table of symbols is not whole")
		}
		name := names[at:]
		name = name[:max(0, bytes.IndexByte(name, 0))]
		value, size := binary.LittleEndian.Uint64(one[8:]), binary.LittleEndian.Uint64(one[16:])
		if last := name[bytes.LastIndexByte(name, '.')+1:]; bytes.HasPrefix(last, []byte(marksPrefix)) {
			file, ok := t.symbols[string(name)]
			if !ok {
				return nil, fmt.Errorf("it has %s, which nobody here made", name)
			}
			l.at[file], sizes[file] = value, size
		} else if place := places[string(name)]; place != nil {
			*place = value
		}
	}
	if l.text == 0 || l.etext == 0 || len(l.at) > 0 && l.begin == 0 {
		return nil, errors.New("it does not say where its code and its counters begin")
	}
	for file, at := range l.at {
		// The linker can name a begin that is up to three bytes late (go.dev/issue/58936).
		if want := uint64(len(t.IDs[file])); sizes[file] != want || at+3 < l.begin || at+want > l.end {
			return nil, fmt.Errorf("the %d bytes of %s are %d at %#x, and the counters go from %#x to %#x", want, t.IDs[file][0], sizes[file], at, l.begin, l.end)
		}
	}
	return l, nil
}

// ranMagic begins the file of a process (legionLay in told.go.txt, which writes the other numbers too).
const ranMagic = 0x6e6172_6e6f6967

// ranIn gives the declarations that ran in one process, by the file that lay under its bytes.
func (t *Tables) ranIn(name string) ([]string, error) {
	if t.laid == nil {
		return nil, cmp.Or(t.unlaid, errors.New("nobody looked where the program says what it ran"))
	}
	data, err := os.ReadFile(name)
	if err != nil {
		return nil, err
	}
	var head [8]uint64
	if len(data) < binary.Size(head) {
		// The process ended before its first function began.
		return nil, nil
	}
	if _, err := binary.Decode(data, binary.LittleEndian, &head); err != nil {
		return nil, err
	}
	magic, page, from, size := head[0], head[1], head[2], head[3]
	if magic != ranMagic {
		return nil, fmt.Errorf("%s begins with %#x", name, magic)
	}
	if uint64(len(data)) < page+size {
		return nil, nil
	}
	// A program can lie at other addresses each time (-buildmode=pie).
	l, moved := t.laid, head[4]-t.laid.begin
	if head[5]-moved != l.end || head[6]-moved != l.text || head[7]-moved != l.etext {
		return nil, fmt.Errorf("%s is of another program", name)
	}
	var ran []string
	for file, at := range l.at {
		ids, first := t.IDs[file], page+at+moved-from
		if first < page || first+uint64(len(ids)) > uint64(len(data)) {
			return nil, fmt.Errorf("%s does not hold the bytes of %s", name, ids[0])
		}
		for i, id := range ids {
			if data[first+uint64(i)] != 0 {
				ran = append(ran, id)
			}
		}
	}
	return ran, nil
}
