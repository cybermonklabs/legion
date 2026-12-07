package testwait

import (
	"cmp"
	"fmt"
	"reflect"
	"slices"
	"unicode/utf8"
	"unsafe"
)

// descriptionLimit is the most bytes a give-up prints of its last reading, descriptionCut
// included. A reading's slices and maps are printed whole, so one that holds many values, or
// holds the same ones many times, would otherwise make a failure line megabytes long.
const descriptionLimit = 4 << 10

// descriptionCut ends a reading that descriptionLimit cut.
const descriptionCut = "<the reading is cut here, at 4 KiB>"

// Describe is how a give-up prints a wait's last reading: as fmt's %+v prints it at its top level,
// so a pointer to a struct, an array, a slice or a map prints & and what it points to, a map
// prints its entries in the order %+v sorts their keys, and a value with a Format, Error or String
// method prints by it. Below the top, where %+v prints any pointer as its address, a pointer
// prints what it points to where that is a basic value (a bool, a number or a string) or a value
// with a Format, Error or String method, such as a *time.Time, and <nil> where it is nil; any other
// pointer prints as its address, as %+v prints it, so a give-up reads no struct, slice or map
// behind a pointer that the code under test may still write. A method of an unexported field is
// called as one of an exported field is. A slice or map met again inside its own printing prints
// <cycle>, and the text stops at descriptionLimit with descriptionCut.
func Describe(value any) string {
	if value == nil {
		return "<nil>"
	}
	root := reflect.New(reflect.TypeOf(value)).Elem()
	root.Set(reflect.ValueOf(value))
	d := describer{path: map[place]bool{}}
	d.top(root)
	return string(d.out)
}

// describer is one Describe: the text so far, whether descriptionLimit cut it, and the slices and
// maps it is printing, so a reading that holds itself ends.
type describer struct {
	out  []byte
	cut  bool
	path map[place]bool
}

// place is a slice or a map by its type, its address and, for a slice, its length: a value at the
// same address with another type or length is another value.
type place struct {
	typ     reflect.Type
	address uintptr
	length  int
}

// text adds s to the text, or, where s would take it past descriptionLimit, as much of s as leaves
// room for descriptionCut, in whole runes, then descriptionCut, and nothing after.
func (d *describer) text(s string) {
	if d.cut {
		return
	}
	if len(d.out)+len(s) <= descriptionLimit {
		d.out = append(d.out, s...)
		return
	}
	keep := descriptionLimit - len(descriptionCut)
	if len(d.out) > keep {
		for keep > 0 && !utf8.RuneStart(d.out[keep]) {
			keep--
		}
		d.out = d.out[:keep]
	} else {
		n := keep - len(d.out)
		for n > 0 && !utf8.RuneStart(s[n]) {
			n--
		}
		d.out = append(d.out, s[:n]...)
	}
	d.out = append(d.out, descriptionCut...)
	d.cut = true
}

// top prints v, the reading itself, as %+v prints the value it is handed.
func (d *describer) top(v reflect.Value) {
	if v.Kind() == reflect.Pointer && !v.IsNil() && !printsByMethod(v) {
		switch v.Elem().Kind() {
		case reflect.Struct, reflect.Array, reflect.Slice, reflect.Map:
			d.text("&")
			d.value(v.Elem())
			return
		}
	}
	d.value(v)
}

// value prints v, part of the reading or the reading itself where top leaves it to value.
func (d *describer) value(v reflect.Value) {
	if d.cut {
		return
	}
	v = readable(v)
	switch v.Kind() {
	case reflect.Invalid:
		d.text("<nil>")
		return
	case reflect.Pointer, reflect.Interface:
		if v.IsNil() {
			d.text("<nil>")
			return
		}
	}
	if printsByMethod(v) {
		d.text(fmt.Sprintf("%+v", v.Interface()))
		return
	}
	switch v.Kind() {
	case reflect.Interface:
		d.value(v.Elem())
	case reflect.Pointer:
		if basic(v.Elem().Kind()) {
			d.value(v.Elem())
			return
		}
		d.text(fmt.Sprintf("0x%x", v.Pointer()))
	case reflect.Struct:
		d.text("{")
		for i := range v.NumField() {
			if i > 0 {
				d.text(" ")
			}
			d.text(v.Type().Field(i).Name + ":")
			d.value(v.Field(i))
		}
		d.text("}")
	case reflect.Array:
		d.elements(v)
	case reflect.Slice:
		d.within(v, func() { d.elements(v) })
	case reflect.Map:
		d.within(v, func() { d.entries(v) })
	default:
		// A basic value prints as %+v prints it; a channel, a function and an unsafe.Pointer, which
		// hold nothing a reader could read, print as their address or <nil>, as %+v prints them.
		d.text(fmt.Sprintf("%+v", v))
	}
}

// elements prints the elements of v, an array or a slice, as %+v prints them.
func (d *describer) elements(v reflect.Value) {
	d.text("[")
	for i := range v.Len() {
		if d.cut {
			return
		}
		if i > 0 {
			d.text(" ")
		}
		d.value(v.Index(i))
	}
	d.text("]")
}

// entries prints the entries of v, a map, as %+v prints them: in the order of their keys.
func (d *describer) entries(v reflect.Value) {
	type entry struct{ key, value reflect.Value }
	entries := make([]entry, 0, v.Len())
	for key, value := range v.Seq2() {
		entries = append(entries, entry{key, value})
	}
	slices.SortStableFunc(entries, func(a, b entry) int { return compareKeys(a.key, b.key) })
	d.text("map[")
	for i, e := range entries {
		if d.cut {
			return
		}
		if i > 0 {
			d.text(" ")
		}
		d.value(e.key)
		d.text(":")
		d.value(e.value)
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

// readable is v with its methods callable and its fields addressable, so a value with a Format,
// Error or String method prints by it wherever it sits: an unexported field's value, which reflect
// lets no caller interface or call, is read through its address, and a struct or an array that has
// no address (an interface's or a map's value) is copied to one that does, so its fields have one.
func readable(v reflect.Value) reflect.Value {
	if !v.CanInterface() && v.CanAddr() {
		v = reflect.NewAt(v.Type(), unsafe.Pointer(v.UnsafeAddr())).Elem()
	}
	if v.CanInterface() && !v.CanAddr() && (v.Kind() == reflect.Struct || v.Kind() == reflect.Array) {
		addressed := reflect.New(v.Type()).Elem()
		addressed.Set(v)
		v = addressed
	}
	return v
}

// printsByMethod reports whether v prints by a Format, Error or String method, as %+v prints it.
func printsByMethod(v reflect.Value) bool {
	if !v.CanInterface() {
		return false
	}
	switch v.Interface().(type) {
	case fmt.Formatter, error, fmt.Stringer:
		return true
	default:
		return false
	}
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
