// Package fields reads what a check has to cover from the types of its input, so no person chooses
// it: the fields a type holds, the fields at which two values differ, and the values that differ
// from a given one in one place.
//
// A field is named by its path from the root. `.X` is a field of a struct, `[]` an element of a
// list, `{}` an element of a map, `{key}` its key, and `(T)` the concrete type an interface holds.
// The path of a list, a map or an interface with nothing after it is the container itself: which
// elements it holds and in what order, or whether the interface holds anything.
package fields

import (
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Behind names the concrete type that stands behind each interface type of an input.
type Behind map[reflect.Type]reflect.Type

// Values holds the values a field is given in place of the one it has, by the field's path.
type Values map[string][]reflect.Value

const unknown = "(unknown)"

var moment = reflect.TypeFor[time.Time]()

func leaf(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.Struct:
		return t == moment
	case reflect.Slice, reflect.Array, reflect.Map, reflect.Interface, reflect.Pointer,
		reflect.Func, reflect.Chan, reflect.UnsafePointer:
		return false
	default:
		return true
	}
}

// Of returns the path of every field a value of the type can hold, the containers included. An
// interface that behind does not name, and a kind this package cannot read, give a path that ends
// in `(unknown)`, which no two values differ at, so a check over the paths fails on it.
func Of(root reflect.Type, behind Behind) []string {
	var all []string
	var walk func(t reflect.Type, path string, within []reflect.Type)
	walk = func(t reflect.Type, path string, within []reflect.Type) {
		if leaf(t) {
			all = append(all, path)
			return
		}
		if slices.Contains(within, t) {
			all = append(all, path+unknown)
			return
		}
		within = append(slices.Clone(within), t)
		switch t.Kind() {
		case reflect.Struct:
			for i := range t.NumField() {
				walk(t.Field(i).Type, path+"."+t.Field(i).Name, within)
			}
		case reflect.Slice:
			all = append(all, path)
			walk(t.Elem(), path+"[]", within)
		case reflect.Map:
			all = append(all, path)
			walk(t.Key(), path+"{key}", within)
			walk(t.Elem(), path+"{}", within)
		case reflect.Interface:
			all = append(all, path)
			held, named := behind[t]
			if !named {
				all = append(all, path+unknown)
				return
			}
			walk(held, path+"("+held.Name()+")", within)
		default:
			all = append(all, path+unknown)
		}
	}
	walk(root, "", nil)
	slices.Sort(all)
	return slices.Compact(all)
}

// Field strips the places from a path Between returns, which leaves the path Of gives the field.
func Field(located string) string {
	var b strings.Builder
	inside := false
	for _, r := range located {
		switch {
		case r == '[':
			inside = true
			b.WriteRune(r)
		case r == ']':
			inside = false
			b.WriteRune(r)
		case !inside:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// Place returns the place that a path Between returns gives in the innermost list it lies in, and
// -1 for a path that lies in no list.
func Place(located string) int {
	_, inside, _ := cutLast(located, "[")
	index, _, _ := strings.Cut(inside, "]")
	if at, err := strconv.Atoi(index); err == nil {
		return at
	}
	return -1
}

func cutLast(text, separator string) (before, after string, found bool) {
	if at := strings.LastIndex(text, separator); at >= 0 {
		return text[:at], text[at+len(separator):], true
	}
	return text, "", false
}

// Between returns the paths at which two values of one type differ, each with the place of the
// element it lies in, and stops after limit of them. Two lists of one length that hold the same
// elements in another order differ in the list itself, as do two of which one lacks elements the
// other holds. Lists or maps that differ in more ways than one give more than one path.
func Between[T any](a, b T, limit int) []string {
	d := &differ{limit: limit}
	d.compare(held(reflect.ValueOf(&a).Elem()), held(reflect.ValueOf(&b).Elem()), "")
	return d.at
}

type differ struct {
	limit int
	at    []string
}

func (d *differ) full() bool { return len(d.at) >= d.limit }

func (d *differ) add(path string) {
	if !d.full() {
		d.at = append(d.at, path)
	}
}

func (d *differ) compare(a, b reflect.Value, path string) {
	if d.full() {
		return
	}
	t := a.Type()
	switch {
	case leaf(t):
		if a.Interface() != b.Interface() {
			d.add(path)
		}
	case t.Kind() == reflect.Struct:
		for i := range t.NumField() {
			d.compare(held(a.Field(i)), held(b.Field(i)), path+"."+t.Field(i).Name)
		}
	case t.Kind() == reflect.Slice:
		d.lists(a, b, path)
	case t.Kind() == reflect.Map:
		d.maps(a, b, path)
	case t.Kind() == reflect.Interface:
		if a.IsNil() || b.IsNil() || a.Elem().Type() != b.Elem().Type() {
			if a.IsNil() != b.IsNil() || !a.IsNil() {
				d.add(path)
			}
			return
		}
		d.compare(held(a.Elem()), held(b.Elem()), path+"("+a.Elem().Type().Name()+")")
	default:
		if t.Kind() == reflect.Func && a.UnsafePointer() == b.UnsafePointer() ||
			t.Comparable() && a.Interface() == b.Interface() {
			return
		}
		d.add(path + unknown)
	}
}

func (d *differ) lists(a, b reflect.Value, path string) {
	if a.Len() != b.Len() {
		short, long := a, b
		if short.Len() > long.Len() {
			short, long = long, short
		}
		at := 0
		for i := range long.Len() {
			if at < short.Len() && same(short.Index(at), long.Index(i)) {
				at++
			}
		}
		d.add(path)
		if at < short.Len() {
			d.add(path + " and its elements")
		}
		return
	}
	var moved []int
	for i := range a.Len() {
		if !same(a.Index(i), b.Index(i)) {
			moved = append(moved, i)
		}
	}
	if len(moved) > 1 {
		if slices.Equal(sortedText(a), sortedText(b)) {
			d.add(path)
			return
		}
	}
	for _, i := range moved {
		d.compare(held(a.Index(i)), held(b.Index(i)), fmt.Sprintf("%s[%d]", path, i))
	}
}

func (d *differ) maps(a, b reflect.Value, path string) {
	var onlyA, onlyB []reflect.Value
	for _, key := range a.MapKeys() {
		if other := b.MapIndex(key); other.IsValid() {
			d.compare(held(a.MapIndex(key)), held(other), path+"{}")
			continue
		}
		onlyA = append(onlyA, key)
	}
	for _, key := range b.MapKeys() {
		if !a.MapIndex(key).IsValid() {
			onlyB = append(onlyB, key)
		}
	}
	switch {
	case len(onlyA) == 0 && len(onlyB) == 0:
	case len(onlyA) == 1 && len(onlyB) == 1 && same(a.MapIndex(onlyA[0]), b.MapIndex(onlyB[0])):
		d.compare(held(onlyA[0]), held(onlyB[0]), path+"{key}")
	case len(onlyA) == 0 || len(onlyB) == 0:
		d.add(path)
	default:
		d.add(path)
		d.add(path + " and its elements")
	}
}

func same(a, b reflect.Value) bool {
	d := &differ{limit: 1}
	d.compare(held(a), held(b), "")
	return len(d.at) == 0
}

// Text renders a value with every field it holds, the unexported ones included, so two values have
// one text exactly when Between finds no difference.
func Text[T any](v T) string { return text(held(reflect.ValueOf(&v).Elem())) }

func text(v reflect.Value) string {
	var b strings.Builder
	write(&b, v)
	return b.String()
}

func write(b *strings.Builder, v reflect.Value) {
	t := v.Type()
	switch {
	case t == moment:
		fmt.Fprintf(b, "%#v", v.Interface())
	case leaf(t):
		fmt.Fprintf(b, "%#v", v.Interface())
	case t.Kind() == reflect.Struct:
		b.WriteString("{")
		for i := range t.NumField() {
			b.WriteString(t.Field(i).Name + ":")
			write(b, held(v.Field(i)))
			b.WriteString(" ")
		}
		b.WriteString("}")
	case t.Kind() == reflect.Slice:
		b.WriteString("[")
		for i := range v.Len() {
			write(b, held(v.Index(i)))
			b.WriteString(", ")
		}
		b.WriteString("]")
	case t.Kind() == reflect.Map:
		b.WriteString("{")
		for _, key := range sortedKeys(v) {
			write(b, held(key))
			b.WriteString("=>")
			write(b, held(v.MapIndex(key)))
			b.WriteString(", ")
		}
		b.WriteString("}")
	case t.Kind() == reflect.Interface:
		if v.IsNil() {
			b.WriteString("nil")
			return
		}
		b.WriteString("(" + v.Elem().Type().String() + ")")
		write(b, held(v.Elem()))
	default:
		b.WriteString(unknown + t.String())
	}
}

func sortedText(list reflect.Value) []string {
	all := make([]string, list.Len())
	for i := range all {
		all[i] = text(held(list.Index(i)))
	}
	slices.Sort(all)
	return all
}

func sortedKeys(m reflect.Value) []reflect.Value {
	keys := m.MapKeys()
	slices.SortFunc(keys, func(a, b reflect.Value) int { return strings.Compare(text(held(a)), text(held(b))) })
	return keys
}

func held(v reflect.Value) reflect.Value {
	if v.CanAddr() {
		return reflect.NewAt(v.Type(), v.Addr().UnsafePointer()).Elem()
	}
	copied := reflect.New(v.Type()).Elem()
	copied.Set(v)
	return copied
}

// Collect adds each value the input holds to the values of its field, once each, so a field can be
// given every value it has anywhere in a set of inputs.
func (vs Values) Collect(input any) {
	vs.collect(held(reflect.ValueOf(input)), "")
}

func (vs Values) collect(v reflect.Value, path string) {
	t := v.Type()
	switch {
	case leaf(t):
		vs.Add(path, v)
	case t.Kind() == reflect.Struct:
		for i := range t.NumField() {
			vs.collect(held(v.Field(i)), path+"."+t.Field(i).Name)
		}
	case t.Kind() == reflect.Slice:
		for i := range v.Len() {
			vs.element(held(v.Index(i)), path+"[]")
		}
	case t.Kind() == reflect.Map:
		for _, key := range sortedKeys(v) {
			vs.element(held(key), path+"{key}")
			vs.element(held(v.MapIndex(key)), path+"{}")
		}
	case t.Kind() == reflect.Interface && !v.IsNil():
		vs.collect(held(v.Elem()), path+"("+v.Elem().Type().Name()+")")
	}
}

func (vs Values) element(v reflect.Value, path string) {
	if !leaf(v.Type()) {
		vs.Add(path, v)
	}
	vs.collect(v, path)
}

// Add adds one value to the values of a field, unless the field holds it already.
func (vs Values) Add(path string, v reflect.Value) {
	if !slices.ContainsFunc(vs[path], func(other reflect.Value) bool { return same(other, v) }) {
		vs[path] = append(vs[path], held(v))
	}
}

// Edits returns the inputs that differ from the given one in one place. A field takes every other
// value the values hold for its path, and the values its kind is given here, so a field added to
// the type later is changed with no edit to this package. A list loses each element, holds each
// one twice, holds each beside a changed copy of itself on either side, swaps each two neighbours
// and takes one element more, of each value the element has anywhere and of the zero one. A map
// loses each entry, takes one more in the same way, and has each key and each element changed. An
// element that is not one value is also emptied whole. An interface is emptied, and the value it
// holds is changed. A string becomes each text a loose comparison takes for it: longer at either
// end, with a space behind it, in the other case, empty, with a byte that is no UTF-8 and with the
// character that stands in for one.
//
// The inputs share what they do not change with the one given, so none of them may be written to.
func Edits[T any](input T, values Values) []T {
	made := edits(held(reflect.ValueOf(&input).Elem()), "", values)
	all := make([]T, len(made))
	for i, v := range made {
		all[i] = v.Interface().(T)
	}
	return all
}

func edits(v reflect.Value, path string, values Values) []reflect.Value {
	t := v.Type()
	var all []reflect.Value
	switch {
	case leaf(t):
		return others(v, append(slices.Clone(values[path]), generic(v)...))
	case t.Kind() == reflect.Struct:
		for i := range t.NumField() {
			for _, edited := range edits(held(v.Field(i)), path+"."+t.Field(i).Name, values) {
				whole := held(copied(v))
				held(whole.Field(i)).Set(edited)
				all = append(all, whole)
			}
		}
	case t.Kind() == reflect.Slice:
		return listEdits(v, path, values)
	case t.Kind() == reflect.Map:
		return mapEdits(v, path, values)
	case t.Kind() == reflect.Interface && !v.IsNil():
		all = append(all, reflect.Zero(t))
		for _, edited := range edits(held(v.Elem()), path+"("+v.Elem().Type().Name()+")", values) {
			whole := reflect.New(t).Elem()
			whole.Set(edited)
			all = append(all, whole)
		}
	}
	return all
}

func copied(v reflect.Value) reflect.Value {
	whole := reflect.New(v.Type()).Elem()
	whole.Set(v)
	return whole
}

func others(v reflect.Value, given []reflect.Value) []reflect.Value {
	var all []reflect.Value
	for _, value := range given {
		if same(value, v) || slices.ContainsFunc(all, func(other reflect.Value) bool { return same(other, value) }) {
			continue
		}
		all = append(all, value)
	}
	return all
}

func generic(v reflect.Value) []reflect.Value {
	of := func(change func(reflect.Value)) reflect.Value {
		changed := copied(v)
		change(changed)
		return changed
	}
	switch v.Kind() {
	case reflect.Bool:
		return []reflect.Value{of(func(c reflect.Value) { c.SetBool(!v.Bool()) })}
	case reflect.String:
		var all []reflect.Value
		for _, other := range near(v.String()) {
			all = append(all, of(func(c reflect.Value) { c.SetString(other) }))
		}
		return all
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return []reflect.Value{of(func(c reflect.Value) { c.SetInt(v.Int() ^ 1) })}
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return []reflect.Value{of(func(c reflect.Value) { c.SetUint(v.Uint() ^ 1) })}
	case reflect.Float32, reflect.Float64:
		return []reflect.Value{of(func(c reflect.Value) { c.SetFloat(v.Float() + 1) })}
	default:
		return nil
	}
}

func near(text string) []string {
	otherCase := strings.Map(func(r rune) rune {
		if unicode.IsUpper(r) {
			return unicode.ToLower(r)
		}
		return unicode.ToUpper(r)
	}, text)
	return []string{"", text + "~", "~" + text, text + " ", otherCase, text + "\xff", text + "\ufffd", "absent"}
}

func listEdits(v reflect.Value, path string, values Values) []reflect.Value {
	n := v.Len()
	list := func(elements ...reflect.Value) reflect.Value {
		made := reflect.MakeSlice(v.Type(), 0, len(elements))
		return reflect.Append(made, elements...)
	}
	elements := make([]reflect.Value, n)
	for i := range elements {
		elements[i] = held(v.Index(i))
	}
	with := func(at, drop int, put ...reflect.Value) reflect.Value {
		return list(slices.Replace(slices.Clone(elements), at, at+drop, put...)...)
	}
	var all []reflect.Value
	for _, extra := range more(v.Type().Elem(), path+"[]", values) {
		all = append(all, with(n, 0, extra))
	}
	for i, element := range elements {
		all = append(all, with(i, 1), with(i, 0, element))
		if i+1 < n && !same(element, elements[i+1]) {
			all = append(all, with(i, 2, elements[i+1], element))
		}
		for _, edited := range elementEdits(element, path+"[]", values) {
			all = append(all, with(i, 1, edited), with(i, 0, edited), with(i+1, 0, edited))
		}
	}
	return all
}

func elementEdits(v reflect.Value, path string, values Values) []reflect.Value {
	all := edits(v, path, values)
	if empty := reflect.Zero(v.Type()); !leaf(v.Type()) && !same(v, empty) {
		all = append(all, empty)
	}
	return all
}

func more(t reflect.Type, path string, values Values) []reflect.Value {
	return append(slices.Clone(values[path]), reflect.Zero(t))
}

func mapEdits(v reflect.Value, path string, values Values) []reflect.Value {
	without := func(drop reflect.Value) reflect.Value {
		made := reflect.MakeMap(v.Type())
		for _, key := range sortedKeys(v) {
			if !drop.IsValid() || !same(key, drop) {
				made.SetMapIndex(key, v.MapIndex(key))
			}
		}
		return made
	}
	var all []reflect.Value
	for _, key := range more(v.Type().Key(), path+"{key}", values) {
		if v.Len() > 0 && v.MapIndex(key).IsValid() {
			continue
		}
		for _, element := range more(v.Type().Elem(), path+"{}", values) {
			made := without(reflect.Value{})
			made.SetMapIndex(key, element)
			all = append(all, made)
		}
	}
	for _, key := range sortedKeys(v) {
		all = append(all, without(key))
		for _, edited := range edits(held(key), path+"{key}", values) {
			if v.MapIndex(edited).IsValid() {
				continue
			}
			made := without(key)
			made.SetMapIndex(edited, v.MapIndex(key))
			all = append(all, made)
		}
		for _, edited := range elementEdits(held(v.MapIndex(key)), path+"{}", values) {
			made := without(key)
			made.SetMapIndex(key, edited)
			all = append(all, made)
		}
	}
	return all
}

// Sizes returns how many elements each list and map of a value holds, by its path.
func Sizes[T any](v T) map[string][]int {
	all := map[string][]int{}
	containers(held(reflect.ValueOf(&v).Elem()), "", func(path string, container reflect.Value) {
		all[path] = append(all[path], container.Len())
	})
	return all
}

// Repeats returns how many elements of the lists of a value are equal to the element before them,
// in the lists whose elements hold fields of their own.
func Repeats[T any](v T) int {
	repeats := 0
	containers(held(reflect.ValueOf(&v).Elem()), "", func(_ string, container reflect.Value) {
		if container.Kind() != reflect.Slice || leaf(container.Type().Elem()) {
			return
		}
		for i := 1; i < container.Len(); i++ {
			if same(container.Index(i-1), container.Index(i)) {
				repeats++
			}
		}
	})
	return repeats
}

func containers(v reflect.Value, path string, visit func(path string, container reflect.Value)) {
	t := v.Type()
	switch {
	case leaf(t):
	case t.Kind() == reflect.Struct:
		for i := range t.NumField() {
			containers(held(v.Field(i)), path+"."+t.Field(i).Name, visit)
		}
	case t.Kind() == reflect.Slice:
		visit(path, v)
		for i := range v.Len() {
			containers(held(v.Index(i)), path+"[]", visit)
		}
	case t.Kind() == reflect.Map:
		visit(path, v)
		for _, key := range sortedKeys(v) {
			containers(held(key), path+"{key}", visit)
			containers(held(v.MapIndex(key)), path+"{}", visit)
		}
	case t.Kind() == reflect.Interface && !v.IsNil():
		containers(held(v.Elem()), path+"("+v.Elem().Type().Name()+")", visit)
	}
}
