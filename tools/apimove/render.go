package main

import (
	"bytes"
	"cmp"
	"fmt"
	"go/ast"
	"go/format"
	"go/token"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
)

type textEdit struct {
	start, end int
	text       string
}

type renderedDecl struct {
	source  *decl
	edits   []textEdit
	imports map[string]string
}

type renderImport struct {
	alias string
	path  string
}

type fileRenderer struct {
	file      *file
	positions *token.File
	edits     []textEdit
	// own is what the import path of each package of this repository begins with.
	own string
}

func renderFile(fset *token.FileSet, f *file, packageName string, decls []renderedDecl) ([]byte, error) {
	r := fileRenderer{file: f, positions: fset.File(f.ast.Package)}
	if f.pkg != nil {
		r.own = repositoryPath(f.pkg.path)
	}
	out, err := r.render(packageName, decls)
	if err != nil {
		return nil, fmt.Errorf("%s to package %s: %w", f.name, packageName, err)
	}
	return out, nil
}

func (r *fileRenderer) render(packageName string, decls []renderedDecl) ([]byte, error) {
	f := r.file
	selected := make(map[ast.Node]bool, len(decls))
	imports := map[renderImport]bool{}
	aliases := map[string]string{}
	for _, item := range decls {
		node := item.source.node
		if r.positions.Pos(0) > node.Pos() || node.End() > r.positions.Pos(len(f.src)) || selected[node] {
			return nil, fmt.Errorf("declaration at position %d is outside the source file or selected twice", node.Pos())
		}
		selected[node] = true
		start := r.start(node)
		end, _ := r.trailing(r.syntaxEnd(node))
		for _, edit := range item.edits {
			if edit.start < start || edit.end > end || edit.start > edit.end {
				return nil, fmt.Errorf("edit [%d,%d) is outside its declaration [%d,%d)", edit.start, edit.end, start, end)
			}
			r.edits = append(r.edits, edit)
		}
		for _, alias := range sorted(item.imports) {
			p := item.imports[alias]
			if other, ok := aliases[alias]; ok && other != p {
				return nil, fmt.Errorf("import alias %q names both %q and %q", alias, other, p)
			}
			if alias != "_" {
				aliases[alias] = p
			}
			imports[renderImport{alias, p}] = true
		}
	}

	embeds, err := r.selectDeclarations(selected)
	if err != nil {
		return nil, err
	}
	if err := r.selectImports(imports, embeds); err != nil {
		return nil, err
	}
	if packageName != f.ast.Name.Name {
		r.replace(r.offset(f.ast.Name.Pos()), r.offset(f.ast.Name.End()), packageName)
	}
	return r.format()
}

func (r *fileRenderer) selectDeclarations(selected map[ast.Node]bool) (bool, error) {
	embeds := false
	for _, node := range r.file.ast.Decls {
		group, grouped := node.(*ast.GenDecl)
		if grouped && group.Tok == token.IMPORT {
			continue
		}
		if selected[node] {
			delete(selected, node)
			if grouped && group.Tok == token.VAR {
				for _, spec := range group.Specs {
					embeds = embeds || r.hasEmbed(spec.Pos())
				}
				embeds = embeds || r.hasEmbed(group.Pos())
			}
			continue
		}
		if !grouped || !group.Lparen.IsValid() {
			r.remove(node)
			continue
		}
		count := 0
		for _, spec := range group.Specs {
			if selected[spec] {
				count++
			}
		}
		if count > 0 && count < len(group.Specs) && group.Tok == token.CONST && countsLines(group) {
			return false, fmt.Errorf("line %d: cannot split const group with iota or implicit values", r.positions.Line(group.Pos()))
		}
		if count == 0 && len(group.Specs) > 0 {
			r.removeGroup(group)
		}
		for _, spec := range group.Specs {
			if selected[spec] {
				delete(selected, spec)
				embeds = embeds || group.Tok == token.VAR && r.hasEmbed(spec.Pos())
				continue
			}
			r.remove(spec)
		}
	}
	if len(selected) > 0 {
		return false, fmt.Errorf("%d selected declarations do not match the source file's declaration layout", len(selected))
	}
	return embeds, nil
}

func (r *fileRenderer) selectImports(wanted map[renderImport]bool, embeds bool) error {
	original := map[*ast.ImportSpec]renderImport{}
	for _, spec := range r.file.ast.Imports {
		p, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return fmt.Errorf("import path %s: %w", spec.Path.Value, err)
		}
		key := renderImport{r.importAlias(spec, p), p}
		original[spec] = key
		if key.alias == "_" && p != "embed" {
			wanted[key] = true
		}
	}
	hasEmbedImport := false
	for key := range wanted {
		hasEmbedImport = hasEmbedImport || key.path == "embed"
	}
	if embeds && !hasEmbedImport {
		wanted[renderImport{"_", "embed"}] = true
	}

	var host *ast.GenDecl
	var hostSpecs []ast.Spec
	for _, node := range r.file.ast.Decls {
		group, ok := node.(*ast.GenDecl)
		if !ok || group.Tok != token.IMPORT {
			continue
		}
		var kept []ast.Spec
		for _, spec := range group.Specs {
			key := original[spec.(*ast.ImportSpec)]
			if wanted[key] {
				kept = append(kept, spec)
				delete(wanted, key)
			}
		}
		if len(kept) == 0 && len(group.Specs) > 0 && !group.Lparen.IsValid() {
			r.remove(group)
			continue
		}
		if len(kept) == 0 && len(group.Specs) > 0 {
			r.removeGroup(group)
		}
		for _, spec := range group.Specs {
			if !slices.Contains(kept, spec) {
				r.remove(spec)
			}
		}
		if len(kept) > 0 && (host == nil || group.Lparen.IsValid() && !host.Lparen.IsValid()) &&
			!slices.ContainsFunc(kept, func(spec ast.Spec) bool { return original[spec.(*ast.ImportSpec)].path == "C" }) {
			host, hostSpecs = group, kept
		}
	}

	added := make([]renderImport, 0, len(wanted))
	for key := range wanted {
		added = append(added, key)
	}
	slices.SortFunc(added, func(a, b renderImport) int {
		return cmp.Or(cmp.Compare(r.importGroup(a.path), r.importGroup(b.path)), cmp.Compare(a.path, b.path), cmp.Compare(a.alias, b.alias))
	})
	if len(added) > 0 {
		r.addImports(host, hostSpecs, original, added)
	}
	return nil
}

func (r *fileRenderer) importAlias(spec *ast.ImportSpec, p string) string {
	if spec.Name != nil {
		return spec.Name.Name
	}
	if pkg := r.file.pkg; pkg != nil && pkg.info != nil {
		if obj := pkg.info.Implicits[spec]; obj != nil {
			return obj.Name()
		}
	}
	return path.Base(p)
}

// repositoryPath gives the host, the owner and the repository of an import path.
func repositoryPath(p string) string {
	parts := strings.SplitN(p, "/", 4)
	return strings.Join(parts[:min(len(parts), 3)], "/")
}

// importGroup is the place of an import among the groups: the standard library, other modules, this
// repository.
func (r *fileRenderer) importGroup(p string) int {
	if r.own != "" && (p == r.own || strings.HasPrefix(p, r.own+"/")) {
		return 2
	}
	first, _, _ := strings.Cut(p, "/")
	if strings.Contains(first, ".") {
		return 1
	}
	return 0
}

func (r *fileRenderer) newImports(imports []renderImport) string {
	var out strings.Builder
	for i, spec := range imports {
		if i > 0 && r.importGroup(imports[i-1].path) != r.importGroup(spec.path) {
			out.WriteByte('\n')
		}
		if spec.alias != path.Base(spec.path) || r.importGroup(spec.path) == 1 {
			out.WriteString(spec.alias)
			out.WriteByte(' ')
		}
		out.WriteString(strconv.Quote(spec.path))
		out.WriteByte('\n')
	}
	return out.String()
}

func (r *fileRenderer) addImports(host *ast.GenDecl, kept []ast.Spec, original map[*ast.ImportSpec]renderImport, added []renderImport) {
	if host == nil {
		start := r.offset(r.file.ast.Name.End())
		end, _ := r.trailing(r.file.ast.Name.End())
		r.replace(start, end, string(r.file.src[start:end])+"\n\nimport (\n"+r.newImports(added)+")\n")
		return
	}
	groupOf := func(spec ast.Spec) int {
		return r.importGroup(original[spec.(*ast.ImportSpec)].path)
	}
	if !host.Lparen.IsValid() {
		start := r.offset(host.Pos()) + len("import")
		end, _ := r.trailing(r.syntaxEnd(host))
		group := groupOf(kept[0])
		first := sort.Search(len(added), func(i int) bool { return r.importGroup(added[i].path) >= group })
		last := sort.Search(len(added), func(i int) bool { return r.importGroup(added[i].path) > group })
		var text strings.Builder
		text.WriteString(" (\n")
		if first > 0 {
			text.WriteString(r.newImports(added[:first]))
			text.WriteByte('\n')
		}
		text.WriteString(r.newImports(added[first:last]))
		text.WriteString(strings.TrimSpace(string(r.file.src[start:end])))
		text.WriteByte('\n')
		if last < len(added) {
			text.WriteByte('\n')
			text.WriteString(r.newImports(added[last:]))
		}
		text.WriteString(")\n")
		r.replace(start, end, text.String())
		return
	}

	before := make([][]renderImport, len(kept)+1)
	for _, spec := range added {
		group := r.importGroup(spec.path)
		index := slices.IndexFunc(kept, func(s ast.Spec) bool { return groupOf(s) == group })
		if index < 0 {
			index = slices.IndexFunc(kept, func(s ast.Spec) bool { return groupOf(s) > group })
			if index < 0 {
				index = len(kept)
			}
		}
		before[index] = append(before[index], spec)
	}
	for i, imports := range before {
		if len(imports) == 0 {
			continue
		}
		at := r.offset(host.Rparen)
		if i < len(kept) {
			at = r.start(kept[i])
		}
		line := r.lineStart(at)
		prefix, suffix := "", ""
		if len(bytes.TrimSpace(r.file.src[line:at])) == 0 {
			at = line
		} else {
			prefix = "\n"
		}
		if i > 0 && groupOf(kept[i-1]) != r.importGroup(imports[0].path) {
			prefix += "\n"
		}
		if i < len(kept) && groupOf(kept[i]) != r.importGroup(imports[len(imports)-1].path) {
			suffix = "\n"
		}
		r.replace(at, at, prefix+r.newImports(imports)+suffix)
	}
}

func (r *fileRenderer) offset(pos token.Pos) int {
	return r.positions.Offset(pos)
}

func (r *fileRenderer) start(node ast.Node) int {
	var doc *ast.CommentGroup
	switch n := node.(type) {
	case *ast.FuncDecl:
		doc = n.Doc
	case *ast.GenDecl:
		doc = n.Doc
	case *ast.ImportSpec:
		doc = n.Doc
	case *ast.TypeSpec:
		doc = n.Doc
	case *ast.ValueSpec:
		doc = n.Doc
	}
	if doc != nil {
		return r.offset(doc.Pos())
	}
	return r.offset(node.Pos())
}

func (r *fileRenderer) syntaxEnd(node ast.Node) token.Pos {
	end := node.End()
	ast.Inspect(node, func(child ast.Node) bool {
		if child == nil || child.End() != node.End() {
			return false
		}
		if lit, ok := child.(*ast.BasicLit); ok && lit.Kind == token.STRING && strings.HasPrefix(lit.Value, "`") {
			start := r.offset(lit.Pos()) + 1
			end = r.positions.Pos(start + bytes.IndexByte(r.file.src[start:], '`') + 1)
		}
		return true
	})
	return end
}

func (r *fileRenderer) lineStart(offset int) int {
	return bytes.LastIndexByte(r.file.src[:offset], '\n') + 1
}

func (r *fileRenderer) commentEnd(offset int) int {
	src := r.file.src
	if bytes.HasPrefix(src[offset:], []byte("//")) {
		if n := bytes.IndexByte(src[offset:], '\n'); n >= 0 {
			return offset + n
		}
		return len(src)
	}
	return offset + bytes.Index(src[offset+2:], []byte("*/")) + len("/**/")
}

func (r *fileRenderer) trailing(pos token.Pos) (int, string) {
	src := r.file.src
	end := r.offset(pos)
	semicolon := false
	var blockComments strings.Builder
	for {
		at := end
		for at < len(src) && (src[at] == ' ' || src[at] == '\t' || src[at] == '\r') {
			at++
		}
		switch {
		case bytes.HasPrefix(src[at:], []byte("//")):
			return r.commentEnd(at), ""
		case bytes.HasPrefix(src[at:], []byte("/*")):
			end = r.commentEnd(at)
			blockComments.Write(src[at:end])
			blockComments.WriteByte('\n')
		case at < len(src) && src[at] == ';' && !semicolon:
			end, semicolon = at+1, true
		default:
			if at < len(src) && src[at] != '\n' && blockComments.Len() > 0 {
				return end, blockComments.String() + "\n"
			}
			return end, ""
		}
	}
}

func (r *fileRenderer) leadingEmbeds(pos token.Pos) []*ast.Comment {
	comments := r.file.ast.Comments
	i := sort.Search(len(comments), func(i int) bool { return comments[i].Pos() >= pos })
	at := r.offset(pos)
	var embeds []*ast.Comment
	for i--; i >= 0; i-- {
		group := comments[i]
		last := r.offset(group.List[len(group.List)-1].Pos())
		end := r.commentEnd(last)
		if end > at || len(bytes.TrimSpace(r.file.src[end:at])) > 0 {
			break
		}
		at = r.offset(group.Pos())
		for _, c := range group.List {
			start := r.offset(c.Pos())
			if (c.Text == "//go:embed" || strings.HasPrefix(c.Text, "//go:embed ")) &&
				len(bytes.TrimSpace(r.file.src[r.lineStart(start):start])) == 0 {
				embeds = append(embeds, c)
			}
		}
	}
	return embeds
}

func (r *fileRenderer) hasEmbed(pos token.Pos) bool {
	return len(r.leadingEmbeds(pos)) > 0
}

func (r *fileRenderer) remove(node ast.Node) {
	end, comments := r.trailing(r.syntaxEnd(node))
	r.removeStart(node, end, comments)
}

func (r *fileRenderer) removeStart(node ast.Node, end int, comments string) {
	start := r.start(node)
	for _, directive := range r.leadingEmbeds(node.Pos()) {
		at := r.offset(directive.Pos())
		if at < start {
			r.replace(at, r.commentEnd(at), "")
		}
	}
	r.replace(start, end, comments)
}

func (r *fileRenderer) removeGroup(group *ast.GenDecl) {
	r.removeStart(group, r.offset(group.Lparen)+1, "")
	end, comments := r.trailing(group.End())
	r.replace(r.offset(group.Rparen), end, comments)
}

func (r *fileRenderer) replace(start, end int, text string) {
	r.edits = append(r.edits, textEdit{start, end, text})
}

func (r *fileRenderer) format() ([]byte, error) {
	slices.SortFunc(r.edits, func(a, b textEdit) int {
		return cmp.Or(cmp.Compare(a.start, b.start), cmp.Compare(a.end, b.end))
	})
	var out bytes.Buffer
	at := 0
	for i, edit := range r.edits {
		if edit.start < at || i > 0 && edit.start == edit.end && r.edits[i-1].start == edit.start {
			return nil, fmt.Errorf("overlapping edits at byte %d (%q) and span [%d,%d) (%q)", edit.start, edit.text, r.edits[i-1].start, r.edits[i-1].end, r.edits[i-1].text)
		}
		out.Write(r.file.src[at:edit.start])
		out.WriteString(edit.text)
		at = edit.end
	}
	out.Write(r.file.src[at:])
	return format.Source(out.Bytes())
}
