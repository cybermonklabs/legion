package compiled

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// proof holds what the compiler's files say against the program that the linker made of them.
//
// A function that stands in the program is found there by its name. Its bytes have to be those of the file, and each place in it that the linker filled
// in has to lead to where the thing stands that this package takes for it. What has no name in the program, as a type or a text has none, is known by
// its content, and by the places in that. So a symbol that was looked up in the wrong file, or a copy that is not the one in the program, is found out
// here. It counts as changed then, in each new program.
type proof struct {
	p *Program
	l *linked
	// whole says to look at all that outside packages have for themselves too. Else it is enough that it is there: what it names is fixed by its version.
	whole bool
	// at is where each symbol stands in the program, or 0.
	at []uint64
	// waits are those of which that is known and nothing else yet.
	waits []int32
	// against says of a symbol what speaks against it.
	against map[int]error
	// later are functions that more than one place of the program can hold, as where the compiler put the code of a function in place of two calls and so has
	// two functions of one name in it. What calls them says which is which. Then taken has the places that are known, and the rest gets what is left.
	later []int
	taken map[uint64]bool
	// tried are answers of fits.
	tried map[try]bool
	// builtins are where the functions stand that the compiler calls by a number, and numbers are these numbers by place.
	builtins map[uint32]uint64
	numbers  map[uint64]uint32
	// known says which lines of the program's table of functions stand for a function of these files.
	known []bool
	// What was compared: symbols that are instructions, other ones with a name in the program, and those without one, their bytes, places that the linker
	// filled in, and tables beside functions.
	Functions, Named, Unnamed, Bytes, Places, Tables int
}

var (
	errNoName    = errors.New("the program has nothing by its name")
	errNamed     = errors.New("something with another name stands there in the program")
	errElsewhere = errors.New("the program has it in another place")
	errSize      = errors.New("the program has it in another size")
	errBytes     = errors.New("the program has other bytes there")
	errOutside   = errors.New("no part of the program is there")
	errCopies    = errors.New("no file has the copy that stands in the program")
	errNoPlace   = errors.New("it is no place that the linker fills in")
	errUnknown   = errors.New("nothing here reads such a place")
	errNowhere   = errors.New("it leads to nothing that stands in a file")
	errLeftOut   = errors.New("the program has it, and the place says that it does not")
	errNoTable   = errors.New("the program has no such table beside the function")
	errNoLine    = errors.New("the program's table of functions does not have it")
	errUnread    = errors.New("its file does not have it")
	errLine      = errors.New("the program's table of functions has it under another name, file or line")
)

// The kinds of places (cmd/internal/objabi, RelocType) that stand in code and data for these two processors.
const (
	toAddress     = 1
	toAddressARM  = 3
	toDistance    = 5
	toSize        = 6
	toCall        = 7
	toCallARM     = 9
	toNear        = 14
	toThread      = 15
	toMethod      = 26
	toTable       = 29
	toThreadARM   = 32
	toNearARM     = 36
	toNearARMLast = 40
	// weak places do not keep in the program what they name.
	weak = 1 << 15
)

// prove looks for all functions of the project's own files in the program, and for what each package does at its start, and for all that those name.
// Where whole is true it does so with every function of every file.
func (p *Program) prove(l *linked, whole bool) *proof {
	v := &proof{p: p, l: l, whole: whole, at: make([]uint64, len(p.of)), against: map[int]error{}, tried: map[try]bool{}, builtins: map[uint32]uint64{}, numbers: map[uint64]uint32{}, known: make([]bool, l.functions.number)}
	for _, o := range p.objects {
		if !o.own && !whole {
			continue
		}
		for i := range o.defined() {
			if o.isText(i) || bytes.HasSuffix(o.called(i), startTask) {
				if err := readable(func() error { return v.find(o, i) }); err != nil {
					v.against[o.first+i] = err
				}
			}
		}
		v.follow()
	}
	if len(v.later) == 0 {
		return v
	}
	// Which places are taken already, of those that such functions can have: they are few, and the symbols that stand somewhere are many.
	can := map[uint64]bool{}
	for _, n := range v.later {
		o, i := p.at(n)
		first, more := v.l.under(o.name(i), o.version(i), o.isText(i))
		can[first.at] = true
		for _, one := range more {
			can[one.at] = true
		}
	}
	v.taken = map[uint64]bool{}
	for _, at := range v.at {
		if (at != 0 || can[0]) && can[at] {
			v.taken[at] = true
		}
	}
	for _, n := range v.later {
		if err := readable(func() error { return v.find(p.at(n)) }); err != nil {
			v.against[n] = err
		}
		v.follow()
	}
	return v
}

// follow checks all that is known to stand somewhere, and so comes to know where more stands.
func (v *proof) follow() {
	for len(v.waits) > 0 {
		n := int(v.waits[len(v.waits)-1])
		v.waits = v.waits[:len(v.waits)-1]
		if err := readable(func() error { return v.check(n) }); err != nil {
			v.against[n] = err
		}
	}
}

// readable turns into an error that a file does not have what was looked for in it.
func readable(look func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%w: %v", errUnread, r)
		}
	}()
	return look()
}

// find looks for a symbol by its name, and says what speaks against it at once. The linker leaves out a function that nothing calls, as where the
// compiler put its code in place of each call.
func (v *proof) find(o *object, i int) error {
	n := o.first + i
	first, more := v.l.under(o.name(i), o.version(i), o.isText(i))
	if first.at == 0 || v.at[n] != 0 {
		return nil
	}
	if name := o.entry(i); name != nil {
		return v.copyAt(name, first.at, false)
	}
	// Functions that the compiler names by their content can differ and have one name, such as those that it makes for a defer in a generic function.
	several := len(more) > 0 || o.hashed(i)
	var can []uint64
	for _, one := range append([]stand{first}, more...) {
		if !several || one.size == uint64(o.size(i)) && v.fits(n, one.at, steps) {
			can = append(can, one.at)
		}
	}
	switch {
	case len(can) == 0:
		// The program has others by that name and not this one. Where it does have it, it is a stranger (strangers).
		return nil
	case len(can) > 1 && v.taken == nil:
		v.later = append(v.later, n)
		return nil
	}
	at := can[max(slices.IndexFunc(can, func(at uint64) bool { return !v.taken[at] }), 0)]
	if v.taken != nil {
		v.taken[at] = true
	}
	return v.stands(n, at, false)
}

// named says whether something stands at an address under a symbol's name, in its size.
func (v *proof) named(o *object, i int, at uint64) error {
	first, more := v.l.under(o.name(i), o.version(i), o.isText(i))
	if first.at == 0 {
		return errNoName
	}
	for _, one := range append([]stand{first}, more...) {
		if one.at == at {
			if one.size != uint64(o.size(i)) && !v.byC(o, i, at) {
				return errSize
			}
			return nil
		}
	}
	return errNamed
}

// unnamed says that the program has no name for a symbol (cmd/link/internal/ld/symtab.go, symtab): what has its name from its content, what one file keeps
// to itself, types, and counters.
func (o *object) unnamed(i int) bool {
	if o.isText(i) {
		return false
	}
	name := o.called(i)
	return o.hashed(i) || o.version(i) == staticABI || o.symbol(i)[12]&isItab != 0 || o.kind(i) == counterKind ||
		bytes.HasPrefix(name, []byte("type:")) || bytes.HasPrefix(name, []byte("go:string.")) || bytes.HasPrefix(name, []byte("runtime.gcbits.")) ||
		bytes.HasSuffix(name, []byte("\u00b7f"))
}

// isItab is the flag of what the compiler makes for a type that is used by way of an interface.
const isItab = 2

// same compares a symbol with what stands at an address, without the places that the linker fills in.
func (v *proof) same(o *object, i int, at uint64) error {
	size, content := int(o.size(i)), o.content(i)
	code, ok := v.l.bytes(at, uint64(size))
	if !ok || len(content) > size {
		return errOutside
	}
	if code == nil {
		if len(bytes.TrimLeft(content, "\x00")) > 0 {
			return errBytes
		}
		return nil
	}
	from := 0
	for what := range o.places(i) {
		off, size := int(binary.LittleEndian.Uint32(what)), int(what[4])
		if size == 0 || off+size <= from {
			continue
		}
		if off > from && !bytes.Equal(content[from:off], code[from:off]) {
			return errBytes
		}
		if v.l.arm {
			for at := off; at+4 <= off+size; at += 4 {
				if fixed := fixedARM(binary.LittleEndian.Uint16(what[5:]), at-off); (binary.LittleEndian.Uint32(content[at:])^binary.LittleEndian.Uint32(code[at:]))&fixed != 0 {
					return errBytes
				}
			}
		}
		from = off + size
	}
	// The file leaves out zeros at the end.
	if behind := max(from, len(content)); from < len(content) && !bytes.Equal(content[from:], code[from:len(content)]) || len(bytes.TrimLeft(code[behind:], "\x00")) > 0 {
		return errBytes
	}
	return nil
}

// fits says whether a copy of a symbol is the one at an address, as far as its own bytes say it, the names of what it leads to, and the bytes of what has
// its name from its content, so many steps deep. Two copies can differ there alone. It notes nothing.
func (v *proof) fits(n int, at uint64, deep int) bool {
	o, i := v.p.at(n)
	if v.same(o, i, at) != nil {
		return false
	}
	for what, r := range o.places(i) {
		to, known, err := v.leads(o, what, r, at)
		if err != nil {
			return false
		}
		if known || r.pkg == builtin {
			continue
		}
		if name := o.byName(r); name != nil {
			first, _ := v.l.under(name.text, name.version, name.isText(v.p))
			if name.at != 0 && name.at != to || name.at == 0 && first.at != 0 && first.at != to {
				return false
			}
			continue
		}
		next := o.node(r)
		if next < 0 {
			continue
		}
		if was := v.at[next]; was != 0 {
			if was != to {
				return false
			}
			continue
		}
		q, j := v.p.at(next)
		if !q.unnamed(j) && v.named(q, j, to) != nil || (q.unnamed(j) || q.hashed(j)) && deep > 0 && !v.fitsAgain(next, to, deep-1) {
			return false
		}
	}
	return !o.isText(i) || v.fitTables(o, i, at, deep)
}

// alike says whether two copies are the same in their files, so that it does not matter which one the program has.
func (v *proof) alike(x, y, deep int) bool {
	if x == y {
		return true
	}
	o, i := v.p.at(x)
	q, j := v.p.at(y)
	if s, r := o.symbol(i), q.symbol(j); deep == 0 || o.fixed(i) || q.fixed(j) || s[10] != r[10] || !bytes.Equal(s[13:], r[13:]) || !bytes.Equal(o.content(i), q.content(j)) {
		return false
	}
	if a, b := unnumbered(o.called(i)), unnumbered(q.called(j)); !bytes.Equal(a, b) && !(bytes.HasSuffix(a, unnamedValue) && bytes.HasSuffix(b, unnamedValue)) {
		return false
	}
	next := q.cursor(j)
	for what, r := range o.lines(i) {
		other, s, ok := next.line()
		if !ok || !bytes.Equal(what, other) {
			return false
		}
		to, and := o.node(r), q.node(s)
		if to < 0 || and < 0 {
			// One package can call a function of runtime by its number and another one by its name. Then it is the same if it stands at the same place.
			if a, b := v.where(o, r, 0), v.where(q, s, 0); (a == 0 || a != b && v.where(o, r, b) != b && v.where(q, s, a) != a) && (to >= 0 || and >= 0 || o.calls(r) != q.calls(s)) {
				return false
			}
			continue
		}
		if !v.alike(to, and, deep-1) {
			return false
		}
	}
	_, _, more := next.line()
	return !more
}

// where says at which place of the program that stands which a symbol names, or 0. It can be that nothing but a number led there so far. Then its name says
// it, or for what has no name in the program whether it can be what stands at a place.
func (v *proof) where(o *object, r ref, at uint64) uint64 {
	if r.pkg == builtin {
		return v.builtins[r.i]
	}
	n := o.node(r)
	if n < 0 {
		return 0
	}
	if v.at[n] != 0 {
		return v.at[n]
	}
	q, i := v.p.at(n)
	if !q.unnamed(i) {
		if first, more := v.l.under(q.name(i), q.version(i), q.isText(i)); len(more) == 0 {
			return first.at
		}
		return 0
	}
	if at != 0 && v.fits(n, at, 1) {
		return at
	}
	return 0
}

// try is a question to fits.
type try struct {
	n    int
	at   uint64
	deep int
}

// fitsAgain remembers the answers. A no stays one. A yes can become a no when more is known: then something speaks against what was taken, and it counts as
// changed.
func (v *proof) fitsAgain(n int, at uint64, deep int) bool {
	was, is := v.tried[try{n, at, deep}]
	if !is {
		was = v.fits(n, at, deep)
		v.tried[try{n, at, deep}] = was
	}
	return was
}

// fitTables says the same of what stands beside a function.
func (v *proof) fitTables(o *object, i int, at uint64, deep int) bool {
	f, _, ok := v.l.functions.at(at)
	if !ok {
		return false
	}
	k := -1
	for what, r := range o.lines(i) {
		if len(what) != 1 {
			continue
		}
		k++
		far, is := f.table(k)
		if next := o.node(r); r.pkg != 0 && is && next >= 0 && deep > 0 {
			if q, j := v.p.at(next); v.same(q, j, v.l.tables+uint64(far)) != nil {
				return false
			}
		}
	}
	return true
}

// hashed says that a symbol has its name from its content, or that its content tells it from others of its name.
func (o *object) hashed(i int) bool { return i >= o.starts[1] && i < o.starts[3] }

// steps is how deep two copies are looked at to tell them apart.
const steps = 6

// copyAt notes where the thing stands that a name means, and which file has the copy of it that the program has. Each package that needs such a thing
// can make one for itself, and the copies can differ, as where one package puts the code of a call in its place and another does not.
func (v *proof) copyAt(name *name, at uint64, table bool) error {
	if name.at != 0 {
		if name.at != at {
			return errElsewhere
		}
		return name.against
	}
	name.at = at
	if len(name.copies) == 0 {
		// The linker makes it, or the C compiler.
		first, more := v.l.under(name.text, name.version, name.isText(v.p))
		if first.at != at && !slices.ContainsFunc(more, func(one stand) bool { return one.at == at }) {
			name.against = errNamed
		}
		return name.against
	}
	for _, n := range name.copies {
		if len(name.copies) > 1 && !v.fits(int(n), at, steps) {
			continue
		}
		name.node = n
		name.against = v.stands(int(n), at, table)
		return name.against
	}
	name.against = errCopies
	return errCopies
}

// several finds the copies that count together, because the program does not show which one it has. All is known now that can be, and nothing new
// becomes known here. So each name is looked at by itself, on all threads, each with answers of its own, and what came of it is taken in the order of the
// names.
func (v *proof) several() {
	v.p.others = map[int][]int32{}
	clear(v.tried)
	var todo []int
	for i := range v.p.names {
		if n := &v.p.names[i]; n.at != 0 && n.against == nil && len(n.copies) >= 2 {
			todo = append(todo, i)
		}
	}
	failed := make([][]error, len(todo))
	each(len(todo), func(k int) {
		n, alone := &v.p.names[todo[k]], *v
		alone.tried = map[try]bool{}
		failed[k] = make([]error, len(n.copies))
		for c, other := range n.copies {
			if other == n.node {
				continue
			}
			failed[k][c] = readable(func() error {
				if !alone.alike(int(n.node), int(other), steps) && alone.fits(int(other), n.at, steps) {
					n.more = append(n.more, other)
				}
				return nil
			})
		}
	})
	for k, i := range todo {
		n := &v.p.names[i]
		for c, err := range failed[k] {
			if err != nil {
				v.against[int(n.copies[c])], v.against[int(n.node)] = err, err
			}
		}
		if len(n.more) > 0 {
			v.p.others[int(n.node)] = n.more
		}
	}
}

// stands notes where a symbol stands, and says what speaks against that at once.
func (v *proof) stands(n int, at uint64, table bool) error {
	if was := v.at[n]; was != 0 {
		if was != at {
			return errElsewhere
		}
		return nil
	}
	if o, i := v.p.at(n); !table && !o.unnamed(i) {
		if err := v.named(o, i, at); err != nil {
			return err
		}
		if !o.isText(i) {
			v.Named++
		}
	} else {
		// Where a C linker made the program it does have the names of counters.
		if o.kind(i) == counterKind {
			if err := v.named(o, i, at); err != nil && !errors.Is(err, errNoName) {
				return err
			}
		}
		v.Unnamed++
	}
	v.at[n] = at
	v.waits = append(v.waits, int32(n))
	return nil
}

// check looks at all of a symbol of which it is known where it stands.
func (v *proof) check(n int) error {
	o, i := v.p.at(n)
	at := v.at[n]
	if !v.whole && o.pkg == "runtime" && filledIn[o.name(i)] {
		return nil
	}
	if v.byC(o, i, at) {
		return nil
	}
	if err := v.same(o, i, at); err != nil && !(o.fixed(i) && len(o.content(i)) == 0 && v.filled(o, i, at)) {
		return fmt.Errorf("%w%s", err, v.differs(o, i, at))
	}
	v.Bytes += int(o.size(i))
	if o.fixed(i) && !v.whole {
		return nil
	}
	tables := 0
	for what, r := range o.lines(i) {
		var err error
		if len(what) == 1 {
			err = v.table(o, r, at, tables)
			tables++
		} else {
			err = v.place(o, what, r, at)
		}
		if err != nil {
			if len(what) == 1 {
				return fmt.Errorf("table %d beside it: %w", tables-1, err)
			}
			return fmt.Errorf("byte %d, which leads to %s: %w", binary.LittleEndian.Uint32(what), o.calls(r), err)
		}
	}
	if o.isText(i) {
		v.Functions++
		return v.line(o, i, n)
	}
	return nil
}

// filled says whether an assembler's file gives the content to what an outside package only declares: the linker takes the one with content.
func (v *proof) filled(o *object, i int, at uint64) bool {
	for _, q := range v.p.objects {
		if q == o || q.pkg != o.pkg {
			continue
		}
		for j := range q.defined() {
			if len(q.content(j)) > 0 && q.size(j) == o.size(i) && q.name(j) == o.name(i) && v.same(q, j, at) == nil {
				return true
			}
		}
	}
	return false
}

// bothWays finds the functions that the files have for both ways of calling.
func (p *Program) bothWays() map[string]bool {
	both := map[string]bool{}
	for _, o := range p.objects {
		for i := range o.defined() {
			if o.isText(i) && o.version(i) == 0 {
				both[strings.ReplaceAll(o.name(i), "\u00b7", ".")] = false
			}
		}
	}
	for i := range p.names {
		if n := &p.names[i]; n.version == 0 && len(n.copies) == 0 {
			both[strings.ReplaceAll(n.text, "\u00b7", ".")] = false
		}
	}
	for _, o := range p.objects {
		for i := range o.defined() {
			if !o.isText(i) || o.version(i) != 1 {
				continue
			}
			if _, is := both[string(o.called(i))]; is {
				both[string(o.called(i))] = true
			}
		}
	}
	return both
}

// filledIn are variables of Go's package runtime that the linker writes: which version of Go it is, and where the parts of the program stand. They count by
// their names. The version of Go counts for the whole program, and where something stands is nothing that a test can have from its own code.
var filledIn = map[string]bool{"runtime.buildVersion": true, "runtime.firstmoduledata": true}

// differs shows a person where a symbol has another byte than the program.
func (v *proof) differs(o *object, i int, at uint64) string {
	content := o.content(i)
	code, ok := v.l.bytes(at, uint64(o.size(i)))
	if !ok || code == nil {
		return fmt.Sprintf(" (%d bytes at %#x)", o.size(i), at)
	}
	for k := range code {
		in := false
		for what := range o.places(i) {
			off := int(binary.LittleEndian.Uint32(what))
			in = in || k >= off && k < off+int(what[4])
		}
		if was := byteAt(content, k); !in && was != code[k] {
			return fmt.Sprintf(" (byte %d of %d at %#x is %#x and not %#x)", k, len(code), at, code[k], was)
		}
	}
	return ""
}

func byteAt(content []byte, k int) byte {
	if k < len(content) {
		return content[k]
	}
	return 0
}

// place says whether a place in a symbol leads to what the file names there.
func (v *proof) place(o *object, what []byte, r ref, at uint64) error {
	v.Places++
	to, known, err := v.leads(o, what, r, at)
	if err != nil || known {
		return err
	}
	return v.means(o, r, to, false)
}

// means says whether an address is where the thing stands that a file names.
func (v *proof) means(o *object, r ref, at uint64, table bool) error {
	switch r.pkg {
	case 0:
		return errNowhere
	case builtin:
		// The version of Go fixes which function of its package runtime, or which type that is part of the language, has which number. So the number counts, and
		// nothing is looked up. Two numbers never stand for one of them.
		if was, is := v.builtins[r.i]; is && was != at {
			return errElsewhere
		}
		if was, is := v.numbers[at]; is && was != r.i {
			return errNamed
		}
		if !v.l.runtimes[at] && (at < v.l.types || at >= v.l.typesEnd) {
			return errNamed
		}
		v.builtins[r.i], v.numbers[at] = at, r.i
		return nil
	case none:
		if name := o.byName(r); name != nil {
			return v.copyAt(name, at, table)
		}
	}
	n := o.node(r)
	if n < 0 {
		return errNowhere
	}
	return v.stands(n, at, table)
}

// leads gives the address to which a place leads. What is known already leads nowhere, as the linker writes it where nothing else uses what the place names.
func (v *proof) leads(o *object, what []byte, r ref, at uint64) (to uint64, known bool, err error) {
	off, size, kind := binary.LittleEndian.Uint32(what), int(what[4]), binary.LittleEndian.Uint16(what[5:])
	add := binary.LittleEndian.Uint64(what[7:])
	if size == 0 {
		return 0, false, errNoPlace
	}
	here := at + uint64(off)
	code, ok := v.l.bytes(here, uint64(size))
	if !ok || code == nil {
		return 0, false, errOutside
	}
	loose := kind&weak != 0
	switch kind &^= weak; {
	case kind == toAddress && size == 8:
		to = binary.LittleEndian.Uint64(code) - add
		return to, loose && to == v.l.absent, nil
	case kind == toAddress && size == 4:
		return uint64(binary.LittleEndian.Uint32(code)) - add, false, nil
	case (kind == toCall || kind == toNear || kind == toTable) && size == 4 && !v.l.arm:
		to = here + 4 + uint64(int64(int32(binary.LittleEndian.Uint32(code)))) - add
		return to, loose && kind == toCall && to == v.l.nothing, nil
	case (kind == toDistance || kind == toMethod) && size == 4:
		far := binary.LittleEndian.Uint32(code)
		if kind == toMethod && far == 1<<32-1 || loose && far == 0 {
			if v.has(o, r) {
				return 0, false, errLeftOut
			}
			return 0, true, nil
		}
		return v.begins(o, r) + uint64(far) - add, false, nil
	case kind == toSize && size <= 8:
		n := o.node(r)
		if n < 0 {
			return 0, false, errNowhere
		}
		var all [8]byte
		copy(all[:], code)
		if q, j := v.p.at(n); binary.LittleEndian.Uint64(all[:]) != uint64(q.size(j))+add {
			return 0, false, errSize
		}
		return 0, true, nil
	case kind == toThread && size == 4 && !v.l.arm:
		// What each thread has for itself: Go has one such thing.
		if int64(int32(binary.LittleEndian.Uint32(code)))-int64(add) != v.l.thread || v.l.thread == 0 || r != (ref{}) && !threadLocal(o.calls(r)) {
			return 0, false, errElsewhere
		}
		return 0, true, nil
	case kind == toThreadARM && size == 4:
		if int64(binary.LittleEndian.Uint32(code)>>5&0xffff) != v.l.thread || v.l.thread == 0 || r != (ref{}) && !threadLocal(o.calls(r)) {
			return 0, false, errElsewhere
		}
		return 0, true, nil
	case kind == toCallARM && size == 4:
		to = here + uint64(int64(int32(binary.LittleEndian.Uint32(code)<<6))>>4) - add
		return to, loose && to == v.l.nothing, nil
	case (kind == toAddressARM || kind >= toNearARM && kind <= toNearARMLast) && size == 8:
		page, rest := binary.LittleEndian.Uint32(code), binary.LittleEndian.Uint32(code[4:])
		far := int64(int32((page>>5&0x7ffff<<2|page>>29&3)<<11)) >> 11
		low := uint64(rest >> 10 & 0xfff)
		if kind > toNearARM+1 {
			low <<= kind - toNearARM - 1
		}
		return here&^0xfff + uint64(far<<12) + low - add, false, nil
	}
	return 0, false, fmt.Errorf("%w: kind %d, %d bytes", errUnknown, kind, size)
}

// fixedARM gives the bits of an instruction that the linker leaves as they are. A place is one instruction, or two that make an address together.
func fixedARM(kind uint16, at int) uint32 {
	switch kind &^= weak; {
	case kind == toCallARM:
		return 0xfc000000
	case kind == toThreadARM:
		return 0xffe0001f
	case kind == toAddressARM || kind >= toNearARM && kind <= toNearARMLast:
		if at == 0 {
			return 0x9f00001f
		}
		return 0xffc003ff
	}
	return 0
}

func threadLocal(name string) bool {
	return name == "runtime.tlsg" || name == "runtime.tls_g"
}

// begins gives the address from which the linker counts the distance to a symbol.
func (v *proof) begins(o *object, r ref) uint64 {
	text := false
	if n := o.node(r); n >= 0 {
		q, j := v.p.at(n)
		text = q.isText(j)
		if q.symbol(j)[12]&isItab != 0 {
			return v.l.types
		}
	}
	switch {
	case text:
		return v.l.text
	case r.pkg == builtin, bytes.HasPrefix(o.nameOf(r), []byte("type:")):
		// Of what the version of Go has a number for, only types are reached by a distance: the type of a method, such as func(error) string.
		return v.l.types
	}
	return v.l.rodata
}

// byC says whether a symbol is the name that a package of Go has for a function of C: a variable with nothing in it, and the linker takes the function
// for it, as with those of the race detector.
func (v *proof) byC(o *object, i int, at uint64) bool {
	return !o.isText(i) && o.fixed(i) && len(o.content(i)) == 0 && at >= v.l.text && at < v.l.textEnd
}

// has says whether the program has what a place names, where its name or an earlier place says so.
func (v *proof) has(o *object, r ref) bool {
	n := o.node(r)
	if n < 0 {
		return false
	}
	if v.at[n] != 0 {
		return true
	}
	q, j := v.p.at(n)
	first, _ := v.l.under(q.name(j), q.version(j), q.isText(j))
	return !q.unnamed(j) && first.at != 0
}

// table says whether the program has a table beside a function that the file names there.
func (v *proof) table(o *object, r ref, at uint64, i int) error {
	v.Tables++
	f, _, ok := v.l.functions.at(at)
	if !ok {
		return errNoLine
	}
	far, is := f.table(i)
	n := o.node(r)
	switch {
	case r.pkg == 0:
		if is && i != allCalls {
			return errNowhere
		}
		return nil
	case !is:
		// What an assembler's file says of the values that it was called with, where it says nothing (cmd/link/internal/ld, ignoreFuncData).
		if n < 0 {
			return nil
		}
		if q, j := v.p.at(n); len(q.content(j)) == 0 {
			return nil
		}
		return errNoTable
	}
	return v.means(o, r, v.l.tables+uint64(far), true)
}

// line says whether the program's table of functions has a function as the file describes it: under its name, and where it begins in which source.
func (v *proof) line(o *object, i, n int) error {
	f, number, ok := v.l.functions.at(v.at[n])
	if !ok {
		return errNoLine
	}
	v.known[number] = true
	if !bytes.Equal(f.name(), o.called(i)) {
		return fmt.Errorf("%w: it is called %s", errLine, f.name())
	}
	of := v.p.of[n]
	if of == 0 {
		return nil
	}
	said := &v.p.functions[of-1]
	if f.begins() != said.Line {
		return fmt.Errorf("%w: it begins in line %d and not in line %d", errLine, f.begins(), said.Line)
	}
	if v.p.generated(said) {
		// It gives a package its first values, and no declaration is looked up for it. It can consist of other functions' code alone.
		return nil
	}
	for _, file := range said.Files {
		if !f.inFile(file) {
			return fmt.Errorf("%w: it comes from %q and not from %s", errLine, f.source(), file)
		}
	}
	if !slices.Contains(said.Files, wraps) {
		return nil
	}
	calls, _ := f.table(allCalls)
	for k, node := range said.inlined {
		one, ok := v.l.bytes(v.l.tables+uint64(calls)+uint64(callSize*said.numbers[k]), callSize)
		if q, j := v.p.at(node); !ok || one == nil || !bytes.Equal(until0(v.l.functions.names[binary.LittleEndian.Uint32(one[4:]):]), q.called(j)) {
			return errLine
		}
	}
	return nil
}

// strangers are functions in the program that bear the name of a package and stand in none of its files.
func (v *proof) strangers(own func(pkg string) bool) (names []string) {
	unproven := map[string]bool{}
	for n := range v.against {
		if of := v.p.of[n]; of > 0 {
			unproven[v.p.functions[of-1].Name] = true
		}
	}
	for i, known := range v.known {
		if known {
			continue
		}
		name := string(v.l.functions.line(i).name())
		if unproven[name] {
			continue
		}
		pkg, _, _ := strings.Cut(name, "[")
		at := strings.LastIndexByte(pkg, '/') + 1
		dot := strings.IndexByte(pkg[at:], '.')
		if dot < 0 {
			continue
		}
		if own(strings.ReplaceAll(pkg[:at+dot], "%2e", ".")) {
			names = append(names, name)
		}
	}
	return names
}
