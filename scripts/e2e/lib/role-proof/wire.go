//go:build ignore

package main

import (
	"cmp"
	"go/ast"
	"go/parser"
	"go/scanner"
	"go/token"
	"go/types"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

type fixtureRef struct {
	file, target, via string
	line              int
	glob              bool
}

func (ref fixtureRef) covers(fixture string) bool {
	if ref.glob {
		return globMatch(ref.target, fixture)
	}
	return fixture == ref.target || path.Dir(fixture) == ref.target
}

type fileRefs struct {
	refs   []fixtureRef
	writer bool
}

func (f fileRefs) reads() []fixtureRef {
	var declared, other []fixtureRef
	for _, ref := range f.refs {
		if ref.via == "ci:reads" {
			declared = append(declared, ref)
		} else {
			other = append(other, ref)
		}
	}
	if len(declared) > 0 {
		return declared
	}
	return other
}

func (f fileRefs) literals() []fixtureRef {
	var literal []fixtureRef
	for _, ref := range f.refs {
		if ref.via == "literal" {
			literal = append(literal, ref)
		}
	}
	return literal
}

func (f fileRefs) readsFixture(fixture string) bool {
	return slices.ContainsFunc(f.reads(), func(ref fixtureRef) bool { return ref.covers(fixture) })
}

func (f fileRefs) writesFixture(fixture string) bool {
	return f.writer && slices.ContainsFunc(f.literals(), func(ref fixtureRef) bool { return ref.covers(fixture) })
}

func (f fileRefs) names(target string) bool {
	return slices.ContainsFunc(f.refs, func(ref fixtureRef) bool { return ref.target == target })
}

func (r *runner) wireEdges(changes []change, present []string) []edge {
	refs := map[string]fileRefs{}
	var files []string
	for _, file := range r.tree.sources {
		src, err := os.ReadFile(filepath.Join(r.headTree, filepath.FromSlash(file)))
		if err != nil {
			r.finding("dependency", "%s: cannot read it for fixture references: %v", file, err)
			continue
		}
		found, ambiguous := r.fixtureRefsOf(r.headTree, file, src)
		if ambiguous > 0 {
			r.finding("dependency", "%s:%d: cannot read it for fixture references: %s", file, ambiguous, tsAmbiguity)
		}
		if len(found.refs) > 0 {
			refs[file] = found
			files = append(files, file)
		}
	}
	changed := map[string]bool{}
	for _, p := range present {
		changed[p] = true
	}
	added := map[string]bool{}
	for _, c := range changes {
		if c.status[0] == 'A' || c.status[0] == 'R' || c.status[0] == 'C' {
			added[c.path] = true
		}
	}
	baseRefs := map[string]fileRefs{}
	before := func(file string) fileRefs {
		if !changed[file] {
			return refs[file]
		}
		found, ok := baseRefs[file]
		if !ok {
			if src, old, ok := r.baseSource(file); ok {
				var ambiguous int
				found, ambiguous = r.fixtureRefsOf(r.baseTree, old, src)
				if ambiguous > 0 {
					r.finding("dependency", "the base's %s:%d: cannot read it for fixture references: %s", old, ambiguous, tsAmbiguity)
				}
			}
			baseRefs[file] = found
		}
		return found
	}
	fixtures := slices.Sorted(maps.Keys(r.tree.fixtures))
	inScope := map[string]bool{}
	var edges []edge
	for _, p := range present {
		if r.tree.fixtures[p] {
			inScope[p] = true
		}
	}
	for _, file := range files {
		if !changed[file] {
			continue
		}
		for _, ref := range refs[file].refs {
			matched := false
			for _, fixture := range fixtures {
				if ref.covers(fixture) {
					inScope[fixture] = true
					matched = true
				}
			}
			if !matched && !r.isDir(ref.target) {
				e := unresolvedEdge("wire", file, ref.target, ref.line, "it names no fixture the head holds")
				e.Via, e.Changed = ref.via, !before(file).names(ref.target)
				edges = append(edges, e)
			}
		}
	}
	for _, c := range changes {
		deleted := c.path
		switch c.status[0] {
		case 'D':
		case 'R':
			deleted = c.old
		default:
			continue
		}
		if !strings.HasPrefix(deleted, fixtureRoot+"/") {
			continue
		}
		for _, file := range files {
			for _, ref := range refs[file].refs {
				if !ref.glob && ref.target == deleted {
					e := unresolvedEdge("wire", file, deleted, ref.line, "the head deleted the fixture it names")
					e.Via = ref.via
					edges = append(edges, e)
				}
			}
		}
	}
	for _, fixture := range slices.Sorted(maps.Keys(inScope)) {
		var writers []fixtureRef
		for _, file := range files {
			if !refs[file].writer {
				continue
			}
			for _, ref := range refs[file].literals() {
				if !ref.covers(fixture) {
					continue
				}
				switch {
				case len(writers) == 0 || len(ref.target) > len(writers[0].target):
					writers = []fixtureRef{ref}
				case len(ref.target) == len(writers[0].target):
					writers = append(writers, ref)
				}
			}
		}
		writerFiles := map[string]bool{}
		for _, w := range writers {
			writerFiles[w.file] = true
		}
		for _, file := range files {
			if writerFiles[file] {
				continue
			}
			readerNew := added[fixture] || !before(file).readsFixture(fixture)
			for _, ref := range refs[file].reads() {
				if !ref.covers(fixture) {
					continue
				}
				if len(writers) == 0 {
					if changed[fixture] || changed[file] {
						edges = append(edges, edge{Kind: "wire", From: end{Path: file}, To: end{Path: fixture}, Spec: fixture, Line: ref.line, Via: ref.via, Scope: scopeRepo, Changed: readerNew})
					}
					continue
				}
				for _, w := range writers {
					if !changed[fixture] && !changed[file] && !changed[w.file] {
						continue
					}
					writerNew := changed[w.file] && !before(w.file).writesFixture(fixture)
					edges = append(edges, edge{Kind: "wire", From: end{Path: file}, To: end{Path: w.file}, Spec: fixture, Line: ref.line, Via: ref.via + ", written at line " + strconv.Itoa(w.line), Scope: scopeRepo, Changed: readerNew || writerNew})
				}
			}
		}
	}
	return dedupeEdges(edges)
}

func dedupeEdges(edges []edge) []edge {
	seen := map[string]bool{}
	var kept []edge
	for _, e := range edges {
		key := strings.Join([]string{e.Kind, e.From.Path, strconv.Itoa(e.Line), e.Spec, e.To.Path, e.Via}, "\x00")
		if !seen[key] {
			seen[key] = true
			kept = append(kept, e)
		}
	}
	return kept
}

func isTestFile(file string) bool {
	if strings.HasSuffix(file, "_test.go") {
		return true
	}
	return isTypeScript(file) && strings.Contains(path.Base(file), ".test.")
}

func (r *runner) fixtureRefsOf(tree, file string, src []byte) (fileRefs, int) {
	if !strings.Contains(string(src), "fixtures") {
		return fileRefs{}, 0
	}
	test := isTestFile(file)
	var found fileRefs
	add := func(literal, via string, line int) {
		if target, ok := fixturePath(file, literal); ok {
			found.refs = append(found.refs, fixtureRef{file: file, target: target, via: via, line: line})
		}
	}
	if path.Ext(file) == ".go" {
		found.writer = strings.HasSuffix(file, "_test.go") && r.producer(tree, file, src)
		fset := token.NewFileSet()
		handle := fset.AddFile(file, -1, len(src))
		var s scanner.Scanner
		s.Init(handle, src, nil, scanner.ScanComments)
		for {
			pos, tok, lit := s.Scan()
			if tok == token.EOF {
				break
			}
			line := fset.Position(pos).Line
			switch tok {
			case token.COMMENT:
				if rest, ok := strings.CutPrefix(lit, "//ci:reads "); ok {
					if fields := strings.Fields(rest); len(fields) > 0 && strings.HasPrefix(fields[0], fixtureRoot+"/") {
						found.refs = append(found.refs, fixtureRef{file: file, target: fields[0], via: "ci:reads", line: line, glob: strings.ContainsAny(fields[0], "*?[")})
					}
				}
			case token.STRING:
				if value, err := strconv.Unquote(lit); err == nil && test {
					add(value, "literal", line)
				}
			}
		}
		return found, 0
	}
	text, specs, ambiguous := tsRead(src)
	if ambiguous > 0 {
		return fileRefs{}, ambiguous
	}
	imported := map[tsString]bool{}
	for _, spec := range specs {
		imported[tsString{value: spec.spec, line: spec.line}] = true
		add(tsSpecifier(spec.spec), "import", spec.line)
	}
	if test {
		for _, literal := range text.strings {
			if !imported[literal] {
				add(literal.value, "literal", literal.line)
			}
		}
	}
	return found, 0
}

func (r *runner) producer(tree, file string, src []byte) bool {
	if !strings.Contains(string(src), "update") {
		return false
	}
	fset := token.NewFileSet()
	parsed, err := parser.ParseFile(fset, file, src, 0)
	if err != nil {
		return false
	}
	declares := false
	var guards []*ast.Ident
	flagName := flagImportName(parsed)
	ast.Inspect(parsed, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.CallExpr:
			declares = declares || flagName != "" && declaresUpdate(n, flagName)
		case *ast.IfStmt:
			if deref, ok := n.Cond.(*ast.StarExpr); ok {
				if name, ok := deref.X.(*ast.Ident); ok && name.Name == "update" {
					guards = append(guards, name)
				}
			}
		}
		return !declares
	})
	if declares || len(guards) == 0 {
		return declares
	}
	files := append([]*ast.File{parsed}, packageFiles(fset, tree, file, parsed.Name.Name, 0)...)
	info := checkOpaque(fset, files, r.packageName)
	flags := updateFlags(files, info)
	return slices.ContainsFunc(guards, func(guard *ast.Ident) bool {
		obj := info.Uses[guard]
		return obj != nil && flags[obj]
	})
}

func flagImportName(file *ast.File) string {
	name := ""
	for _, spec := range file.Imports {
		if importPath, err := strconv.Unquote(spec.Path.Value); err == nil && importPath == "flag" {
			name = "flag"
			if spec.Name != nil {
				name = spec.Name.Name
			}
		}
	}
	return name
}

func updateFlags(files []*ast.File, info *types.Info) map[types.Object]bool {
	flags := map[types.Object]bool{}
	mark := func(expr ast.Expr) {
		if id, ok := expr.(*ast.Ident); ok {
			if obj := cmp.Or(info.Defs[id], info.Uses[id]); obj != nil {
				flags[obj] = true
			}
		}
	}
	for _, file := range files {
		flagName := flagImportName(file)
		if flagName == "" {
			continue
		}
		declared := func(expr ast.Expr) bool {
			call, ok := expr.(*ast.CallExpr)
			return ok && declaresUpdate(call, flagName)
		}
		ast.Inspect(file, func(node ast.Node) bool {
			switch n := node.(type) {
			case *ast.ValueSpec:
				for i, name := range n.Names {
					if i < len(n.Values) && declared(n.Values[i]) {
						mark(name)
					}
				}
			case *ast.AssignStmt:
				for i, lhs := range n.Lhs {
					if len(n.Lhs) == len(n.Rhs) && declared(n.Rhs[i]) {
						mark(lhs)
					}
				}
			case *ast.CallExpr:
				if !declared(n) {
					break
				}
				if bound, ok := n.Args[0].(*ast.UnaryExpr); ok && bound.Op == token.AND {
					mark(bound.X)
				}
			}
			return true
		})
	}
	return flags
}

func declaresUpdate(call *ast.CallExpr, flagName string) bool {
	var fn *ast.Ident
	switch f := call.Fun.(type) {
	case *ast.SelectorExpr:
		if pkg, ok := f.X.(*ast.Ident); ok && pkg.Name == flagName && pkg.Obj == nil {
			fn = f.Sel
		}
	case *ast.Ident:
		if flagName == "." && f.Obj == nil {
			fn = f
		}
	}
	at := -1
	switch {
	case fn == nil:
	case fn.Name == "Bool":
		at = 0
	case fn.Name == "BoolVar":
		at = 1
	}
	if at < 0 || len(call.Args) <= at {
		return false
	}
	lit, ok := call.Args[at].(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return false
	}
	name, err := strconv.Unquote(lit.Value)
	return err == nil && name == "update"
}

func fixturePath(file, literal string) (string, bool) {
	if !strings.Contains(literal, "fixtures") || strings.ContainsAny(literal, " \t\n") {
		return "", false
	}
	var target string
	switch {
	case strings.HasPrefix(literal, fixtureRoot):
		target = path.Clean(literal)
	case strings.HasPrefix(literal, "./") || strings.HasPrefix(literal, "../"):
		target = path.Join(path.Dir(file), literal)
	default:
		return "", false
	}
	if target == fixtureRoot || strings.HasPrefix(target, fixtureRoot+"/") {
		return target, true
	}
	return "", false
}

func globMatch(pattern, name string) bool {
	return matchSegments(strings.Split(pattern, "/"), strings.Split(name, "/"))
}

func matchSegments(pattern, name []string) bool {
	for len(pattern) > 0 {
		if pattern[0] == "**" {
			for skip := 0; skip <= len(name); skip++ {
				if matchSegments(pattern[1:], name[skip:]) {
					return true
				}
			}
			return false
		}
		if len(name) == 0 {
			return false
		}
		if ok, err := path.Match(pattern[0], name[0]); err != nil || !ok {
			return false
		}
		pattern, name = pattern[1:], name[1:]
	}
	return len(name) == 0
}
