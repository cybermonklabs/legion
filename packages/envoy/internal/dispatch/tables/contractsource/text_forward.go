package contractsource

import (
	"go/ast"
	"go/token"
	"go/types"
	"regexp"
	"regexp/syntax"
	"slices"
	"strings"
	"unicode/utf8"

	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"

	"github.com/sjawhar/envoy/internal/dispatch/tables/sqlsites"
)

const migratorPackage = "github.com/sjawhar/envoy/internal/pgmigrate"

// judged reports a whole statement that this check reads at another place or leaves out: the SQL
// that a wrapper gets from its caller, a queued statement, and a migration that the migrator runs.
func (a *analyzer) judged(value ssa.Value) bool {
	var owner, field string
	switch value := value.(type) {
	case *ssa.Parameter:
		return a.forwarded(value)
	case *ssa.Field:
		pkg, name := typeIdentity(value.X.Type())
		owner, field = pkg+"."+name, value.X.Type().Underlying().(*types.Struct).Field(value.Field).Name()
	case *ssa.UnOp:
		address, ok := value.X.(*ssa.FieldAddr)
		if !ok || value.Op != token.MUL {
			return false
		}
		owner, field, _ = fieldIdentity(address)
	}
	if field != "SQL" {
		return false
	}
	return owner == migratorPackage+".Migration" || owner == driverPath+".QueuedQuery" && !slices.ContainsFunc(a.flow.stores, func(store *ssa.Store) bool {
		written, name, known := storedField(store)
		return known && written == owner && name == field
	})
}

// interfaceMethod makes the recognizer read a method as a call through an interface selects it.
var interfaceMethod = types.NewInterfaceType(nil, nil)

// passedSQL lists the statements that direct callers give a wrapper's method. A call through an
// interface is an execution of its own, so its statement is read there.
func (t *textFlow) passedSQL(value ssa.Value) ([]ssa.Value, bool) {
	parameter, ok := value.(*ssa.Parameter)
	if !ok || parameter.Parent().Signature.Recv() == nil {
		return nil, false
	}
	method, ok := parameter.Parent().Object().(*types.Func)
	if !ok || t.node(parameter).outside != "" {
		return nil, false
	}
	index := slices.Index(parameter.Parent().Params, parameter)
	argument, watched := sqlsites.Execution(method, interfaceMethod)
	if !watched || argument.Kind != sqlsites.StatementArgument || argument.Index != index-1 {
		return nil, false
	}
	var values []ssa.Value
	for _, call := range t.flow.staticCalls[parameter.Parent()] {
		values = append(values, call.Args[index])
	}
	return values, true
}

// migrationText reports the content of a file that a variable embeds from a directory of migrations.
func (t *textFlow) migrationText(value ssa.Value) bool {
	content, ok := value.(*ssa.Extract)
	if !ok || content.Index != 0 {
		return false
	}
	call, ok := content.Tuple.(*ssa.Call)
	if !ok || call.Common().StaticCallee() == nil {
		return false
	}
	if id := libraryIdentity(call.Common().StaticCallee()); id.Package != "embed" || id.Name != "ReadFile" {
		return false
	}
	load, ok := call.Common().Args[0].(*ssa.UnOp)
	return ok && t.flow.migrations[load.X]
}

// embeddedMigrations lists the variables that embed only files of a directory of migrations.
func embeddedMigrations(program *Program, pkg *packages.Package, file *ast.File) []ssa.Value {
	var result []ssa.Value
	for _, declaration := range file.Decls {
		decl, ok := declaration.(*ast.GenDecl)
		if !ok || decl.Tok != token.VAR || decl.Doc == nil || len(decl.Specs) != 1 {
			continue
		}
		var patterns []string
		for _, comment := range decl.Doc.List {
			if pattern, ok := strings.CutPrefix(comment.Text, "//go:embed "); ok {
				patterns = append(patterns, strings.Fields(pattern)...)
			}
		}
		names := decl.Specs[0].(*ast.ValueSpec).Names
		if len(patterns) == 0 || len(names) != 1 || slices.ContainsFunc(patterns, func(pattern string) bool { return !migrationPattern.MatchString(pattern) }) {
			continue
		}
		if global, ok := program.SSA.Package(pkg.Types).Members[names[0].Name].(*ssa.Global); ok {
			result = append(result, global)
		}
	}
	return result
}

var migrationPattern = regexp.MustCompile(`^"?(all:)?migrations(/[^/]*)?"?$`)

// splice reads a text that is put inside a whole statement at one place, as
// sql[:at] + more + sql[at:] does. It reads the statement apart from what is put inside it.
func (r *textReader) splice(sum *ssa.BinOp, frame *textFrame) ([][]TextPart, bool) {
	var operands []ssa.Value
	var add func(ssa.Value)
	add = func(value ssa.Value) {
		if inner, ok := value.(*ssa.BinOp); ok && inner.Op == token.ADD {
			add(inner.X)
			add(inner.Y)
			return
		}
		operands = append(operands, value)
	}
	add(sum)
	before, starts := operands[0].(*ssa.Slice)
	after, ends := operands[len(operands)-1].(*ssa.Slice)
	if !starts || !ends || before.X != after.X || before.Low != nil || after.High != nil || !sameIndex(before.High, after.Low) {
		return nil, false
	}
	parts := addText(nil, TextStatement)
	for _, operand := range operands[1 : len(operands)-1] {
		parts = r.joined(operand, frame, parts)
	}
	return [][]TextPart{addText(parts, TextStatement), refer(r.value(before.X, frame))}, true
}

// sameIndex reports two values that are one number: the same value, or two reads of one field with
// no store or call between them.
func sameIndex(left, right ssa.Value) bool {
	if left == nil || right == nil {
		return false
	}
	if left == right {
		return true
	}
	if a, ok := left.(*ssa.Field); ok {
		b, ok := right.(*ssa.Field)
		return ok && a.X == b.X && a.Field == b.Field
	}
	first, ok := left.(*ssa.UnOp)
	second, again := right.(*ssa.UnOp)
	if !ok || !again || first.Op != token.MUL || second.Op != token.MUL || first.Block() != second.Block() {
		return false
	}
	a, ok := first.X.(*ssa.FieldAddr)
	b, again := second.X.(*ssa.FieldAddr)
	if !ok || !again || a.X != b.X || a.Field != b.Field {
		return false
	}
	instructions := first.Block().Instrs
	from, to := slices.Index(instructions, ssa.Instruction(first)), slices.Index(instructions, ssa.Instruction(second))
	return from < to && !slices.ContainsFunc(instructions[from:to], func(instruction ssa.Instruction) bool {
		switch instruction.(type) {
		case *ssa.Store, ssa.CallInstruction:
			return true
		}
		return false
	})
}

// placeholders reads a call that puts what a function gives in place of each match of a constant
// expression.
func (r *textReader) placeholders(call *ssa.Call, frame *textFrame) ([][]TextPart, bool) {
	arguments := call.Common().Args
	expression, ok := r.expression(arguments[0])
	targets, known := r.t.flow.callees(arguments[2], map[ssa.Value]bool{})
	if !ok || !known || len(targets) != 1 || len(targets[0].function.Blocks) == 0 {
		return nil, false
	}
	put, kept := r.rule(), false
	var results [][]TextPart
	for _, block := range targets[0].function.Blocks {
		returned, ok := block.Instrs[len(block.Instrs)-1].(*ssa.Return)
		switch {
		case !ok:
		case returned.Results[0] == targets[0].function.Params[0]:
			kept = true
		default:
			results = append(results, refer(r.value(returned.Results[0], nil)))
		}
	}
	r.rules[put-1] = results
	if prefix, class, ok := prefixedRun(expression); ok && !kept {
		rule := r.rule()
		r.copies = append(r.copies, textCopy{rule: rule, source: r.value(arguments[1], frame), old: prefix, more: class, put: refer(put), times: -1})
		return [][]TextPart{refer(rule)}, true
	}
	rule := r.rule()
	r.matches = append(r.matches, textMatch{rule: rule, source: r.value(arguments[1], frame), expression: expression, put: refer(put), kept: kept})
	return [][]TextPart{refer(rule)}, true
}

// prefixedRun splits an expression that is a fixed text and one or more characters of a class.
func prefixedRun(expression *regexp.Regexp) (string, func(byte) bool, bool) {
	parsed, err := syntax.Parse(expression.String(), syntax.Perl)
	if err != nil || parsed.Op != syntax.OpConcat || len(parsed.Sub) != 2 || parsed.Sub[0].Op != syntax.OpLiteral || parsed.Sub[0].Flags&syntax.FoldCase != 0 {
		return "", nil, false
	}
	run := parsed.Sub[1]
	if run.Op == syntax.OpCapture {
		run = run.Sub[0]
	}
	if run.Op != syntax.OpPlus || run.Flags&syntax.NonGreedy != 0 || run.Sub[0].Op != syntax.OpCharClass {
		return "", nil, false
	}
	ranges := run.Sub[0].Rune
	if ranges[len(ranges)-1] >= utf8.RuneSelf {
		return "", nil, false
	}
	return string(parsed.Sub[0].Rune), func(char byte) bool {
		for index := 0; index < len(ranges); index += 2 {
			if rune(char) >= ranges[index] && rune(char) <= ranges[index+1] {
				return true
			}
		}
		return false
	}, true
}

// expression compiles the constant that a regular expression comes from.
func (r *textReader) expression(value ssa.Value) (*regexp.Regexp, bool) {
	for range 8 {
		if made, ok := value.(*ssa.Call); ok {
			target := made.Common().StaticCallee()
			if target == nil || libraryIdentity(target).Package != "regexp" || target.Name() != "MustCompile" {
				return nil, false
			}
			text, constant := foldText(made.Common().Args[0], 0)
			compiled, err := regexp.Compile(text)
			return compiled, constant && err == nil
		}
		sources, known := r.t.flow.sources(value)
		if !known || len(sources) != 1 {
			return nil, false
		}
		value = sources[0]
	}
	return nil, false
}

// formatsItself reports a type whose own method writes its text when fmt prints it.
func formatsItself(typ types.Type) bool {
	methods := types.NewMethodSet(typ)
	return slices.ContainsFunc([]string{"Format", "Error", "String", "GoString"}, func(name string) bool { return methods.Lookup(nil, name) != nil })
}
