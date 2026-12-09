package testwait

import (
	"cmp"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"unicode/utf8"
)

// descriptionLimit is the most bytes a give-up line prints of its last reading, descriptionCut
// included, counted as the line prints them: each module's announce writes a newline or a carriage
// return as its two-byte escape (printedSize). The reading is the one part of the line with a
// bound. A reading's slices and maps are printed whole, so one that holds many values, or holds the
// same ones many times, would otherwise make a failure line megabytes long.
const descriptionLimit = 4 << 10

// descriptionCut ends a reading that descriptionLimit cut.
const descriptionCut = "<the reading is cut here, at 4 KiB>"

// Describe is how a give-up prints a wait's last reading: as fmt's %+v prints it at its top level,
// so a pointer to a struct, an array, a slice or a map prints & and what it points to, any other
// pointer its address (<nil> where it is nil), a map prints its entries in the order %+v sorts
// their keys, and a value with a Format, Error or String method prints by it, a nil pointer's
// method among them. Below the top, where %+v prints any pointer as its address, a pointer of an
// exported field prints the basic value it points to (a bool, a number or a string), or prints by
// a Format, Error or String method, as a *time.Time does, <nil> where it is nil, and its address
// otherwise; an element of a slice or a map counts as an exported field's unless an unexported
// field holds that slice or map. Describe reads nothing behind an unexported field: it calls no
// method of the field's value or of anything in it, and follows no pointer in it, so the field
// prints as %+v prints it, a pointer as its address (<nil> where it is nil), and a basic value, a
// struct, a slice or a map the field holds by value as what it holds. Below the top, no struct,
// slice or map behind any pointer is read. Since Describe reads what an exported field's pointer
// points to, a reading that holds such a pointer to a value a goroutine still writes must be a
// snapshot its caller takes. A slice or map met again inside its own printing prints <cycle>.
// Describe's text stays as %+v writes it, and stops with descriptionCut where a give-up line would
// print more than descriptionLimit bytes of it, each newline and carriage return counted as the
// two of its escape.
func Describe(value any) string {
	if value == nil {
		return "<nil>"
	}
	d := describer{path: map[place]bool{}}
	d.top(reflect.ValueOf(value))
	return string(d.out)
}

// describer is one Describe: the text so far, the bytes a give-up line prints of it, whether
// descriptionLimit cut it, and the slices and maps it is printing, so a reading that holds itself
// ends.
type describer struct {
	out     []byte
	printed int
	cut     bool
	path    map[place]bool
}

// place is a slice or a map by its type, its address and, for a slice, its length: a value at the
// same address with another type or length is another value.
type place struct {
	typ     reflect.Type
	address uintptr
	length  int
}

// text adds s to the text, or, where a give-up line would then print more than descriptionLimit
// bytes of it, cuts the text to leave room for descriptionCut, then adds descriptionCut and nothing
// after. The cut keeps as much of s as fits, or, where the text so far leaves no room, drops the
// end of that text. It cuts between whole runes, so never inside a newline's escape, and copies
// each byte it keeps as it is, an invalid UTF-8 byte among them.
func (d *describer) text(s string) {
	if d.cut {
		return
	}
	if len(s) <= descriptionLimit-d.printed {
		if size := printedSize(s); d.printed+size <= descriptionLimit {
			d.out = append(d.out, s...)
			d.printed += size
			return
		}
	}
	keep := descriptionLimit - len(descriptionCut)
	if d.printed > keep {
		for d.printed > keep {
			_, n := utf8.DecodeLastRune(d.out)
			d.printed -= printedSize(string(d.out[len(d.out)-n:]))
			d.out = d.out[:len(d.out)-n]
		}
	} else {
		n := 0
		for n < len(s) {
			_, size := utf8.DecodeRuneInString(s[n:])
			width := printedSize(s[n : n+size])
			if d.printed+width > keep {
				break
			}
			d.printed += width
			n += size
		}
		d.out = append(d.out, s[:n]...)
	}
	d.out = append(d.out, descriptionCut...)
	d.printed += len(descriptionCut)
	d.cut = true
}

// printedSize is how many bytes a give-up line prints of text: each module's announce writes a
// newline or a carriage return as its two-byte escape, and every other byte as it is.
func printedSize(text string) int {
	return len(text) + strings.Count(text, "\n") + strings.Count(text, "\r")
}

// top prints v, the reading itself, as %+v prints the value it is handed. A pointer prints by its
// Format, Error or String method where it has one, a nil one too, so fmt calls a method whose
// receiver may be nil; otherwise it prints <nil> where it is nil, & and what it points to where
// that is a struct, an array, a slice or a map, and its address where it is anything else.
func (d *describer) top(v reflect.Value) {
	if v.Kind() != reflect.Pointer {
		d.value(v, false)
		return
	}
	switch {
	case printsByMethod(v):
		d.text(fmt.Sprintf("%+v", v.Interface()))
	case v.IsNil():
		d.text("<nil>")
	default:
		switch v.Elem().Kind() {
		case reflect.Struct, reflect.Array, reflect.Slice, reflect.Map:
			d.text("&")
			d.value(v.Elem(), false)
		default:
			d.text(fmt.Sprintf("0x%x", v.Pointer()))
		}
	}
}

// value prints v, part of the reading, or the reading itself where it is no pointer (top).
// private stays true below an unexported field, even where reflect clears its restriction on
// interfacing an exported descendant. Such a value prints by no method and follows no pointer.
func (d *describer) value(v reflect.Value, private bool) {
	if d.cut {
		return
	}
	private = private || !v.CanInterface()
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface:
		if v.IsNil() {
			d.text("<nil>")
			return
		}
	}
	if !private && printsByMethod(v) {
		d.text(fmt.Sprintf("%+v", v.Interface()))
		return
	}
	switch v.Kind() {
	case reflect.String:
		d.text(v.String())
	case reflect.Interface:
		d.value(v.Elem(), private)
	case reflect.Pointer:
		if !private && basic(v.Elem().Kind()) {
			d.value(v.Elem(), private)
			return
		}
		d.text(fmt.Sprintf("0x%x", v.Pointer()))
	case reflect.Struct:
		d.text("{")
		for i := range v.NumField() {
			if d.cut {
				return
			}
			if i > 0 {
				d.text(" ")
			}
			d.text(v.Type().Field(i).Name + ":")
			d.value(v.Field(i), private)
		}
		d.text("}")
	case reflect.Array:
		d.elements(v, private)
	case reflect.Slice:
		d.within(v, func() { d.elements(v, private) })
	case reflect.Map:
		d.within(v, func() { d.entries(v, private) })
	// fmt can invoke the underlying methods of a reflect.Value. Give it only native scalars here.
	case reflect.Bool:
		d.text(fmt.Sprintf("%+v", v.Bool()))
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		d.text(fmt.Sprintf("%+v", v.Int()))
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		d.text(fmt.Sprintf("%+v", v.Uint()))
	case reflect.Float32:
		d.text(fmt.Sprintf("%+v", float32(v.Float())))
	case reflect.Float64:
		d.text(fmt.Sprintf("%+v", v.Float()))
	case reflect.Complex64:
		d.text(fmt.Sprintf("%+v", complex64(v.Complex())))
	case reflect.Complex128:
		d.text(fmt.Sprintf("%+v", v.Complex()))
	case reflect.Chan, reflect.Func, reflect.UnsafePointer:
		if v.IsNil() {
			d.text("<nil>")
		} else {
			d.text(fmt.Sprintf("0x%x", v.Pointer()))
		}
	case reflect.Invalid:
		d.text("<invalid reflect.Value>")
	}
}

// elements prints the elements of v, an array or a slice, as %+v prints them.
func (d *describer) elements(v reflect.Value, private bool) {
	d.text("[")
	for i := range v.Len() {
		if d.cut {
			return
		}
		if i > 0 {
			d.text(" ")
		}
		d.value(v.Index(i), private)
	}
	d.text("]")
}

// entries prints the entries of v, a map, as %+v prints them: in the order of their keys.
func (d *describer) entries(v reflect.Value, private bool) {
	d.text("map[")
	if d.cut {
		return
	}
	type entry struct{ key, value reflect.Value }
	entries := make([]entry, 0, v.Len())
	for key, value := range v.Seq2() {
		entries = append(entries, entry{key, value})
	}
	slices.SortStableFunc(entries, func(a, b entry) int { return compareKeys(a.key, b.key) })
	for i, e := range entries {
		if d.cut {
			return
		}
		if i > 0 {
			d.text(" ")
		}
		d.value(e.key, private)
		d.text(":")
		d.value(e.value, private)
	}
	d.text("]")
}

// within prints what print writes for v, a slice or a map, once per path: a slice or map met again
// inside its own printing prints <cycle>. An empty one holds nothing that could lead back to it.
func (d *describer) within(v reflect.Value, print func()) {
	if v.Len() == 0 {
		print()
		return
	}
	at := place{typ: v.Type(), address: v.Pointer()}
	if v.Kind() == reflect.Slice {
		at.length = v.Len()
	}
	if d.path[at] {
		d.text("<cycle>")
		return
	}
	d.path[at] = true
	defer delete(d.path, at)
	print()
}

// printsByMethod reports whether v can print by a Format, Error or String method, as %+v prints it.
// Its caller separately excludes values below an unexported ancestor.
func printsByMethod(v reflect.Value) bool {
	if !v.CanInterface() {
		return false
	}
	typ := v.Type()
	if v.Kind() == reflect.Interface {
		if v.IsNil() {
			return false
		}
		typ = v.Elem().Type()
	}
	return typ.Implements(reflect.TypeFor[fmt.Formatter]()) ||
		typ.Implements(reflect.TypeFor[error]()) ||
		typ.Implements(reflect.TypeFor[fmt.Stringer]())
}

// basic reports whether a value of kind holds no pointer: a bool, a number or a string.
func basic(kind reflect.Kind) bool {
	switch kind {
	case reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
		reflect.Float32, reflect.Float64, reflect.Complex64, reflect.Complex128, reflect.String:
		return true
	default:
		return false
	}
}

// compareKeys orders two keys of one map as %+v orders them (internal/fmtsort): numbers, strings
// and addresses by value, false before true, structs and arrays by their fields or elements in
// turn, and interfaces, a nil one first, by their dynamic type (the address of its descriptor, as
// fmtsort orders them), then their value.
func compareKeys(a, b reflect.Value) int {
	switch a.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return cmp.Compare(a.Int(), b.Int())
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return cmp.Compare(a.Uint(), b.Uint())
	case reflect.String:
		return cmp.Compare(a.String(), b.String())
	case reflect.Float32, reflect.Float64:
		return cmp.Compare(a.Float(), b.Float())
	case reflect.Complex64, reflect.Complex128:
		if c := cmp.Compare(real(a.Complex()), real(b.Complex())); c != 0 {
			return c
		}
		return cmp.Compare(imag(a.Complex()), imag(b.Complex()))
	case reflect.Bool:
		switch {
		case a.Bool() == b.Bool():
			return 0
		case a.Bool():
			return 1
		default:
			return -1
		}
	case reflect.Pointer, reflect.UnsafePointer, reflect.Chan:
		return cmp.Compare(a.Pointer(), b.Pointer())
	case reflect.Struct:
		for i := range a.NumField() {
			if c := compareKeys(a.Field(i), b.Field(i)); c != 0 {
				return c
			}
		}
		return 0
	case reflect.Array:
		for i := range a.Len() {
			if c := compareKeys(a.Index(i), b.Index(i)); c != 0 {
				return c
			}
		}
		return 0
	case reflect.Interface:
		switch {
		case a.IsNil() && b.IsNil():
			return 0
		case a.IsNil():
			return -1
		case b.IsNil():
			return 1
		}
		if c := cmp.Compare(reflect.ValueOf(a.Elem().Type()).Pointer(), reflect.ValueOf(b.Elem().Type()).Pointer()); c != 0 {
			return c
		}
		return compareKeys(a.Elem(), b.Elem())
	default:
		return 0
	}
}
