package instrument

import (
	"bytes"
	"cmp"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strings"
)

// maxLine is the last line that the compiler's position table can hold.
const maxLine = 1<<20 - 3

// edit replaces the original bytes from at to end. Where edits share an offset, those that close a
// node come before those that open one, and from and to, the node's extent, nest them.
type edit struct {
	at, end  int
	text     string
	from, to int
	opening  bool
}

func generatedPath(path string) string { return PositionRoot + path }

func (f *sourceFile) offset(pos token.Pos) int { return f.token.Offset(pos) }

func (f *sourceFile) text(from, to token.Pos) string {
	return string(f.data[f.offset(from):f.offset(to)])
}

// anchor takes a line past the original ones and returns the directive that gives it to the next
// token. A call's frame carries the position of its opening parenthesis.
func (f *sourceFile) anchor() (int, string) {
	line := f.next
	f.next++
	return line, f.directive(line, 1)
}

func (f *sourceFile) directive(line, column int) string {
	return fmt.Sprintf("/*line %s:%d:%d*/", generatedPath(f.path), line, column)
}

func (f *sourceFile) before(node ast.Node, text string) {
	at := f.offset(node.Pos())
	f.edits = append(f.edits, edit{at: at, end: at, text: text, from: at, to: f.offset(node.End()), opening: true})
}

func (f *sourceFile) after(node ast.Node, text string) {
	at := f.offset(node.End())
	f.edits = append(f.edits, edit{at: at, end: at, text: text, from: f.offset(node.Pos()), to: at})
}

func (f *sourceFile) within(body *ast.BlockStmt, text string) {
	at := f.offset(body.Lbrace) + 1
	f.edits = append(f.edits, edit{at: at, end: at, text: text, from: at, to: f.offset(body.End()), opening: true})
}

func (f *sourceFile) replace(from, to token.Pos, text string) {
	at, end := f.offset(from), f.offset(to)
	f.edits = append(f.edits, edit{at: at, end: end, text: text, from: at, to: end, opening: true})
}

// open replaces the start of node up to a position, before every edit inside node.
func (f *sourceFile) open(node ast.Node, to token.Pos, text string) {
	at := f.offset(node.Pos())
	f.edits = append(f.edits, edit{at: at, end: f.offset(to), text: text, from: at, to: f.offset(node.End()), opening: true})
}

// imported keeps recorder calls direct, without a package variable changing product initialization
// dependencies or a forwarding function adding a frame.
func (f *sourceFile) imported(recorder string) {
	var out strings.Builder
	for _, change := range f.edits {
		if strings.Contains(change.text, recorderName+".") {
			fmt.Fprintf(&out, "; import %s %q", recorderName, recorder)
			break
		}
	}
	for _, path := range slices.Sorted(maps.Keys(f.imports)) {
		fmt.Fprintf(&out, "; import %s %q", f.imports[path], path)
	}
	if out.Len() > 0 {
		f.after(f.syntax.Name, out.String())
	}
}

func (f *sourceFile) qualify(pkg *types.Package) string {
	if f.imports == nil {
		f.imports = map[string]string{}
	}
	if alias := f.imports[pkg.Path()]; alias != "" {
		return alias
	}
	alias := fmt.Sprintf("storeauditImport%d", len(f.imports))
	f.imports[pkg.Path()] = alias
	return alias
}

// render applies the edits and gives each original byte after one its original line and column
// again. An unedited file keeps its original bytes.
func (f *sourceFile) render() ([]byte, error) {
	if len(f.edits) == 0 {
		return f.data, nil
	}
	if f.next > maxLine {
		return nil, fmt.Errorf("instrument: %s needs line %d, past the compiler's last line", f.path, f.next)
	}
	f.replace(f.syntax.Package, f.syntax.Package, "")
	slices.SortStableFunc(f.edits, func(a, b edit) int {
		if order := cmp.Compare(a.at, b.at); order != 0 {
			return order
		}
		switch {
		case a.opening && b.opening:
			return cmp.Compare(b.to, a.to)
		case a.opening:
			return 1
		case b.opening:
			return -1
		}
		return cmp.Compare(b.from, a.from)
	})
	var out bytes.Buffer
	at, moved := 0, false
	original := func(end int) {
		if end <= at {
			return
		}
		if moved {
			position := f.token.PositionFor(f.token.Pos(at), false)
			out.WriteString(f.directive(position.Line, position.Column))
			moved = false
		}
		out.Write(f.data[at:end])
		at = end
	}
	for _, change := range f.edits {
		if change.at < at {
			return nil, fmt.Errorf("instrument: overlapping edits of %s at %s", f.path, f.token.PositionFor(f.token.Pos(change.at), false))
		}
		original(change.at)
		out.WriteString(change.text)
		at, moved = change.end, true
	}
	original(len(f.data))
	return out.Bytes(), nil
}
