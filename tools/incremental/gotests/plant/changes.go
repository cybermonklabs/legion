package main

import (
	"cmp"
	"encoding/json"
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

// The kinds of change. The first ones change one declaration, in a way that shows in a test that depends on it. The last ones
// change what runs before the first test.
const (
	panics    = "a function that panics"
	returns   = "a function that returns zero values at once"
	keeps     = "a function that could keep what it gets"
	value     = "a constant with another value"
	prints    = "a type with a new String method"
	encodes   = "a type with a new MarshalJSON method"
	decodes   = "a type with a new UnmarshalJSON method that panics"
	field     = "a struct with a new exported field"
	tag       = "a struct field with another JSON name"
	unmethods = "a type without one of its methods"
	plain     = "another first value of a variable that runs no code"
	quiet     = "another first value of a variable that is a literal or an error"
	emptied   = "no first value any more for a variable that is a literal or an error"
	loud      = "another first value of a variable that counts for all"

	effect  = "a first value that now has a side effect"
	initNew = "a new init function"
	initCut = "an init function that returns at once"
	blank   = "a new variable without a name that has a side effect"
	mainNew = "a new TestMain"

	pickedValue   = "picked: another first value of a variable"
	pickedInit    = "picked: another init function"
	pickedNewInit = "picked: a new init function"
	pickedBlank   = "picked: a new variable without a name that has a side effect"
	pickedEffect  = "picked: a first value that now has a side effect"
)

// startKinds change what runs before the first test, so no process may be kept after them.
var startKinds = []string{effect, initNew, initCut, blank, mainNew, loud}

// change is one edit. decl is the declaration that it changes, or the one whose value the new start-up code takes away. Text goes
// into file between at and until, add goes to the end of the file, more are other files by their whole text, and gone are files that it takes away.
type change struct {
	kind, decl, file string
	at, until        int
	text, add        string
	more             map[string]string
	gone             []string
	// bare says that only the order of the code as it stands changes.
	bare bool
	// groups is in how many of the recorded processes something ran that depends on decl, and reads the declaration whose users
	// run first, where that is another one.
	groups int
	reads  string
}

// pick is a change of what runs before the first test that somebody chose by what the tests read, and gave a reason for, before it
// was made. Chance seldom takes such a value from a test that looks at it.
type pick struct {
	// For is the package under test.
	For string `json:"for"`
	// How is text, where Old in the first value of the variable Decl, or in the init function Decl, becomes New. Or it is init,
	// blank or effect, where new code takes the value of the variable Decl away: an init function, a variable without a name, or
	// the first value of another variable. Or it is edit, where Edits are made and Kind says what they are.
	How  string `json:"how"`
	Decl string `json:"decl"`
	Old  string `json:"old"`
	New  string `json:"new"`
	// Reads is the variable that the tests read, where Decl is an init function.
	Reads string `json:"reads"`
	Why   string `json:"why"`
	Kind  string `json:"kind"`
	Edits []edit `json:"edits"`
}

// edit makes Old, which the file holds once, into New. File is a path from the top of a checkout that the program is told of.
type edit struct {
	File string `json:"file"`
	Old  string `json:"old"`
	New  string `json:"new"`
}

func (p pick) edit(root string) (change, error) {
	c := change{kind: "picked: " + p.Kind, decl: p.Decl, more: map[string]string{}}
	for _, e := range p.Edits {
		c.file = filepath.Join(root, e.File)
		text, held := c.more[c.file]
		if !held {
			data, err := os.ReadFile(c.file)
			if err != nil {
				return change{}, err
			}
			text = string(data)
		}
		if e.Old == "" || e.Old == e.New || strings.Count(text, e.Old) != 1 {
			return change{}, fmt.Errorf("%s holds %q %d times, and it has to become something else at one place", e.File, e.Old, strings.Count(text, e.Old))
		}
		c.more[c.file] = strings.Replace(text, e.Old, e.New, 1)
	}
	if c.file == "" || p.Kind == "" {
		return change{}, fmt.Errorf("the change of %s has no edit, or nobody says of what kind it is", p.Decl)
	}
	return c, nil
}

// picks reads the chosen changes for the package under test, one in a line.
func picks(b *analysis.Binary, root, name, pkg string) ([]change, error) {
	data, err := os.ReadFile(name)
	if err != nil {
		return nil, err
	}
	uses := map[string]analysis.Use{}
	for _, u := range b.Uses {
		uses[u.ID] = u
	}
	var out []change
	for line := range strings.Lines(string(data)) {
		var p pick
		if err := json.Unmarshal([]byte(line), &p); err != nil {
			return nil, fmt.Errorf("%s: %w", line, err)
		}
		if p.For != pkg {
			continue
		}
		if p.Why == "" {
			return nil, fmt.Errorf("%s: no reason is given", line)
		}
		var c change
		if p.How == "edit" {
			c, err = p.edit(root)
		} else {
			c, err = p.change(b, uses)
		}
		if err != nil {
			return nil, err
		}
		c.reads = cmp.Or(p.Reads, p.Decl)
		if _, known := uses[c.reads]; !known {
			return nil, fmt.Errorf("the program has no %s", c.reads)
		}
		out = append(out, c)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s holds no change for %s", name, pkg)
	}
	return out, nil
}

func (p pick) change(b *analysis.Binary, uses map[string]analysis.Use) (change, error) {
	for _, pkg := range b.Packages {
		if !pkg.Own || !strings.HasPrefix(p.Decl, pkg.Path+".") {
			continue
		}
		for _, name := range pkg.GoFiles {
			src, err := os.ReadFile(name)
			if err != nil {
				return change{}, err
			}
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, name, src, parser.SkipObjectResolution)
			if err != nil {
				return change{}, err
			}
			offset := func(pos token.Pos) int { return fset.Position(pos).Offset }
			inits, from, until, kind := 0, 0, 0, pickedValue
			var other *ast.ValueSpec
			for _, d := range file.Decls {
				switch d := d.(type) {
				case *ast.FuncDecl:
					if d.Name.Name != "init" || d.Recv != nil || d.Body == nil {
						continue
					}
					if pkg.Path+".init#"+filepath.Base(name)+"#"+strconv.Itoa(inits) == p.Decl {
						from, until, kind = offset(d.Body.Pos()), offset(d.Body.End()), pickedInit
					}
					inits++
				case *ast.GenDecl:
					if d.Tok != token.VAR {
						continue
					}
					for _, spec := range d.Specs {
						s := spec.(*ast.ValueSpec)
						if slices.ContainsFunc(s.Names, func(n *ast.Ident) bool { return pkg.Path+"."+n.Name == p.Decl }) {
							from, until = offset(s.Pos()), offset(s.End())
						} else if s.Type == nil && len(s.Names) == 1 && len(s.Values) == 1 && s.Names[0].Name != "_" && uses[pkg.Path+"."+s.Names[0].Name].Var {
							other = s
						}
					}
				}
			}
			if until == 0 {
				continue
			}
			if p.How == "text" {
				within := string(src[from:until])
				if p.Old == "" || strings.Count(within, p.Old) != 1 {
					return change{}, fmt.Errorf("%s holds %q %d times and not once", p.Decl, p.Old, strings.Count(within, p.Old))
				}
				from += strings.Index(within, p.Old)
				return change{kind: kind, decl: p.Decl, file: name, at: from, until: from + len(p.Old), text: p.New}, nil
			}
			victim := strings.TrimPrefix(p.Decl, pkg.Path+".")
			c := change{decl: p.Decl, file: name}
			code := "import \"reflect\"\n\nfunc plantedReset() { reflect.ValueOf(&" + victim + ").Elem().SetZero() }\n\n"
			switch p.How {
			case "init":
				c.kind, code = pickedNewInit, code+"func init() { plantedReset() }\n"
			case "blank":
				c.kind, code = pickedBlank, code+"var _ = func() int { plantedReset(); return 0 }()\n"
			case "effect":
				if other == nil {
					return change{}, fmt.Errorf("%s holds no other variable whose first value could have the side effect", name)
				}
				c.kind, c.at, c.until = pickedEffect, offset(other.Values[0].Pos()), offset(other.Values[0].End())
				c.text, code = "planted("+string(src[c.at:c.until])+")", code+"func planted[T any](v T) T { plantedReset(); return v }\n"
			default:
				return change{}, fmt.Errorf("nobody knows how to make the change %q", p.How)
			}
			at := filepath.Join(filepath.Dir(name), "zz_planted.go")
			if strings.HasSuffix(name, "_test.go") {
				at = filepath.Join(filepath.Dir(name), "zz_planted_test.go")
			}
			c.more = map[string]string{at: "package " + file.Name.Name + "\n\n" + code}
			return c, nil
		}
	}
	return change{}, fmt.Errorf("the program has no variable and no init function %s", p.Decl)
}

// write makes the change in the tree and gives what puts everything back.
func (c change) write() (restore func() error, err error) {
	before, err := os.ReadFile(c.file)
	if err != nil {
		return nil, err
	}
	held := map[string][]byte{c.file: before}
	for _, name := range append(slices.Collect(maps.Keys(c.more)), c.gone...) {
		if data, err := os.ReadFile(name); err == nil {
			held[name] = data
		}
	}
	restore = func() error {
		var errs []error
		for name := range c.more {
			if _, was := held[name]; !was {
				_ = os.Remove(name)
			}
		}
		for name, data := range held {
			errs = append(errs, os.WriteFile(name, data, 0o644))
		}
		return errors.Join(errs...)
	}
	after := string(before[:c.at]) + c.text + string(before[c.until:])
	if c.add != "" {
		after += "\n" + c.add + "\n"
	}
	if after != string(before) {
		err = os.WriteFile(c.file, []byte(after), 0o644)
	}
	for name, text := range c.more {
		if err == nil {
			err = os.WriteFile(name, []byte(text), 0o644)
		}
	}
	for _, name := range c.gone {
		if err == nil {
			err = os.Remove(name)
		}
	}
	if err != nil {
		_ = restore()
		return nil, err
	}
	return restore, nil
}

type finder struct {
	file, path, clause string
	src                []byte
	offset             func(token.Pos) int
	uses               map[string]analysis.Use
}

// changes finds every change of one declaration in the own packages of a program.
func changes(b *analysis.Binary) ([]change, error) {
	uses := map[string]analysis.Use{}
	for _, u := range b.Uses {
		uses[u.ID] = u
	}
	var out []change
	done := map[string]bool{}
	for _, pkg := range b.Packages {
		if !pkg.Own {
			continue
		}
		for _, name := range pkg.GoFiles {
			if done[name] {
				continue
			}
			done[name] = true
			src, err := os.ReadFile(name)
			if err != nil {
				return nil, err
			}
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, name, src, parser.ParseComments|parser.SkipObjectResolution)
			if err != nil {
				return nil, err
			}
			f := finder{file: name, path: pkg.Path, clause: file.Name.Name, src: src, offset: func(pos token.Pos) int { return fset.Position(pos).Offset }, uses: uses}
			out = append(out, f.find(file)...)
		}
	}
	return slices.DeleteFunc(out, func(c change) bool {
		_, known := uses[c.decl]
		return !known || strings.Contains(c.decl, "planted") || strings.Contains(filepath.Base(c.file), "planted")
	}), nil
}

func (f finder) find(file *ast.File) (out []change) {
	inits := 0
	for _, d := range file.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			if d.Name.Name == "init" && d.Recv == nil && d.Body != nil {
				at := f.offset(d.Body.Lbrace) + 1
				out = append(out, change{kind: initCut, decl: f.path + ".init#" + filepath.Base(f.file) + "#" + strconv.Itoa(inits), file: f.file, at: at, until: at, text: " return; "})
				inits++
				continue
			}
			out = append(out, f.function(d)...)
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				switch spec := spec.(type) {
				case *ast.TypeSpec:
					out = append(out, f.typ(spec)...)
				case *ast.ValueSpec:
					out = append(out, f.values(d.Tok, spec)...)
				}
			}
		}
	}
	return out
}

func (f finder) text(n ast.Node) string { return string(f.src[f.offset(n.Pos()):f.offset(n.End())]) }

func (f finder) function(d *ast.FuncDecl) []change {
	if d.Body == nil || d.Name.Name == "_" || d.Name.Name == "TestMain" {
		return nil
	}
	id := f.path + "." + d.Name.Name
	if d.Recv != nil {
		receiver := base(d.Recv.List[0].Type)
		if receiver == "" {
			return nil
		}
		id = f.path + ".(" + receiver + ")." + d.Name.Name
	}
	at := f.offset(d.Body.Lbrace) + 1
	out := []change{{kind: panics, decl: id, file: f.file, at: at, until: at, text: ` panic("planted in ` + d.Name.Name + `"); `}}
	var zero []string
	if d.Type.Results != nil {
		for _, r := range d.Type.Results.List {
			for range max(1, len(r.Names)) {
				zero = append(zero, "*new("+f.text(r.Type)+")")
			}
		}
	}
	out = append(out, change{kind: returns, decl: id, file: f.file, at: at, until: at, text: " return " + strings.Join(zero, ", ") + "; "})
	// This changes nothing that the function does. But the compiler has to put what its callers give it on the heap.
	if kept := canKeep(d); len(kept) > 0 {
		out = append(out, change{kind: keeps, decl: id, file: f.file, at: at, until: at, text: " if plantedKept != nil { plantedKept = []any{" + strings.Join(kept, ", ") + "} }; ", add: "\nvar plantedKept any\n"})
	}
	if d.Recv != nil {
		switch d.Name.Name {
		case "String", "Error", "MarshalJSON", "UnmarshalJSON", "MarshalText", "UnmarshalText", "Unwrap", "Is", "As", "LogValue", "Format":
			name := f.offset(d.Name.Pos())
			out = append(out, change{kind: unmethods, decl: id, file: f.file, at: name, until: name + len(d.Name.Name), text: "Planted" + d.Name.Name})
		}
	}
	return out
}

// canKeep are the names of what a function gets that can lead to memory of its caller.
func canKeep(d *ast.FuncDecl) (names []string) {
	all := slices.Clone(d.Type.Params.List)
	if d.Recv != nil {
		all = append(all, d.Recv.List...)
	}
	for _, one := range all {
		switch t := one.Type.(type) {
		case *ast.StarExpr, *ast.MapType, *ast.FuncType, *ast.InterfaceType, *ast.Ellipsis:
		case *ast.ArrayType:
			if t.Len != nil {
				continue
			}
		default:
			continue
		}
		for _, name := range one.Names {
			if name.Name != "_" {
				names = append(names, name.Name)
			}
		}
	}
	return names
}

func base(t ast.Expr) string {
	switch t := t.(type) {
	case *ast.Ident:
		return t.Name
	case *ast.StarExpr:
		return base(t.X)
	case *ast.ParenExpr:
		return base(t.X)
	case *ast.IndexExpr:
		return base(t.X)
	case *ast.IndexListExpr:
		return base(t.X)
	}
	return ""
}

func (f finder) typ(s *ast.TypeSpec) []change {
	if _, isInterface := s.Type.(*ast.InterfaceType); isInterface || s.TypeParams != nil || s.Assign.IsValid() {
		return nil
	}
	name, id := s.Name.Name, f.path+"."+s.Name.Name
	with := func(kind, add string) change { return change{kind: kind, decl: id, file: f.file, add: add} }
	out := []change{
		with(prints, "func ("+name+`) String() string { return "planted" }`),
		with(encodes, "func ("+name+") MarshalJSON() ([]byte, error) { return []byte(\"\\\"planted\\\"\"), nil }"),
		with(decodes, "func (*"+name+") UnmarshalJSON([]byte) error { panic(\"planted in "+name+"\") }"),
	}
	st, ok := s.Type.(*ast.StructType)
	if !ok {
		return out
	}
	at := f.offset(st.Fields.Closing)
	out = append(out, change{kind: field, decl: id, file: f.file, at: at, until: at, text: "\nPlanted int\n"})
	for _, one := range st.Fields.List {
		if one.Tag != nil && strings.Contains(one.Tag.Value, `json:"`) {
			from := f.offset(one.Tag.Pos()) + strings.Index(one.Tag.Value, `json:"`) + len(`json:"`)
			out = append(out, change{kind: tag, decl: id, file: f.file, at: from, until: from, text: "planted_"})
		}
	}
	return out
}

// without says what takes a first value away and leaves its type: an error becomes none, and a table, a slice or a struct an empty one.
func without(v ast.Expr) (at, until token.Pos, text string, ok bool) {
	v = ast.Unparen(v)
	if u, isAddress := v.(*ast.UnaryExpr); isAddress && u.Op == token.AND {
		v = ast.Unparen(u.X)
	}
	switch v := v.(type) {
	case *ast.CompositeLit:
		return v.Lbrace + 1, v.Rbrace, "", len(v.Elts) > 0
	case *ast.CallExpr:
		if s, isName := v.Fun.(*ast.SelectorExpr); isName && s.Sel.Name == "New" {
			of, isPackage := s.X.(*ast.Ident)
			return v.Pos(), v.End(), "error(nil)", isPackage && of.Name == "errors"
		}
	}
	return 0, 0, "", false
}

func (f finder) values(tok token.Token, s *ast.ValueSpec) []change {
	var out []change
	for i, v := range s.Values {
		if i >= len(s.Names) || s.Names[i].Name == "_" {
			continue
		}
		id := f.path + "." + s.Names[i].Name
		kind := value
		at, until, text, ok := without(v)
		if u := f.uses[id]; tok == token.VAR {
			switch {
			case !u.Runs:
				kind = plain
			case ok:
				kind = quiet
			default:
				kind = loud
			}
		}
		if kind == quiet {
			out = append(out, change{kind: emptied, decl: id, file: f.file, at: f.offset(at), until: f.offset(until), text: text})
		}
		var lit *ast.BasicLit
		ast.Inspect(v, func(n ast.Node) bool {
			if l, ok := n.(*ast.BasicLit); ok && lit == nil {
				lit = l
			}
			return lit == nil
		})
		if lit == nil {
			continue
		}
		c := change{kind: kind, decl: id, file: f.file, at: f.offset(lit.Pos()), until: f.offset(lit.End())}
		switch lit.Kind {
		case token.INT, token.FLOAT:
			c.text = "(" + lit.Value + "+1)"
		case token.STRING:
			text, err := strconv.Unquote(lit.Value)
			if err != nil {
				continue
			}
			c.text = strconv.Quote(text + "planted")
		default:
			continue
		}
		out = append(out, c)
	}
	return out
}

// start makes changes of what runs before the first test. Each takes the value of a variable away on which a recorded process
// depends, so a rule that does not see the new start-up code keeps a process that fails.
func start(b *analysis.Binary, groups func(id string) int, random *rand.Rand, each int) ([]change, error) {
	type pkg struct {
		path, clause, dir string
		test              bool
		victims           []string
		quiet             []change
		main              bool
	}
	uses := map[string]analysis.Use{}
	for _, u := range b.Uses {
		uses[u.ID] = u
	}
	var pkgs []*pkg
	done := map[string]bool{}
	for _, p := range b.Packages {
		if !p.Own || done[p.Path] {
			continue
		}
		done[p.Path] = true
		of := map[bool]*pkg{}
		for _, name := range p.GoFiles {
			src, err := os.ReadFile(name)
			if err != nil {
				return nil, err
			}
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, name, src, parser.SkipObjectResolution)
			if err != nil {
				return nil, err
			}
			test := strings.HasSuffix(name, "_test.go")
			in := of[test]
			if in == nil {
				in = &pkg{path: p.Path, clause: file.Name.Name, dir: p.Dir, test: test}
				of[test] = in
				pkgs = append(pkgs, in)
			}
			for _, d := range file.Decls {
				g, ok := d.(*ast.GenDecl)
				if !ok || g.Tok != token.VAR {
					continue
				}
				for _, spec := range g.Specs {
					s := spec.(*ast.ValueSpec)
					for i, n := range s.Names {
						id := p.Path + "." + n.Name
						if n.Name == "_" || i >= len(s.Values) || strings.Contains(id, "planted") {
							continue
						}
						if groups(id) > 0 {
							in.victims = append(in.victims, n.Name)
						}
						if _, _, _, ok := without(s.Values[i]); ok && uses[id].Runs {
							at, until := fset.Position(s.Values[i].Pos()).Offset, fset.Position(s.Values[i].End()).Offset
							in.quiet = append(in.quiet, change{kind: effect, file: name, at: at, until: until, text: "planted(" + string(src[at:until]) + ")"})
						}
					}
				}
			}
			in.main = in.main || uses[p.Path+".TestMain"].ID != ""
		}
	}
	pkgs = slices.DeleteFunc(pkgs, func(p *pkg) bool { return len(p.victims) == 0 })
	if len(pkgs) == 0 {
		return nil, nil
	}
	var out []change
	for _, kind := range []string{effect, initNew, blank, mainNew} {
		for range each * 20 {
			if count(out, kind) == each {
				break
			}
			p := pkgs[random.IntN(len(pkgs))]
			victim := p.victims[random.IntN(len(p.victims))]
			name, more := filepath.Join(p.dir, "zz_planted.go"), "import \"reflect\"\n\nfunc plantedReset() { reflect.ValueOf(&"+victim+").Elem().SetZero() }\n\n"
			if p.test {
				name = filepath.Join(p.dir, "zz_planted_test.go")
			}
			c := change{kind: kind}
			switch kind {
			case effect:
				if len(p.quiet) == 0 {
					continue
				}
				c = p.quiet[random.IntN(len(p.quiet))]
				if strings.HasPrefix(strings.TrimPrefix(c.text, "planted("), "nil") {
					continue
				}
				more += "func planted[T any](v T) T { plantedReset(); return v }\n"
			case initNew:
				more += "func init() { plantedReset() }\n"
			case blank:
				more += "var _ = func() int { plantedReset(); return 0 }()\n"
			case mainNew:
				if p.main || p.path != b.Path && p.path != b.Path+"_test" || !p.test {
					continue
				}
				more = strings.Replace(more, "import \"reflect\"", "import (\n\t\"os\"\n\t\"reflect\"\n\t\"testing\"\n)", 1) + "func TestMain(m *testing.M) { plantedReset(); os.Exit(m.Run()) }\n"
			}
			if c.file == "" {
				for _, q := range b.Packages {
					if q.Path == p.path && len(q.GoFiles) > 0 {
						c.file = q.GoFiles[0]
					}
				}
			}
			c.decl, c.more = p.path+"."+victim, map[string]string{name: "package " + p.clause + "\n\n" + more}
			if slices.ContainsFunc(out, func(o change) bool { return o.kind == c.kind && o.decl == c.decl && o.file == c.file && o.at == c.at }) {
				continue
			}
			c.groups = groups(c.decl)
			out = append(out, c)
		}
	}
	return out, nil
}

func count(list []change, kind string) (n int) {
	for _, c := range list {
		if c.kind == kind {
			n++
		}
	}
	return n
}
