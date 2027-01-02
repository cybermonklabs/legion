package main

import (
	"go/ast"
	"go/token"
	"regexp"
	"slices"
	"strings"
)

var nolintPattern = regexp.MustCompile(`^nolint( |:|$)`)

type ignoredRange struct {
	from, to, column int
	linters          []string
}

func (r ignoredRange) covers(line int) bool {
	return r.from <= line && line <= r.to && (len(r.linters) == 0 || slices.Contains(r.linters, "unused"))
}

func ignoredRanges(fset *token.FileSet, file *ast.File) []ignoredRange {
	var inline []ignoredRange
	for _, group := range file.Comments {
		for _, comment := range group.List {
			if r, ok := inlineRange(fset, group, comment.Text); ok {
				inline = append(inline, r)
			}
		}
	}
	if len(inline) == 0 {
		return nil
	}
	expanded := slices.Clone(inline)
	ast.Inspect(file, func(node ast.Node) bool {
		if node == nil {
			return true
		}
		start := fset.Position(node.Pos())
		end := fset.Position(node.End()).Line
		for _, r := range inline {
			if r.to == start.Line-1 && start.Column == r.column {
				if r.to < end {
					r.to = end
				}
				expanded = append(expanded, r)
				break
			}
		}
		return true
	})
	return expanded
}

func inlineRange(fset *token.FileSet, group *ast.CommentGroup, text string) (ignoredRange, bool) {
	text = strings.TrimLeft(text, "/ ")
	if !nolintPattern.MatchString(text) {
		return ignoredRange{}, false
	}
	start := fset.Position(group.Pos())
	r := ignoredRange{from: start.Line, to: fset.Position(group.End()).Line, column: start.Column}
	if strings.HasPrefix(text, "nolint:all") || !strings.HasPrefix(text, "nolint:") {
		return r, true
	}
	text, _, _ = strings.Cut(text, "//")
	for item := range strings.SplitSeq(strings.TrimPrefix(text, "nolint:"), ",") {
		name := strings.ToLower(strings.TrimSpace(item))
		if name == "all" {
			r.linters = nil
			return r, true
		}
		r.linters = append(r.linters, name)
	}
	return r, true
}
