package compiled

import (
	"bytes"
	"cmp"
	"debug/elf"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
)

// linked is a program as the linker wrote it: its bytes by their address, what stands under each name, and its table of functions.
type linked struct {
	arm      bool
	sections []section
	// names has what stands under a name, and again what stands there too, as where two functions got their name from one place in the source.
	names map[string]stand
	again map[string][]stand
	// both are the functions that the files have for both ways of calling. Of those the linker marks the one for assembler code (cmd/link/internal/ld,
	// mangleABIName), so without that mark the program does not have it.
	both map[string]bool
	// runtimes are the addresses of what Go's own package runtime has under a name.
	runtimes map[uint64]bool
	// text, types and rodata are where the parts begin from which the program counts a distance, and tables where the tables beside functions begin.
	text, types, rodata, tables uint64
	// textEnd and typesEnd are where the instructions and the types end.
	textEnd, typesEnd uint64
	// Where a place names what nothing else in the program uses, the linker leaves that out. An address then leads to absent, and a call to nothing.
	absent, nothing uint64
	// thread is how far that stands which Go has for each thread, as the program's own header says it, or 0 where it does not say so: on amd64 from the end
	// of what each thread has, and on arm64 from its beginning.
	thread    int64
	functions functions
	// content is the part of the program's build ID that is a hash of its content.
	content string
}

type stand struct{ at, size uint64 }

type section struct {
	at, size uint64
	// data is nil where all bytes are 0.
	data []byte
}

func open(file string) (l *linked, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("it has another form than this plug-in knows: %v", r)
		}
		if err != nil {
			err = fmt.Errorf("the built program %s: %w", file, err)
		}
	}()
	f, err := elf.Open(file)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	if f.Class != elf.ELFCLASS64 || f.Data != elf.ELFDATA2LSB || f.Machine != elf.EM_X86_64 && f.Machine != elf.EM_AARCH64 {
		return nil, fmt.Errorf("nothing here reads a program for %v", f.Machine)
	}
	l = &linked{arm: f.Machine == elf.EM_AARCH64, names: map[string]stand{}, again: map[string][]stand{}, runtimes: map[uint64]bool{}}
	for _, s := range f.Sections {
		if s.Name == ".note.go.buildid" {
			note, err := sectionData(s)
			if err != nil {
				return nil, err
			}
			l.content = string(bytes.TrimRight(note[bytes.LastIndexByte(note, '/')+1:], "\x00"))
		}
		if s.Flags&elf.SHF_ALLOC == 0 || s.Flags&elf.SHF_TLS != 0 || s.Size == 0 {
			continue
		}
		one := section{at: s.Addr, size: s.Size}
		if s.Type != elf.SHT_NOBITS {
			if one.data, err = sectionData(s); err != nil {
				return nil, err
			}
		}
		l.sections = append(l.sections, one)
	}
	slices.SortFunc(l.sections, func(x, y section) int { return cmp.Compare(x.at, y.at) })
	symbols, err := f.Symbols()
	if err != nil {
		return nil, err
	}
	l.thread = threadOf(f, symbols)
	for _, s := range symbols {
		if kind := elf.ST_TYPE(s.Info); s.Section == elf.SHN_UNDEF || s.Name == "" || kind == elf.STT_TLS || kind == elf.STT_FILE || kind == elf.STT_SECTION {
			continue
		}
		one := stand{s.Value, s.Size}
		if was, is := l.names[s.Name]; !is {
			l.names[s.Name] = one
		} else if was != one {
			l.again[s.Name] = append(l.again[s.Name], one)
		}
		if strings.HasPrefix(s.Name, "runtime.") {
			l.runtimes[s.Value] = true
		}
	}
	for name, at := range map[string]*uint64{"runtime.text": &l.text, "runtime.etext": &l.textEnd, "runtime.types": &l.types, "runtime.etypes": &l.typesEnd, "runtime.rodata": &l.rodata, "go:func.*": &l.tables} {
		one, is := l.names[name]
		if !is {
			return nil, fmt.Errorf("it does not say where its %s is, as where it was linked without its names", name)
		}
		*at = one.at
	}
	l.absent, l.nothing = l.names["runtime.unreachableMethod"].at, l.names["runtime.mapinitnoop"].at
	return l, l.functions.read(l)
}

// threadOf finds the one thing that Go has for each thread. C code can have some too, and the C linker says in which order they stand.
func threadOf(f *elf.File, symbols []elf.Symbol) int64 {
	var size, align uint64 = 8, 8
	for _, part := range f.Progs {
		if part.Type == elf.PT_TLS {
			size, align = part.Memsz, max(part.Align, 1)
		}
	}
	for _, s := range symbols {
		if s.Name != "runtime.tlsg" || elf.ST_TYPE(s.Info) != elf.STT_TLS {
			continue
		}
		if f.Machine == elf.EM_AARCH64 {
			return int64((16+align-1)/align*align + s.Value)
		}
		return int64(s.Value) - int64((size+align-1)/align*align)
	}
	// Go's own linker puts nothing else there, and leaves out the name (cmd/link/internal/ld, genelfsym).
	switch {
	case size != 8:
		return 0
	case f.Machine == elf.EM_AARCH64:
		return 16
	}
	return -8
}

// sectionData reads a part of the program with one read into a buffer of its size. debug/elf reads it in pieces and copies all of it again each time its
// buffer grows (internal/saferio), which takes longer than the read. It does that still where the part is compressed, or larger than any program.
func sectionData(s *elf.Section) ([]byte, error) {
	if s.Flags&elf.SHF_COMPRESSED != 0 || s.Size > 1<<34 {
		return s.Data()
	}
	data := make([]byte, s.Size)
	if n, err := s.ReadAt(data, 0); n < len(data) {
		return nil, cmp.Or(err, io.ErrUnexpectedEOF)
	}
	return data, nil
}

// under gives what stands in the program under a symbol's name. There the linker writes another dot than the assembler, and tells by an ending the
// function that takes its values on the stack from the one of that name that does not.
func (l *linked) under(name string, version uint16, text bool) (stand, []stand) {
	name = strings.ReplaceAll(name, "\u00b7", ".")
	if text && version == 0 {
		if one, is := l.names[name+".abi0"]; is || l.both[name] {
			return one, l.again[name+".abi0"]
		}
	}
	return l.names[name], l.again[name]
}

// bytes gives what stands at an address, and nil where that is 0 all along.
func (l *linked) bytes(at, size uint64) (data []byte, ok bool) {
	behind, to := 0, len(l.sections)
	for behind < to {
		if half := int(uint(behind+to) >> 1); l.sections[half].at <= at {
			behind = half + 1
		} else {
			to = half
		}
	}
	if behind == 0 {
		return nil, false
	}
	s := &l.sections[behind-1]
	from := at - s.at
	if from > s.size || size > s.size-from {
		return nil, false
	}
	if s.data == nil {
		return nil, true
	}
	return s.data[from : from+size], true
}

// functions is the table from which the runtime knows a function by its address (runtime/symtab.go, pcHeader and _func).
type functions struct {
	text    uint64
	number  int
	step    uint64
	names   []byte
	units   []byte
	files   []byte
	values  []byte
	entries []byte
}

// What is fixed of that form.
const (
	tableMagic = 0xfffffff1
	// What stands of a function before its lists, and the numbers of two such lists: in which code put there in place of a call an instruction is, and the
	// names of such code.
	fixed    = 44
	inCalls  = 2
	allCalls = 3
	callSize = 16
)

var errTable = errors.New("its table of functions has another form than this plug-in knows")

func (f *functions) read(l *linked) error {
	from, is := l.names["runtime.pclntab"]
	if !is {
		return errTable
	}
	var all []byte
	for _, s := range l.sections {
		if s.at <= from.at && from.at < s.at+s.size && s.data != nil {
			all = s.data[from.at-s.at:]
		}
	}
	if len(all) < 72 || binary.LittleEndian.Uint32(all) != tableMagic || all[7] != 8 {
		return errTable
	}
	part := func(i int) []byte { return all[binary.LittleEndian.Uint64(all[8+8*i:]):] }
	*f = functions{text: l.text, number: int(binary.LittleEndian.Uint64(all[8:])), step: uint64(all[6]),
		names: part(3), units: part(4), files: part(5), values: part(6), entries: part(7)}
	return nil
}

// entry is where a function begins, as a distance from the first one.
func (f *functions) entry(i int) uint32 { return binary.LittleEndian.Uint32(f.entries[8*i:]) }

// function is one line of the table.
type function struct {
	f    *functions
	line []byte
}

// at finds the function that begins at an address, and its number.
func (f *functions) at(address uint64) (function, int, bool) {
	from, to := 0, f.number
	for from < to {
		if half := (from + to) / 2; uint64(f.entry(half)) < address-f.text {
			from = half + 1
		} else {
			to = half
		}
	}
	if address < f.text || from == f.number || uint64(f.entry(from)) != address-f.text {
		return function{}, 0, false
	}
	return f.line(from), from, true
}

func (f *functions) line(i int) function {
	return function{f, f.entries[binary.LittleEndian.Uint32(f.entries[8*i+4:]):]}
}

func (f function) number(at int) uint32 { return binary.LittleEndian.Uint32(f.line[at:]) }

func until0(b []byte) []byte { return b[:bytes.IndexByte(b, 0)] }

func (f function) name() []byte { return until0(f.f.names[f.number(4):]) }
func (f function) begins() int  { return int(int32(f.number(36))) }
func (f function) lists() int   { return int(f.number(28)) }

// table gives the distance of a table beside the function, or false where it has none of that number.
func (f function) table(i int) (uint32, bool) {
	if i >= int(f.line[fixed-1]) {
		return 0, false
	}
	at := f.number(fixed + 4*f.lists() + 4*i)
	return at, at != 1<<32-1
}

// ranges is a list that says something of each instruction: a value, and up to where it holds (runtime.step).
type ranges struct {
	b     []byte
	value int32
	to    uint64
}

func (f function) ranges(at uint32) ranges {
	if at == 0 {
		return ranges{}
	}
	return ranges{b: f.f.values[at:], value: -1}
}

func (r *ranges) next(step uint64) bool {
	if len(r.b) == 0 || r.b[0] == 0 && r.to > 0 {
		return false
	}
	by, n := binary.Uvarint(r.b)
	far, m := binary.Uvarint(r.b[n:])
	r.b = r.b[n+m:]
	r.value += int32(uint32(by)>>1) ^ -int32(by&1)
	r.to += far * step
	return true
}

// source gives the files from which instructions of the function come, for a person.
func (f function) source() (names []string) {
	for files := f.ranges(f.number(20)); files.next(f.f.step); {
		of := binary.LittleEndian.Uint32(f.f.units[4*(f.number(32)+uint32(files.value)):])
		names = append(names, string(until0(f.f.files[of:])))
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// inFile says whether an instruction of the function comes from a file, and not from the code of another function that stands in place of a call.
func (f function) inFile(name string) bool {
	files, calls := f.ranges(f.number(20)), ranges{value: -1, to: 1<<64 - 1}
	if f.lists() > inCalls {
		if at := f.number(fixed + 4*inCalls); at != 0 {
			calls = f.ranges(at)
			calls.next(f.f.step)
		}
	}
	for from := uint64(0); files.next(f.f.step); from = files.to {
		for calls.to <= from && calls.next(f.f.step) {
		}
		for own := calls.value < 0; ; own = calls.value < 0 {
			if own {
				of := binary.LittleEndian.Uint32(f.f.units[4*(f.number(32)+uint32(files.value)):])
				if got := until0(f.f.files[of:]); string(got) == name || strings.HasPrefix(name, goroot) && bytes.HasSuffix(got, []byte(name[len(goroot):])) {
					return true
				}
				break
			}
			if calls.to >= files.to || !calls.next(f.f.step) {
				break
			}
		}
	}
	return false
}

// goroot begins the name of a file of Go's own, in place of the directory where Go stands.
const goroot = "$GOROOT"
