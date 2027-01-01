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
	return fmt.Sprintf("%T", v)
}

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
// pointer, F for a function, G for a variable that holds one, and I for an init function. Its text names only declarations with a lower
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

// startPkg can import those that stand before it in the program.
type startPkg struct {
	name   string
	files  []startFile
	blank  []string
	number int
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
	if name, ok := p.cell(random, at, below, "V"); ok {
		return name
	}
	return `errors.New("nothing to read")`
}

// body is what a function does: it reads something, or writes something first.
func (p *startProgram) body(random *rand.Rand, at, below int, by string) string {
	says := p.reads(random, at, below)
	switch name, ok := p.cell(random, at, below, "VNLR"); {
	case !ok || random.IntN(5) < 3:
		return "return " + says
	case strings.Contains(name, "V"):
		return name + " = errors.New(" + strconv.Quote("by "+by) + "); return " + says
	case strings.Contains(name, "N"):
		return name + "++; return " + says
	case strings.Contains(name, "L"):
		return name + " = append(" + name + ", " + says + "); return " + says
	default:
		return "return base.Put(" + name + ", " + strconv.Quote(by) + ", " + says + ")"
	}
}

const inTests, everyNumber = 1000, 1 << 30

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

var startKindsOf = []byte("VVVVVVVVNLRPFFGG")

func newStartProgram(random *rand.Rand) startProgram {
	p := startProgram{}
	names := []string{"aa", "bb", "cc", "dd", "ee"}
	random.Shuffle(len(names), func(i, j int) { names[i], names[j] = names[j], names[i] })
	for i, name := range append(names[:1+random.IntN(3)], "m") {
		k := startPkg{name: name}
		for j := range 1 + random.IntN(3) {
			k.files = append(k.files, startFile{name: string(rune('p'+j)) + ".go"})
		}
		if name == "m" {
			k.files = append(k.files, startFile{name: "s_test.go"})
		}
		p.pkgs = append(p.pkgs, k)
		// The names come first, because a method may get to what stands behind it.
		n := 4 + random.IntN(7)
		for range n {
			p.put(random, i, startKindsOf[random.IntN(len(startKindsOf))])
		}
		for range random.IntN(3) {
			p.put(random, i, 'I')
		}
		for f := range p.pkgs[i].files {
			for d := range p.pkgs[i].files[f].decls {
				one := &p.pkgs[i].files[f].decls[d]
				one.text = p.text(random, i, one.kind, one.number)
			}
		}
	}
	last := len(p.pkgs) - 1
	for range 8 {
		name, _ := p.cell(random, last, everyNumber, "VVNLRPFG")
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
		at := random.IntN(len(p.pkgs))
		if at == 0 {
			return false
		}
		name := p.pkgs[random.IntN(at)].name
		p.pkgs[at].blank = append(p.pkgs[at].blank, name)
		return true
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
}

func (w *startWorld) write(p startProgram) error {
	for _, name := range w.held {
		if err := os.Remove(filepath.Join(w.dir, name)); err != nil {
			return err
		}
	}
	w.held = nil
	for name, text := range p.sources() {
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
	p, err := groups.Of(b)
	if err != nil {
		return nil, nil, "", err
	}
	if p.Unknown != "" {
		return nil, nil, "", errors.New(p.Unknown)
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
	cmd := exec.Command("go", "test", "-c", "-vet=off", "-overlay="+overlay, "-o", program, ".")
	cmd.Dir = w.dir
	if text, err := cmd.CombinedOutput(); err != nil {
		return nil, nil, "", fmt.Errorf("%w\n%s", err, text)
	}
	return p, tables, program, nil
}

// sees runs one test in a process of its own and gives what it printed, and where its flags went.
func (w *startWorld) sees(program, test string) (says, ran string, err error) {
	ran, err = os.MkdirTemp(filepath.Dir(w.dir), "ran")
	if err != nil {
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
	edits, tests, changed int
	kept                  [3]int
}

var startRules = []string{"every start-up variable counts for all", "a harmless one counts for its users", "blind to what starts"}

// tryStarts makes a program and its edits, and says what each rule got wrong.
func tryStarts(dir, store string, seed uint64, edits int, count func(kind string, c startCount), wrong func(rule int, text string)) error {
	random := rand.New(rand.NewPCG(seed, 9656))
	w := &startWorld{dir: filepath.Join(dir, "s"), store: store}
	p := newStartProgram(random)
	if err := w.write(p); err != nil {
		return err
	}
	was, tables, program, err := w.build()
	if err != nil {
		return fmt.Errorf("the program does not build: %w\n%s", err, differing(nil, p.sources()))
	}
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
	before := p.sources()
	for range edits {
		q := p.clone()
		var kinds []string
		for len(kinds) < 1+random.IntN(2)*random.IntN(2) {
			// Every second edit changes the order alone.
			if e := startEdits[random.IntN(len(startEdits))]; (e.isOrder || random.IntN(2) == 0) && e.edit(&q, random) {
				kinds = append(kinds, e.name)
			}
		}
		if err := w.write(q); err != nil {
			return err
		}
		now, _, program, err := w.build()
		if err != nil {
			return fmt.Errorf("%v: %w\n%s", kinds, err, differing(before, q.sources()))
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
			blind.Start, blind.StartByUse = now.Start, now.StartByUse
			var kept [3]bool
			kept[0], _ = r.Holds(now, groups.Rule{})
			kept[1], _ = r.Holds(now, groups.Rule{StartByUse: true})
			kept[2], _ = blind.Holds(now, groups.Rule{StartByUse: true})
			for rule, k := range kept {
				if k {
					c.kept[rule]++
				}
				if k && says != saw[i] {
					wrong(rule, fmt.Sprintf("seed %d, %s, %s: kept by the rule %q. It said %q and says %q now\n%s", seed, strings.Join(kinds, " and "), test, startRules[rule], saw[i], says, differing(before, q.sources())))
				}
			}
		}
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
// and for others. The third rule does not look at what starts: it has to be wrong, or the programs show nothing.
func TestNoRuleKeepsATestThatSeesAnotherStart(t *testing.T) {
	t.Setenv("GOWORK", "off")
	t.Setenv("GOFLAGS", "-mod=mod")
	programs, edits, seed := numberFrom(t, "START_PROGRAMS", 20), numberFrom(t, "START_EDITS", 10), numberFrom(t, "START_SEED", 1000)
	store := t.TempDir()
	var mu sync.Mutex
	counts, wrongs, failed := map[string]*startCount{}, [3]int{}, 0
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
						sum.edits, sum.tests, sum.changed = sum.edits+c.edits, sum.tests+c.tests, sum.changed+c.changed
						for rule, k := range c.kept {
							sum.kept[rule] += k
						}
					}
				}, func(rule int, text string) {
					mu.Lock()
					defer mu.Unlock()
					if wrongs[rule]++; rule < 2 && wrongs[rule] <= 5 {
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
		t.Logf("%-70s %5d edits, %6d tests, %6d see something else; kept %d, %d and %d", kind, c.edits, c.tests, c.changed, c.kept[0], c.kept[1], c.kept[2])
	}
	t.Logf("%d programs, %d of them failed; wrong: %d, %d and %d", programs, failed, wrongs[0], wrongs[1], wrongs[2])
	if wrongs[2] == 0 {
		t.Error("a rule that is blind to what starts was never wrong, so these programs show nothing")
	}
}
