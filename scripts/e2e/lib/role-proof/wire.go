//go:build ignore

package main

import (
	"go/ast"
	"go/parser"
	"go/scanner"
	"go/token"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// updateFlag is how a producer test of this repository declares the flag under which it rewrites
// the committed fixture it holds its output to.
var updateFlag = regexp.MustCompile(`flag\.Bool\(\s*"update"`)

// fixtureRef is one place a file names a committed fixture under packages/contracts/fixtures: a
// //ci:reads pattern, a TypeScript import, or a string literal of a test file, repository-relative
// or relative to the file's directory.
type fixtureRef struct {
	file, target, via string
	line              int
	glob              bool
}

// covers reports whether the reference names fixture: the fixture itself, the directory that
// holds it, or a pattern that matches it. A directory names the files directly in it, as a test
// joins one file name to it; a directory further up names no fixture by itself.
func (ref fixtureRef) covers(fixture string) bool {
	if ref.glob {
		return globMatch(ref.target, fixture)
	}
	return fixture == ref.target || path.Dir(fixture) == ref.target
}

// fileRefs is what one file says of the fixtures: its references, and whether it is a producer
// test, a _test.go file that declares -update or guards writes with the shared flag's if *update.
type fileRefs struct {
	refs   []fixtureRef
	writer bool
}

// reads are the references by which a file reads fixtures: its //ci:reads lines where it has
// any, since they are its declared reads, and its imports and test-file literals otherwise.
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

// literals are the references a producer test writes through: its string literals.
func (f fileRefs) literals() []fixtureRef {
	var literal []fixtureRef
	for _, ref := range f.refs {
		if ref.via == "literal" {
			literal = append(literal, ref)
		}
	}
	return literal
}

// readsFixture reports whether a file's reads name fixture.
func (f fileRefs) readsFixture(fixture string) bool {
	return slices.ContainsFunc(f.reads(), func(ref fixtureRef) bool { return ref.covers(fixture) })
}

// writesFixture reports whether a file is a producer test whose literal names fixture.
func (f fileRefs) writesFixture(fixture string) bool {
	return f.writer && slices.ContainsFunc(f.literals(), func(ref fixtureRef) bool { return ref.covers(fixture) })
}

// names reports whether a file has any reference to target as written.
func (f fileRefs) names(target string) bool {
	return slices.ContainsFunc(f.refs, func(ref fixtureRef) bool { return ref.target == target })
}

// wireEdges inventories the wire writer/reader edges of the change. A fixture under
// packages/contracts/fixtures is in scope when the range changes it or a changed file names it.
// For each one in scope, each reader (a file that names it and does not write it) has an edge to
// each producer test that writes it through the most specific literal; a fixture no producer test
// writes gives each reader an edge to the fixture itself. An edge is listed when the range
// changes its reader, its writer or its fixture, and it is changed when the base's reader did not
// read the fixture, the base's writer did not write it, or the fixture is new. A name in a changed
// file that names nothing the head holds, and a name of a fixture the range deleted, are
// unresolved edges.
func (r *runner) wireEdges(changes []change, present []string) []edge {
	refs := map[string]fileRefs{}
	var files []string
	for _, file := range r.tree.sources {
		src, err := os.ReadFile(filepath.Join(r.headTree, filepath.FromSlash(file)))
		if err != nil {
			r.finding("dependency", "%s: cannot read it for fixture references: %v", file, err)
			continue
		}
		if found := fixtureRefsOf(file, src); len(found.refs) > 0 {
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
	// before is what a file said of the fixtures at the base: an unchanged file what it says now,
	// a changed one its base version's text, read once, an added one nothing.
	baseRefs := map[string]fileRefs{}
	before := func(file string) fileRefs {
		if !changed[file] {
			return refs[file]
		}
		found, ok := baseRefs[file]
		if !ok {
			if src, old, ok := r.baseSource(file); ok {
				found = fixtureRefsOf(old, src)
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
		// The producer tests of the fixture: those whose literal names it most closely.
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

// isTestFile reports whether a file is a test: a Go _test.go file, or a TypeScript file whose
// name holds .test. before its extension.
func isTestFile(file string) bool {
	if strings.HasSuffix(file, "_test.go") {
		return true
	}
	return isTypeScript(file) && strings.Contains(path.Base(file), ".test.")
}

// fixtureRefsOf reads one source file's text, at path file, for its fixture references: a
// //ci:reads line, a TypeScript import, and a string literal of a test file. A literal of a
// non-test source names no read: the runner's own fixtureRoot is such a literal. Only a text
// that holds the word "fixtures" is read token by token.
func fixtureRefsOf(file string, src []byte) fileRefs {
	if !strings.Contains(string(src), "fixtures") {
		return fileRefs{}
	}
	test := isTestFile(file)
	var found fileRefs
	add := func(literal, via string, line int) {
		if target, ok := fixturePath(file, literal); ok {
			found.refs = append(found.refs, fixtureRef{file: file, target: target, via: via, line: line})
		}
	}
	if path.Ext(file) == ".go" {
		found.writer = strings.HasSuffix(file, "_test.go") && (updateFlag.Match(src) || sharedUpdateGuard(file, src))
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
		return found
	}
	text := lexTypeScript(src)
	imported := map[tsString]bool{}
	for _, spec := range tsImports(text) {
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
	return found
}

// sharedUpdateGuard reports whether a file has an if *update guard whose identifier is declared
// in another file of its package. Parsing excludes comments, strings and locally shadowed names.
// Merely sharing a package with the flag's declaration makes no fixture reader a writer.
func sharedUpdateGuard(file string, src []byte) bool {
	if !strings.Contains(string(src), "update") {
		return false
	}
	parsed, err := parser.ParseFile(token.NewFileSet(), file, src, 0)
	if err != nil {
		return false
	}
	var guarded bool
	ast.Inspect(parsed, func(node ast.Node) bool {
		if guarded {
			return false
		}
		branch, ok := node.(*ast.IfStmt)
		if !ok {
			return true
		}
		deref, ok := branch.Cond.(*ast.StarExpr)
		if !ok {
			return true
		}
		name, ok := deref.X.(*ast.Ident)
		guarded = ok && name.Name == "update" && name.Obj == nil
		return !guarded
	})
	return guarded
}

// fixturePath reads a literal as a path under packages/contracts/fixtures: written from the
// repository's root, or relative to the directory of the file that holds it, where a test runs.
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

// globMatch matches a //ci:reads pattern: path.Match for each segment, and ** for any number of
// segments.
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
