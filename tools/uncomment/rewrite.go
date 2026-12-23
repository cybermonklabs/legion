package main

import (
	"bytes"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/bazelbuild/buildtools/build"
	"mvdan.cc/sh/v3/syntax"
)

type span struct {
	start int
	end   int
}

func rewrite(path string, src []byte) ([]byte, error) {
	if protectedPath(path) {
		return src, nil
	}
	switch {
	case filepath.Ext(path) == ".go":
		return rewriteGo(path, src)
	case starlarkPath(path):
		return rewriteStarlark(path, src)
	default:
		return rewriteShell(path, src)
	}
}

func protectedPath(path string) bool {
	for component := range strings.SplitSeq(filepath.ToSlash(path), "/") {
		switch component {
		case "testdata", "fixtures", "__fixtures__", "__recordings__", "__snapshots__", "vendor", "node_modules":
			return true
		}
	}
	if goFixture(path) {
		return true
	}
	name := filepath.Base(path)
	return strings.Contains(name, ".generated.") || strings.HasSuffix(name, "_generated.go") ||
		strings.HasSuffix(name, "_generated_test.go") || strings.HasSuffix(name, ".gen.go") || strings.HasSuffix(name, ".pb.go")
}

func starlarkPath(path string) bool {
	name := filepath.Base(path)
	return name == "BUILD" || name == "WORKSPACE" || strings.HasSuffix(name, ".bazel") || strings.HasSuffix(name, ".bzl")
}

func rewriteGo(path string, src []byte) ([]byte, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, src, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	if ast.IsGenerated(f) {
		return src, nil
	}
	for _, group := range f.Comments {
		if group.Pos() >= f.Package {
			break
		}
		if generated(group.Text()) {
			return src, nil
		}
	}

	keep := map[*ast.CommentGroup]bool{f.Doc: true}
	brokerDocs := generatedBrokerDocs(path)
	if brokerDocs {
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.Field:
				keep[n.Doc], keep[n.Comment] = true, true
			case *ast.ValueSpec:
				keep[n.Comment] = true
			}
			return true
		})
	}
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Name.IsExported() || brokerDocs || (path == "packages/envoy/internal/dispatch/api/inbox_read.go" && d.Name.Name == "markInboxReadThreads") {
				keep[d.Doc] = true
			}
			if brokerDocs && d.Name.Name == "routes" {
				for _, group := range f.Comments {
					if group.Pos() > d.Pos() && group.End() < d.End() {
						keep[group] = true
					}
				}
			}
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				var doc *ast.CommentGroup
				var exported bool
				switch s := spec.(type) {
				case *ast.ImportSpec:
					if s.Path.Value == `"C"` || s.Path.Value == "`C`" {
						exported, doc = true, s.Doc
					}
				case *ast.TypeSpec:
					exported, doc = s.Name.IsExported(), s.Doc
				case *ast.ValueSpec:
					exported, doc = slices.ContainsFunc(s.Names, (*ast.Ident).IsExported), s.Doc
				}
				if exported || brokerDocs {
					keep[doc] = true
					keep[d.Doc] = true
				}
			}
		}
	}

	var remove []span
	for _, group := range f.Comments {
		if keep[group] || readGoGroup(path, group) || slices.ContainsFunc(group.List, func(c *ast.Comment) bool {
			text := commentText(c.Text)
			return license(text)
		}) {
			continue
		}
		if begins(strings.ToLower(group.Text()), "output:", "unordered output:") {
			continue
		}
		for _, c := range group.List {
			if goDirective(c.Text) || readGateCitation(path, c.Text) || strings.HasPrefix(c.Text, "//carry:part ") {
				continue
			}
			start := fset.PositionFor(c.Pos(), false).Offset
			end := lineEnd(src, start)
			if bytes.HasPrefix(src[start:], []byte("/*")) {
				end = start + 2 + bytes.Index(src[start+2:], []byte("*/")) + 2
			}
			remove = append(remove, span{start, end})
		}
	}
	if len(remove) == 0 {
		return src, nil
	}
	return format.Source(erase(src, remove, false, false))
}

func goDirective(text string) bool {
	return begins(text, "//go:", "//line ", "/*line ", "//export ", "//extern ", "//nolint:", "//nolint ") ||
		begins(commentText(text), "+build ", "Not parallel:", "lint:ignore ", "lint:file-ignore ", "gocyclo:ignore", "gosec:disable", "#nosec") ||
		commentText(text) == "nolint" || keptForRelease(text)
}

func rewriteShell(path string, src []byte) ([]byte, error) {
	f, err := syntax.NewParser(syntax.KeepComments(true)).Parse(bytes.NewReader(src), path)
	if err != nil {
		return nil, err
	}
	return stripShell(path, src, shellComments(f)), nil
}

func stripShell(path string, src []byte, spans []span) []byte {
	header := 0
	if shellHelpHeader(path) {
		for line := range bytes.SplitAfterSeq(src, []byte{'\n'}) {
			if text := bytes.TrimSpace(line); len(text) != 0 && text[0] != '#' {
				break
			}
			header += len(line)
		}
	}
	return rewriteHashComments(src, spans, func(pos int, text string) bool {
		return pos < header || (pos == 0 && strings.HasPrefix(text, "!")) ||
			text == "shellcheck" || begins(text, "shellcheck ", "shellcheck\t", "shfmt:")
	}, true)
}

func shellComments(f *syntax.File) []span {
	var comments []span
	syntax.Walk(f, func(n syntax.Node) bool {
		if c, ok := n.(*syntax.Comment); ok {
			start := int(c.Hash.Offset())
			comments = append(comments, span{start, int(c.End().Offset())})
		}
		return true
	})
	return comments
}

func rewriteStarlark(path string, src []byte) ([]byte, error) {
	f, err := build.Parse(path, src)
	if err != nil {
		return nil, err
	}
	var comments []span
	var parenComments map[int]bool
	collect := func(c *build.Comments) {
		for _, list := range [][]build.Comment{c.Before, c.Suffix, c.After} {
			for _, comment := range list {
				start := comment.Start.Byte
				comments = append(comments, span{start, lineEnd(src, start)})
			}
		}
	}
	build.Walk(f, func(n build.Expr, _ []build.Expr) {
		collect(n.Comment())
		switch e := n.(type) {
		case *build.CallExpr:
			collect(e.End.Comment())
		case *build.LoadStmt:
			collect(e.Rparen.Comment())
		case *build.ListExpr:
			collect(e.End.Comment())
		case *build.Comprehension:
			collect(e.End.Comment())
		case *build.SetExpr:
			collect(e.End.Comment())
		case *build.DictExpr:
			collect(e.End.Comment())
		case *build.TupleExpr:
			collect(e.End.Comment())
		case *build.ParenExpr:
			collect(e.End.Comment())
			for _, list := range [][]build.Comment{e.Before, e.After, e.Suffix} {
				for _, comment := range list {
					if parenComments == nil {
						parenComments = make(map[int]bool)
					}
					parenComments[comment.Start.Byte] = true
				}
			}
		case *build.IfStmt:
			collect(e.ElsePos.Comment())
		}
	})
	removable := removableHashComments(src, comments, func(pos int, text string) bool {
		return parenComments[pos] || starlarkDirective(text)
	})
	if len(removable) == 0 {
		return src, nil
	}
	original := buildifierShape(f)
	lf, crlf := []byte("\n"), []byte("\r\n")
	lineCount := bytes.Count(src, lf)
	windowsLines := lineCount != 0 && lineCount == bytes.Count(src, crlf)
	try := func(remove []span) ([]byte, bool) {
		result := erase(src, remove, false, false)
		tree, err := build.Parse(path, result)
		if err != nil {
			return nil, false
		}
		formatted := build.FormatWithoutRewriting(tree)
		if !slices.Equal(original, buildifierShape(tree)) {
			return nil, false
		}
		if windowsLines {
			formatted = bytes.ReplaceAll(bytes.ReplaceAll(formatted, crlf, lf), lf, crlf)
		}
		printed, err := build.Parse(path, formatted)
		return formatted, err == nil && slices.Equal(original, buildifierShape(printed))
	}
	accepted := make([]span, 0, len(removable))
	result := src
	var keepSafeRemovals func([]span)
	keepSafeRemovals = func(group []span) {
		trial := append(accepted, group...)
		if next, ok := try(trial); ok {
			accepted, result = trial, next
		} else if len(group) > 1 {
			middle := len(group) / 2
			keepSafeRemovals(group[:middle])
			keepSafeRemovals(group[middle:])
		}
	}
	keepSafeRemovals(removable)
	return result, nil
}

func starlarkDirective(text string) bool {
	lower := strings.ToLower(text)
	return text == "keep" || begins(text, "gazelle:", "keep:") ||
		strings.Contains(lower, "buildifier:") || strings.Contains(lower, "keep sorted") ||
		strings.Contains(lower, "do not sort")
}

type starlarkNode struct {
	kind  reflect.Type
	depth int
	text  string
}

func buildifierShape(f *build.File) []starlarkNode {
	build.Rewrite(f)
	var shape []starlarkNode
	build.Walk(f, func(n build.Expr, parents []build.Expr) {
		var text string
		switch e := n.(type) {
		case *build.CommentBlock:
			return
		case *build.Ident:
			text = e.Name
		case *build.LiteralExpr:
			text = e.Token
		case *build.StringExpr:
			text = e.Value
		case *build.DotExpr:
			text = e.Name
		case *build.DefStmt:
			text = e.Name
		case *build.BranchStmt:
			text = e.Token
		case *build.AssignExpr:
			text = e.Op
		case *build.BinaryExpr:
			text = e.Op
		case *build.UnaryExpr:
			text = e.Op
		}
		shape = append(shape, starlarkNode{reflect.TypeOf(n), len(parents), text})
	})
	return shape
}

func rewriteHashComments(src []byte, comments []span, directive func(int, string) bool, shell bool) []byte {
	return erase(src, removableHashComments(src, comments, directive), shell, shell && bytes.Contains(src, []byte("LINENO")))
}

func removableHashComments(src []byte, comments []span, directive func(int, string) bool) []span {
	slices.SortFunc(comments, func(a, b span) int { return a.start - b.start })
	comments = slices.Compact(comments)
	remove := comments[:0]
	for i := 0; i < len(comments); {
		j := i + 1
		for j < len(comments) && comments[j-1].end < len(src) && comments[j-1].end+1 == lineStart(src, comments[j].start) &&
			len(bytes.TrimSpace(src[comments[j-1].end+1:comments[j].start])) == 0 {
			j++
		}
		group := comments[i:j]
		if slices.ContainsFunc(group, func(s span) bool { return generated(commentText(string(src[s.start:s.end]))) }) {
			return nil
		}
		if !slices.ContainsFunc(group, func(s span) bool { return license(commentText(string(src[s.start:s.end]))) }) {
			for _, s := range group {
				text := commentText(string(src[s.start:s.end]))
				if !directive(s.start, text) && !keptForRelease(text) {
					remove = append(remove, s)
				}
			}
		}
		i = j
	}
	return remove
}

func erase(src []byte, comments []span, shell, keepLines bool) []byte {
	if len(comments) == 0 {
		return src
	}
	out := make([]byte, 0, len(src))
	cursor := 0
	for _, c := range comments {
		start, end := c.start, c.end
		line := lineStart(src, start)
		newline := lineEnd(src, end)
		limit := newline
		if limit < len(src) && limit > start && src[limit-1] == '\r' {
			limit--
			end = min(end, limit)
		}
		if len(bytes.TrimSpace(src[end:limit])) == 0 {
			end = limit
			for start > line && (src[start-1] == ' ' || src[start-1] == '\t') {
				start--
			}
			beforeLine := line - 2
			if beforeLine >= 0 && src[beforeLine] == '\r' {
				beforeLine--
			}
			if start == line && newline < len(src) && !keepLines && (!shell || beforeLine < 0 || src[beforeLine] != '\\') {
				end = newline + 1
			}
		}
		start = max(start, cursor)
		out = append(out, src[cursor:start]...)
		if end == c.end && end < limit {
			if bytes.Contains(src[c.start:c.end], []byte{'\n'}) {
				out = append(out, '\n')
			} else {
				out = append(out, ' ')
			}
		}
		cursor = end
	}
	return append(out, src[cursor:]...)
}

func lineStart(src []byte, at int) int { return bytes.LastIndexByte(src[:at], '\n') + 1 }

func lineEnd(src []byte, at int) int {
	if n := bytes.IndexByte(src[at:], '\n'); n >= 0 {
		return at + n
	}
	return len(src)
}

func commentText(text string) string {
	return strings.TrimSpace(strings.TrimLeft(text, "/#*"))
}

func begins(text string, prefixes ...string) bool {
	return slices.ContainsFunc(prefixes, func(prefix string) bool { return strings.HasPrefix(text, prefix) })
}

func license(text string) bool {
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.ToLower(commentText(strings.TrimSpace(line)))
		if begins(line, "copyright ", "copyright\t", "spdx-", "licensed under ", "released under ", "@license", "@preserve", "permission is hereby granted") {
			return true
		}
	}
	return false
}

func keptForRelease(text string) bool {
	return strings.Contains(text, "kept for one release: ")
}

func generated(text string) bool {
	text = strings.ToLower(text)
	return begins(text, "@generated", "automatically generated", "code generated", "this file is generated", "this file was generated") ||
		strings.Contains(text, "do not edit") && strings.Contains(text, "generated")
}
