package flags

import (
	"go/ast"
	"go/token"
	"slices"
	"strconv"
	"strings"
)

// source is one Go file of a package.
type source struct {
	path, base string
	src        []byte
	file       *ast.File
	at         *token.File
	cgo        bool
}

// coded is one declaration with code that runs. ID names it as the analysis does (testkeys' summary), and bodies are its
// function and the function literals in it: each of them says that the declaration ran. refused says why it can have no flag. generic says that the
// compiler makes its code anew for the types of each package that uses it. There the compiler does not know our byte for a counter, and the store
// would have a price.
type coded struct {
	id      string
	refused string
	generic bool
	bodies  []*ast.BlockStmt
}

// codedDecls are the declarations of a file that hold code: functions, methods, and variables whose first value holds a
// function literal. The first value itself runs at the start of every process, which the analysis says and no flag has to.
func codedDecls(s *source, path string, linknamed map[string]bool) []coded {
	var all []coded
	inits, blanks := 0, 0
	above := s.file.Name.End()
	for _, d := range s.file.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			c := coded{bodies: bodiesIn(d), refused: refusal(s, d, above, linknamed), generic: isGeneric(d)}
			switch name := d.Name.Name; {
			case name == "_":
				c.id = "" // nothing can call it
			case d.Recv != nil:
				receiver := receiverName(d.Recv)
				if receiver == "" {
					c.refused = "the receiver names no type"
				}
				c.id = path + ".(" + receiver + ")." + name
			case name == "init":
				c.id = path + ".init#" + s.base + "#" + strconv.Itoa(inits)
				if c.refused == "" && !statements(d.Body.List) {
					// The compiler leaves it out, and with a mark it would not: then the package would start at a place of its own.
					c.refused = "no statement"
				}
				inits++
			default:
				c.id = path + "." + name
			}
			if c.id != "" {
				all = append(all, c)
			}
		case *ast.GenDecl:
			if d.Tok != token.VAR {
				break
			}
			for _, spec := range d.Specs {
				spec := spec.(*ast.ValueSpec)
				for i, name := range spec.Names {
					id := path + "." + name.Name
					if name.Name == "_" {
						id = path + "._#" + s.base + "#" + strconv.Itoa(blanks)
						blanks++
					}
					if i >= len(spec.Values) {
						continue
					}
					if bodies := bodiesIn(spec.Values[i]); len(bodies) > 0 {
						all = append(all, coded{id: id, bodies: bodies})
					}
				}
			}
		}
		above = d.End()
	}
	return all
}

func statements(body []ast.Stmt) bool {
	return slices.ContainsFunc(body, func(s ast.Stmt) bool {
		if block, is := s.(*ast.BlockStmt); is {
			return statements(block.List)
		}
		_, empty := s.(*ast.EmptyStmt)
		return !empty
	})
}

func bodiesIn(node ast.Node) []*ast.BlockStmt {
	var bodies []*ast.BlockStmt
	ast.Inspect(node, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncDecl:
			if n.Body != nil {
				bodies = append(bodies, n.Body)
			}
		case *ast.FuncLit:
			bodies = append(bodies, n.Body)
		}
		return true
	})
	return bodies
}

// isGeneric says whether a function has types as parameters, or is a method of a type that has some.
func isGeneric(d *ast.FuncDecl) bool {
	if d.Type.TypeParams != nil {
		return true
	}
	if d.Recv == nil || len(d.Recv.List) != 1 {
		return false
	}
	t := d.Recv.List[0].Type
	for {
		switch e := t.(type) {
		case *ast.ParenExpr:
			t = e.X
		case *ast.StarExpr:
			t = e.X
		case *ast.IndexExpr, *ast.IndexListExpr:
			return true
		default:
			return false
		}
	}
}

func receiverName(recv *ast.FieldList) string {
	if len(recv.List) != 1 {
		return ""
	}
	t := recv.List[0].Type
	for {
		switch e := t.(type) {
		case *ast.ParenExpr:
			t = e.X
		case *ast.StarExpr:
			t = e.X
		case *ast.IndexExpr:
			t = e.X
		case *ast.IndexListExpr:
			t = e.X
		case *ast.Ident:
			return e.Name
		default:
			return ""
		}
	}
}

// refusedPragmas are the lines above a function after which a call at its start could break it.
var refusedPragmas = []string{
	"//go:cgo_unsafe_args", "//go:linkname", "//go:linknamestd", "//go:noescape", "//go:norace", "//go:nosplit", "//go:nowritebarrier",
	"//go:nowritebarrierrec", "//go:systemstack", "//go:uintptrescapes", "//go:uintptrkeepalive", "//go:yeswritebarrierrec",
}

func refusal(s *source, fn *ast.FuncDecl, above token.Pos, linknamed map[string]bool) string {
	if fn.Body == nil {
		return "no body"
	}
	for _, group := range s.file.Comments {
		if group.Pos() < above || group.Pos() > fn.Pos() {
			continue
		}
		for _, c := range group.List {
			if verb, _, _ := strings.Cut(c.Text, " "); slices.Contains(refusedPragmas, verb) {
				return verb
			}
		}
	}
	if fn.Recv == nil && linknamed[fn.Name.Name] {
		return "//go:linkname"
	}
	return ""
}

// linknames are the names that a //go:linkname line of the package gives to code elsewhere.
func linknames(sources []*source) map[string]bool {
	names := map[string]bool{}
	for _, s := range sources {
		for _, group := range s.file.Comments {
			for _, c := range group.List {
				fields := strings.Fields(c.Text)
				if len(fields) > 1 && (fields[0] == "//go:linkname" || fields[0] == "//go:linknamestd") {
					names[fields[1]] = true
				}
			}
		}
	}
	return names
}
