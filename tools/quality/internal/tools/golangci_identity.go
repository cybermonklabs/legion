package tools

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"path/filepath"
	"strings"

	"github.com/sjawhar/legion/tools/quality/internal/census"
	"github.com/sjawhar/legion/tools/quality/internal/diag"
	"github.com/sjawhar/legion/tools/quality/internal/run"
)

// golangciFunctionLinters are the linters whose finding is about one function declaration, at
// its line, and whose message states what they measured of it ("Function 'serve' is too long (85
// > 60)", "cognitive complexity 31 of func (*B).serve is high (> 15)", "calculated cyclomatic
// complexity for function serve is 12, max is 10"). funlen and cyclop name no receiver.
var golangciFunctionLinters = map[string]bool{"funlen": true, "gocognit": true, "cyclop": true}

// golangciFileLength is the prefix of revive's file-length-limit message, a finding about a whole
// file that revive places on the file's last line.
const golangciFileLength = "file-length-limit:"

// golangciFinding is one golangci-lint issue as a finding. A golangciFunctionLinters finding, a
// nestif one and a revive file-length-limit one are Measured, so the length or complexity their
// message states is no part of their identity: a golangciFunctionLinters finding's anchor names
// its function (golangciIdentify), nestif's is the flagged `if` line, and file-length-limit names
// no line (Line 0), so neither the file's last line nor its text is part of it.
func golangciFinding(linter, file string, line int, text string) diag.Finding {
	f := diag.Finding{Tool: census.Golangci, Rule: linter, Path: file, Line: line, Message: text}
	switch {
	case golangciFunctionLinters[linter], linter == "nestif":
		f.Measured = true
	case linter == "revive" && strings.HasPrefix(text, golangciFileLength):
		f.Line, f.Measured = 0, true
	}
	return f
}

// golangciIdentify sets the Anchor of each golangciFunctionLinters finding to the function it is
// about, as the declaration at its line in the file under root names it: "Name" for a function,
// "(T).Name" or "(*T).Name" for a method. A change of the function's parameters, results or body
// keeps that anchor; a function of another name, or a method of another type, is another
// finding. A file that does not parse, or a finding at a line that starts no declaration, is
// *run.Unreadable: golangci-lint read the file, and each of these linters reports a declaration.
func golangciIdentify(root string, findings []diag.Finding) error {
	fset := token.NewFileSet()
	files := map[string]*ast.File{}
	for i := range findings {
		f := &findings[i]
		if !golangciFunctionLinters[f.Rule] {
			continue
		}
		file, ok := files[f.Path]
		if !ok {
			var err error
			if file, err = parser.ParseFile(fset, filepath.Join(root, filepath.FromSlash(f.Path)), nil, parser.SkipObjectResolution); err != nil {
				return &run.Unreadable{Reason: fmt.Sprintf("golangci-lint's %s finding's file %s does not parse: %v", f.Rule, f.Path, err)}
			}
			files[f.Path] = file
		}
		name := golangciFunctionAt(fset, file, f.Line)
		if name == "" {
			return &run.Unreadable{Reason: fmt.Sprintf("golangci-lint's %s finding at %s:%d is at no function declaration", f.Rule, f.Path, f.Line)}
		}
		f.Anchor = name
	}
	return nil
}

// golangciFunctionAt names the function declaration of file whose `func` keyword or name is at
// line: funlen reports the name's line, gocognit and cyclop the keyword's.
func golangciFunctionAt(fset *token.FileSet, file *ast.File, line int) string {
	at := func(pos token.Pos) bool {
		return fset.PositionFor(pos, false).Line == line || fset.Position(pos).Line == line
	}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || !at(fn.Pos()) && !at(fn.Name.Pos()) {
			continue
		}
		if fn.Recv == nil || len(fn.Recv.List) == 0 {
			return fn.Name.Name
		}
		return "(" + types.ExprString(fn.Recv.List[0].Type) + ")." + fn.Name.Name
	}
	return ""
}
