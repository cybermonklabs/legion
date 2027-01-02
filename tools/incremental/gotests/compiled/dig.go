package compiled

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"os"
	"slices"
	"strings"
)

// dig writes, for the comparing script dig.py, what it needs to follow two programs side by side: each symbol that the walk reached, what it is by
// itself and what each of its places leads to as sum takes it; each function of a declaration and what it comes to; each name of which the program
// can have several copies; and each symbol against which a number of Go's own list speaks. A line is its kind, a tab, and for N the node and a tab,
// and then JSON.
func (w *walk) dig(path string, homes [][]string) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	out := bufio.NewWriterSize(f, 1<<20)
	p, v := w.p, w.p.proof
	line := func(kind string, node int, rec any) error {
		data, err := json.Marshal(rec)
		if err != nil {
			return err
		}
		if node >= 0 {
			_, err = fmt.Fprintf(out, "%s\t%d\t%s\n", kind, node, data)
		} else {
			_, err = fmt.Fprintf(out, "%s\t%s\n", kind, data)
		}
		return err
	}
	for i, ids := range homes {
		if len(ids) == 0 {
			continue
		}
		fn := &p.functions[i]
		rec := map[string]any{"n": fn.node, "name": fn.Name, "label": fn.label, "ids": ids}
		if why := v.against[fn.node]; why != nil {
			rec["against"] = why.Error()
		} else if p.elsewhere(fn.node) {
			rec["elsewhere"] = true
		}
		var s sum
		if readable(func() error { s = w.sum(fn.node, nil); return nil }) == nil {
			rec["sum"] = hex.EncodeToString(s[:])
		}
		if err := line("F", -1, rec); err != nil {
			return err
		}
	}
	for node, known := range w.known {
		if known == 0 {
			continue
		}
		rec := map[string]any{}
		if err := readable(func() error { rec = w.digNode(node, known); return nil }); err != nil {
			rec = map[string]any{"unread": err.Error()}
		}
		if err := line("N", node, rec); err != nil {
			return err
		}
	}
	for i := range p.names {
		n := &p.names[i]
		if len(n.copies) < 2 || len(n.more) == 0 && !strings.Contains(n.text, "HashTrieMap[go.shape.interface {},go.shape.interface {}]") {
			continue
		}
		if err := line("M", -1, v.digName(n)); err != nil {
			return err
		}
	}
	for node, why := range v.against {
		if !errors.Is(why, errNamed) {
			continue
		}
		rec := map[string]any{}
		if err := readable(func() error { rec = v.digAgainst(node, why); return nil }); err != nil {
			rec = map[string]any{"node": node, "unread": err.Error()}
		}
		if err := line("A", -1, rec); err != nil {
			return err
		}
	}
	return errors.Join(out.Flush(), f.Close())
}

func short(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:8])
}

// digNode is one symbol as sum takes it.
func (w *walk) digNode(node int, known byte) map[string]any {
	p := w.p
	o, i := p.at(node)
	rec := map[string]any{"pkg": o.pkg, "name": o.name(i), "known": known, "d": hex.EncodeToString(w.digests[node][:]), "at": p.proof.at[node]}
	if known == ran {
		return rec
	}
	if why := p.proof.against[node]; why != nil {
		rec["against"] = why.Error()
		return rec
	}
	if w.digests[node] == p.unproven(node) {
		rec["dropped"] = true
		return rec
	}
	if at := p.of[node]; at > 0 {
		rec["f"], rec["decl"] = p.functions[at-1].label, p.functions[at-1].declared
	}
	if o.fixed(i) {
		rec["fixed"] = true
		return rec
	}
	s, content := o.symbol(i), o.content(i)
	var used []byte
	if at := p.of[node]; at > 0 && p.functions[at-1].declared {
		used = []byte(p.functions[at-1].label)
	} else {
		used = unnumbered(o.called(i))
		if bytes.HasSuffix(used, unnamedValue) {
			used = unnamedValue
		}
	}
	head := append(append(slices.Clone(used), 0, s[10]), s[13:]...)
	head = append(binary.LittleEndian.AppendUint32(head, uint32(len(content))), content...)
	rec["head"], rec["used"], rec["attr"], rec["size"] = short(head), string(used), hex.EncodeToString(append([]byte{s[10]}, s[13:]...)), len(content)
	if len(content) <= 1<<16 {
		rec["c"] = hex.EncodeToString(content)
	} else {
		rec["c#"] = short(content)
	}
	entries := [][]any{}
	for what, r := range o.lines(i) {
		to := o.node(r)
		e := []any{hex.EncodeToString(what)}
		if more := p.others[to]; len(more) > 0 {
			all := []int{}
			for one := range p.to(to) {
				all = append(all, one)
			}
			e = append(e, "m", to, all, w.copies(node, to, more, nil))
		} else {
			switch {
			case to < 0:
				e = append(e, "o", o.calls(r))
			case w.known[to] == ran:
				e = append(e, "r", to)
			case to == node && w.known[to] != done:
				e = append(e, "i")
			case w.known[to] == done:
				e = append(e, "d", to)
			default:
				e = append(e, "c", to)
			}
		}
		entries = append(entries, e)
	}
	rec["e"] = entries
	return rec
}

// digName is a name of which several files have a copy: which one the proof took, which count with it, and what the program has there.
func (v *proof) digName(n *name) map[string]any {
	p := v.p
	rec := map[string]any{"text": n.text, "version": n.version, "at": n.at, "node": n.node, "more": n.more}
	if n.against != nil {
		rec["against"] = n.against.Error()
	}
	copies := []map[string]any{}
	for _, c := range n.copies {
		q, j := p.at(int(c))
		one := map[string]any{"n": c, "pkg": q.pkg, "size": q.size(j), "c#": short(q.content(j)), "own": q.own}
		if n.at != 0 {
			one["fits"] = readable(func() error {
				if !v.fits(int(c), n.at, steps) {
					return errNamed
				}
				return nil
			}) == nil
			one["alike"] = n.node >= 0 && readable(func() error {
				if !v.alike(int(n.node), int(c), steps) {
					return errNamed
				}
				return nil
			}) == nil
			if n.node >= 0 {
				if err := readable(func() error { one["unlike"] = v.unlike(int(n.node), int(c), steps); return nil }); err != nil {
					one["unlike"] = err.Error()
				}
			}
		}
		copies = append(copies, one)
	}
	rec["copies"] = copies
	if n.at != 0 && n.node >= 0 {
		q, j := p.at(int(n.node))
		first, more := v.l.under(n.text, n.version, n.isText(p))
		program := [][2]uint64{}
		for _, one := range append([]stand{first}, more...) {
			program = append(program, [2]uint64{one.at, one.size})
		}
		rec["program"] = program
		size := uint64(q.size(j))
		if code, ok := v.l.bytes(n.at, size); ok {
			if code == nil {
				code = make([]byte, size)
			}
			masked, file := slices.Clone(code), make([]byte, size)
			copy(file, q.content(j))
			for what := range q.places(j) {
				off, width := int(binary.LittleEndian.Uint32(what)), int(what[4])
				for k := off; k < off+width && k < len(masked); k++ {
					masked[k], file[k] = 0, 0
				}
			}
			rec["program#"], rec["masked#"], rec["file#"] = short(code), short(masked), short(file)
		}
	}
	return rec
}

// digAgainst shows, of a symbol that a number of Go's own list speaks against, each such place: the distance that the program has there, and what stands
// where that distance leads from each part of the program from which the linker counts.
func (v *proof) digAgainst(node int, why error) map[string]any {
	p := v.p
	o, i := p.at(node)
	at := v.at[node]
	rec := map[string]any{"node": node, "title": p.title(node), "why": why.Error(), "at": at, "size": o.size(i),
		"text": v.l.text, "types": v.l.types, "typesEnd": v.l.typesEnd, "rodata": v.l.rodata}
	all, numbered := [][]any{}, []map[string]any{}
	for what, r := range o.places(i) {
		off, size, kind := binary.LittleEndian.Uint32(what), int(what[4]), binary.LittleEndian.Uint16(what[5:])
		add := binary.LittleEndian.Uint64(what[7:])
		all = append(all, []any{off, size, kind, add, o.calls(r)})
		if r.pkg != builtin || at == 0 {
			continue
		}
		one := map[string]any{"off": off, "size": size, "kind": kind, "add": add, "builtin": r.i, "known": v.builtins[r.i]}
		code, ok := v.l.bytes(at+uint64(off), uint64(size))
		if ok && code != nil && size == 4 {
			far := uint64(binary.LittleEndian.Uint32(code))
			one["raw"], one["far"] = hex.EncodeToString(code), far
			for _, base := range []struct {
				name string
				at   uint64
			}{{"text", v.l.text}, {"types", v.l.types}, {"rodata", v.l.rodata}} {
				to := base.at + far - add
				one[base.name] = map[string]any{"to": to, "runtime": v.l.runtimes[to], "inTypes": to >= v.l.types && to < v.l.typesEnd,
					"symbol": v.l.around(to), "files": v.standsAt(to), "type": v.l.typeAt(to)}
			}
		}
		numbered = append(numbered, one)
	}
	rec["places"], rec["numbered"] = all, numbered
	return rec
}

// around names the symbol of the program's own list that begins nearest before an address, how far into it that is, and its size.
func (l *linked) around(to uint64) string {
	best, at, size := "", uint64(0), uint64(0)
	for name, one := range l.names {
		if one.at <= to && (one.at > at || one.at == at && (best == "" || name < best)) {
			best, at, size = name, one.at, one.size
		}
	}
	return fmt.Sprintf("%s+%d of %d", best, to-at, size)
}

// standsAt names the symbols of the files that the proof put where an address lies.
func (v *proof) standsAt(to uint64) []string {
	names := []string{}
	for n, at := range v.at {
		if at == 0 || at > to {
			continue
		}
		if q, j := v.p.at(n); to < at+uint64(max(q.size(j), 1)) {
			names = append(names, fmt.Sprintf("%s+%d", v.p.title(n), to-at))
			if len(names) == 8 {
				break
			}
		}
	}
	return names
}

// typeAt reads a type as the runtime does (internal/abi, Type): its kind, and its name, which stands at a distance from the first type.
func (l *linked) typeAt(to uint64) string {
	head, ok := l.bytes(to, 48)
	if !ok || head == nil {
		return "nothing readable"
	}
	kind, flags, str := head[23], head[20], binary.LittleEndian.Uint32(head[40:])
	name, ok := l.bytes(l.types+uint64(str), 3)
	if !ok || name == nil {
		return fmt.Sprintf("kind %d, no name at %d", kind&0x1f, str)
	}
	length, width := uint64(0), 0
	for k := 1; k < 3; k++ {
		length |= uint64(name[k]&0x7f) << (7 * (k - 1))
		width = k
		if name[k]&0x80 == 0 {
			break
		}
	}
	text, ok := l.bytes(l.types+uint64(str)+1+uint64(width), length)
	if !ok || text == nil {
		return fmt.Sprintf("kind %d, name of %d bytes unreadable", kind&0x1f, length)
	}
	if flags&2 != 0 && len(text) > 0 {
		text = text[1:]
	}
	return fmt.Sprintf("kind %d, %q", kind&0x1f, text)
}

// unlike says where two copies first differ in their files as alike looks at them, or nothing where alike finds them alike.
func (v *proof) unlike(x, y, deep int) string {
	if x == y {
		return ""
	}
	o, i := v.p.at(x)
	q, j := v.p.at(y)
	s, r := o.symbol(i), q.symbol(j)
	here := fmt.Sprintf("%s of %s / of %s", o.name(i), o.pkg, q.pkg)
	switch {
	case deep == 0:
		return "no step left at " + here
	case o.fixed(i) || q.fixed(j):
		return "fixed by the version: " + here
	case s[10] != r[10] || !bytes.Equal(s[13:], r[13:]):
		return fmt.Sprintf("kind, size, alignment %x / %x: %s", append([]byte{s[10]}, s[13:]...), append([]byte{r[10]}, r[13:]...), here)
	case !bytes.Equal(o.content(i), q.content(j)):
		a, b := o.content(i), q.content(j)
		k := 0
		for k < len(a) && k < len(b) && a[k] == b[k] {
			k++
		}
		return fmt.Sprintf("content %d / %d bytes, first other byte %d (%x / %x): %s", len(a), len(b), k, a[max(0, k-4):min(len(a), k+12)], b[max(0, k-4):min(len(b), k+12)], here)
	}
	if a, b := unnumbered(o.called(i)), unnumbered(q.called(j)); !bytes.Equal(a, b) && !(bytes.HasSuffix(a, unnamedValue) && bytes.HasSuffix(b, unnamedValue)) {
		return fmt.Sprintf("names %q / %q", a, b)
	}
	next, stop := iter.Pull2(q.lines(j))
	defer stop()
	k := 0
	for what, rr := range o.lines(i) {
		other, ss, ok := next()
		if !ok || !bytes.Equal(what, other) {
			return fmt.Sprintf("line %d %x / %x (%s / %s): %s", k, what, other, o.calls(rr), q.calls(ss), here)
		}
		to, and := o.node(rr), q.node(ss)
		if to < 0 || and < 0 {
			if a, b := v.where(o, rr, 0), v.where(q, ss, 0); (a == 0 || a != b && v.where(o, rr, b) != b && v.where(q, ss, a) != a) && (to >= 0 || and >= 0 || o.calls(rr) != q.calls(ss)) {
				return fmt.Sprintf("line %d leads to %s / %s, at %#x / %#x: %s", k, o.calls(rr), q.calls(ss), a, b, here)
			}
		} else if why := v.unlike(to, and, deep-1); why != "" {
			return fmt.Sprintf("%s line %d (%x) -> %s", o.name(i), k, what, why)
		}
		k++
	}
	if _, _, more := next(); more {
		return "more lines in the second: " + here
	}
	return ""
}
