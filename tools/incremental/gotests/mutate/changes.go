package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/tools/incremental/gotests/marks"
	"github.com/sjawhar/legion/tools/testkeys/analysis"
)

// change is one edit to one declaration.
type change struct {
	kind string
	decl string
	file string
	// at is where the edit goes, and until where it ends; text takes the place of what stands between.
	at, until int
	text      string
	// add is code that goes at the end of the file, and imports what it needs.
	add string
}

func (c change) apply(src []byte) ([]byte, bool) {
	if c.until > len(src) || c.at > c.until {
		return nil, false
	}
	out := string(src[:c.at]) + c.text + string(src[c.until:])
	if c.add != "" {
		out += "\n" + c.add + "\n"
	}
	return []byte(out), out != string(src)
}

// The kinds of change. Each breaks a test that depends on the declaration in the way that the kind names:
// a function that runs panics, a constant or a variable has another value, and a type prints, encodes or
// decodes in another way.
const (
	panics    = "a function that panics"
	value     = "a constant with another value"
	noValue   = "a constant that is zero or empty"
	initial   = "a variable with another first value"
	noInitial = "a variable with a zero or an empty first value"
	prints    = "a type with a new String method"
	encodes   = "a type with a new MarshalJSON method"
	decodes   = "a type with a new UnmarshalJSON method that panics"
	field     = "a struct with a new exported field"
	tag       = "a struct field with another JSON name"
	unmethods = "a type without one of its methods"
)

// changes lists every change to a declaration that at least one test can reach by mention and that the
// marks of at least one such test do not hold.
func changes(b *analysis.Binary, processes []marks.Process) (map[string][]change, error) {
	at := map[string]int32{}
	for i, u := range b.Uses {
		at[u.ID] = int32(i)
	}
	reached, ran := map[int32]int{}, map[int32]int{}
	var tests []marks.Test
	for _, p := range processes {
		tests = append(tests, p.Tests...)
	}
	for _, t := range tests {
		if strings.Contains(t.Name, "/") {
			continue
		}
		for _, path := range []string{b.Path, b.Path + "_test"} {
			if root, ok := at[path+"."+t.Name]; ok {
				for _, i := range analysis.Closure(b.Uses, root) {
					reached[i]++
				}
			}
		}
		for _, d := range t.Decls {
			ran[at[d]]++
		}
	}
	out := map[string][]change{}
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
			path := b.Path
			if pkg.Path != b.Path && pkg.Path != b.Path+"_test" {
				path = pkg.Path
			} else if strings.HasSuffix(file.Name.Name, "_test") {
				path = b.Path + "_test"
			}
			f := finder{file: name, path: path, offset: func(pos token.Pos) int { return fset.Position(pos).Offset }}
			for _, c := range f.find(file) {
				i, ok := at[c.decl]
				// A function shows most where some tests ran it and others only could have.
				if !ok || reached[i] == 0 || c.kind == panics && (ran[i] == 0 || ran[i] >= reached[i]) {
					continue
				}
				out[c.kind] = append(out[c.kind], c)
			}
		}
	}
	return out, nil
}

type finder struct {
	file, path string
	offset     func(token.Pos) int
}

func (f finder) find(file *ast.File) (out []change) {
	for _, d := range file.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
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

func (f finder) function(d *ast.FuncDecl) []change {
	if d.Body == nil || d.Name.Name == "init" || d.Name.Name == "_" || d.Name.Name == "TestMain" {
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
	if d.Recv != nil {
		switch d.Name.Name {
		case "String", "Error", "MarshalJSON", "UnmarshalJSON", "MarshalText", "UnmarshalText", "Unwrap", "Is", "As", "LogValue", "Format":
			name := f.offset(d.Name.Pos())
			out = append(out, change{kind: unmethods, decl: id, file: f.file, at: name, until: name + len(d.Name.Name), text: "Planted" + d.Name.Name})
		}
	}
	return out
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
	if s.TypeParams != nil || s.Assign.IsValid() {
		return nil
	}
	id := f.path + "." + s.Name.Name
	end := change{decl: id, file: f.file}
	with := func(kind, add string) change {
		c := end
		c.kind, c.add = kind, add
		return c
	}
	if _, isInterface := s.Type.(*ast.InterfaceType); isInterface {
		return nil
	}
	name := s.Name.Name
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

func (f finder) values(tok token.Token, s *ast.ValueSpec) []change {
	kind, none := initial, noInitial
	if tok == token.CONST {
		kind, none = value, noValue
	}
	var out []change
	for i, v := range s.Values {
		if i >= len(s.Names) || s.Names[i].Name == "_" {
			continue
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
		c := change{kind: kind, decl: f.path + "." + s.Names[i].Name, file: f.file, at: f.offset(lit.Pos()), until: f.offset(lit.End())}
		empty := c
		empty.kind = none
		switch lit.Kind {
		case token.INT, token.FLOAT:
			c.text, empty.text = "("+lit.Value+"+1)", "0"
		case token.STRING:
			text, err := strconv.Unquote(lit.Value)
			if err != nil {
				continue
			}
			c.text, empty.text = strconv.Quote(text+"planted"), `""`
		default:
			continue
		}
		out = append(out, c, empty)
	}
	return out
}
