package onesource

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"hash/maphash"
	"io"
	"reflect"
	"slices"
	"strings"
	"sync"
)

// Marks turn the fields of a row into fingerprints, so that a program can hold every row of a masked
// copy twice and none of its texts. The seed is the process's own: a mark means nothing outside it.
type Marks struct {
	Names map[string]bool

	seed maphash.Seed

	mu      sync.Mutex
	names   map[string]mark
	all     []string
	columns map[string]bool
}

type mark uint64

const (
	nameBits  = 12
	namesMost = 1 << nameBits
)

// ErrTooManyFields ends a run in which the names of the fields are values of a row.
var ErrTooManyFields = Refuse("the rows have too many fields to be told apart")

// NewMarks makes an empty set of names.
func NewMarks() *Marks {
	return &Marks{seed: maphash.MakeSeed(), names: map[string]mark{}, columns: map[string]bool{}}
}

func (m *Marks) know(columns ...string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, one := range columns {
		m.columns[one] = true
	}
}

func (m *Marks) name(name string) (mark, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	number, known := m.names[name]
	if !known {
		if len(m.all) == namesMost {
			return 0, ErrTooManyFields
		}
		number = mark(len(m.all))
		m.names[name], m.all = number, append(m.all, name)
	}
	return number, nil
}

func (m *Marks) nameOf(one mark) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.all[one&(namesMost-1)]
}

func (m *Marks) of(name, value string) (mark, error) {
	number, err := m.name(name)
	return mark(maphash.String(m.seed, value))<<nameBits | number, err
}

// Fields gives a mark for each value of a JSON document, by the path of its keys. The place in a
// list and the kind of a value belong to the value.
func (m *Marks) Fields(raw []byte) ([]mark, error) {
	value, err := decoded(raw)
	if err != nil {
		return nil, Refuse("an answer is no JSON")
	}
	var marks []mark
	if err := m.walk(&marks, "", "", value); err != nil {
		return nil, err
	}
	slices.Sort(marks)
	return marks, nil
}

const threadBelow = "replies"

func decoded(raw []byte) (any, error) {
	from := json.NewDecoder(bytes.NewReader(raw))
	from.UseNumber()
	var value any
	if err := from.Decode(&value); err != nil {
		return nil, err
	}
	if _, err := from.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("more than one value")
	}
	return value, nil
}

func (m *Marks) walk(marks *[]mark, path, place string, value any) error {
	add := func(text string) error {
		one, err := m.of(path, place+text)
		*marks = append(*marks, one)
		return err
	}
	if path == threadBelow {
		return add(canonical(value))
	}
	switch value := value.(type) {
	case map[string]any:
		for key, inner := range value {
			if err := m.walk(marks, strings.TrimPrefix(path+"."+key, "."), place, inner); err != nil {
				return err
			}
		}
		if len(value) == 0 {
			return add("{}")
		}
	case []any:
		for i, inner := range value {
			if err := m.walk(marks, path+"[]", place+canonical(i)+"/", inner); err != nil {
				return err
			}
		}
		if len(value) == 0 {
			return add("[]")
		}
	default:
		return add(canonical(value))
	}
	return nil
}

func canonical(value any) string {
	raw, err := json.Marshal(value)
	if err != nil {
		return "\x00"
	}
	return string(raw)
}

// Rows are the saved rows of one kind, by their ids.
type Rows map[string][]mark

// Difference is a row that differs in some of its fields.
type Difference struct {
	Kind   Word
	ID     string
	Fields []string
}

const (
	onlyBefore = "(in the first set only)"
	onlyAfter  = "(in the second set only)"
)

// Compare names each row of two sets that differs, and the fields in which it does.
func (m *Marks) Compare(kind Word, first, second Rows) []Difference {
	var differ []Difference
	for id, before := range first {
		after, there := second[id]
		switch {
		case !there:
			differ = append(differ, Difference{kind, id, []string{onlyBefore}})
		case !slices.Equal(before, after):
			differ = append(differ, Difference{kind, id, m.apart(before, after)})
		}
	}
	for id := range second {
		if _, there := first[id]; !there {
			differ = append(differ, Difference{kind, id, []string{onlyAfter}})
		}
	}
	slices.SortFunc(differ, func(a, b Difference) int { return cmp.Compare(a.ID, b.ID) })
	return differ
}

func (m *Marks) apart(before, after []mark) []string {
	var names []string
	add := func(one mark) {
		if name := m.nameOf(one); !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	for len(before) > 0 || len(after) > 0 {
		switch {
		case len(after) == 0 || len(before) > 0 && before[0] < after[0]:
			add(before[0])
			before = before[1:]
		case len(before) == 0 || after[0] < before[0]:
			add(after[0])
			after = after[1:]
		default:
			before, after = before[1:], after[1:]
		}
	}
	slices.Sort(names)
	return names
}

const unknownKey = "(a key that this program does not know)"

func (m *Marks) printed(path string) Word {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.columns[path] || slices.Contains([]string{onlyBefore, onlyAfter, refusedField, factNode}, path) {
		return Word(path)
	}
	keys := strings.Split(path, ".")
	for i, key := range keys {
		if !m.Names[strings.ReplaceAll(key, "[]", "")] {
			return Word(strings.Join(append(keys[:i:i], unknownKey), "."))
		}
	}
	return Word(path)
}

// NamesOf gives the names that JSON has for the fields of these types and of those inside them.
func NamesOf(values ...any) map[string]bool {
	names, seen := map[string]bool{}, map[reflect.Type]bool{}
	var walk func(reflect.Type)
	walk = func(of reflect.Type) {
		for slices.Contains([]reflect.Kind{reflect.Pointer, reflect.Slice, reflect.Array, reflect.Map}, of.Kind()) {
			of = of.Elem()
		}
		if of.Kind() != reflect.Struct || seen[of] {
			return
		}
		seen[of] = true
		for field := range of.Fields() {
			if name, _, _ := strings.Cut(field.Tag.Get("json"), ","); name != "" && name != "-" {
				names[name] = true
			}
			walk(field.Type)
		}
	}
	for _, value := range values {
		walk(reflect.TypeOf(value))
	}
	for _, name := range factNames {
		names[name] = true
	}
	return names
}

func (m *Marks) changed(marks []mark, path string) ([]mark, error) {
	at := slices.IndexFunc(marks, func(one mark) bool { return m.nameOf(one) == path })
	if at < 0 {
		return nil, nil
	}
	other, err := m.of(path, "(changed by the control)")
	if err != nil {
		return nil, err
	}
	out := slices.Clone(marks)
	out[at] = other
	slices.Sort(out)
	return out, nil
}
