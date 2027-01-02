package compiled

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Two packages make the same generic functions for themselves, and one of them is built without the code of any call in its place, so their copies
// differ. The package aa has constants only, and its file no symbol. The rest has one of each thing that the compiler makes something special of.
var sample = map[string]string{
	"go.mod":    "module ex\n\ngo 1.27\n",
	"a/a.go":    "package a\n" + uses,
	"b/b.go":    "package b\n" + uses,
	"b.go":      "package ex\n\nfunc spread(n int) int\n",
	"b_amd64.s": "#include \"textflag.h\"\n\nTEXT \u00b7spread(SB), NOSPLIT, $0-16\n\tMOVQ n+0(FP), AX\n\tADDQ \u00b7first(SB), AX\n\tMOVQ AX, ret+8(FP)\n\tRET\n",
	"b_arm64.s": "#include \"textflag.h\"\n\nTEXT \u00b7spread(SB), NOSPLIT, $0-16\n\tMOVD n+0(FP), R0\n\tMOVD \u00b7first(SB), R1\n\tADD R1, R0\n\tMOVD R0, ret+8(FP)\n\tRET\n",
	"aa/aa.go":  "package aa\n\nconst One = 1\n",
	"ex.go": `package ex

import (
	"errors"
	"fmt"
	"io"

	"ex/a"
	"ex/aa"
	"ex/b"
)

var first = 5

type shape interface{ area() float64 }

type square struct{ side float64 }

func (s square) area() float64 { return s.side * s.side }

type named struct {
	square
	io.Reader
	name string
}

var table = map[string]func(int) int{"a": func(n int) int { return n + 1 }, "b": twice, "c": spread, "d": nil, "e": nil, "f": nil, "g": nil, "h": nil, "i": nil, "j": nil,
	"k": nil, "l": nil, "m": nil, "n": nil, "o": nil, "p": nil, "q": nil, "r": nil, "s": nil, "t": nil, "u": nil, "v": nil, "w": nil, "x": nil, "y": nil, "z": nil}

var large [1 << 12]byte

// The compiler puts the code of row in place of each call, and then the file has the functions in it once more for each, under one name. The program has one.
func rows(n int) []func() func() string {
	row := func(words []string) func() func() string {
		return func() func() string {
			text := fmt.Sprint(words, n)
			return func() string { return text + "." }
		}
	}
	return []func() func() string{row([]string{"one"}), row([]string{"two", "three"}), row(nil)}
}

// These get one name after the build.
//
//go:noinline
func twin1(n int) int { return 7*n + 1 }

//go:noinline
func twin2(n int) int { return 7*n + 1 }

func twice(n int) int { return 2 * n }

func kind(v any) (text string) {
	defer func() {
		if r := recover(); r != nil {
			text = fmt.Sprint(r)
		}
	}()
	switch v := v.(type) {
	case shape:
		return fmt.Sprintf("area %.1f", v.area())
	case string:
		switch v {
		case "one", "two", "three", "four", "five", "six", "seven", "eight", "nine":
			return "a number"
		}
		return v
	case error:
		return v.Error()
	}
	panic(errors.New("no kind"))
}

func Both(m map[string]int) int {
	large[len(m)] = aa.One
	kind(named{square: square{2}, name: "n"})
	kind(&named{})
	for _, row := range rows(twin1(1) + twin2(1)) {
		kind(row()())
	}
	return a.Use(m) + b.Use(m) + table["a"](first)
}
`,
	"ex_test.go": "package ex\n\nimport \"testing\"\n\nfunc TestBoth(t *testing.T) { Both(map[string]int{\"x\": 1}) }\n",
}

const uses = `
import (
	"maps"
	"slices"
	"strings"
	"sync"
)

var held sync.Map

func Use(m map[string]int) int {
	keys := slices.Sorted(maps.Keys(m))
	slices.SortFunc(keys, strings.Compare)
	held.Store(len(keys), m)
	if _, found := held.LoadOrStore(1, keys); found {
		return slices.Index(keys, "x")
	}
	return len(slices.Max(keys))
}
`

// built builds the sample, and gives the go command's working directory, the program, and the compiler's listing of it.
func built(t *testing.T, arch, plain string) (work, program, list string) {
	t.Helper()
	dir := t.TempDir()
	for name, text := range sample {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	work = t.TempDir()
	program, list = filepath.Join(work, "ex.test"), filepath.Join(work, "listing")
	out, err := os.Create(list)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = out.Close() }()
	args := []string{"test", "-c", "-vet=off", "-work", "-ldflags=-w", "-gcflags=all=-dwarf=false -S=2", "-gcflags=" + plain + "=-dwarf=false -S=2 -l", "-asmflags=all=-S=2"}
	arch, race := strings.CutSuffix(arch, " race")
	cgo := "0"
	if race {
		args, cgo = append(args, "-race"), "1"
	}
	cmd := exec.Command("go", append(args, "-o", program, ".")...)
	cmd.Dir, cmd.Stdout, cmd.Stderr = dir, out, out
	cmd.Env = append(cmd.Environ(), "GOTMPDIR="+work, "GOWORK=off", "CGO_ENABLED="+cgo, "GOOS=linux", "GOARCH="+arch)
	if err := cmd.Run(); err != nil {
		text, _ := os.ReadFile(list)
		t.Fatalf("%v\n%s", err, text[max(0, len(text)-4000):])
	}
	return work, program, list
}

func ours(pkg string) bool { return pkg == "ex" || strings.HasPrefix(pkg, "ex/") }

func all(string) bool { return true }

// held reads the files of a build, lets spoil change what was read, and holds that against the program.
func held(t *testing.T, work, program string, every bool, spoil func(p *Program)) *Program {
	t.Helper()
	p, err := left(work, ours)
	if err != nil || p == nil {
		t.Fatal("nothing can be read:", err)
	}
	t.Cleanup(p.Release)
	if spoil != nil {
		spoil(p)
	}
	l, err := open(program)
	if err != nil {
		t.Fatal(err)
	}
	own := ours
	if every {
		own = all
	}
	if err := p.hold(l, own, every); err != nil {
		t.Fatal(err)
	}
	return p
}

// Each symbol of each file, those of Go's own packages too, is held against the compiler's listing and against the program.
func TestEachSymbolIsAsTheCompilerListsItAndAsTheProgramHasIt(t *testing.T) {
	for _, arch := range []string{"amd64", "arm64", "amd64 race"} {
		t.Run(arch, func(t *testing.T) {
			work, program, list := built(t, arch, "ex/a")
			p := held(t, work, program, true, nil)
			in, err := os.Open(list)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = in.Close() }()
			// In the same way as the plug-in asks: nothing of the project counts as changed.
			if asked := held(t, work, program, false, nil); len(asked.proof.against)+len(asked.strangers) > 0 || asked.proof.Functions < 50 {
				t.Errorf("of %d functions of the project: %v; in no file: %q", asked.proof.Functions, asked.proof.against, asked.strangers)
			}
			var w whole
			if err := w.compare(p, in); err != nil {
				t.Fatal(err)
			}
			v := p.proof
			t.Logf("%v\nin the program: %d functions, %d other symbols with a name and %d without, %d bytes, %d places, %d tables beside functions\nwithout a file: %q",
				&w, v.Functions, v.Named, v.Unnamed, v.Bytes, v.Places, v.Tables, p.uncovered())
			if w.Functions < 3000 || v.Functions < 1000 || v.Named < 100 || v.Unnamed < 1000 || v.Tables < 1000 {
				t.Error("UNKNOWN: this compared next to nothing")
			}
			// Of each way in which something is wrong a few.
			many := map[string]int{}
			for _, one := range w.Wrong {
				if many[way(one)]++; many[way(one)] <= 6 {
					t.Error(one)
				}
			}
			for way, n := range many {
				t.Errorf("%d times: %s", n, way)
			}
		})
	}
}

// A reader that takes another symbol than the right one is found out: the function that it was for is named, and counts as changed.
func TestWhatTheReaderTakesWronglyIsNamedAndCountsAsChanged(t *testing.T) {
	work, program, _ := built(t, "amd64", "ex/a")
	home := func(f *Function) []string {
		if strings.HasPrefix(f.Name, "ex") && !strings.Contains(f.Name, ".init") {
			return []string{f.Name}
		}
		return nil
	}
	say := func(spoil func(p *Program)) *Said {
		t.Helper()
		said, err := held(t, work, program, false, spoil).Say(home)
		if err != nil {
			t.Fatal(err)
		}
		return said
	}
	right := say(nil)
	if len(right.Unproven)+len(right.Strangers) > 0 || len(right.Code) < 10 || right.Starts["ex"] == "" {
		t.Fatalf("as it is: %d declarations, unproven %q, strangers %q", len(right.Code), right.Unproven, right.Strangers)
	}
	wrong := map[int][]int32{}
	p := held(t, work, program, false, nil)
	for k := range p.names {
		if n := &p.names[k]; n.at != 0 && len(n.copies) > 1 {
			for _, c := range n.copies {
				if o, i := p.at(int(c)); o.own && p.proof.same(o, i, n.at) != nil {
					wrong[k] = append(wrong[k], c)
				}
			}
		}
	}
	if len(wrong) == 0 {
		t.Fatal("each copy is as the one in the program")
	}
	for name, one := range map[string]struct {
		spoil func(p *Program)
		// named is in what is said, and changed is a declaration that counts as changed, or a package whose start does.
		named, changed string
	}{
		"a copy of a generic function that the program does not have": {func(p *Program) {
			for k, copies := range wrong {
				p.names[k].copies, p.names[k].node = copies, copies[0]
			}
		}, "slices.", "ex/a.Use"},
		"a line that only tells in which order packages start": {func(p *Program) { p.spoilStart(t, "ex") }, "ex..inittask of ex: byte 0, which leads to ", "start ex"},
		"the first symbol behind a file without any": {func(p *Program) {
			// The search found the file without a symbol, which begins at the same number.
			k, none := slices.Index(p.objects, p.byPackage["ex/b"]), *p.byPackage["ex/aa"]
			none.first, none.starts = p.objects[k].first, [6]int{}
			p.objects = slices.Insert(slices.Clone(p.objects), k+1, &none)
			p.index()
		}, "ex/b.Use: ", "ex/b.Use"},
		"another package in place of the right one": {func(p *Program) {
			ex := p.byPackage["ex"]
			for i, o := range ex.others {
				if o != nil && o.pkg == "ex/a" {
					ex.others[i] = p.byPackage["ex/b"]
					return
				}
			}
			t.Fatal("ex does not use ex/a")
		}, "ex.Both: byte ", "ex.Both"},
		"the description of another function": {func(p *Program) {
			for i := range p.functions {
				if p.functions[i].Name == "ex.twice" {
					p.functions[i].Line++
					return
				}
			}
			t.Fatal("no function is called ex.twice")
		}, "ex.twice: the program's table of functions", "ex.twice"},
	} {
		t.Run(name, func(t *testing.T) {
			said := say(one.spoil)
			text := strings.Join(said.Unproven, "\n")
			t.Logf("%d are named: %.600s", len(said.Unproven), text)
			if len(said.Unproven) == 0 || !strings.Contains(text, one.named) {
				t.Errorf("nothing is said of %q", one.named)
			}
			if pkg, is := strings.CutPrefix(one.changed, "start "); is && said.Starts[pkg] == right.Starts[pkg] || !is && one.changed != "" && said.Code[one.changed] == right.Code[one.changed] {
				t.Errorf("%s counts as it did", one.changed)
			}
			for id, was := range right.Code {
				if now := said.Code[id]; now != was && !strings.Contains(text, id) {
					t.Logf("%s counts as changed by way of another", id)
				}
			}
		})
	}
}

// Two packages can have copies that differ in what no program keeps. Then a change of either counts, and copies that are the same count as one.
func TestEachCopyThatTheProgramCanHaveCounts(t *testing.T) {
	work, program, _ := built(t, "amd64", "ex/a")
	say := func(p *Program) *Said {
		t.Helper()
		said, err := p.Say(func(f *Function) []string {
			if strings.HasPrefix(f.Name, "ex") && !strings.Contains(f.Name, ".init") {
				return []string{f.Name}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return said
	}
	p := held(t, work, program, false, nil)
	right := say(p)
	if len(right.Copies) > 0 {
		t.Errorf("of these the program is said not to show which it has: %q", right.Copies)
		for node, more := range p.others {
			if slices.Contains(right.Copies, p.title(node)) {
				t.Logf("%s: %s", p.title(node), p.apart(node, int(more[0])))
			}
		}
	}
	tried, shown := 0, 0
	for k := range p.names {
		n := &p.names[k]
		if n.at == 0 || len(n.copies) < 2 || tried == 60 {
			continue
		}
		for _, one := range n.copies {
			if o, i := p.at(int(one)); !o.isText(i) || one != n.node && !p.proof.alike(int(n.node), int(one), steps) {
				continue
			}
			tried++
			said := say(held(t, work, program, false, func(p *Program) {
				// What its place has to be a multiple of.
				o, i := p.at(int(one))
				o.symbol(i)[17] ^= 64
			}))
			if len(said.Copies) == 0 {
				// Nothing here leads to it.
				continue
			}
			if shown++; !slices.ContainsFunc(said.Copies, func(title string) bool { return strings.HasPrefix(title, n.text) }) || maps.Equal(said.Code, right.Code) {
				t.Errorf("one copy of %s is another one, and %q is said of it", n.text, said.Copies)
			}
		}
	}
	t.Logf("of %d copies changed, %d count", tried, shown)
	if shown < 2 {
		t.Error("UNKNOWN: too few copies were changed")
	}
}

// Two functions of one name can be two places in the program. Each is found, and a change of either counts.
func TestTwoFunctionsOfOneNameAreBothFound(t *testing.T) {
	work, program, _ := built(t, "amd64", "ex/a")
	files := 0
	if err := filepath.WalkDir(filepath.Dir(program), func(at string, e os.DirEntry, err error) error {
		if err != nil || !e.Type().IsRegular() {
			return err
		}
		data, err := os.ReadFile(at)
		if err != nil || !bytes.Contains(data, []byte("ex.twin2")) {
			return err
		}
		files++
		return os.WriteFile(at, bytes.ReplaceAll(data, []byte("ex.twin2"), []byte("ex.twin1")), 0o755)
	}); err != nil || files < 2 {
		t.Fatalf("%d files have the name, of the program and of the compiler: %v", files, err)
	}
	home := func(f *Function) []string {
		if f.Name == "ex.twin1" || strings.HasPrefix(f.Name, "ex.rows") {
			return []string{f.Name}
		}
		return nil
	}
	p := held(t, work, program, false, nil)
	right, err := p.Say(home)
	if err != nil || len(p.proof.against)+len(p.strangers) > 0 {
		t.Fatalf("%v; against the files: %v; in no file: %q", err, p.proof.against, p.strangers)
	}
	places, tried := map[string]map[uint64]bool{}, map[string]int{}
	for i := range p.functions {
		f := &p.functions[i]
		if home(f) == nil || p.proof.at[f.node] == 0 {
			continue
		}
		if places[f.Name] == nil {
			places[f.Name] = map[uint64]bool{}
		}
		places[f.Name][p.proof.at[f.node]] = true
		tried[f.Name]++
		changed := held(t, work, program, false, func(p *Program) {
			o, i := p.at(f.node)
			o.content(i)[0]++
		})
		if said, err := changed.Say(home); err != nil || said.Code[f.Name] == right.Code[f.Name] {
			t.Errorf("one of the functions called %s is another one, and nothing counts as changed (%v)", f.Name, err)
		}
	}
	t.Logf("functions of a name in the files: %v; places of theirs: %v", tried, places)
	if n := len(places["ex.twin1"]); n != 2 || tried["ex.twin1"] != 2 {
		t.Errorf("of two functions of one name %d are found, in %d places", tried["ex.twin1"], n)
	}
	if tried["ex.rows.func1.func1"] < 2 {
		t.Error("UNKNOWN: the compiler wrote no function twice")
	}
}

// What each thread has for itself stands at one distance for all. A function that reaches elsewhere is named.
func TestAnotherDistanceToWhatEachThreadHasIsNamed(t *testing.T) {
	work, program, _ := built(t, "amd64", "ex/a")
	first := held(t, work, program, true, nil)
	data, err := os.ReadFile(program)
	if err != nil {
		t.Fatal(err)
	}
	places, tried := 0, 0
	for n, at := range first.proof.at {
		o, i := first.at(n)
		if at == 0 || !o.isText(i) || first.proof.against[n] != nil {
			continue
		}
		for what := range o.places(i) {
			if binary.LittleEndian.Uint16(what[5:]) != toThread {
				continue
			}
			places++
			code, ok := first.proof.l.bytes(at, uint64(o.size(i)))
			if !ok || len(code) < 32 || tried == 6 || bytes.Count(data, code) != 1 {
				continue
			}
			tried++
			other, from := slices.Clone(data), bytes.Index(data, code)+int(binary.LittleEndian.Uint32(what))
			binary.LittleEndian.PutUint32(other[from:], binary.LittleEndian.Uint32(other[from:])-8)
			name := filepath.Join(t.TempDir(), "other")
			if err := os.WriteFile(name, other, 0o755); err != nil {
				t.Fatal(err)
			}
			if p := held(t, work, name, true, nil); p.proof.against[n] == nil {
				t.Errorf("%s reaches another place of its thread, and nobody says so", o.name(i))
			}
		}
	}
	t.Logf("%d places lead there, and %d were changed", places, tried)
	if places < 3 || tried < 2 {
		t.Error("UNKNOWN: too few places were changed")
	}
}

// apart finds where two copies first differ.
func (p *Program) apart(x, y int) string {
	type pair struct{ x, y int }
	came := map[pair]string{{x, y}: ""}
	for next := []pair{{x, y}}; len(next) > 0; next = next[1:] {
		at := next[0]
		way := came[at] + " > " + p.title(at.x)
		o, i := p.at(at.x)
		q, j := p.at(at.y)
		if s, r := o.symbol(i), q.symbol(j); s[10] != r[10] || !bytes.Equal(s[13:], r[13:]) || !bytes.Equal(unnumbered(o.called(i)), unnumbered(q.called(j))) {
			return fmt.Sprintf("%s: %x and %x, %q and %q of %s", way, s[10:], r[10:], o.called(i), q.called(j), q.pkg)
		}
		if !bytes.Equal(o.content(i), q.content(j)) {
			return fmt.Sprintf("%s: content %.80x and %.80x of %s", way, o.content(i), q.content(j), q.pkg)
		}
		type line struct {
			what []byte
			to   int
			text string
		}
		of := func(o *object, i int) (all []line) {
			for what, r := range o.lines(i) {
				one := line{what, o.node(r), ""}
				if one.to < 0 {
					one.text = string(o.calls(r))
				}
				all = append(all, one)
			}
			return all
		}
		a, b := of(o, i), of(q, j)
		if len(a) != len(b) {
			return fmt.Sprintf("%s: %d and %d lines", way, len(a), len(b))
		}
		for k := range a {
			if !bytes.Equal(a[k].what, b[k].what) || a[k].text != b[k].text || (a[k].to < 0) != (b[k].to < 0) {
				return fmt.Sprintf("%s: line %d: %x %s and %x %s", way, k, a[k].what, a[k].text, b[k].what, b[k].text)
			}
			if to := (pair{a[k].to, b[k].to}); to.x != to.y {
				if _, is := came[to]; !is {
					came[to] = way
					next = append(next, to)
				}
			}
		}
	}
	return "they do not differ"
}

// spoilStart gives a size to the first line of a package's start that names another package's start.
func (p *Program) spoilStart(t *testing.T, pkg string) {
	t.Helper()
	o := p.byPackage[pkg]
	for i := range o.defined() {
		if !bytes.HasSuffix(o.called(i), startTask) {
			continue
		}
		for all := o.part(blockRelocAt, blockRelocs, i, relocSize); len(all) > 0; all = all[relocSize:] {
			if all[4] == 0 {
				all[4] = 8
				return
			}
		}
	}
	t.Fatal("the package starts before or after no other one")
}

// Whatever one byte of a file says otherwise than it did, of a symbol that is in the program, somebody says so.
func TestNoByteOfAFileChangesWithoutAWord(t *testing.T) {
	work, program, _ := built(t, "amd64", "ex/a")
	first := held(t, work, program, false, nil)
	if len(first.proof.against) > 0 {
		t.Fatal("something is said of the files as they are, so this shows nothing")
	}
	var in []int
	for n, at := range first.proof.at {
		// Of what an outside package has for itself only the content counts here, and of a thing with more copies another one can be taken.
		if o, i := first.at(n); at != 0 && len(o.content(i)) > 0 && !o.fixed(i) && (o.entry(i) == nil || len(o.entry(i).copies) == 1) {
			in = append(in, n)
		}
	}
	from := rand.New(rand.NewPCG(9656, 1))
	tried, lines, left, counted := 0, 0, 0, 0
	every := func(*Function) []string { return []string{"all"} }
	right, err := first.Say(every)
	if err != nil {
		t.Fatal(err)
	}
	for range 1000 {
		if tried-left >= 100 && lines >= 40 {
			break
		}
		n := in[from.IntN(len(in))]
		said, numbered := "", false
		p := held(t, work, program, false, func(p *Program) {
			o, i := p.at(n)
			of, at := o.content(i), 0
			if all, what := o.part(blockRelocAt, blockRelocs, i, relocSize), from.IntN(4); len(all) > 0 && what > 0 {
				// The place, what is added to the address, or the number of what stands there.
				of, at = all[from.IntN(len(all)/relocSize)*relocSize:][:relocSize], []int{0, 7, 19}[what-1]
				if of[4] == 0 {
					return
				}
				lines++
				numbered = at == 19 && refAt(of[15:]).pkg == builtin || at == 7 && binary.LittleEndian.Uint16(of[5:])&weak != 0
				said = fmt.Sprintf(" in the line of kind %d that leads to %s", binary.LittleEndian.Uint16(of[5:]), o.calls(refAt(of[15:])))
			} else {
				at = from.IntN(len(of))
				for what := range o.places(i) {
					if off := int(binary.LittleEndian.Uint32(what)); at >= off && at < off+int(what[4]) {
						return
					}
				}
			}
			of[at]++
			tried++
			said = fmt.Sprintf("byte %d of %d for %s of %s%s", at, len(of), o.name(i), o.pkg, said)
		})
		switch {
		case said == "" || len(p.proof.against) > 0:
		case p.proof.at[n] == 0:
			// What names it has another copy, and that one is taken now.
			left++
		case numbered:
			// A number of Go's own list that nothing else here names cannot be held against the program, and neither can what is added to an address that
			// the linker left out. So they have to count themselves.
			counted++
			if now, err := p.Say(every); err != nil || now.Code["all"] == right.Code["all"] {
				t.Errorf("%s is another one, and it does not count (%v)", said, err)
			}
		default:
			t.Errorf("%s is another one, and nobody says so", said)
		}
	}
	t.Logf("%d bytes changed, %d of them in lines, %d in what was no longer taken, and %d that only count themselves", tried, lines, left, counted)
	if tried-left < 50 || lines < 20 {
		t.Error("UNKNOWN: this shows too little")
	}
}
