// Package compiled reads what the compiler made of a program's own packages, and says of each function what it comes to.
//
// The compiler leaves a file for each package, in the form of cmd/internal/goobj. It holds the instructions of each function, and beside each
// place in them that only the linker can fill in stands what belongs there. So the same function is the same text, whatever else changes in the
// program, and a change that the compiler makes nothing of changes nothing here.
//
// A function that says for itself that it ran counts by its name where another one uses it: what it does counts for those that ran it. All else that
// a function uses counts with its content: constants, types, tables, the first values of variables that need no code, and functions that say nothing.
package compiled

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"iter"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
)

// magic begins a file of this form. Where Go changes the form it changes this, and then nothing is read.
const magic = "\x00go120ld"

// The parts of a file (cmd/internal/goobj, "Blocks"), and the sizes of what stands in them.
const (
	blockPackages  = 1
	blockFiles     = 2
	blockSymbols   = 3
	blockOutside   = 7
	blockRelocAt   = 11
	blockAuxAt     = 12
	blockDataAt    = 13
	blockRelocs    = 14
	blockAuxs      = 15
	blockData      = 16
	blocks         = 19
	symbolSize     = 21
	relocSize      = 23
	auxSize        = 9
	inlinedSize    = 24
	auxFunction    = 1
	auxTables      = 2
	none           = 1<<31 - 1
	hashed64       = none - 1
	hashed         = none - 2
	builtin        = none - 3
	self           = none - 4
	staticABI      = 1<<16 - 1
	textKind       = 1
	textKindFIPS   = 2
	counterKind    = 23
	headerNumbers  = len(magic) + 8 + 4
	functionNumber = 16
)

// object is one such file.
type object struct {
	pkg string
	// own says that the package is the project's. Of others the version fixes what they are.
	own  bool
	data []byte
	at   [blocks]uint32
	// starts are the numbers in this file at which each kind of symbol begins: those with a name in the package, two kinds that are named by their content, those
	// that any package can define, and those that it only uses.
	starts   [6]int
	packages []string
	files    []string
	// first is the number of its first symbol among those of all files. others are the packages that it names by a number, and used the symbols that any package
	// can define and those that this one only uses: the number of the name, or, where the file keeps a symbol to itself, the symbol's own number, turned round.
	first   int
	others  []*object
	used    []int32
	program *Program
}

// name is what symbols of any package can be called. Packages can have copies of one thing, and the program has one of them.
type name struct {
	text    string
	version uint16
	// copies are the symbols that the files have by that name, and node is the one that counts.
	copies []int32
	node   int32
	// only are, while the files are read, those that one package alone can have.
	only []int32
	// more are the other copies that the program can have as well: it does not show which one it took.
	more []int32
	// at is where that stands in the program, or 0, and against what speaks against it.
	at      uint64
	against error
}

// has notes that a file has a symbol by that name. What only one package can have stands before the copies that each makes for itself.
func (n *name) has(o *object, i int) {
	if o.oneOfMany(i) {
		n.copies = append(n.copies, int32(o.first+i))
	} else {
		n.only = append(n.only, int32(o.first+i))
	}
}

// isText says whether the name is one of instructions. Of what no file has, a name with a version of its own is taken for one.
func (n *name) isText(p *Program) bool {
	if n.node < 0 {
		return n.version == 0
	}
	o, i := p.at(int(n.node))
	return o.isText(i)
}

// Program is what the compiler made of a program.
type Program struct {
	objects []*object
	// firsts are the numbers at which the files begin, in their order (at).
	firsts []int
	// byPackage are the files of the compiler, without those of the assembler.
	byPackage map[string]*object
	names     []name
	// functions are those of the project's own files, and of has for each symbol one more than the number of the function that it is, or 0.
	functions []Function
	of        []int32
	// proof holds all that against the program. strangers are functions of the project in the program that no file has.
	proof     *proof
	strangers []string
	// others are, for a copy that the program can have, the other ones that it can have as well.
	others map[int][]int32
	// counters are the variables that the compiler took for counters, by their names, and uncounted says why nobody knows where they all are.
	counters  map[string]Counter
	uncounted string
	// mapped are the files that the kernel maps into memory, until Release.
	mapped [][]byte
}

// Function is one function that the compiler made. A declaration can have many: those without a name in it, and one for each kind of type that a
// generic one gets.
type Function struct {
	Name string
	// Files has its own file, and more only where //line directives give it more. Line is where it begins.
	Files []string
	Line  int
	node  int
	// inlined are the functions whose calls in it are replaced with their code, without those that stand in such code, and numbers which of all such calls
	// those are.
	inlined, numbers []int
	// label is its name where others use it.
	label string
	// declared says that a declaration has it. The names of others can have numbers that differ from copy to copy.
	declared bool
}

// Counter is where a program has a variable of the compiler's own kind for counters. The linker leaves their names out of the program
// (cmd/link/internal/ld/symtab.go, symtab), so the code that stores into one is what says where it is. At is 0 where no function of the program
// leads to it: then none of those that would is in the program.
type Counter struct {
	At   uint64 `json:"at"`
	Size uint64 `json:"size"`
}

// countersOf finds them in the project's own files. It is an error if a function of the project was not found as the compiler made it: that one can lead
// to a counter that stands nowhere else.
func (p *Program) countersOf() (map[string]Counter, error) {
	all := map[string]Counter{}
	type place struct {
		name string
		Counter
	}
	var places []place
	unsure := len(p.strangers) > 0
	for n := range p.proof.against {
		unsure = unsure || p.of[n] > 0
	}
	for _, o := range p.objects {
		if !o.own {
			continue
		}
		for i := range o.defined() {
			if o.kind(i) != counterKind {
				continue
			}
			name, one := o.name(i), Counter{p.proof.at[o.first+i], uint64(o.size(i))}
			if _, twice := all[name]; twice {
				return nil, fmt.Errorf("two files have %s", name)
			}
			all[name] = one
			if one.At != 0 {
				places = append(places, place{name, one})
			} else if unsure {
				return nil, fmt.Errorf("no proven function leads to %s, and the program has functions that are not proven", name)
			}
		}
	}
	slices.SortFunc(places, func(x, y place) int { return cmp.Compare(x.At, y.At) })
	for i, one := range places[:max(0, len(places)-1)] {
		if next := places[i+1]; one.At+one.Size > next.At {
			return nil, fmt.Errorf("%s and %s stand at one place", one.name, next.name)
		}
	}
	return all, nil
}

// Left reads the files of a built program's packages, and holds them against the program itself. own says which packages are the project's. dir is where the
// go command worked, by GOTMPDIR, and left what it gave to the linker, by -work. There is nothing to read, and no error, where the program stood there
// already as it is: then the go command links nothing.
func Left(dir, program string, own func(pkg string) bool) (*Program, error) {
	list, err := linkedFrom(dir)
	if list == "" || err != nil {
		return nil, err
	}
	// The program is read beside the files: neither needs the other.
	var l *linked
	var opened error
	var reading sync.WaitGroup
	reading.Go(func() { l, opened = open(program) })
	p, err := read(list, own)
	reading.Wait()
	if err != nil {
		return nil, err
	}
	if opened == nil {
		opened = p.hold(l, own, false)
	}
	if opened != nil {
		p.Release()
		return nil, opened
	}
	return p, nil
}

func (p *Program) hold(l *linked, own func(pkg string) bool, whole bool) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("the compiler's files have another form than this plug-in knows: %v", r)
		}
	}()
	l.both = p.bothWays()
	p.proof = p.prove(l, whole)
	p.proof.several()
	p.strangers = p.proof.strangers(own)
	if p.counters, err = p.countersOf(); err != nil {
		p.counters, p.uncounted = nil, err.Error()
	}
	return nil
}

// left finds the list of packages that the go command made for the linker, and read reads the files of all of them.
func left(dir string, own func(pkg string) bool) (*Program, error) {
	list, err := linkedFrom(dir)
	if list == "" || err != nil {
		return nil, err
	}
	return read(list, own)
}

// linkedFrom finds that list, or nothing where the go command linked nothing.
func linkedFrom(dir string) (string, error) {
	lists, err := filepath.Glob(filepath.Join(dir, "go-build*", "b*", "importcfg.link"))
	if err != nil || len(lists) == 0 {
		return "", err
	}
	if len(lists) > 1 {
		return "", fmt.Errorf("the go command linked %d programs, not one", len(lists))
	}
	return lists[0], nil
}

func read(list string, own func(pkg string) bool) (p *Program, err error) {
	text, err := os.ReadFile(list)
	if err != nil {
		return nil, err
	}
	// piece is one package that the list names, and what came of its file.
	type piece struct {
		pkg, file string
		own       bool
		data      []byte
		mapped    bool
		objects   []*object
		main      *object
		err       error
	}
	var pieces []piece
	for line := range strings.Lines(string(text)) {
		rest, is := strings.CutPrefix(strings.TrimSpace(line), "packagefile ")
		pkg, file, ok := strings.Cut(rest, "=")
		if !is || !ok {
			continue
		}
		if !filepath.IsAbs(file) {
			file = filepath.Join(filepath.Dir(list), file)
		}
		pieces = append(pieces, piece{pkg: pkg, file: file, own: own(pkg)})
	}
	p = &Program{byPackage: map[string]*object{}}
	defer func() {
		if err != nil {
			p.Release()
			p = nil
		}
	}()
	// Each file is read by itself, and then all are taken in the order of the list.
	each(len(pieces), func(k int) {
		one := &pieces[k]
		if one.data, one.mapped, one.err = mapping(one.file); one.err != nil {
			return
		}
		if one.objects, one.main, one.err = archive(one.pkg, one.data, one.own); one.err != nil {
			one.err = fmt.Errorf("%s: %w", one.pkg, one.err)
		}
	})
	for _, one := range pieces {
		if one.mapped {
			p.mapped = append(p.mapped, one.data)
		}
	}
	ours := 0
	for _, one := range pieces {
		if one.err != nil {
			return nil, one.err
		}
		p.objects = append(p.objects, one.objects...)
		p.byPackage[one.pkg] = one.main
		if one.own {
			ours++
		}
	}
	if ours == 0 {
		return nil, fmt.Errorf("%s names no package of this project", list)
	}
	return p, p.link()
}

// mapping gives the bytes of a file, and says whether the kernel maps them into memory: then nothing is copied, and only what is read is brought in. Most
// of the bytes of such a file nobody looks at. What a test changes in them stays in this process.
func mapping(file string) (data []byte, mapped bool, err error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, false, err
	}
	if size := info.Size(); size > 0 && int64(int(size)) == size {
		if data, err := syscall.Mmap(int(f.Fd()), 0, int(size), syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_PRIVATE); err == nil {
			return data, true, nil
		}
	}
	data, err = io.ReadAll(f)
	return data, false, err
}

// errReleased says that the files were given back.
var errReleased = errors.New("the compiler's files of the program were given back already")

// Release gives back the memory that the files take. Nothing that the program says can be read after it, and Say says so.
func (p *Program) Release() {
	if p == nil {
		return
	}
	for _, data := range p.mapped {
		_ = syscall.Munmap(data)
	}
	p.mapped, p.objects, p.firsts, p.byPackage = nil, nil, nil, nil
}

// archive takes the files with code out of a package's archive, and the one of them that the compiler made.
func archive(pkg string, data []byte, own bool) (objects []*object, main *object, err error) {
	rest, ok := bytes.CutPrefix(data, []byte("!<arch>\n"))
	if !ok {
		return nil, nil, errors.New("it is no archive")
	}
	for len(rest) >= 60 {
		name := strings.TrimSpace(string(rest[:16]))
		size, err := strconv.Atoi(strings.TrimSpace(string(rest[48:58])))
		if err != nil || size < 0 || 60+size > len(rest) {
			return nil, nil, fmt.Errorf("the part %q has no size", name)
		}
		part := rest[60 : 60+size]
		rest = rest[min(len(rest), 60+size+size&1):]
		if name == "__.PKGDEF" {
			continue
		}
		_, code, ok := bytes.Cut(part, []byte("\n!\n"))
		if !ok || !bytes.HasPrefix(part, []byte("go object ")) || !bytes.HasPrefix(code, []byte(magic)) {
			// The C compiler made it. A package with C of ours is known by the whole program.
			continue
		}
		o, err := newObject(pkg, code)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", name, err)
		}
		o.own = own
		objects = append(objects, o)
		if name == "_go_.o" {
			main = o
		}
	}
	if main == nil {
		return nil, nil, errors.New("the compiler left nothing in it that can be read")
	}
	return objects, main, nil
}

// each calls do for each number below n, on as many threads as Go runs at once. What one call does depends on no other one. A panic in a call comes
// back here, that of the lowest number, so that it is the same one each time.
func each(n int, do func(k int)) {
	caught := make([]any, n)
	var next atomic.Int64
	run := func() {
		for {
			k := int(next.Add(1) - 1)
			if k >= n {
				return
			}
			func() {
				defer func() { caught[k] = recover() }()
				do(k)
			}()
		}
	}
	var all sync.WaitGroup
	for range min(runtime.GOMAXPROCS(0), n) - 1 {
		all.Go(run)
	}
	run()
	all.Wait()
	for _, r := range caught {
		if r != nil {
			panic(r)
		}
	}
}

func newObject(pkg string, data []byte) (o *object, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("it has another form: %v", r)
		}
	}()
	o = &object{pkg: pkg, data: data}
	for i := range o.at {
		o.at[i] = o.number(uint32(headerNumbers + 4*i))
	}
	for i := 1; i < len(o.starts); i++ {
		o.starts[i] = int(o.at[blockSymbols+i]-o.at[blockSymbols]) / symbolSize
	}
	for at := o.at[blockPackages]; at < o.at[blockPackages+1]; at += 8 {
		// The dots behind the last slash of a path are written as %2e (cmd/internal/objabi.PathToPrefix).
		pkg, err := url.PathUnescape(o.text(at))
		if err != nil {
			return nil, err
		}
		o.packages = append(o.packages, pkg)
	}
	for at := o.at[blockFiles]; at < o.at[blockFiles+1]; at += 8 {
		name := o.text(at)
		o.files = append(o.files, strings.TrimPrefix(name, "gofile.."))
	}
	return o, nil
}

func (o *object) number(at uint32) uint32 { return binary.LittleEndian.Uint32(o.data[at:]) }

func (o *object) text(at uint32) string {
	size, from := o.number(at), o.number(at+4)
	return string(o.data[from : from+size])
}

// defined is how many symbols the file holds.
func (o *object) defined() int { return o.starts[4] }

func (o *object) symbol(i int) []byte {
	at := int(o.at[blockSymbols]) + i*symbolSize
	return o.data[at : at+symbolSize]
}

func (o *object) called(i int) []byte {
	s := o.symbol(i)
	from := binary.LittleEndian.Uint32(s[4:])
	return o.data[from : from+binary.LittleEndian.Uint32(s)]
}

func (o *object) name(i int) string { return string(o.called(i)) }
func (o *object) kind(i int) byte   { return o.symbol(i)[10] }
func (o *object) isText(i int) bool { return o.kind(i) == textKind || o.kind(i) == textKindFIPS }

// version is the way in which a function takes its values, which belongs to its name.
func (o *object) version(i int) uint16 { return binary.LittleEndian.Uint16(o.symbol(i)[8:]) }

func (o *object) nameless(i int) bool { return binary.LittleEndian.Uint32(o.symbol(i)) == 0 }

// oneOfMany says that each package that needs the symbol defines it, and size how large it is.
func (o *object) oneOfMany(i int) bool { return o.symbol(i)[11]&1 != 0 }
func (o *object) size(i int) uint32    { return binary.LittleEndian.Uint32(o.symbol(i)[13:]) }

// part gives the lines of symbol i in a block, whose lines have a size.
func (o *object) part(index, block, i, size int) []byte {
	from, to := o.number(o.at[index]+uint32(4*i)), o.number(o.at[index]+uint32(4*i+4))
	at := int(o.at[block])
	return o.data[at+int(from)*size : at+int(to)*size]
}

func (o *object) content(i int) []byte { return o.part(blockDataAt, blockData, i, 1) }

// ref is a symbol as another one names it.
type ref struct{ pkg, i uint32 }

func refAt(b []byte) ref {
	return ref{binary.LittleEndian.Uint32(b), binary.LittleEndian.Uint32(b[4:])}
}

// places gives each place in a symbol that the linker fills in, with what belongs there. A line of the file without a size is none: with such lines the
// compiler tells the linker what has to stay in the program, and which packages start before this one. The order that the linker makes of that stands in
// the program (groups.Started).
func (o *object) places(i int) iter.Seq2[[]byte, ref] {
	return func(yield func(what []byte, r ref) bool) {
		for all := o.part(blockRelocAt, blockRelocs, i, relocSize); len(all) > 0; all = all[relocSize:] {
			if all[4] > 0 && !yield(all[:15], refAt(all[15:])) {
				return
			}
		}
	}
}

// lines gives these, and each table beside a function that says what its instructions do not: how the values that it was called with are shown, and what it
// does as it ends.
func (o *object) lines(i int) iter.Seq2[[]byte, ref] {
	return func(yield func(what []byte, r ref) bool) {
		for what, r := range o.places(i) {
			if !yield(what, r) {
				return
			}
		}
		for all := o.part(blockAuxAt, blockAuxs, i, auxSize); len(all) > 0; all = all[auxSize:] {
			if all[0] == auxTables && !yield(all[:1], refAt(all[1:])) {
				return
			}
		}
	}
}

// cursor gives the lines of a symbol one after the other, as lines does.
type cursor struct{ places, tables []byte }

func (o *object) cursor(i int) cursor {
	return cursor{o.part(blockRelocAt, blockRelocs, i, relocSize), o.part(blockAuxAt, blockAuxs, i, auxSize)}
}

// line gives the next one, or false where there is none.
func (c *cursor) line() (what []byte, r ref, ok bool) {
	for len(c.places) > 0 {
		one := c.places[:relocSize]
		c.places = c.places[relocSize:]
		if one[4] > 0 {
			return one[:15], refAt(one[15:]), true
		}
	}
	for len(c.tables) > 0 {
		one := c.tables[:auxSize]
		c.tables = c.tables[auxSize:]
		if one[0] == auxTables {
			return one[:1], refAt(one[1:]), true
		}
	}
	return nil, ref{}, false
}

// node is the number among all of a symbol as a file names it, or -1 for what stands in no file.
func (o *object) node(r ref) int {
	switch r.pkg {
	case self:
		return o.first + int(r.i)
	case hashed64:
		return o.first + o.starts[1] + int(r.i)
	case hashed:
		return o.first + o.starts[2] + int(r.i)
	case none:
		if name := o.byName(r); name != nil {
			return int(name.node)
		}
		return int(^o.used[r.i])
	case builtin, 0:
		return -1
	}
	if other := o.others[r.pkg]; other != nil {
		return other.first + int(r.i)
	}
	return -1
}

// byName gives the name by which a file means a symbol, or nil where it does so by a number, or by a name that it keeps to itself.
func (o *object) byName(r ref) *name {
	if r.pkg != none || o.used[r.i] < 0 {
		return nil
	}
	return &o.program.names[o.used[r.i]]
}

// entry gives the name of a symbol of this file under which other files can have it too, or nil.
func (o *object) entry(i int) *name {
	if i < o.starts[3] {
		return nil
	}
	return o.byName(ref{none, uint32(i - o.starts[3])})
}

// calls is what a file calls a symbol that it names.
func (o *object) calls(r ref) string { return string(o.call(nil, r)) }

// call appends that to b.
func (o *object) call(b []byte, r ref) []byte {
	if name := o.nameOf(r); name != nil {
		return append(b, name...)
	}
	b = strconv.AppendUint(append(b, "number "...), uint64(r.i), 10)
	return strconv.AppendUint(append(b, " of "...), uint64(r.pkg), 10)
}

// nameOf gives the name of a symbol that a file names, or nil where the file names it by a number that no file has.
func (o *object) nameOf(r ref) []byte {
	if r.pkg == none {
		return o.called(o.starts[3] + int(r.i))
	}
	if n := o.node(r); n >= 0 {
		q, i := o.program.at(n)
		return q.called(i)
	}
	return nil
}

// fixed says that the version of a package from outside fixes what a symbol is: all that such a package has for itself. What each package makes for itself
// that needs it is none of that, because the program can have the copy of any of them.
func (o *object) fixed(i int) bool {
	return !o.own && !o.oneOfMany(i) && (i < o.starts[1] || i >= o.starts[3])
}

// at finds the file of a symbol: the last one that begins at its number or before. A file that holds none, such as that of a package of constants, begins
// at the same number as the next one.
func (p *Program) at(node int) (*object, int) {
	from, to := 0, len(p.firsts)
	for from < to {
		if half := int(uint(from+to) >> 1); p.firsts[half] <= node {
			from = half + 1
		} else {
			to = half
		}
	}
	o := p.objects[from-1]
	return o, node - o.first
}

// index notes where each file begins.
func (p *Program) index() {
	p.firsts = p.firsts[:0]
	for _, o := range p.objects {
		p.firsts = append(p.firsts, o.first)
	}
}

// link numbers all symbols and names, and finds the functions.
func (p *Program) link() (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("the compiler's files have another form than this plug-in knows: %v", r)
		}
	}()
	slices.SortStableFunc(p.objects, func(x, y *object) int { return strings.Compare(x.pkg, y.pkg) })
	next := 0
	for _, o := range p.objects {
		o.first, o.program = next, p
		next += o.defined()
		for _, pkg := range o.packages {
			o.others = append(o.others, p.byPackage[pkg])
		}
	}
	p.index()
	p.name()
	p.of = make([]int32, next)
	found := make([][]Function, len(p.objects))
	each(len(p.objects), func(k int) {
		o := p.objects[k]
		if !o.own {
			return
		}
		for i := range o.defined() {
			if !o.isText(i) {
				continue
			}
			f := Function{Name: o.name(i), node: o.first + i}
			for aux := o.part(blockAuxAt, blockAuxs, i, auxSize); len(aux) > 0; aux = aux[auxSize:] {
				if aux[0] == auxFunction {
					of, at := p.at(o.node(refAt(aux[1:])))
					f.read(o, of.content(at))
				}
			}
			found[k] = append(found[k], f)
		}
	})
	for _, fs := range found {
		for _, f := range fs {
			p.functions = append(p.functions, f)
			p.of[f.node] = int32(len(p.functions))
		}
	}
	return nil
}

// shards are the parts in which the names are numbered side by side, and groups how many of them one thread takes at a time. Both are fixed, so that
// the names have the same numbers whatever the number of processors.
const (
	shards = 64
	groups = 8
)

// shard is one such part: the names in it, by the way in which a function takes its values, which belongs to its name.
type shard struct {
	known map[uint16]map[string]int32
	names []name
}

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

// shardOf says in which part a name is.
func shardOf(text []byte, version uint16) uint8 {
	return uint8(crc32.Update(uint32(version), castagnoli, text) % shards)
}

// local marks a symbol that nothing else can name.
const local = 255

// name numbers the names under which files can have or mean the same thing, and notes which files have each.
func (p *Program) name() {
	parts := make([][]uint8, len(p.objects))
	each(len(p.objects), func(k int) {
		o := p.objects[k]
		o.used, parts[k] = make([]int32, o.starts[5]-o.starts[3]), make([]uint8, o.starts[5]-o.starts[3])
		for i := o.starts[3]; i < o.starts[5]; i++ {
			version, here := o.version(i), i < o.defined()
			if here && (version == staticABI || o.nameless(i)) {
				// Nothing else can name it. There are millions without a name, and they are no copies of one thing.
				o.used[i-o.starts[3]], parts[k][i-o.starts[3]] = ^int32(o.first+i), local
				continue
			}
			parts[k][i-o.starts[3]] = shardOf(o.called(i), version)
		}
	})
	// Each part numbers its names in the order of the files, as one thread would.
	all := make([]shard, shards)
	each(groups, func(g int) {
		for k, o := range p.objects {
			for j, s := range parts[k] {
				if s == local || int(s)%groups != g {
					continue
				}
				i := o.starts[3] + j
				version, one := o.version(i), &all[s]
				if one.known == nil {
					one.known = map[uint16]map[string]int32{}
				}
				of := one.known[version]
				if of == nil {
					of = map[string]int32{}
					one.known[version] = of
				}
				at, is := of[string(o.called(i))]
				if !is {
					at = int32(len(one.names))
					text := o.name(i)
					of[text] = at
					one.names = append(one.names, name{text: text, version: version, node: -1})
				}
				o.used[j] = at
				if i < o.defined() {
					one.names[at].has(o, i)
				}
			}
		}
	})
	var firsts [shards]int32
	count := 0
	for s := range all {
		firsts[s] = int32(count)
		count += len(all[s].names)
	}
	p.names = make([]name, 0, count)
	for s := range all {
		p.names = append(p.names, all[s].names...)
		all[s].names = nil
	}
	// A file can also mean by its name what another package has for itself and numbers, as with go:linkname.
	more := make([][][2]int32, len(p.objects))
	each(len(p.objects), func(k int) {
		o := p.objects[k]
		for j, s := range parts[k] {
			if s != local {
				o.used[j] += firsts[s]
			}
		}
		for i := range o.starts[1] {
			version := o.version(i)
			if o.nameless(i) || version == staticABI {
				continue
			}
			s := shardOf(o.called(i), version)
			if at, is := all[s].known[version][string(o.called(i))]; is {
				more[k] = append(more[k], [2]int32{firsts[s] + at, int32(i)})
			}
		}
	})
	for k, o := range p.objects {
		for _, one := range more[k] {
			p.names[one[0]].has(o, int(one[1]))
		}
	}
	for i := range p.names {
		n := &p.names[i]
		if len(n.only) > 0 {
			slices.Reverse(n.only)
			n.copies, n.only = append(n.only, n.copies...), nil
		}
		if len(n.copies) > 0 {
			n.node = n.copies[0]
		}
	}
}

// read takes what the compiler says of a function beside its instructions.
func (f *Function) read(o *object, info []byte) {
	number := func(at int) int { return int(int32(binary.LittleEndian.Uint32(info[at:]))) }
	f.Line = number(functionNumber - 4)
	files := number(functionNumber)
	at := functionNumber + 4 + 4*files
	for i := range number(at) {
		one := info[at+4+i*inlinedSize:]
		if int32(binary.LittleEndian.Uint32(one)) != -1 {
			continue
		}
		// The call that was replaced stands in the function's own file. The list below has the files of the code in its place too.
		f.Files = append(f.Files, o.files[binary.LittleEndian.Uint32(one[4:])])
		if node := o.node(refAt(one[12:])); node >= 0 {
			f.inlined, f.numbers = append(f.inlined, node), append(f.numbers, i)
		}
	}
	if len(f.Files) == 0 {
		for i := range files {
			f.Files = append(f.Files, o.files[number(functionNumber+4+4*i)])
		}
	}
}

// Home says which declarations can hold a function, and nothing for what stands in no source of ours. Each process says of such a declaration whether it
// ran, or it counts for all of them.
type Home func(f *Function) (ids []string)

// Said is what the functions come to.
type Said struct {
	// Code is what the compiler made of each declaration that has code, and Starts of what each package runs before the first test.
	Code   map[string]string `json:"code"`
	Starts map[string]string `json:"starts"`
	// Unproven are the symbols of which the program does not have what the files say, each with what speaks against it. They count as changed. Strangers are
	// functions of the project in the program that no file has, and then nothing is known of it.
	Unproven  []string `json:"unproven,omitempty"`
	Strangers []string `json:"strangers,omitempty"`
	// Copies are things of which several packages have a copy of their own, and the program does not show which of two that differ it has. All of them count.
	Copies []string `json:"copies,omitempty"`
	// Counters are the variables that the compiler took for counters, by their names, and Uncounted says why nobody knows where they all are.
	Counters  map[string]Counter `json:"counters,omitempty"`
	Uncounted string             `json:"uncounted,omitempty"`
	// Functions are those with a declaration, and Without those with none.
	Functions int `json:"functions"`
	Without   int `json:"without"`
}

// unnumbered cuts off the number that the compiler gives to what has no name, one after the other in a package, as in pkg..stmp_12, or in what belongs
// to a function without a name, as in pkg.glob..func3·f. Another function before it changes that number.
func unnumbered(name []byte) []byte {
	if bytes.Contains(name, []byte(".func")) {
		name = unnumberedFunctions(name)
	}
	at := len(name)
	for at > 0 && name[at-1] >= '0' && name[at-1] <= '9' {
		at--
	}
	word := at
	if at > 0 && (name[at-1] == '.' || name[at-1] == '_') {
		word--
	}
	from := word
	for from > 0 && (name[from-1]|0x20 >= 'a' && name[from-1]|0x20 <= 'z') {
		from--
	}
	if at == len(name) || from == word || !bytes.HasSuffix(name[:from], []byte("..")) {
		return name
	}
	return name[:at]
}

var unnamedValue = []byte("..stmp_")

// numbered is a function without a name outside of all functions.
var numbered = regexp.MustCompile(`(\.(?:glob\.|init)\.func)\d+`)

// unnumberedFunctions does what numbered.ReplaceAll(name, []byte("${1}")) does: it cuts off the number of each such function in a name.
func unnumberedFunctions(name []byte) []byte {
	var out []byte
	kept := 0
	for at := 0; at < len(name); at++ {
		end := at
		for _, word := range [...]string{".glob..func", ".init.func"} {
			if bytes.HasPrefix(name[at:], []byte(word)) {
				end = at + len(word)
			}
		}
		digits := end
		for digits < len(name) && name[digits] >= '0' && name[digits] <= '9' {
			digits++
		}
		if end == at || digits == end {
			continue
		}
		out = append(out, name[kept:end]...)
		kept, at = digits, digits-1
	}
	if out == nil {
		return name
	}
	return append(out, name[kept:]...)
}

// Numbered says whether the compiler named a function after no declaration.
func Numbered(name string) bool { return strings.Contains(name, ".func") && numbered.MatchString(name) }

// generated says whether the compiler made a function for the first values of a package's variables. Where such a function has lines of ours, they are
// those of the variables.
func (p *Program) generated(f *Function) bool {
	if !strings.HasSuffix(f.Name, ".init") && !strings.Contains(f.Name, ".map.init.") {
		return false
	}
	o, _ := p.at(f.node)
	rest, is := strings.CutPrefix(strings.ReplaceAll(f.Name, "%2e", "."), o.pkg+".")
	return is && (rest == "init" || strings.HasPrefix(rest, "map.init."))
}

// wraps is the name of the file in which the compiler puts a function that it makes for a method that is reached by another type.
const wraps = "<autogenerated>"

// startTask ends the name of what the runtime does for a package before the first test.
var startTask = []byte("..inittask")

// marks are the variables in which a function says that it ran. Where its byte stands there says nothing of the function.
var marks = []byte(".__legionRan")

// Say gives what each declaration comes to.
func (p *Program) Say(home Home) (said *Said, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("the compiler's files have another form than this plug-in knows: %v", r)
		}
	}()
	if p.objects == nil {
		return nil, errReleased
	}
	said = &Said{Code: make(map[string]string, len(p.functions)), Starts: map[string]string{}, Strangers: p.strangers, Counters: p.counters, Uncounted: p.uncounted}
	homes, count := make([][]string, len(p.functions)), map[string]int{}
	for i := range p.functions {
		f := &p.functions[i]
		f.label = f.Name
		if !p.generated(f) {
			homes[i] = home(f)
		}
		if len(homes[i]) == 0 {
			said.Without++
			continue
		}
		said.Functions++
		f.declared = true
		if Numbered(f.Name) {
			at := strings.Join(homes[i], " ")
			count[at]++
			f.label = fmt.Sprintf("number %d in %s", count[at], at)
		}
	}
	w := &walk{p: p, known: make([]byte, len(p.of)), digests: make([]sum, len(p.of)), index: make([]int32, len(p.of)), low: make([]int32, len(p.of)),
		circle: make([]int32, len(p.of)), levels: []int32{-1}, froms: []int32{0}}
	for node, why := range p.proof.against {
		w.digests[node], w.known[node] = p.unproven(node), done
		said.Unproven = append(said.Unproven, fmt.Sprintf("%s: %v", p.title(node), why))
	}
	for i := range p.functions {
		f := &p.functions[i]
		if len(homes[i]) > 0 {
			w.named(f)
			continue
		}
		// What gives a package its first values stands in that file too, and holds no method: nobody says of it that it ran.
		if !slices.Contains(f.Files, wraps) || p.generated(f) {
			continue
		}
		// Where the compiler builds the method into the function that it makes, this copy is what runs, and it says so in the name of the method.
		for _, node := range f.inlined {
			if at := p.of[node]; at > 0 && !slices.Contains(p.functions[at-1].Files, wraps) {
				homes[i] = append(homes[i], homes[at-1]...)
			}
		}
		if len(homes[i]) > 0 {
			w.named(f)
		}
	}
	for _, o := range p.objects {
		if !o.own {
			continue
		}
		for i := range o.defined() {
			if !o.isText(i) && bytes.Contains(o.called(i), marks) {
				w.known[o.first+i] = ran
			}
		}
	}
	// First the walk finds what each declaration comes to, one after the other, and which digests wait for which (visit). Then all digests are found, on
	// all threads (reckon).
	texts, ready, waits := make([]sum, len(homes)), make([]bool, len(homes)), make([]bool, len(homes))
	for i, ids := range homes {
		node := p.functions[i].node
		if len(ids) == 0 {
			continue
		}
		if p.proof.against[node] == nil && p.elsewhere(node) {
			continue
		}
		if p.proof.against[node] != nil {
			texts[i], ready[i] = p.unproven(node), true
			continue
		}
		err := readable(func() error {
			o, at := p.at(node)
			for _, r := range o.lines(at) {
				for to := range p.to(o.node(r)) {
					if w.known[to] == 0 {
						w.visit(to)
					}
				}
			}
			w.touch(node)
			return nil
		})
		if err != nil {
			w.drop()
			texts[i], ready[i] = p.unproven(node), true
			said.Unproven = append(said.Unproven, fmt.Sprintf("%s: %v", p.title(node), err))
			continue
		}
		waits[i] = true
	}
	type start struct {
		pkg  string
		node int
	}
	var starts []start
	for _, o := range p.objects {
		if !o.own || o != p.byPackage[o.pkg] {
			continue
		}
		for i := range o.defined() {
			if !bytes.HasSuffix(o.called(i), startTask) {
				continue
			}
			if w.known[o.first+i] == 0 {
				w.visit(o.first + i)
			}
			starts = append(starts, start{o.pkg, o.first + i})
		}
	}
	w.reckon()
	each((len(homes)+chunk-1)/chunk, func(k int) {
		var text []byte
		for i := k * chunk; i < min(len(homes), (k+1)*chunk); i++ {
			if waits[i] {
				texts[i], text = w.sum(p.functions[i].node, nil, 0, text)
			}
		}
	})
	parts := make(map[string][]sum, len(p.functions))
	for i, ids := range homes {
		if waits[i] || ready[i] {
			for _, id := range ids {
				parts[id] = append(parts[id], texts[i])
			}
		}
	}
	for id, all := range parts {
		said.Code[id] = together(all)
	}
	for _, one := range starts {
		said.Starts[one.pkg] = hex.EncodeToString(w.digests[one.node][:])
	}
	for node, more := range p.others {
		if slices.ContainsFunc(more, func(other int32) bool { return w.alone(int(other)) != w.alone(node) }) {
			said.Copies = append(said.Copies, p.title(node))
		}
	}
	slices.Sort(said.Copies)
	slices.Sort(said.Unproven)
	return said, nil
}

// unproven is what a symbol comes to that the program does not have as the files say: another thing in each program.
func (p *Program) unproven(node int) sum {
	return sumOf([]byte("unproven in " + p.proof.l.content + ": " + p.title(node)))
}

// title is what a person reads of a symbol.
func (p *Program) title(node int) (title string) {
	defer func() {
		if recover() != nil {
			title = fmt.Sprintf("symbol %d", node)
		}
	}()
	if of := p.of[node]; of > 0 {
		return p.functions[of-1].Name
	}
	o, i := p.at(node)
	return o.name(i) + " of " + o.pkg
}

// elsewhere says that the program has another copy of a function than this one. Where it has none, because the compiler put the code in place of each
// call, all copies count: what they come to matters to nobody in this program.
func (p *Program) elsewhere(node int) bool {
	o, i := p.at(node)
	if i >= o.defined() {
		return false
	}
	name := o.entry(i)
	return name != nil && name.at != 0 && int(name.node) != node && !slices.Contains(name.more, int32(node))
}

// sum is the beginning of a digest.
type sum [16]byte

func sumOf(b []byte) sum {
	all := sha256.Sum256(b)
	return sum(all[:len(sum{})])
}

func compare(x, y sum) int { return bytes.Compare(x[:], y[:]) }

// together is one digest of many, whatever their order and however often each is there.
func together(all []sum) string {
	slices.SortFunc(all, compare)
	var b []byte
	for _, one := range slices.Compact(all) {
		b = append(b, one[:]...)
	}
	whole := sumOf(b)
	return hex.EncodeToString(whole[:])
}

// What is known of a symbol: nothing yet, its digest, or that it is where a function says that it ran.
const (
	done = 1
	ran  = 2
)

// to gives what a line leads to: one symbol, or each copy of which the program does not show that it is not the one.
func (p *Program) to(to int) iter.Seq[int] {
	return func(yield func(int) bool) {
		if to < 0 || !yield(to) || len(p.others) == 0 {
			return
		}
		for _, other := range p.others[to] {
			if !yield(int(other)) {
				return
			}
		}
	}
}

// walk finds the digests of what counts with its content. Such things can name each other in a circle, as types do, and then each of them has the
// digest of the whole circle in its own (Tarjan). The walk goes through them one after the other, and notes each circle, with how many steps it is away
// from the end: one more than the furthest circle that it leads to. Then the digests of all circles one step away are found side by side, then those two
// steps away, and so on (reckon).
type walk struct {
	p          *Program
	known      []byte
	digests    []sum
	index, low []int32
	count      int32
	stack      []int
	text       []byte
	// circle is the number of the circle of each symbol whose digest was noted, or 0. Of each circle levels has how far it is from the end, or -1 where
	// its file does not have what was looked for, and froms where its symbols begin in members. The first of each is for no circle.
	circle        []int32
	levels, froms []int32
	members       []int32
	reckoned      int
}

// chunk is how many things one thread takes at a time.
const chunk = 64

// alone is what a copy comes to, where something led to it. A function that counts by its name for others is looked at again.
func (w *walk) alone(node int) (own sum) {
	if w.known[node] != done || w.p.of[node] == 0 || w.p.proof.against[node] != nil {
		return w.digests[node]
	}
	if readable(func() error { own, w.text = w.sum(node, nil, 0, w.text); return nil }) != nil {
		return w.p.unproven(node)
	}
	return own
}

// drop ends a walk that came to something which its file does not have. All on the way there counts as changed.
func (w *walk) drop() {
	for _, node := range w.stack {
		w.digests[node], w.known[node] = w.p.unproven(node), done
	}
	w.stack = w.stack[:0]
}

// named lets a function count by its name.
func (w *walk) named(f *Function) {
	w.digests[f.node], w.known[f.node] = sumOf([]byte("the function "+f.label)), done
}

// isKnown says whether the digest of to counted as known when that of a circle was found: where to is not in that circle. A circle of 0 is none,
// and then each known digest counts.
func (w *walk) isKnown(to int, circle int32) bool {
	return w.known[to] == done && (circle == 0 || w.circle[to] != circle)
}

// copies is what all copies that the program can have come to, where a symbol leads to them. That it leads to itself by its name says nothing more.
func (w *walk) copies(node, to int, more []int32, inside map[int]sum, circle int32) string {
	if to == node || slices.Contains(more, int32(node)) {
		return "itself"
	}
	all := []sum{}
	for one := range w.p.to(to) {
		if w.isKnown(one, circle) {
			all = append(all, w.digests[one])
		} else {
			all = append(all, inside[one])
		}
	}
	return together(all)
}

// sum is what a symbol comes to. Of those that stand in a circle with it, inside says what to take. circle is the number of its circle, or 0 where all
// that it leads to is known. b holds the text that is digested, and comes back for the next one.
func (w *walk) sum(node int, inside map[int]sum, circle int32, b []byte) (sum, []byte) {
	o, i := w.p.at(node)
	s, content := o.symbol(i), o.content(i)
	b = b[:0]
	if at := w.p.of[node]; at > 0 && w.p.functions[at-1].declared {
		b = append(b, w.p.functions[at-1].label...)
	} else {
		name := unnumbered(o.called(i))
		if bytes.HasSuffix(name, unnamedValue) {
			// Copies of one function in several packages have such values each, under the names of their packages.
			name = unnamedValue
		}
		b = append(b, name...)
	}
	// Its kind, its size and what its place has to be a multiple of.
	b = append(append(b, 0, s[10]), s[13:]...)
	b = append(binary.LittleEndian.AppendUint32(b, uint32(len(content))), content...)
	for what, r := range o.lines(i) {
		to := o.node(r)
		if more := w.p.others[to]; len(more) > 0 {
			b = append(append(append(b, what...), 'm'), w.copies(node, to, more, inside, circle)...)
			continue
		}
		switch {
		case to < 0:
			// The linker makes it, or the C compiler, or it has a number that the version of Go fixes.
			b = append(o.call(append(append(b, what...), 'o'), r), 0)
		case w.known[to] == ran:
			// Without which byte it is.
			b = append(append(b, what[:min(len(what), 7)]...), 'r')
		case to == node && !w.isKnown(to, circle):
			b = append(append(b, what...), 'i')
		case w.isKnown(to, circle):
			b = append(append(append(b, what...), 'd'), w.digests[to][:]...)
		default:
			one := inside[to]
			b = append(append(append(b, what...), 'c'), one[:]...)
		}
	}
	return sumOf(b), b
}

// touch reads of a symbol all that sum reads, in the same order, so that what its file does not have comes out in the walk. It says how far the symbol
// is from the end.
func (w *walk) touch(node int) (level int32) {
	o, i := w.p.at(node)
	_, _ = o.symbol(i), o.content(i)
	if at := w.p.of[node]; at == 0 || !w.p.functions[at-1].declared {
		_ = o.called(i)
	}
	for _, r := range o.lines(i) {
		to := o.node(r)
		if more := w.p.others[to]; len(more) > 0 {
			for one := range w.p.to(to) {
				level = max(level, w.after(one))
			}
			continue
		}
		if to < 0 {
			_ = o.nameOf(r)
			continue
		}
		level = max(level, w.after(to))
	}
	return level
}

// after is how far a symbol that something leads to is from the end, where its digest waits, and one more.
func (w *walk) after(to int) int32 {
	if id := w.circle[to]; w.known[to] == done && id != 0 && w.levels[id] >= 0 {
		return w.levels[id] + 1
	}
	return 0
}

// visit walks through a symbol and all that it names, and notes the circles whose digests wait.
func (w *walk) visit(node int) {
	if o, i := w.p.at(node); o.fixed(i) {
		w.digests[node], w.known[node] = sumOf([]byte("outside "+o.pkg+"\x00"+o.name(i))), done
		return
	}
	w.count++
	w.index[node], w.low[node] = w.count, w.count
	w.stack = append(w.stack, node)
	o, i := w.p.at(node)
	for _, r := range o.lines(i) {
		for to := range w.p.to(o.node(r)) {
			switch {
			case w.known[to] != 0:
			case w.index[to] == 0:
				if w.visit(to); w.known[to] == 0 {
					w.low[node] = min(w.low[node], w.low[to])
				}
			default:
				w.low[node] = min(w.low[node], w.index[to])
			}
		}
	}
	if w.low[node] != w.index[node] {
		return
	}
	from := len(w.stack) - 1
	for w.stack[from] != node {
		from--
	}
	circle := w.stack[from:]
	w.stack = w.stack[:from]
	id := int32(len(w.levels))
	w.levels, w.froms = append(w.levels, -1), append(w.froms, int32(len(w.members)))
	level := int32(0)
	for _, one := range circle {
		w.circle[one] = id
	}
	for _, one := range circle {
		level = max(level, w.touch(one))
	}
	w.levels[id] = level
	for _, one := range circle {
		w.members = append(w.members, int32(one))
		w.known[one] = done
	}
}

// reckon finds the digests of the circles that were noted since the last time: first of all those that lead to no other that waits, then of those that
// lead to these, and so on, and of each step on all threads.
func (w *walk) reckon() {
	var steps [][]int32
	for id := max(w.reckoned, 1); id < len(w.levels); id++ {
		if level := int(w.levels[id]); level >= 0 {
			for len(steps) <= level {
				steps = append(steps, nil)
			}
			steps[level] = append(steps[level], int32(id))
		}
	}
	w.reckoned = len(w.levels)
	for _, ids := range steps {
		each((len(ids)+chunk-1)/chunk, func(k int) {
			var text []byte
			for _, id := range ids[k*chunk : min(len(ids), (k+1)*chunk)] {
				text = w.digest(id, text)
			}
		})
	}
}

// digest finds the digests of one circle. Of several, first each of them without the others, and then with what those are by themselves.
func (w *walk) digest(id int32, text []byte) []byte {
	end := len(w.members)
	if int(id)+1 < len(w.froms) {
		end = int(w.froms[id+1])
	}
	circle := w.members[w.froms[id]:end]
	if len(circle) == 1 {
		w.digests[circle[0]], text = w.sum(int(circle[0]), nil, id, text)
		return text
	}
	alone, each := map[int]sum{}, map[int]sum{}
	for _, one := range circle {
		alone[int(one)], text = w.sum(int(one), nil, id, text)
	}
	all := make([]sum, 0, len(circle))
	for _, one := range circle {
		each[int(one)], text = w.sum(int(one), alone, id, text)
		all = append(all, each[int(one)])
	}
	whole := together(all)
	for _, one := range circle {
		own := each[int(one)]
		w.digests[one] = sumOf(append([]byte(whole), own[:]...))
	}
	return text
}
