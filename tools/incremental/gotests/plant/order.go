package main

import (
	"cmp"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/analysis"
)

// orderKind begins the kind of each change that only puts what starts into another order.
const orderKind = "order: "

// Real code seldom depends on the order of what starts, so a change of the order alone shows little there. prepare therefore writes some
// real start-up variables in another way before anything is recorded: their value is what it was, but only in this order. Each of its
// changes then puts that order the other way round, and the variable loses its value.
//
// The real variable keeps its name. Its first value moves to a new variable, and the real one gets it from there, before other start-up
// code takes it away.
type preparation struct {
	// base are the files of the checkout with every variable prepared, by their whole text.
	base    map[string]string
	changes []change
	// tests are some of those that use a prepared variable, by few steps.
	tests []string
}

// victim is a variable of our own whose first value does nothing else, and which a test uses.
type victim struct {
	id, path, clause, dir, file string
	name                        string
	// name stands at at, and its declaration, with others where they share one, from from to until.
	at, from, until int
	// typ is the type as the source spells it, or empty.
	typ string
	// plain is a first value that the compiler makes at the start without code of ours, such as a map of constants.
	plain bool
	tests []string
}

// insert is a text that takes the place of what stands from at to until.
type insert struct {
	at, until int
	text      string
}

func insertAll(src string, list []insert) string {
	list = slices.Clone(list)
	slices.SortStableFunc(list, func(x, y insert) int { return cmp.Compare(y.at, x.at) })
	for _, e := range list {
		src = src[:e.at] + e.text + src[e.until:]
	}
	return src
}

// form is one way to let a value depend on the order, and one change of that order.
type form struct{ how, edit string }

// The ways. In the first four the real variable copies another one, which start-up code clears afterwards: by its name, through a pointer,
// by a function that a variable holds, or by a method of an interface. In inits both are init functions. In late the real variable is
// given its value by code that gets to another one through an interface, which Go does not see as a dependency. In the last four, new
// packages do it. In unset the real variable loses its value if start-up code finds another variable without one; that one's first value
// is of a form for which the compiler writes start-up code, and there is a form for each of these.
const (
	byName      = "a copy of a variable that other start-up code clears by its name"
	byPointer   = "a copy of a variable that other start-up code clears through a pointer"
	byFunction  = "a copy of a variable that a function value clears"
	byInterface = "a copy of a variable that a method of an interface clears"
	inits       = "two init functions, of which one clears what the other copies"
	late        = "a variable that is read through an interface, perhaps before it has its value"
	otherInit   = "a copy of a variable of another package that an init function of a third one sets"
	otherVar    = "a copy of a variable of another package that a variable of a third one sets"
	otherIdle   = "a copy of a variable of another package, which waits for a package without start-up code"
	unset       = "a variable that start-up code may find before it has its value, "

	swapped  = "two declarations swapped"
	moved    = "a declaration in another file"
	renamed  = "a file with another name"
	imported = "a package imported newly, which so starts earlier"
	started  = "the first import of a package without start-up code"
)

// madeAtStart are first values for which the compiler writes start-up code, and how to ask whether a variable lacks it yet.
var madeAtStart = []struct{ value, lacks string }{
	{"new(int)", "%s == nil"},
	{"make(map[int]int)", "%s == nil"},
	{"make(chan int)", "%s == nil"},
	{"map[int]int{1: 1}", "%s == nil"},
	{"make([]int, 3)", "%s == nil"},
	{"make(map[int]int, 9)", "%s == nil"},
	{"struct{ m map[int]int }{map[int]int{1: 1}}", "%s.m == nil"},
	{"&struct{ m map[int]int }{map[int]int{1: 1}}", "%s.m == nil"},
	{"[]map[int]int{{1: 1}}", "%s[0] == nil"},
}

func forms() (out []form) {
	for _, how := range []string{byName, byPointer, byFunction, byInterface, inits, late} {
		for _, edit := range []string{swapped, moved, renamed} {
			out = append(out, form{how, edit})
		}
	}
	for i, made := range madeAtStart {
		out = append(out, form{unset + made.value, []string{swapped, moved, renamed}[i%3]})
	}
	return append(out, form{otherInit, imported}, form{otherVar, imported}, form{otherIdle, imported}, form{otherIdle, started})
}

const plantedHelp = `
type plantedGetter interface{ get() any }

type plantedSetter interface{ set() }

func plantedAs[T any](v any) T { x, _ := v.(T); return x }

func plantedPick[T any](bad bool, v T) T {
	if bad {
		var none T
		return none
	}
	return v
}

func plantedClear[T any](p *T) int {
	var none T
	*p = none
	return 0
}

func plantedCall(f func()) int { f(); return 0 }

type plantedBox[T any] struct{ v T }

//go:noinline
func plantedKeep[T any](v T) T { return v }

func plantedSet[T any](s plantedSetter, _ T) int { s.set(); return 0 }
`

// victims finds the variables, with the tests that get to them in few steps.
func victims(b *analysis.Binary) ([]victim, error) {
	uses, at, back := map[string]analysis.Use{}, map[string]int{}, make([][]int, len(b.Uses))
	for i, u := range b.Uses {
		uses[u.ID], at[u.ID] = u, i
		for _, j := range u.Refs {
			back[j] = append(back[j], i)
		}
	}
	tests := map[int]string{}
	for _, name := range b.Tests {
		for _, path := range []string{b.Path, b.Path + "_test"} {
			if i, ok := at[path+"."+name]; ok {
				tests[i] = name
			}
		}
	}
	usedBy := func(id string) (found []string) {
		seen, todo := map[int]bool{at[id]: true}, []int{at[id]}
		for range 3 {
			var next []int
			for _, i := range todo {
				for _, j := range back[i] {
					if name, isTest := tests[j]; isTest && !slices.Contains(found, name) {
						found = append(found, name)
					}
					if !seen[j] {
						seen[j], next = true, append(next, j)
					}
				}
			}
			if len(found) > 0 {
				return found
			}
			todo = next
		}
		return nil
	}
	var out []victim
	done := map[string]bool{}
	for _, p := range b.Packages {
		if !p.Own || done[p.Path] {
			continue
		}
		done[p.Path] = true
		for _, name := range p.GoFiles {
			if strings.HasSuffix(name, "_test.go") {
				continue
			}
			src, err := os.ReadFile(name)
			if err != nil {
				return nil, err
			}
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, name, src, parser.ParseComments|parser.SkipObjectResolution)
			if err != nil {
				return nil, err
			}
			offset := func(pos token.Pos) int { return fset.Position(pos).Offset }
			text := func(n ast.Node) string { return string(src[offset(n.Pos()):offset(n.End())]) }
			for _, d := range file.Decls {
				g, ok := d.(*ast.GenDecl)
				if !ok || g.Tok != token.VAR {
					continue
				}
				from := g.Pos()
				if g.Doc != nil {
					from = g.Doc.Pos()
				}
				for _, spec := range g.Specs {
					s := spec.(*ast.ValueSpec)
					for i, n := range s.Names {
						id := p.Path + "." + n.Name
						plain := uses[id].Starts && !uses[id].Runs
						if n.Name == "_" || i >= len(s.Values) {
							continue
						}
						if _, _, _, ok := without(s.Values[i]); uses[id].Runs && !ok {
							continue
						}
						v := victim{plain: plain, id: id, path: p.Path, clause: file.Name.Name, dir: p.Dir, file: name, name: n.Name, at: offset(n.Pos()), from: offset(from), until: offset(g.End())}
						switch value := ast.Unparen(s.Values[i]).(type) {
						case *ast.CompositeLit:
							if array, isArray := value.Type.(*ast.ArrayType); value.Type != nil && (!isArray || array.Len == nil) {
								v.typ = text(value.Type)
							}
						case *ast.CallExpr:
							if text(value.Fun) == "errors.New" {
								v.typ = "error"
							}
						}
						if s.Type != nil {
							v.typ = text(s.Type)
						}
						if v.tests = usedBy(id); len(v.tests) > 0 {
							out = append(out, v)
						}
					}
				}
			}
		}
	}
	return out, nil
}

// top gives the directory and the path of the module that a package of ours is in.
func top(dir, path string) (string, string) {
	for filepath.Base(dir) == filepath.Base(path) && strings.Contains(path, "/internal") {
		dir, path = filepath.Dir(dir), path[:strings.LastIndex(path, "/")]
	}
	return dir, path
}

func prepare(b *analysis.Binary, random *rand.Rand, n int) (*preparation, error) {
	all, err := victims(b)
	if err != nil {
		return nil, err
	}
	if len(all) < n {
		return nil, fmt.Errorf("only %d start-up variables can be prepared, and not %d", len(all), n)
	}
	random.Shuffle(len(all), func(i, j int) { all[i], all[j] = all[j], all[i] })
	spelled := func(v victim) bool { return v.typ != "" && !strings.Contains(v.typ, ".") }
	isMap := func(v victim) bool { return strings.HasPrefix(v.typ, "map[") && !strings.Contains(v.typ, ".") }
	kinds := forms()
	random.Shuffle(len(kinds), func(i, j int) { kinds[i], kinds[j] = kinds[j], kinds[i] })
	p := &preparation{base: map[string]string{}}
	type one struct {
		victim
		form
		// before and after are new files, and into what goes into the file of the variable before and after the change.
		before, after map[string]string
		into          [2][]insert
	}
	var list []one
	inFile := map[string][]int{}
	for i := range n {
		f := kinds[i%len(kinds)]
		// A test seldom notices that an error is gone, where it asks whether one thing is the other. So every second variable is a map, as
		// long as there are any.
		k := -1
		if (i+i/len(kinds))%2 == 0 {
			k = slices.IndexFunc(all, isMap)
		}
		if k < 0 && f.how == late {
			k = slices.IndexFunc(all, spelled)
		}
		if k < 0 {
			if k = 0; f.how == late {
				f.how = byName
			}
		}
		v := all[k]
		all = slices.Delete(all, k, k+1)
		id := strconv.Itoa(i)
		first, from := "plantedFirst"+id, "plantedFrom"+id
		o := one{victim: v, form: f, before: map[string]string{}, after: map[string]string{}}
		write := func(to map[string]string, name, text string) {
			to[filepath.Join(v.dir, name)] = "package " + v.clause + "\n\n" + text
		}
		rename := insert{at: v.at, until: v.at + len(v.name), text: first}
		// The compiler lays many first values down as data, and the copies of them too, so that nothing ever finds the variable without its
		// value, whatever comes first. This one is made while the program starts.
		made := fmt.Sprintf("var %s = plantedKeep(%s)\n", from, first)
		if spelled(v) {
			made = fmt.Sprintf("var %s = plantedBox[%s]{%s}.v\n", from, v.typ, first)
		}
		switch {
		case f.how == otherInit || f.how == otherVar || f.how == otherIdle:
			dir, path := top(v.dir, v.path)
			dir, path = filepath.Join(dir, "internal", "planted", "n"+id), path+"/internal/planted/n"+id
			sets := "func init() { state.Bad = true }\n"
			if f.how == otherVar {
				sets = "var _ = func() int { state.Bad = true; return 0 }()\n"
			}
			write(o.before, "planted"+id+".go", fmt.Sprintf("import (\n\t%q\n\t_ %q\n)\n\nvar %s = plantedPick(aacopy.Bad, %s)\n", path+"/aacopy", path+"/zzset", v.name, first))
			copies := func(more string) string {
				return fmt.Sprintf("package aacopy\n\nimport (\n\t%q\n%s)\n\n// Bad is what the other one was when this package started.\nvar Bad = state.Bad\n", path+"/state", more)
			}
			o.before[filepath.Join(dir, "state", "state.go")] = "package state\n\n// Bad is set by another package.\nvar Bad bool\n"
			o.before[filepath.Join(dir, "zzset", "zzset.go")] = fmt.Sprintf("package zzset\n\nimport %q\n\n", path+"/state") + sets
			at := filepath.Join(dir, "aacopy", "aacopy.go")
			o.before[at], o.after[at] = copies(""), copies(fmt.Sprintf("\t_ %q\n", path+"/zzset"))
			if f.how == otherIdle {
				// The linker lets nothing wait for a package without start-up code, and so its name, which sorts last, means nothing.
				idle, name := "package zzzidle\n", filepath.Join(dir, "zzzidle", "zzzidle.go")
				o.before[name], o.before[at] = idle, copies(fmt.Sprintf("\t_ %q\n", path+"/zzzidle"))
				o.after[at] = copies(fmt.Sprintf("\t_ %q\n\t_ %q\n", path+"/zzset", path+"/zzzidle"))
				if f.edit == started {
					delete(o.after, at)
					o.after[name] = idle + "\nimport _ \"os\"\n"
				}
			}
		case strings.HasPrefix(f.how, unset):
			value := "plantedValue" + id
			made := madeAtStart[slices.IndexFunc(madeAtStart, func(m struct{ value, lacks string }) bool { return unset+m.value == f.how })]
			write(o.before, "planted"+id+".go", fmt.Sprintf("type plantedHolder%s struct{}\n\nfunc (plantedHolder%[1]s) get() any { return %[2]s }\n", id, fmt.Sprintf(made.lacks, value)))
			shared := fmt.Sprintf("var %s = %s\n", value, made.value)
			reader := fmt.Sprintf("var %s = plantedPick(plantedAs[bool](plantedGetter(plantedHolder%s{}).get()), %s)\n", v.name, id, first)
			// The real first value has to be there before both, so they stand in files whose names sort last.
			a, c, m := "zzz_planted"+id+"_a.go", "zzz_planted"+id+"_c.go", "zzz_planted"+id+"_m.go"
			switch f.edit {
			case swapped:
				write(o.before, m, shared+"\n"+reader)
				write(o.after, m, reader+"\n"+shared)
			case moved:
				write(o.before, c, shared)
				write(o.before, m, reader)
				write(o.after, c, reader+"\n"+shared)
				write(o.after, m, "")
			case renamed:
				write(o.before, c, shared)
				write(o.before, m, reader)
				write(o.after, a, reader)
				o.after[filepath.Join(v.dir, m)] = ""
			}
		case f.how == late:
			if v.plain {
				rename.text, made = from, ""
			}
			holder := fmt.Sprintf("type plantedHolder%s struct{}\n\nfunc (plantedHolder%[1]s) get() any { return %[2]s }\n", id, from)
			reader := fmt.Sprintf("var %s = plantedAs[%s](plantedGetter(plantedHolder%s{}).get())\n", v.name, v.typ, id)
			switch f.edit {
			case swapped:
				write(o.before, "planted"+id+".go", holder)
				o.into = [2][]insert{{{v.until, v.until, "\n\n" + made + "\n" + reader}}, {{v.from, v.from, reader + "\n"}, {v.until, v.until, "\n\n" + made}}}
			case moved:
				o.into = [2][]insert{{{v.until, v.until, "\n\n" + made}}, {{v.until, v.until, "\n\n" + made}}}
				write(o.before, "aaa_planted"+id+".go", holder)
				write(o.before, "zzz_planted"+id+".go", reader)
				write(o.after, "aaa_planted"+id+".go", holder+"\n"+reader)
				write(o.after, "zzz_planted"+id+".go", "")
			case renamed:
				o.into = [2][]insert{{{v.until, v.until, "\n\n" + made}}, {{v.until, v.until, "\n\n" + made}}}
				write(o.before, "planted"+id+".go", holder)
				write(o.before, "zzz_planted"+id+".go", reader)
				write(o.after, "aaa_planted"+id+".go", reader)
				o.after[filepath.Join(v.dir, "zzz_planted"+id+".go")] = ""
			}
		default:
			shared, reader := made, fmt.Sprintf("var %s = %s\n", v.name, from)
			writer := fmt.Sprintf("var _ = plantedClear(&%s)\n", from)
			switch f.how {
			case byPointer:
				shared += fmt.Sprintf("\nvar plantedPointer%s = &%s\n", id, from)
				writer = fmt.Sprintf("var _ = plantedClear(plantedPointer%s)\n", id)
			case byFunction:
				shared += fmt.Sprintf("\nvar plantedFunction%s = func() { plantedClear(&%s) }\n", id, from)
				writer = fmt.Sprintf("var _ = plantedCall(plantedFunction%s)\n", id)
			case byInterface:
				shared += fmt.Sprintf("\ntype plantedHolder%s struct{}\n\nfunc (plantedHolder%[1]s) set() { plantedClear(&%[2]s) }\n", id, from)
				writer = fmt.Sprintf("var _ = plantedSet(plantedHolder%s{}, %s)\n", id, first)
			case inits:
				shared += fmt.Sprintf("\nvar %s = %s\n", v.name, first)
				reader, writer = fmt.Sprintf("func init() { %s = %s }\n", v.name, from), fmt.Sprintf("func init() { plantedClear(&%s) }\n", from)
			}
			c, m, t := "planted"+id+"_c.go", "planted"+id+"_m.go", "planted"+id+"_t.go"
			switch f.edit {
			case swapped:
				write(o.before, m, shared+"\n"+reader+"\n"+writer)
				write(o.after, m, shared+"\n"+writer+"\n"+reader)
			case moved:
				write(o.before, c, shared)
				write(o.before, m, reader)
				write(o.before, t, writer)
				write(o.after, c, shared+"\n"+writer)
				write(o.after, t, "")
			case renamed:
				// What is cleared has its value before the other file, whichever name that one has.
				write(o.before, "planted"+id+"_a.go", shared)
				write(o.before, m, reader)
				write(o.before, t, writer)
				write(o.after, c, writer)
				o.after[filepath.Join(v.dir, t)] = ""
			}
		}
		for side := range o.into {
			o.into[side] = append(o.into[side], rename)
		}
		help := filepath.Join(v.dir, "planted_help.go")
		p.base[help] = "package " + v.clause + "\n" + plantedHelp
		maps.Copy(p.base, o.before)
		inFile[v.file] = append(inFile[v.file], i)
		list = append(list, o)
		// A few for each, so that one variable does not take all the processes.
		for _, test := range v.tests[:min(3, len(v.tests))] {
			if !slices.Contains(p.tests, test) {
				p.tests = append(p.tests, test)
			}
		}
	}
	// whole gives a file with what goes into it for each variable, for one of them as after its change.
	whole := func(file string, changed int) (string, error) {
		src, err := os.ReadFile(file)
		if err != nil {
			return "", err
		}
		var in []insert
		for _, i := range inFile[file] {
			side := 0
			if i == changed {
				side = 1
			}
			in = append(in, list[i].into[side]...)
		}
		return insertAll(string(src), in), nil
	}
	for file := range inFile {
		if p.base[file], err = whole(file, -1); err != nil {
			return nil, err
		}
	}
	for i, o := range list {
		c := change{kind: orderKind + o.edit + ", " + o.how, decl: o.id, reads: o.id, file: o.file, more: map[string]string{}}
		for name, text := range o.after {
			if text == "" {
				c.gone = append(c.gone, name)
			} else {
				c.more[name] = text
			}
		}
		if text, err := whole(o.file, i); err != nil {
			return nil, err
		} else if text != p.base[o.file] {
			c.more[o.file] = text
		}
		p.changes = append(p.changes, c)
	}
	return p, nil
}

// lay writes the prepared files into the checkouts and gives what puts them back. from is the checkout that they were made for.
func (p *preparation) lay(from string, trees []string) (restore func() error, err error) {
	type was struct {
		name string
		data []byte
	}
	var held []was
	restore = func() error {
		var errs []error
		for _, w := range slices.Backward(held) {
			if w.data == nil {
				errs = append(errs, os.Remove(w.name))
				// The directories of new packages go too. One that holds anything else stays.
				for dir := filepath.Dir(w.name); os.Remove(dir) == nil; dir = filepath.Dir(dir) {
				}
				continue
			}
			errs = append(errs, os.WriteFile(w.name, w.data, 0o644))
		}
		return errors.Join(errs...)
	}
	for _, tree := range trees {
		for name, text := range p.base {
			rel, err := filepath.Rel(from, name)
			if err != nil {
				return restore, err
			}
			name = filepath.Join(tree, rel)
			data, err := os.ReadFile(name)
			if errors.Is(err, os.ErrNotExist) {
				data, err = nil, os.MkdirAll(filepath.Dir(name), 0o755)
			}
			if err != nil {
				return restore, err
			}
			held = append(held, was{name, data})
			if err := os.WriteFile(name, []byte(text), 0o644); err != nil {
				return restore, err
			}
		}
	}
	return restore, nil
}

// orders makes changes of the order in the code as it stands: two first values swapped, a file with another name, a package imported
// newly. It gives more of them than n, since some do not build and some leave everything in its order.
func orders(b *analysis.Binary, random *rand.Rand, n int) ([]change, error) {
	uses := map[string]analysis.Use{}
	for _, u := range b.Uses {
		uses[u.ID] = u
	}
	var swaps, names, imports []change
	type pkg struct{ path, clause, dir string }
	var own []pkg
	done := map[string]bool{}
	for _, p := range b.Packages {
		if !p.Own || done[p.Path] || strings.Contains(p.Path, "/internal/planted/") {
			continue
		}
		done[p.Path] = true
		clause := ""
		for _, name := range p.GoFiles {
			if strings.Contains(filepath.Base(name), "planted") {
				continue
			}
			src, err := os.ReadFile(name)
			if err != nil {
				return nil, err
			}
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, name, src, parser.SkipObjectResolution)
			if err != nil {
				return nil, err
			}
			if !strings.HasSuffix(name, "_test.go") {
				clause = file.Name.Name
			}
			var specs []insert
			var ids []string
			starts := false
			for _, d := range file.Decls {
				if f, ok := d.(*ast.FuncDecl); ok && f.Recv == nil && f.Name.Name == "init" {
					starts = true
				}
				g, ok := d.(*ast.GenDecl)
				if !ok || g.Tok != token.VAR {
					continue
				}
				for _, spec := range g.Specs {
					s := spec.(*ast.ValueSpec)
					id := p.Path + "." + s.Names[0].Name
					if len(s.Values) == 0 || !uses[id].Runs && !uses[id].Starts || strings.Contains(s.Names[0].Name, "planted") {
						continue
					}
					at, until := fset.Position(s.Pos()).Offset, fset.Position(s.End()).Offset
					specs, ids, starts = append(specs, insert{at, until, string(src[at:until])}), append(ids, id), true
				}
			}
			if starts {
				to := filepath.Join(filepath.Dir(name), oneOf(random, "aaa_", "zzz_")+filepath.Base(name))
				names = append(names, change{kind: orderKind + renamed + ", as the code stands", decl: cmp.Or(append(ids, p.Path)...), file: name, more: map[string]string{to: string(src)}, gone: []string{name}})
			}
			if len(specs) > 1 {
				for range min(3, len(specs)-1) {
					i := random.IntN(len(specs) - 1)
					j := i + 1 + random.IntN(len(specs)-1-i)
					x, y := specs[i], specs[j]
					x.text, y.text = y.text, x.text
					swaps = append(swaps, change{kind: orderKind + swapped + ", as the code stands", decl: ids[i], reads: ids[j], file: name, more: map[string]string{name: insertAll(string(src), []insert{x, y})}})
				}
			}
		}
		if clause != "" && clause != "main" {
			own = append(own, pkg{p.Path, clause, p.Dir})
		}
	}
	needs := map[string][]string{}
	for _, p := range b.Packages {
		needs[p.ID] = slices.Collect(maps.Values(p.Imports))
	}
	reaches := func(from, to string) bool {
		seen, todo := map[string]bool{from: true}, []string{from}
		for len(todo) > 0 {
			next := needs[todo[len(todo)-1]]
			todo = todo[:len(todo)-1]
			for _, id := range next {
				if id == to {
					return true
				}
				if !seen[id] {
					seen[id], todo = true, append(todo, id)
				}
			}
		}
		return false
	}
	for range 50 * n {
		if len(own) < 2 || len(imports) >= 10*n {
			break
		}
		x, y := oneOf(random, own...), oneOf(random, own...)
		if x == y || reaches(x.path, y.path) || reaches(y.path, x.path) {
			continue
		}
		name := filepath.Join(x.dir, "zz_planted_import.go")
		first := ""
		for _, p := range b.Packages {
			if p.Path == x.path && len(p.GoFiles) > 0 {
				first = p.GoFiles[0]
			}
		}
		imports = append(imports, change{kind: orderKind + imported + ", as the code stands", decl: y.path, file: first, more: map[string]string{name: fmt.Sprintf("package %s\n\nimport _ %q\n", x.clause, y.path)}})
	}
	for _, list := range [][]change{swaps, names} {
		random.Shuffle(len(list), func(i, j int) { list[i], list[j] = list[j], list[i] })
	}
	var out []change
	for i := range max(len(swaps), len(names), len(imports)) {
		for _, list := range [][]change{swaps, names, imports} {
			if i < len(list) && len(out) < 12*n {
				c := list[i]
				c.bare = true
				out = append(out, c)
			}
		}
	}
	if n > 0 && len(out) < n {
		return nil, fmt.Errorf("only %d changes of the order can be made in the code as it stands, and not %d", len(out), n)
	}
	return out, nil
}

func oneOf[T any](random *rand.Rand, list ...T) T { return list[random.IntN(len(list))] }
