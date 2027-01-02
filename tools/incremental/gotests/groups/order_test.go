package groups_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/tools/incremental/gotests/compiled"
	"github.com/sjawhar/legion/tools/incremental/gotests/flags"
	"github.com/sjawhar/legion/tools/incremental/gotests/groups"
	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/analysis"
)

// The programs of this file are made by chance: a few packages whose start-up variables copy each other, write each other and get to
// each other through functions, pointers, interfaces and hooks. Each test prints what it sees of them. Then a program is edited, mostly in
// the order of what starts, and a rule is wrong where it keeps a test that now prints something else.

// baseGo is the package that all others import.
const baseGo = `package base

import (
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strconv"
)

type Getter interface{ Get() error }

var depth, next int
var hooks []func() error

func Show(v any) string {
	if depth++; depth > 6 {
		depth--
		return "deep"
	}
	defer func() { depth-- }()
	switch v := v.(type) {
	case nil:
		return "nil"
	case error:
		return v.Error()
	case int:
		return strconv.Itoa(v)
	case *error:
		return "*" + Show(Deref(v))
	case []error:
		text := "["
		for _, e := range v {
			text += Show(e) + ","
		}
		return text + "]"
	case map[string]error:
		var all []string
		for k, e := range v {
			all = append(all, k+"="+Show(e))
		}
		sort.Strings(all)
		return fmt.Sprint(all)
	}
	r := reflect.ValueOf(v)
	if r.Kind() == reflect.Pointer && !r.IsNil() && r.Elem().Kind() == reflect.Struct {
		r = r.Elem().Field(0)
	}
	if (r.Kind() == reflect.Slice || r.Kind() == reflect.Array) && r.Len() > 0 && r.Type().Elem().Kind() == reflect.Map {
		r = r.Index(0)
	}
	switch r.Kind() {
	case reflect.Chan, reflect.Map, reflect.Pointer, reflect.Slice:
		if r.IsNil() {
			return "unset"
		}
	}
	return fmt.Sprintf("%T", v)
}

func Seen(v any) error { return errors.New(Show(v)) }

func Clear[T any](p *T) { var none T; *p = none }

func Deref(p *error) error {
	if p == nil {
		return nil
	}
	return *p
}

func Put(m map[string]error, k string, v error) error {
	if m != nil {
		m[k] = v
	}
	return v
}

func Wrap(e error) error     { return errors.New("w(" + Show(e) + ")") }
func Same[T any](v T) T      { return v }
func Next(name string) error { next++; return errors.New(name + "#" + strconv.Itoa(next)) }
func Count() int             { next++; return next }
func Hook(f func() error) error {
	hooks = append(hooks, f)
	return nil
}
func Fire() error {
	text := ""
	for _, f := range hooks {
		text += Show(f()) + ";"
	}
	return errors.New("fired(" + text + ")")
}
`

// startDecl is one declaration with what belongs to it. kind is V for an error, N for a number, L for a list, R for a map, P for a
// pointer, F for a function, G for a variable that holds one, I for an init function, and A for a variable of some other type, whose first
// value the compiler makes at the start though it runs no code of the program. Its text names only declarations with a lower
// number, as Go demands it of first values, but for what stands in a method that is called through an interface. The ones in a test file
// have numbers from inTests on, so nothing outside of it names them.
type startDecl struct {
	kind   byte
	number int
	text   string
}

func (d startDecl) name() string { return string(d.kind) + strconv.Itoa(d.number) }

type startFile struct {
	name  string
	decls []startDecl
}

// startPkg can import those that stand before it in the program, and outside says that it imports the package testing, which
// is none of them and starts late.
type startPkg struct {
	outside bool
	name    string
	files   []startFile
	blank   []string
	number  int
}

type startProgram struct {
	pkgs  []startPkg
	tests []string
}

func (p startProgram) clone() startProgram {
	out := startProgram{pkgs: slices.Clone(p.pkgs), tests: slices.Clone(p.tests)}
	for i := range out.pkgs {
		out.pkgs[i].blank = slices.Clone(out.pkgs[i].blank)
		out.pkgs[i].files = slices.Clone(out.pkgs[i].files)
		for j := range out.pkgs[i].files {
			out.pkgs[i].files[j].decls = slices.Clone(out.pkgs[i].files[j].decls)
		}
	}
	return out
}

func (k *startPkg) all() (out []startDecl) {
	for _, f := range k.files {
		out = append(out, f.decls...)
	}
	return out
}

func oneOf[T any](random *rand.Rand, list ...T) T { return list[random.IntN(len(list))] }

// cell names a declaration of one of these kinds: one of this package with a lower number, or any of an earlier package.
func (p *startProgram) cell(random *rand.Rand, at, below int, kinds string) (string, bool) {
	var own, other []string
	for i := range p.pkgs[:at+1] {
		for _, d := range p.pkgs[i].all() {
			switch {
			case !strings.ContainsRune(kinds, rune(d.kind)):
			case i < at:
				other = append(other, p.pkgs[i].name+"."+d.name())
			case d.number < below:
				own = append(own, d.name())
			}
		}
	}
	if len(own)+len(other) == 0 {
		return "", false
	}
	if len(other) == 0 || len(own) > 0 && random.IntN(3) > 0 {
		return oneOf(random, own...), true
	}
	return oneOf(random, other...), true
}

// reads is an expression for an error that only reads.
func (p *startProgram) reads(random *rand.Rand, at, below int) string {
	if name, ok := p.cell(random, at, below, "P"); ok && random.IntN(6) == 0 {
		return "base.Deref(" + name + ")"
	}
	if name, ok := p.cell(random, at, below, "A"); ok && random.IntN(3) == 0 {
		return "base.Seen(" + name + ")"
	}
	if name, ok := p.cell(random, at, below, "V"); ok {
		return name
	}
	return `errors.New("nothing to read")`
}

// body is what a function does: it reads something, or writes something first.
func (p *startProgram) body(random *rand.Rand, at, below int, by string) string {
	says := p.reads(random, at, below)
	switch name, ok := p.cell(random, at, below, "VNLRA"); {
	case !ok || random.IntN(5) < 3:
		return "return " + says
	case strings.Contains(name, "V"):
		return name + " = errors.New(" + strconv.Quote("by "+by) + "); return " + says
	case strings.Contains(name, "A"):
		return "base.Clear(&" + name + "); return " + says
	case strings.Contains(name, "N"):
		return name + "++; return " + says
	case strings.Contains(name, "L"):
		return name + " = append(" + name + ", " + says + "); return " + says
	default:
		return "return base.Put(" + name + ", " + strconv.Quote(by) + ", " + says + ")"
	}
}

const inTests, everyNumber = 1000, 1 << 30

// meets is a variable of the first package, and the copy of it that the others hold. Each of them copies it when it starts, and then writes
// its own name there. So each copy says who started before, and these packages need not import each other.
const meetsAt, meets = everyNumber + 1, "V1073741825"

// beyond is the number below which a declaration can get to everything that is there for it.
func beyond(number int) int {
	if number < inTests {
		return inTests
	}
	return everyNumber
}

// text makes a declaration of this kind.
func (p *startProgram) text(random *rand.Rand, at int, kind byte, number int) string {
	d := startDecl{kind: kind, number: number}
	name, full := d.name(), p.pkgs[at].name+"/"+d.name()
	pick := func(kinds string) (string, bool) { return p.cell(random, at, number, kinds) }
	read := func() string { return p.reads(random, at, number) }
	literal := "errors.New(" + strconv.Quote(full+" "+strconv.Itoa(random.IntN(1000))) + ")"
	switch kind {
	case 'F':
		return "func " + name + "() error { " + p.body(random, at, number, full) + " }"
	case 'G':
		if f, ok := pick("FG"); ok && random.IntN(3) == 0 {
			return "var " + name + " = " + f
		}
		return "var " + name + " = func() error { " + p.body(random, at, number, full) + " }"
	case 'I':
		return "func init() { _ = func() error { " + p.body(random, at, beyond(number), full) + " }() }"
	case 'N':
		if other, ok := pick("N"); ok && random.IntN(2) == 0 {
			return "var " + name + " = " + other + oneOf(random, "", " + 1", " * 2")
		}
		if list, ok := pick("LR"); ok && random.IntN(3) == 0 {
			return "var " + name + " = len(" + list + ")"
		}
		return "var " + name + " = " + oneOf(random, "base.Count()", strconv.Itoa(random.IntN(100)))
	case 'L':
		if other, ok := pick("L"); ok && random.IntN(2) == 0 {
			return "var " + name + " = " + oneOf(random, other, "append("+other+", "+read()+")", "base.Same("+other+")")
		}
		return "var " + name + " = []error{" + oneOf(random, "", read(), read()+", "+literal) + "}"
	case 'R':
		if other, ok := pick("R"); ok && random.IntN(3) == 0 {
			return "var " + name + " = " + other
		}
		return "var " + name + " = map[string]error{" + oneOf(random, "", `"a": `+read(), `"a": `+literal+`, "b": `+read()) + "}"
	case 'P':
		if other, ok := pick("V"); ok {
			return "var " + name + " = &" + other
		}
		return "var " + name + " = new(error)"
	case 'A':
		return "var " + name + " = " + oneOf(random, "new(int)", "make(map[int]int)", "make(chan int)", "map[int]int{1: 1}", "make([]int, 2)",
			"make(map[int]int, 9)", "[]map[int]int{{1: 1}}", "[1]map[int]int{{1: 1}}", "&struct{ M map[int]int }{map[int]int{1: 1}}")
	}
	value := literal
	switch f, ok := pick("FG"); random.IntN(15) {
	case 0, 1:
		return "var " + name + " error"
	case 2, 3, 4:
		value = read()
	case 5:
		value = "struct{ E error }{" + read() + "}.E"
	case 6:
		value = oneOf(random, "base.Wrap(", "base.Same(", "error(") + read() + ")"
	case 7:
		value = "base.Next(" + strconv.Quote(full) + ")"
	case 8, 9:
		return fmt.Sprintf("type H%d struct{}\n\nfunc (H%[1]d) Get() error { %[2]s }\n\nvar %[3]s = base.Getter(H%[1]d{}).Get()", number, p.body(random, at, beyond(number), full), name)
	case 10:
		return fmt.Sprintf("type T%d struct{}\n\nfunc (T%[1]d) Error() string { return \"late \" + base.Show(%[2]s) }\n\nvar %[3]s error = T%[1]d{}", number, p.reads(random, at, beyond(number)), name)
	case 11:
		if ok {
			value = f + "()"
		}
	case 12:
		if ok {
			value = "base.Hook(" + f + ")"
		}
	case 13:
		value = "base.Fire()"
	}
	return "var " + name + " = " + value
}

var startKindsOf = []byte("VVVVVVVVNLRPFFGGAAA")

func newStartProgram(random *rand.Rand) startProgram {
	p := startProgram{}
	names := []string{"aa", "bb", "cc", "dd", "ee"}
	random.Shuffle(len(names), func(i, j int) { names[i], names[j] = names[j], names[i] })
	for i, name := range append(names[:3+random.IntN(2)], "m") {
		k := startPkg{name: name}
		for j := range 1 + random.IntN(3) {
			k.files = append(k.files, startFile{name: string(rune('p'+j)) + ".go"})
		}
		if name == "m" {
			k.files = append(k.files, startFile{name: "s_test.go"})
		}
		p.pkgs = append(p.pkgs, k)
		// The names come first, because a method may get to what stands behind it.
		n, quiet := 4+random.IntN(7), name != "m" && random.IntN(4) == 0
		if quiet {
			// This one has no start-up code yet.
			for range n {
				p.put(random, i, 'F')
			}
		} else {
			for range n {
				p.put(random, i, startKindsOf[random.IntN(len(startKindsOf))])
			}
			for range random.IntN(3) {
				p.put(random, i, 'I')
			}
		}
		if i > 0 && random.IntN(2) == 0 {
			p.pkgs[i].blank = append(p.pkgs[i].blank, p.pkgs[random.IntN(i)].name)
		}
		for f := range p.pkgs[i].files {
			for d := range p.pkgs[i].files[f].decls {
				one := &p.pkgs[i].files[f].decls[d]
				one.text = p.text(random, i, one.kind, one.number)
			}
		}
		switch k := &p.pkgs[i]; {
		case i == 0:
			k.files[0].decls = append(k.files[0].decls, startDecl{'V', meetsAt, "var " + meets + " error"})
		case !quiet:
			there := p.pkgs[0].name + "." + meets
			k.files[0].decls = append(k.files[0].decls, startDecl{'V', meetsAt, "var " + meets + " = " + there},
				startDecl{'I', meetsAt, "func init() { " + there + " = errors.New(" + strconv.Quote(name) + ") }"})
			if name != "m" {
				p.tests = append(p.tests, name+"."+meets)
			} else {
				for _, other := range p.pkgs[:i] {
					k.blank = append(k.blank, other.name)
				}
			}
		}
		if !quiet {
			p.tests = append(p.tests, p.look(random, i), p.copies(random, i))
		}
	}
	last := len(p.pkgs) - 1
	random.Shuffle(len(p.tests), func(i, j int) { p.tests[i], p.tests[j] = p.tests[j], p.tests[i] })
	p.tests = append([]string{meets}, p.tests[:min(len(p.tests), 5)]...)
	for len(p.tests) < 8 {
		name, _ := p.cell(random, last, everyNumber, "VVNLRPFGA")
		switch {
		case random.IntN(10) == 0:
			name = "base.Fire()"
		case strings.ContainsAny(name, "FG"):
			name += "()"
		}
		p.tests = append(p.tests, name)
	}
	return p
}

// look adds a variable whose first value the compiler makes at the start, and one that looks at it through an interface, which Go does not
// see as a dependency. It gives the name of the second, which says which of the two came first.
func (p *startProgram) look(random *rand.Rand, at int) string {
	k := &p.pkgs[at]
	made, looks := startDecl{kind: 'A', number: k.number}, startDecl{kind: 'V', number: k.number + 1}
	k.number += 2
	made.text = p.text(random, at, 'A', made.number)
	looks.text = fmt.Sprintf("type H%d struct{}\n\nfunc (H%[1]d) Get() error { return base.Seen(%[2]s) }\n\nvar %[3]s = base.Getter(H%[1]d{}).Get()", looks.number, made.name(), looks.name())
	return p.place(random, at, made, looks)
}

// copies adds a variable, a function that writes it, a second variable whose first value calls that function, and a third that copies the first. So the
// copy says which of the last two came first.
func (p *startProgram) copies(random *rand.Rand, at int) string {
	k := &p.pkgs[at]
	from, writes, calls, copies := startDecl{kind: 'V', number: k.number}, startDecl{kind: 'F', number: k.number + 1}, startDecl{kind: 'V', number: k.number + 2}, startDecl{kind: 'V', number: k.number + 3}
	k.number += 4
	from.text = "var " + from.name() + " = errors.New(\"as written\")"
	writes.text = "func " + writes.name() + "() error { " + from.name() + " = errors.New(\"as called\"); return nil }"
	calls.text = "var " + calls.name() + " = " + writes.name() + "()"
	copies.text = "var " + copies.name() + " = " + from.name()
	return p.place(random, at, from, writes, calls, copies)
}

// place puts declarations anywhere in a package, but for its test file, and gives the name by which a test knows the last one.
func (p *startProgram) place(random *rand.Rand, at int, all ...startDecl) string {
	k := &p.pkgs[at]
	for _, d := range all {
		f := &k.files[random.IntN(len(k.files))]
		for f.name == "s_test.go" {
			f = &k.files[random.IntN(len(k.files))]
		}
		f.decls = slices.Insert(f.decls, random.IntN(len(f.decls)+1), d)
	}
	last := all[len(all)-1].name()
	if k.name == "m" {
		return last
	}
	return k.name + "." + last
}

// put adds a declaration without a text at some place of some file of a package, and gives it.
func (p *startProgram) put(random *rand.Rand, at int, kind byte) *startDecl {
	k := &p.pkgs[at]
	f := &k.files[random.IntN(len(k.files))]
	d := startDecl{kind: kind, number: k.number}
	if k.number++; f.name == "s_test.go" {
		d.number += inTests
	}
	i := random.IntN(len(f.decls) + 1)
	f.decls = slices.Insert(f.decls, i, d)
	return &f.decls[i]
}

// ownNames finds the names of the variables of the same package.
var ownNames = regexp.MustCompile(`(?:^|[^.\w])([VNLRPA]\d+)\b`)

var startNames = regexp.MustCompile(`\b([a-z]+)\.[A-Z]`)

// sources gives the files of the program.
func (p startProgram) sources() map[string]string {
	out := map[string]string{"go.mod": "module example.com/s\n\ngo 1.26\n", "base/base.go": baseGo}
	file := func(k startPkg, name, body string, more []string) {
		imports := map[string]bool{}
		for _, m := range startNames.FindAllStringSubmatch(body, -1) {
			path := m[1]
			if path != "errors" && path != "fmt" && path != "testing" {
				path = "example.com/s/" + path
			}
			imports[strconv.Quote(path)] = true
		}
		for _, path := range more {
			if !imports[strconv.Quote("example.com/s/"+path)] {
				imports["_ "+strconv.Quote("example.com/s/"+path)] = true
			}
		}
		var lines []string
		for path := range imports {
			lines = append(lines, "import "+path+"\n")
		}
		slices.Sort(lines)
		dir := k.name
		if dir == "m" {
			dir = "."
		}
		out[filepath.Join(dir, name)] = "package " + k.name + "\n\n" + strings.Join(lines, "") + "\n" + body
	}
	for _, k := range p.pkgs {
		if k.outside {
			out[filepath.Join(map[bool]string{true: ".", false: k.name}[k.name == "m"], "outside.go")] = "package " + k.name + "\n\nimport _ \"testing\"\n"
		}
		for i, f := range k.files {
			var body strings.Builder
			for _, d := range f.decls {
				body.WriteString(d.text + "\n\n")
			}
			more := k.blank
			if i > 0 {
				more = nil
			}
			file(k, f.name, body.String(), more)
		}
	}
	var body strings.Builder
	for i, sees := range p.tests {
		fmt.Fprintf(&body, "func TestSees%d(t *testing.T) { fmt.Println(\"says\", base.Show(%s)) }\n", i, sees)
	}
	file(p.pkgs[len(p.pkgs)-1], "z_test.go", body.String(), nil)
	return out
}

// startEdits are the changes, each with its name. One says false where the program has no place for it.
var startEdits = []struct {
	name    string
	isOrder bool
	edit    func(p *startProgram, random *rand.Rand) bool
}{
	{"two neighbours swapped", true, func(p *startProgram, random *rand.Rand) bool {
		f := p.someFile(random)
		if len(f.decls) < 2 {
			return false
		}
		i := random.IntN(len(f.decls) - 1)
		f.decls[i], f.decls[i+1] = f.decls[i+1], f.decls[i]
		return true
	}},
	{"two declarations swapped", true, func(p *startProgram, random *rand.Rand) bool {
		f := p.someFile(random)
		if len(f.decls) < 2 {
			return false
		}
		i, j := random.IntN(len(f.decls)), random.IntN(len(f.decls))
		f.decls[i], f.decls[j] = f.decls[j], f.decls[i]
		return i != j
	}},
	{"a variable and one that it gets to through an interface swapped", true, func(p *startProgram, random *rand.Rand) bool {
		k := &p.pkgs[random.IntN(len(p.pkgs))]
		at := map[string]*startDecl{}
		for i := range k.files {
			for j := range k.files[i].decls {
				d := &k.files[i].decls[j]
				at[d.name()] = d
			}
		}
		var pairs [][2]*startDecl
		for _, name := range slices.Sorted(maps.Keys(at)) {
			if one := at[name]; strings.Contains(one.text, "base.Getter(") {
				for _, other := range ownNames.FindAllStringSubmatch(one.text, -1) {
					if other[1] != name && at[other[1]] != nil && at[other[1]].number < inTests && one.number < inTests {
						pairs = append(pairs, [2]*startDecl{one, at[other[1]]})
					}
				}
			}
		}
		if len(pairs) == 0 {
			return false
		}
		pair := oneOf(random, pairs...)
		*pair[0], *pair[1] = *pair[1], *pair[0]
		return true
	}},
	{"a declaration in another file", true, func(p *startProgram, random *rand.Rand) bool {
		k := &p.pkgs[random.IntN(len(p.pkgs))]
		from, to := random.IntN(len(k.files)), random.IntN(len(k.files))
		if from == to || len(k.files[from].decls) == 0 || k.files[to].name == "s_test.go" || k.files[from].name == "s_test.go" {
			return false
		}
		i := random.IntN(len(k.files[from].decls))
		d := k.files[from].decls[i]
		k.files[from].decls = slices.Delete(k.files[from].decls, i, i+1)
		k.files[to].decls = slices.Insert(k.files[to].decls, random.IntN(len(k.files[to].decls)+1), d)
		return true
	}},
	{"a file with another name", true, func(p *startProgram, random *rand.Rand) bool {
		k := &p.pkgs[random.IntN(len(p.pkgs))]
		i := random.IntN(len(k.files))
		if k.files[i].name == "s_test.go" || len(k.files) < 2 {
			return false
		}
		k.files[i].name = oneOf(random, "a_", "z_") + k.files[i].name
		return true
	}},
	{"a package imported newly", true, func(p *startProgram, random *rand.Rand) bool {
		at := 1 + random.IntN(len(p.pkgs)-2)
		name := p.pkgs[random.IntN(at)].name
		was := slices.Contains(p.pkgs[at].blank, name)
		p.pkgs[at].blank = append(p.pkgs[at].blank, name)
		return !was
	}},
	{"an import of a package gone", true, func(p *startProgram, random *rand.Rand) bool {
		k := &p.pkgs[random.IntN(len(p.pkgs)-1)]
		had := len(k.blank) > 0
		k.blank = nil
		return had
	}},
	{"a package from outside imported newly", true, func(p *startProgram, random *rand.Rand) bool {
		k := &p.pkgs[1+random.IntN(len(p.pkgs)-2)]
		was := k.outside
		k.outside = true
		return !was
	}},
	{"a new declaration", false, func(p *startProgram, random *rand.Rand) bool {
		at := random.IntN(len(p.pkgs))
		d := p.put(random, at, startKindsOf[random.IntN(len(startKindsOf))])
		d.text = p.text(random, at, d.kind, d.number)
		return true
	}},
	{"a new init function", false, func(p *startProgram, random *rand.Rand) bool {
		at := random.IntN(len(p.pkgs))
		d := p.put(random, at, 'I')
		d.text = p.text(random, at, d.kind, d.number)
		return true
	}},
	{"another text of a declaration", false, func(p *startProgram, random *rand.Rand) bool {
		at := random.IntN(len(p.pkgs))
		f := &p.pkgs[at].files[random.IntN(len(p.pkgs[at].files))]
		if len(f.decls) == 0 {
			return false
		}
		d := &f.decls[random.IntN(len(f.decls))]
		if d.number == meetsAt {
			return false
		}
		was := d.text
		d.text = p.text(random, at, d.kind, d.number)
		return d.text != was
	}},
}

func (p *startProgram) someFile(random *rand.Rand) *startFile {
	k := &p.pkgs[random.IntN(len(p.pkgs))]
	return &k.files[random.IntN(len(k.files))]
}

// startWorld is a directory with one program.
type startWorld struct {
	dir   string
	store string
	held  []string
	// blind is the program as the rules see it that are wrong on purpose (build), and plain is the one that go test makes, without flags.
	blind []*groups.Program
	plain string
}

func (w *startWorld) write(sources map[string]string) error {
	for _, name := range w.held {
		if err := os.Remove(filepath.Join(w.dir, name)); err != nil {
			return err
		}
	}
	w.held = nil
	for name, text := range sources {
		at := filepath.Join(w.dir, name)
		if err := errors.Join(os.MkdirAll(filepath.Dir(at), 0o755), os.WriteFile(at, []byte(text), 0o644)); err != nil {
			return err
		}
		w.held = append(w.held, name)
	}
	return nil
}

// build analyses the program and builds it with flags.
func (w *startWorld) build() (*groups.Program, *flags.Tables, string, error) {
	b, err := analysis.Load(context.Background(), w.dir, ".", analysis.Options{Store: w.store})
	if err != nil {
		return nil, nil, "", err
	}
	if b.Unknown != "" {
		return nil, nil, "", errors.New(b.Unknown)
	}
	out, err := os.MkdirTemp(filepath.Dir(w.dir), "flags")
	if err != nil {
		return nil, nil, "", err
	}
	overlay, tables, err := flags.Write(out, b)
	if err != nil {
		return nil, nil, "", err
	}
	program := filepath.Join(out, "s.test")
	name, env := tables.Go()
	cmd := exec.Command(name, append([]string{"test", "-c", "-vet=off", "-work", "-overlay=" + overlay, "-o", program}, append(tables.Compile("", w.dir), ".")...)...)
	cmd.Dir = w.dir
	cmd.Env = append(cmd.Environ(), env...)
	comes, err := left(cmd, program, b)
	if err == nil {
		err = linked(tables, program, b, comes)
	}
	if err != nil {
		return nil, nil, "", err
	}
	started, err := groups.Started(program)
	if err != nil {
		return nil, nil, "", err
	}
	p, err := groups.Of(b, started, comes)
	if err == nil && p.Unknown != "" {
		err = errors.New(p.Unknown)
	}
	if err != nil {
		return nil, nil, "", err
	}
	// Two that are wrong on purpose: one does not know what a package does as it starts, and the other not in which order they start.
	less := func(home compiled.Home) (*compiled.Said, error) {
		said, err := comes(home)
		if err == nil {
			for path := range said.Starts {
				said.Starts[path] = ""
			}
		}
		return said, err
	}
	w.blind = nil
	for _, one := range []struct {
		started []string
		comes   groups.Comes
	}{{started, less}, {slices.Sorted(slices.Values(started)), comes}} {
		blind, err := groups.Of(b, one.started, one.comes)
		if err != nil {
			return nil, nil, "", err
		}
		blind.Unknown = ""
		w.blind = append(w.blind, blind)
	}
	w.plain = filepath.Join(out, "plain.test")
	cmd = exec.Command("go", "test", "-c", "-vet=off", "-o", w.plain, ".")
	cmd.Dir = w.dir
	if text, err := cmd.CombinedOutput(); err != nil {
		return nil, nil, "", fmt.Errorf("%w\n%s", err, text)
	}
	return p, tables, program, nil
}

var distances = regexp.MustCompile(` \+0x[0-9a-f]+`)

// sees runs one test in a process of its own and gives what it printed, and where its flags went.
func (w *startWorld) sees(program, test string) (says, ran string, err error) {
	if says, ran, err = w.asks(program, test); err != nil || w.plain == "" {
		return says, ran, err
	}
	// The flags may not change what a program does. Its first values come in the same order, for one. Only how far in its function a place on the stack
	// is, which the program can print too, is another number.
	if plain, _, err := w.asks(w.plain, test); err != nil || distances.ReplaceAllString(plain, "") != distances.ReplaceAllString(says, "") {
		return "", "", fmt.Errorf("%s says %q with the flags, and %q without (%v)", test, says, plain, err)
	}
	return says, ran, nil
}

func (w *startWorld) asks(program, test string) (says, ran string, err error) {
	ran, err = os.MkdirTemp(filepath.Dir(w.dir), "ran")
	if err = errors.Join(err, flags.Ready(ran)); err != nil {
		return "", "", err
	}
	cmd := exec.Command(program, "-test.run=^"+test+"$")
	cmd.Dir, cmd.Env = w.dir, append(os.Environ(), flags.DirVariable+"="+ran)
	out, ended := cmd.CombinedOutput()
	for line := range bytes.Lines(out) {
		if bytes.HasPrefix(line, []byte("says ")) {
			says += string(line)
		}
	}
	if ended != nil || says == "" {
		return "", "", fmt.Errorf("%s: %v\n%s", test, ended, out)
	}
	return says, ran, nil
}

// startCount is what came of some edits, by the kind of edit.
type startCount struct {
	// seen counts the edits that change what at least one test prints, and changed counts these tests.
	edits, seen, tests, changed int
	kept                        [startRules]int
}

// startRules counts the rules. The first is the one that counts, and the others are wrong on purpose: blind to all that starts, to what each
// package does then, and to the order of the packages.
const startRules = 4

// tryStarts makes a program and its edits, and says what each rule got wrong.
func tryStarts(dir, store string, seed uint64, edits int, count func(kind string, c startCount), wrong func(rule int, text string)) error {
	random := rand.New(rand.NewPCG(seed, 9656))
	w := &startWorld{dir: filepath.Join(dir, "s"), store: store}
	p := newStartProgram(random)
	if err := w.write(p.sources()); err != nil {
		return err
	}
	was, tables, program, err := w.build()
	if err != nil {
		return fmt.Errorf("the program does not build: %w\n%s", err, differing(nil, p.sources()))
	}
	before := w.blind
	records, saw := make([]*groups.Record, len(p.tests)), make([]string, len(p.tests))
	for i := range p.tests {
		test := "TestSees" + strconv.Itoa(i)
		says, at, err := w.sees(program, test)
		if err != nil {
			return err
		}
		ran, err := tables.Read(at)
		if err != nil {
			return err
		}
		if records[i], err = was.Record([]string{test}, ran); err != nil {
			return err
		}
		saw[i] = says
	}
	sources := p.sources()
	for range edits {
		q := p.clone()
		var kinds []string
		for len(kinds) < 1+random.IntN(2)*random.IntN(2) {
			// Most edits change the order alone.
			if e := startEdits[random.IntN(len(startEdits))]; (e.isOrder || random.IntN(4) == 0) && e.edit(&q, random) {
				kinds = append(kinds, e.name)
			}
		}
		if err := w.write(q.sources()); err != nil {
			return err
		}
		now, _, program, err := w.build()
		if err != nil {
			return fmt.Errorf("%v: %w\n%s", kinds, err, differing(sources, q.sources()))
		}
		c := startCount{edits: 1, tests: len(records)}
		for i, r := range records {
			test := "TestSees" + strconv.Itoa(i)
			says, _, err := w.sees(program, test)
			if err != nil {
				return fmt.Errorf("%v: %w", kinds, err)
			}
			if says != saw[i] {
				c.changed++
			}
			blind := *r
			blind.Start = now.Start
			var kept [startRules]bool
			kept[0], _ = r.Holds(now)
			kept[1], _ = blind.Holds(now)
			for n := range before {
				other := *r
				other.Start = before[n].Start
				kept[2+n], _ = other.Holds(w.blind[n])
			}
			for rule, k := range kept {
				if k {
					c.kept[rule]++
				}
				if k && says != saw[i] {
					wrong(rule, fmt.Sprintf("seed %d, %s, %s: kept by rule %d. It said %q and says %q now\n%s", seed, strings.Join(kinds, " and "), test, rule, saw[i], says, differing(sources, q.sources())))
				}
			}
		}
		c.seen = min(c.changed, 1)
		count(strings.Join(kinds, " and "), c)
	}
	return nil
}

// differing shows the files that are not the same in both, and the others.
func differing(before, after map[string]string) string {
	var out strings.Builder
	all := maps.Clone(after)
	maps.Copy(all, before)
	for _, name := range slices.Sorted(maps.Keys(all)) {
		if name == "go.mod" || name == "base/base.go" {
			continue
		}
		if before[name] == after[name] {
			fmt.Fprintf(&out, "=== %s, the same\n%s", name, before[name])
			continue
		}
		fmt.Fprintf(&out, "=== %s, before\n%s=== %s, after\n%s", name, before[name], name, after[name])
	}
	return out.String()
}

func numberFrom(t *testing.T, variable string, otherwise int) int {
	t.Helper()
	text := os.Getenv(variable)
	if text == "" {
		return otherwise
	}
	n, err := strconv.Atoi(text)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// TestNoRuleKeepsATestThatSeesAnotherStart makes few programs in the suite. START_PROGRAMS, START_EDITS and START_SEED ask for more of them
// and for others. The last three rules are wrong on purpose: each has to keep something wrongly, or the programs show nothing.
func TestNoRuleKeepsATestThatSeesAnotherStart(t *testing.T) {
	t.Setenv("GOWORK", "off")
	t.Setenv("GOFLAGS", "-mod=mod")
	programs, edits, seed := numberFrom(t, "START_PROGRAMS", 20), numberFrom(t, "START_EDITS", 10), numberFrom(t, "START_SEED", 1000)
	store := t.TempDir()
	var mu sync.Mutex
	counts, wrongs, failed := map[string]*startCount{}, [startRules]int{}, 0
	var wg sync.WaitGroup
	slots := make(chan struct{}, max(1, runtime.GOMAXPROCS(0)/2))
	for i := range programs {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			dir, err := os.MkdirTemp("", "starts")
			if err == nil {
				defer os.RemoveAll(dir)
				err = tryStarts(dir, store, uint64(seed+i), edits, func(kind string, c startCount) {
					mu.Lock()
					defer mu.Unlock()
					for _, name := range []string{kind, "all"} {
						sum := counts[name]
						if sum == nil {
							sum = &startCount{}
							counts[name] = sum
						}
						sum.edits, sum.seen, sum.tests, sum.changed = sum.edits+c.edits, sum.seen+c.seen, sum.tests+c.tests, sum.changed+c.changed
						for rule, k := range c.kept {
							sum.kept[rule] += k
						}
					}
				}, func(rule int, text string) {
					mu.Lock()
					defer mu.Unlock()
					if wrongs[rule]++; rule == 0 && wrongs[rule] <= 5 {
						t.Errorf("WRONG KEEP: %s", text)
					}
				})
			}
			if err != nil {
				mu.Lock()
				defer mu.Unlock()
				if failed++; failed <= 5 {
					t.Errorf("seed %d: %v", seed+i, err)
				}
			}
		})
	}
	wg.Wait()
	for _, kind := range slices.Sorted(maps.Keys(counts)) {
		c := counts[kind]
		t.Logf("%-70s %5d edits, %5d of them change an answer; %6d tests, %6d see something else; kept %v", kind, c.edits, c.seen, c.tests, c.changed, c.kept)
	}
	t.Logf("%d programs, %d of them failed; wrong: %v", programs, failed, wrongs)
	for rule, n := range wrongs[1:] {
		if n == 0 {
			t.Errorf("rule %d is wrong on purpose and kept nothing wrongly, so these programs show nothing", 1+rule)
		}
	}
}
