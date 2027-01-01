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
	packages []string
	files    []string
	// first is the number of its first symbol among those of all files.
	first int
}

// Program is what the compiler made of the packages asked for.
type Program struct {
	objects []*object
	// byPackage are the files of the compiler, without those of the assembler, and named the symbols that other packages know by their name.
	byPackage map[string]*object
	named     map[string]int
	functions []Function
	of        map[int]int
}

// Function is one function that the compiler made. A declaration can have many: those without a name in it, and one for each kind of type that a
// generic one gets.
type Function struct {
	Name string
	// Files are those of which it holds lines, its own among them, and Line is where it begins.
	Files []string
	Line  int
	node  int
	// inlined are the functions whose calls in it are replaced with their code, without those that stand in such code.
	inlined []int
	// label is its name where others use it, and says that somebody says of it that it ran.
	label string
	says  bool
}

// Left reads the files of those packages that want says. dir is where the go command worked, by GOTMPDIR, and left what it gave to the linker, by
// -work. There is nothing to read, and no error, where the program stood there already as it is: then the go command links nothing.
func Left(dir string, want func(pkg string) bool) (*Program, error) {
	lists, err := filepath.Glob(filepath.Join(dir, "go-build*", "b*", "importcfg.link"))
	if err != nil || len(lists) == 0 {
		return nil, err
	}
	if len(lists) > 1 {
		return nil, fmt.Errorf("the go command linked %d programs, not one", len(lists))
	}
	return read(lists[0], want)
}

// read takes the list of the packages that the go command made for the linker.
func read(list string, want func(pkg string) bool) (*Program, error) {
	text, err := os.ReadFile(list)
	if err != nil {
		return nil, err
	}
	p := &Program{byPackage: map[string]*object{}, named: map[string]int{}, of: map[int]int{}}
	for line := range strings.Lines(string(text)) {
		rest, is := strings.CutPrefix(strings.TrimSpace(line), "packagefile ")
		pkg, file, ok := strings.Cut(rest, "=")
		if !is || !ok || !want(pkg) {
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
	}
	if len(p.objects) == 0 {
		return nil, fmt.Errorf("%s names no package of this project", list)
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

func (o *object) name(i int) string { return o.text(o.at[blockSymbols] + uint32(i*symbolSize)) }
func (o *object) kind(i int) byte   { return o.symbol(i)[10] }
func (o *object) isText(i int) bool { return o.kind(i) == textKind || o.kind(i) == textKindFIPS }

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

// find says which symbol a name in a file means: its number among all, or, for what stands in no file here, what it is called.
func (p *Program) find(o *object, r ref) (node int, outside string) {
	local := -1
	switch r.pkg {
	case self:
		local = o.starts[0] + int(r.i)
	case hashed64:
		local = o.starts[1] + int(r.i)
	case hashed:
		local = o.starts[2] + int(r.i)
	case none:
		if local = o.starts[3] + int(r.i); local >= o.defined() {
			name := o.name(local)
			if node, ok := p.named[name]; ok {
				return node, ""
			}
			return -1, name
		}
	case builtin:
		return -1, "builtin " + strconv.Itoa(int(r.i))
	case 0:
		return -1, "nothing"
	default:
		pkg := o.packages[r.pkg]
		if other, ok := p.byPackage[pkg]; ok {
			return other.first + int(r.i), ""
		}
		// The version of the package fixes what stands under the number.
		return -1, pkg + " " + strconv.Itoa(int(r.i))
	}
	return o.first + local, ""
}

// at finds the file of a symbol.
func (p *Program) at(node int) (*object, int) {
	i, found := slices.BinarySearchFunc(p.objects, node, func(o *object, node int) int { return cmp.Compare(o.first, node) })
	if !found {
		i--
	}
	return p.objects[i], node - p.objects[i].first
}

// link numbers all symbols and finds the functions.
func (p *Program) link() (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("the compiler's files have another form than this plug-in knows: %v", r)
		}
	}()
	slices.SortStableFunc(p.objects, func(x, y *object) int { return strings.Compare(x.pkg, y.pkg) })
	next := 0
	for _, o := range p.objects {
		o.first = next
		next += o.defined()
		for i := range o.defined() {
			if i >= o.starts[1] && i < o.starts[3] || binary.LittleEndian.Uint16(o.symbol(i)[8:]) == staticABI {
				continue
			}
			if name := o.name(i); name != "" {
				if _, is := p.named[name]; !is {
					p.named[name] = o.first + i
				}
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
				if aux[0] != auxFunction {
					continue
				}
				node, _ := p.find(o, refAt(aux[1:]))
				of, at := p.at(node)
				p.function(o, &f, of.content(at))
			}
			p.of[f.node] = len(p.functions)
			p.functions = append(p.functions, f)
		}
	}
	return nil
}

// function reads what the compiler says of a function beside its instructions.
func (p *Program) function(o *object, f *Function, info []byte) {
	number := func(at int) int { return int(int32(binary.LittleEndian.Uint32(info[at:]))) }
	f.Line = number(functionNumber - 4)
	files := number(functionNumber)
	var own []string
	for i := range files {
		own = append(own, o.files[number(functionNumber+4+4*i)])
	}
	at := functionNumber + 4 + 4*files
	for i := range number(at) {
		one := info[at+4+i*inlinedSize:]
		if int32(binary.LittleEndian.Uint32(one)) != -1 {
			continue
		}
		// The call that was replaced stands in the function's own file.
		f.Files = append(f.Files, o.files[binary.LittleEndian.Uint32(one[4:])])
		if node, _ := p.find(o, refAt(one[12:])); node >= 0 {
			f.inlined = append(f.inlined, node)
		}
	}
	f.Files = append(f.Files, own...)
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

// unnamed are the numbers that the compiler gives to what has no name, one after the other in a package. Another function before it changes them.
var unnamed = regexp.MustCompile(`(\.\.[A-Za-z]+[._]?)\d+$`)

// numbered is a function without a name outside of all functions.
var numbered = regexp.MustCompile(`\.(glob\.|init)\.func\d+`)

// Numbered says whether the compiler named a function after no declaration.
func Numbered(name string) bool { return numbered.MatchString(name) }

// generated says whether the compiler made a function for the first values of a package's variables. Its lines are those of a variable.
func (p *Program) generated(f *Function) bool {
	o, _ := p.at(f.node)
	rest, is := strings.CutPrefix(strings.ReplaceAll(f.Name, "%2e", "."), o.pkg+".")
	return is && (rest == "init" || strings.HasPrefix(rest, "map.init."))
}

// wraps is the name of the file in which the compiler puts a function that it makes for a method that is reached by another type.
const wraps = "<autogenerated>"

// marks are the variables in which a function says that it ran. Where its byte stands there says nothing of the function.
const marks = ".__legionRan"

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
		f.label, f.says = f.Name, false
		if !p.generated(f) {
			homes[i] = home(f)
		}
		if f.says = len(homes[i]) > 0; !f.says {
			said.Without++
			continue
		}
		said.Functions++
		if numbered.MatchString(f.Name) {
			at := strings.Join(homes[i], " ")
			count[at]++
			f.label = fmt.Sprintf("number %d in %s", count[at], at)
		}
	}
	for i := range p.functions {
		f := &p.functions[i]
		if f.says || !slices.Contains(f.Files, wraps) {
			continue
		}
		// Where the compiler builds the method into the function that it makes, this copy is what runs, and it says so in the name of the method.
		for _, node := range f.inlined {
			if at, ok := p.of[node]; ok && !slices.Contains(p.functions[at].Files, wraps) {
				homes[i] = append(homes[i], homes[at]...)
			}
		}
	}
	for i := range p.functions {
		p.functions[i].says = len(homes[i]) > 0
	}
	w := &walk{p: p, digests: map[int]string{}, index: map[int]int{}, low: map[int]int{}, own: map[int][]byte{}}
	parts := map[string][]string{}
	for i, ids := range homes {
		if len(ids) == 0 {
			continue
		}
		text := w.text(p.functions[i].node)
		for _, id := range ids {
			parts[id] = append(parts[id], text)
		}
	}
	for id, all := range parts {
		slices.Sort(all)
		said.Code[id] = digest(slices.Compact(all)...)
	}
	for _, o := range p.objects {
		if o != p.byPackage[o.pkg] {
			continue
		}
		for i := range o.defined() {
			if name := o.name(i); strings.HasSuffix(name, "..inittask") {
				said.Starts[o.pkg] = w.digest(o.first + i)
			}
		}
	}
	return said, nil
}

// walk finds the digests of what counts with its content. Such things can name each other in a circle, as types do, and then all of a circle have one
// digest together (Tarjan).
type walk struct {
	p       *Program
	digests map[int]string
	index   map[int]int
	low     map[int]int
	stack   []int
	own     map[int][]byte
}

// byName says whether a symbol counts by its name alone, and by which.
func (w *walk) byName(node int) (string, bool) {
	if i, ok := w.p.of[node]; ok && w.p.functions[i].says {
		return w.p.functions[i].label, true
	}
	return "", false
}

// label is the name of a symbol, without what another symbol of the package can change in it.
func (w *walk) label(o *object, i int) string {
	if at, ok := w.p.of[o.first+i]; ok {
		return w.p.functions[at].label
	}
	return unnamed.ReplaceAllString(o.name(i), "$1")
}

// lines calls a function with each place in a symbol that the linker fills in, and with each table beside a function that says what its instructions do
// not: how the values that it was called with are shown, and what it does as it ends.
func (w *walk) lines(o *object, i int, of func(what []byte, r ref)) {
	for all := o.part(blockRelocAt, blockRelocs, i, relocSize); len(all) > 0; all = all[relocSize:] {
		of(all[:15], refAt(all[15:]))
	}
	for all := o.part(blockAuxAt, blockAuxs, i, auxSize); len(all) > 0; all = all[auxSize:] {
		if all[0] == auxTables {
			of(all[:1], refAt(all[1:]))
		}
	}
}

// self is a symbol without what the others come to that it names.
func (w *walk) self(node int) []byte {
	if own, ok := w.own[node]; ok {
		return own
	}
	o, i := w.p.at(node)
	h := sha256.New()
	s := o.symbol(i)
	// Its kind, its size and what its place has to be a multiple of.
	fmt.Fprintf(h, "%q %d %x\n", w.label(o, i), s[10], s[13:])
	h.Write(o.content(i))
	w.lines(o, i, func(what []byte, r ref) {
		to, outside := w.p.find(o, r)
		if to < 0 {
			h.Write(what)
			fmt.Fprintf(h, " outside %q\n", outside)
			return
		}
		if name, is := w.byName(to); is {
			h.Write(what)
			fmt.Fprintf(h, " %q\n", name)
			return
		}
		if of, at := w.p.at(to); !of.isText(at) && strings.Contains(of.name(at), marks) {
			h.Write(what[:min(len(what), 7)])
			fmt.Fprint(h, " ran\n")
			return
		}
		h.Write(what)
		fmt.Fprint(h, " inside\n")
	})
	own := h.Sum(nil)
	w.own[node] = own
	return own
}

// inside are the symbols that one names and that count with their content.
func (w *walk) inside(node int) (all []int) {
	o, i := w.p.at(node)
	w.lines(o, i, func(_ []byte, r ref) {
		to, _ := w.p.find(o, r)
		if to < 0 {
			return
		}
		if _, is := w.byName(to); is {
			return
		}
		if of, at := w.p.at(to); !of.isText(at) && strings.Contains(of.name(at), marks) {
			return
		}
		all = append(all, to)
	})
	return all
}

// text is what a function with a declaration comes to.
func (w *walk) text(node int) string {
	all := []string{string(w.self(node))}
	for _, to := range w.inside(node) {
		if to == node {
			all = append(all, "itself")
			continue
		}
		all = append(all, w.digest(to))
	}
	return digest(all...)
}

// digest is what a symbol comes to that counts with its content.
func (w *walk) digest(node int) string {
	if _, ok := w.digests[node]; !ok {
		w.visit(node)
	}
	return w.digests[node]
}

func (w *walk) visit(node int) {
	w.index[node] = len(w.index)
	w.low[node] = w.index[node]
	w.stack = append(w.stack, node)
	inside := w.inside(node)
	for _, to := range inside {
		if _, done := w.digests[to]; done {
			continue
		}
		if _, seen := w.index[to]; !seen {
			w.visit(to)
			w.low[node] = min(w.low[node], w.low[to])
		} else {
			w.low[node] = min(w.low[node], w.index[to])
		}
	}
	if w.low[node] != w.index[node] {
		return
	}
	from := slices.Index(w.stack, node)
	circle := slices.Clone(w.stack[from:])
	w.stack = w.stack[:from]
	if len(circle) == 1 && !slices.Contains(inside, node) {
		all := []string{string(w.self(node))}
		for _, to := range inside {
			all = append(all, w.digests[to])
		}
		w.digests[node] = digest(all...)
		return
	}
	// Each of them with what it names: of another one of the circle what that one is by itself.
	each, within := make([]string, len(circle)), map[int]bool{}
	for _, one := range circle {
		within[one] = true
	}
	for i, one := range circle {
		all := []string{string(w.self(one))}
		for _, to := range w.inside(one) {
			if within[to] {
				all = append(all, "circle", string(w.self(to)))
			} else {
				all = append(all, w.digests[to])
			}
		}
		each[i] = digest(all...)
	}
	sorted := slices.Sorted(slices.Values(each))
	whole := digest(sorted...)
	for i, one := range circle {
		w.digests[one] = digest(whole, each[i])
	}
}

func digest(parts ...string) string {
	h := sha256.New()
	for _, part := range parts {
		fmt.Fprintf(h, "%d:%s", len(part), part)
	}
	return hex.EncodeToString(h.Sum(nil))
}
