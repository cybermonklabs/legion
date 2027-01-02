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
	"bufio"
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// magic begins a file of this form. Where Go changes the form it changes this, and then nothing is read.
const magic = "\x00go120ld"

// The parts of a file (cmd/internal/goobj, "Blocks"), and the sizes of what stands in them.
const (
	blockImports   = 0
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
	importSize     = 16
	none           = 1<<31 - 1
	hashed64       = none - 1
	hashed         = none - 2
	builtin        = none - 3
	self           = none - 4
	staticABI      = 1<<16 - 1
	textKind       = 1
	textKindFIPS   = 2
	headerNumbers  = len(magic) + 8 + 4
	functionNumber = 16
)

// object is one such file.
type object struct {
	pkg  string
	data []byte
	at   [blocks]uint32
	// starts are the numbers in this file at which each kind of symbol begins: those with a name in the package, two kinds that are named by their content, those
	// that any package can define, and those that it only uses.
	starts   [6]int
	imports  []string
	packages []string
	files    []string
	// first is the number of its first symbol among those of all files. others are the packages that stand here too, and used the symbols that any package can
	// define and those that this one only uses: the number of the one that the linker takes by that name, or -1.
	first  int
	others []*object
	used   []int32
}

// Program is what the compiler made of the packages asked for.
type Program struct {
	objects []*object
	// main is the package of the program itself, from which the linker starts.
	main *object
	// byPackage are the files of the compiler, without those of the assembler.
	byPackage map[string]*object
	functions []Function
	// of has for each symbol one more than the number of the function that it is, or 0.
	of []int32
}

// Function is one function that the compiler made. A declaration can have many: those without a name in it, and one for each kind of type that a
// generic one gets.
type Function struct {
	Name string
	// Files has its own file, and more only where //line directives give it more. Line is where it begins.
	Files []string
	Line  int
	node  int
	// inlined are the functions whose calls in it are replaced with their code, without those that stand in such code.
	inlined []int
	// label is its name where others use it.
	label string
}

// Left reads the files of those packages that want says out of a program, whose own package is main. dir is where the go command worked, by GOTMPDIR, and left what it gave to the linker, by
// -work. There is nothing to read, and no error, where the program stood there already as it is: then the go command links nothing.
func Left(dir, main string, want func(pkg string) bool) (*Program, error) {
	lists, err := filepath.Glob(filepath.Join(dir, "go-build*", "b*", "importcfg.link"))
	if err != nil || len(lists) == 0 {
		return nil, err
	}
	if len(lists) > 1 {
		return nil, fmt.Errorf("the go command linked %d programs, not one", len(lists))
	}
	return read(lists[0], main, want)
}

// Read is read, for the script that compares.
func Read(list, main string, want func(pkg string) bool) (*Program, error) {
	return read(list, main, want)
}

// read takes the list of the packages that the go command made for the linker.
func read(list, main string, want func(pkg string) bool) (*Program, error) {
	text, err := os.ReadFile(list)
	if err != nil {
		return nil, err
	}
	p := &Program{byPackage: map[string]*object{}}
	for line := range strings.Lines(string(text)) {
		rest, is := strings.CutPrefix(strings.TrimSpace(line), "packagefile ")
		pkg, file, ok := strings.Cut(rest, "=")
		if !is || !ok || !want(pkg) && pkg != main {
			continue
		}
		if !filepath.IsAbs(file) {
			file = filepath.Join(filepath.Dir(list), file)
		}
		data, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		if err := p.archive(pkg, data); err != nil {
			return nil, fmt.Errorf("%s: %w", pkg, err)
		}
		if pkg == main {
			p.main = p.byPackage[pkg]
			if !want(pkg) {
				p.objects = slices.DeleteFunc(p.objects, func(o *object) bool { return o.pkg == pkg })
				delete(p.byPackage, pkg)
			}
		}
	}
	if len(p.objects) == 0 {
		return nil, fmt.Errorf("%s names no package of this project", list)
	}
	if p.main == nil {
		return nil, fmt.Errorf("%s does not name %s, the program itself", list, main)
	}
	return p, p.link()
}

// archive takes the files with code out of a package's archive.
func (p *Program) archive(pkg string, data []byte) error {
	rest, ok := bytes.CutPrefix(data, []byte("!<arch>\n"))
	if !ok {
		return errors.New("it is no archive")
	}
	found := false
	for len(rest) >= 60 {
		name := strings.TrimSpace(string(rest[:16]))
		size, err := strconv.Atoi(strings.TrimSpace(string(rest[48:58])))
		if err != nil || size < 0 || 60+size > len(rest) {
			return fmt.Errorf("the part %q has no size", name)
		}
		part := rest[60 : 60+size]
		rest = rest[min(len(rest), 60+size+size&1):]
		if name == "__.PKGDEF" {
			continue
		}
		_, code, ok := bytes.Cut(part, []byte("\n!\n"))
		if !ok || !bytes.HasPrefix(part, []byte("go object ")) || !bytes.HasPrefix(code, []byte(magic)) {
			// The C compiler made it. A package with C or assembly of ours is known by the whole program.
			continue
		}
		o, err := newObject(pkg, code)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		p.objects = append(p.objects, o)
		if name == "_go_.o" {
			p.byPackage[pkg], found = o, true
		}
	}
	if !found {
		return errors.New("the compiler left nothing in it that can be read")
	}
	return nil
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
	for at := o.at[blockImports]; at < o.at[blockImports+1]; at += importSize {
		o.imports = append(o.imports, o.text(at))
	}
	for at := o.at[blockPackages]; at < o.at[blockPackages+1]; at += 8 {
		o.packages = append(o.packages, o.text(at))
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

// lines gives each place in a symbol that the linker fills in, with what belongs there, and each table beside a function that says what its
// instructions do not: how the values that it was called with are shown, and what it does as it ends. What a package does at its start also names the
// packages that come before, which are no place in it. The order that the linker makes of that stands in the program (groups.Started).
func (o *object) lines(i int) iter.Seq2[[]byte, ref] {
	start := bytes.HasSuffix(o.called(i), startTask)
	return func(yield func(what []byte, r ref) bool) {
		for all := o.part(blockRelocAt, blockRelocs, i, relocSize); len(all) > 0; all = all[relocSize:] {
			if start && all[4] == 0 {
				continue
			}
			if !yield(all[:15], refAt(all[15:])) {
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

// node is the number among all of a symbol as a file names it, or -1 for what stands in no file here.
func (o *object) node(r ref) int {
	switch r.pkg {
	case self:
		return o.first + int(r.i)
	case hashed64:
		return o.first + o.starts[1] + int(r.i)
	case hashed:
		return o.first + o.starts[2] + int(r.i)
	case none:
		return int(o.used[r.i])
	case builtin, 0:
		return -1
	}
	if other := o.others[r.pkg]; other != nil {
		return other.first + int(r.i)
	}
	return -1
}

// outside adds what a symbol is called that stands in no file here. Of a package from outside, its version fixes what stands under a number.
func (o *object) outside(b []byte, r ref) []byte {
	switch r.pkg {
	case none:
		b = append(b, o.called(o.starts[3]+int(r.i))...)
		return append(b, 0)
	case builtin, 0:
		return binary.LittleEndian.AppendUint32(binary.LittleEndian.AppendUint32(b, r.pkg), r.i)
	}
	return binary.LittleEndian.AppendUint32(append(append(b, o.packages[r.pkg]...), 0), r.i)
}

// at finds the file of a symbol. A file that holds none, such as that of a package of constants, begins at the same number as the next one.
func (p *Program) at(node int) (*object, int) {
	behind, _ := slices.BinarySearchFunc(p.objects, node+1, func(o *object, node int) int { return cmp.Compare(o.first, node) })
	o := p.objects[behind-1]
	return o, node - o.first
}

// link numbers all symbols and finds the functions.
func (p *Program) link() (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("the compiler's files have another form than this plug-in knows: %v", r)
		}
	}()
	slices.SortStableFunc(p.objects, func(x, y *object) int { return strings.Compare(x.pkg, y.pkg) })
	// The names that a package does not keep to itself, by the way in which a function takes its values, and the symbol behind each, counted from 1.
	next, names := 0, map[uint16]map[string]int32{}
	for _, o := range p.objects {
		o.first = next
		next += o.defined()
		for _, pkg := range o.packages {
			o.others = append(o.others, p.byPackage[pkg])
		}
		for i := o.starts[3]; i < o.starts[5]; i++ {
			of := names[o.version(i)]
			if of == nil {
				of = map[string]int32{}
				names[o.version(i)] = of
			}
			if _, is := of[string(o.called(i))]; !is {
				of[string(o.called(i))] = 0
			}
		}
	}
	loaded, err := p.loaded()
	if err != nil {
		return err
	}
	for _, o := range loaded {
		for i := range o.defined() {
			if i >= o.starts[1] && i < o.starts[3] || o.version(i) == staticABI {
				continue
			}
			if at, is := names[o.version(i)][string(o.called(i))]; is && (at == 0 || p.over(int(at-1), o, i)) {
				names[o.version(i)][string(o.called(i))] = int32(o.first + i + 1)
			}
		}
	}
	p.of = make([]int32, next)
	for _, o := range p.objects {
		for i := o.starts[3]; i < o.starts[5]; i++ {
			if at := o.first + i; i < o.defined() && o.version(i) == staticABI {
				o.used = append(o.used, int32(at))
			} else {
				o.used = append(o.used, names[o.version(i)][string(o.called(i))]-1)
			}
		}
	}
	for _, o := range p.objects {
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
			p.functions = append(p.functions, f)
			p.of[f.node] = int32(len(p.functions))
		}
	}
	return nil
}

// loaded gives the files in the order in which the linker reads them (cmd/link/internal/ld, loadlib): from the program on, each package's imports behind
// all that wait already. Packages from outside import none of ours, so they change nothing in the order of these.
func (p *Program) loaded() (files []*object, err error) {
	line, seen := []*object{p.main}, map[string]bool{p.main.pkg: true}
	for i := 0; i < len(line); i++ {
		for _, o := range p.objects {
			if o.pkg == line[i].pkg {
				files = append(files, o)
			}
		}
		for _, pkg := range line[i].imports {
			if o := p.byPackage[pkg]; o != nil && !seen[pkg] {
				seen[pkg] = true
				line = append(line, o)
			}
		}
	}
	if len(files) != len(p.objects) {
		return nil, fmt.Errorf("the program leads to %d files of %d", len(files), len(p.objects))
	}
	return files, nil
}

// over says that the linker takes symbol i of this file in place of the one that it has by that name (cmd/link/internal/loader, addSym). Of copies that each
// package makes for itself it takes the largest, and of equally large ones the first. They differ where one package puts the code of a call in its place
// and another does not.
func (p *Program) over(old int, o *object, i int) bool {
	q, j := p.at(old)
	switch {
	case o.oneOfMany(i):
		return q.oneOfMany(j) && q.size(j) < o.size(i)
	case q.oneOfMany(j):
		return true
	}
	return len(q.content(j)) == 0 && len(o.content(i)) > 0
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
			f.inlined = append(f.inlined, node)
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
	// Functions are those with a declaration, and Without those with none.
	Functions int `json:"functions"`
	Without   int `json:"without"`
}

// unnumbered cuts off the number that the compiler gives to what has no name, one after the other in a package, as in pkg..stmp_12, or in what belongs
// to a function without a name, as in pkg.glob..func3·f. Another function before it changes that number.
func unnumbered(name []byte) []byte {
	if bytes.Contains(name, []byte(".func")) {
		name = numbered.ReplaceAll(name, []byte("${1}"))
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

// numbered is a function without a name outside of all functions.
var numbered = regexp.MustCompile(`(\.(?:glob\.|init)\.func)\d+`)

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
	said = &Said{Code: map[string]string{}, Starts: map[string]string{}}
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
		if Numbered(f.Name) {
			at := strings.Join(homes[i], " ")
			count[at]++
			f.label = fmt.Sprintf("number %d in %s", count[at], at)
		}
	}
	w := &walk{p: p, known: make([]byte, len(p.of)), digests: make([]sum, len(p.of)), index: make([]int32, len(p.of)), low: make([]int32, len(p.of))}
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
		for i := range o.defined() {
			if !o.isText(i) && bytes.Contains(o.called(i), marks) {
				w.known[o.first+i] = ran
			}
		}
	}
	parts := map[string][]sum{}
	for i, ids := range homes {
		if len(ids) == 0 {
			continue
		}
		node := p.functions[i].node
		o, at := p.at(node)
		for _, r := range o.lines(at) {
			if to := o.node(r); to >= 0 && w.known[to] == 0 {
				w.visit(to)
			}
		}
		text := w.sum(node, nil)
		for _, id := range ids {
			parts[id] = append(parts[id], text)
		}
	}
	for id, all := range parts {
		said.Code[id] = together(all)
	}
	for _, o := range p.objects {
		if o != p.byPackage[o.pkg] {
			continue
		}
		for i := range o.defined() {
			if !bytes.HasSuffix(o.called(i), startTask) {
				continue
			}
			if w.known[o.first+i] == 0 {
				w.visit(o.first + i)
			}
			said.Starts[o.pkg] = hex.EncodeToString(w.digests[o.first+i][:])
		}
	}
	if path := os.Getenv("WHY"); path != "" {
		if err := w.why(path, homes); err != nil {
			return nil, err
		}
	}
	return said, nil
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

// walk finds the digests of what counts with its content. Such things can name each other in a circle, as types do, and then each of them has the
// digest of the whole circle in its own (Tarjan).
type walk struct {
	p          *Program
	known      []byte
	digests    []sum
	index, low []int32
	count      int32
	stack      []int
	text       []byte
}

// named lets a function count by its name.
func (w *walk) named(f *Function) {
	w.digests[f.node], w.known[f.node] = sumOf([]byte("the function "+f.label)), done
}

// sum is what a symbol comes to. Of those that stand in a circle with it, inside says what to take.
func (w *walk) sum(node int, inside map[int]sum) sum {
	o, i := w.p.at(node)
	s, content := o.symbol(i), o.content(i)
	b := w.text[:0]
	if at := w.p.of[node]; at > 0 {
		b = append(b, w.p.functions[at-1].label...)
	} else {
		b = append(b, unnumbered(o.called(i))...)
	}
	// Its kind, its size and what its place has to be a multiple of.
	b = append(append(b, 0, s[10]), s[13:]...)
	b = append(binary.LittleEndian.AppendUint32(b, uint32(len(content))), content...)
	for what, r := range o.lines(i) {
		to := o.node(r)
		switch {
		case to < 0:
			b = o.outside(append(append(b, what...), 'o'), r)
		case w.known[to] == ran:
			// Without which byte it is.
			b = append(append(b, what[:min(len(what), 7)]...), 'r')
		case to == node && w.known[to] != done:
			b = append(append(b, what...), 'i')
		case w.known[to] == done:
			b = append(append(append(b, what...), 'd'), w.digests[to][:]...)
		default:
			one := inside[to]
			b = append(append(append(b, what...), 'c'), one[:]...)
		}
	}
	w.text = b
	return sumOf(b)
}

// visit finds the digest of a symbol, and of all that it names.
func (w *walk) visit(node int) {
	w.count++
	w.index[node], w.low[node] = w.count, w.count
	w.stack = append(w.stack, node)
	o, i := w.p.at(node)
	for _, r := range o.lines(i) {
		to := o.node(r)
		if to < 0 || w.known[to] != 0 {
			continue
		}
		if w.index[to] == 0 {
			w.visit(to)
			w.low[node] = min(w.low[node], w.low[to])
		} else {
			w.low[node] = min(w.low[node], w.index[to])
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
	if len(circle) == 1 {
		w.digests[node], w.known[node] = w.sum(node, nil), done
		return
	}
	// First each of them without the others, and then with what those are by themselves.
	alone, each := map[int]sum{}, map[int]sum{}
	for _, one := range circle {
		alone[one] = w.sum(one, nil)
	}
	all := make([]sum, 0, len(circle))
	for _, one := range circle {
		each[one] = w.sum(one, alone)
		all = append(all, each[one])
	}
	whole := together(all)
	for _, one := range circle {
		own := each[one]
		w.digests[one], w.known[one] = sumOf(append([]byte(whole), own[:]...)), done
	}
}

// why writes for each symbol that counts what it is by itself and what it names, for the script that looks for the first that changed.
func (w *walk) why(path string, homes [][]string) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	out := bufio.NewWriter(f)
	label := func(node int) string {
		o, i := w.p.at(node)
		if at := w.p.of[node]; at > 0 {
			return "func " + w.p.functions[at-1].label
		}
		// Thousands of symbols differ in their number alone. What tells them apart from one build to another is what they come to.
		if name := unnumbered(o.called(i)); !bytes.Equal(name, o.called(i)) {
			return o.pkg + " | " + string(name) + "#" + hex.EncodeToString(w.digests[node][:4])
		}
		return o.pkg + " | " + string(o.called(i))
	}
	line := func(node int, ids []string, all sum) error {
		o, i := w.p.at(node)
		content := sumOf(o.content(i))
		attributes := sumOf(append([]byte{o.symbol(i)[10]}, o.symbol(i)[13:]...))
		var places []byte
		to := []string{}
		for what, r := range o.lines(i) {
			n := o.node(r)
			switch {
			case n < 0:
				places = o.outside(append(append(places, what...), 'o'), r)
			case w.known[n] == ran:
				places = append(places, 'r')
			case w.p.of[n] > 0 && len(homes[w.p.of[n]-1]) > 0:
				places = append(append(append(places, what...), 'f'), label(n)...)
			default:
				places = append(append(append(places, what...), 's'), label(n)...)
				to = append(to, label(n))
			}
		}
		where := sumOf(places)
		return json.NewEncoder(out).Encode(map[string]any{
			"label": label(node), "ids": ids, "sum": hex.EncodeToString(all[:6]), "content": hex.EncodeToString(content[:6]),
			"attributes": hex.EncodeToString(attributes[:6]), "places": hex.EncodeToString(where[:6]), "size": len(o.content(i)), "to": to,
		})
	}
	for i, ids := range homes {
		if len(ids) > 0 {
			if err := line(w.p.functions[i].node, ids, w.sum(w.p.functions[i].node, nil)); err != nil {
				return err
			}
		}
	}
	for node, known := range w.known {
		if at := w.p.of[node]; known == done && (at == 0 || len(homes[at-1]) == 0) {
			if err := line(node, nil, w.digests[node]); err != nil {
				return err
			}
		}
	}
	return errors.Join(out.Flush(), f.Close())
}
