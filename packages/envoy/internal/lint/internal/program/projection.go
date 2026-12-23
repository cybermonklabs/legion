package program

import (
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/graphcensus/censustest"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

// ProjectionWriteHead matches the head of every statement that writes a projected table: an
// insert or a delete, which makes or unmakes a row, and an update, which changes columns of a row
// that is already there. The table may be qualified by schema public, as a trigger function names
// it. Its first group is the verb, its second the table, without its schema.
var ProjectionWriteHead = regexp.MustCompile(`(?is)\b(insert\s+into|delete\s+from|update)\s+(?:only\s+)?(?:public\.)?(` +
	literalAlternation(slices.Sorted(maps.Keys(censustest.ProjectedColumns))) + `)\b`)

func literalAlternation(words []string) string {
	quoted := make([]string, len(words))
	for index, word := range words {
		quoted[index] = regexp.QuoteMeta(word)
	}
	return strings.Join(quoted, "|")
}

var runtimeTableHead = regexp.MustCompile(`(?is)\b(insert\s+into|delete\s+from|update)\s+(?:only\s+)?(?:public\.)?$`)

// How a statement's text goes on past its table, by its verb's first word: an update's alias and
// set (UpdateGoesOn, which ends at the set), a delete's alias and where, using or returning or
// nothing more, an insert's column list or rows. A head followed by anything else (`update %s:
// %w`, or a write step's description, `"update " + table + " anchor"`) is prose and no statement.
var (
	UpdateGoesOn = regexp.MustCompile(`(?is)^\s+(?:(?:as\s+)?\w+\s+)?set\b`)
	deleteGoesOn = regexp.MustCompile(`(?is)^(?:\s+(?:as\s+)?\w+)?\s*(?:$|;|\b(?:where|using|returning)\b)`)
	insertGoesOn = regexp.MustCompile(`(?is)^(?:\s+as\s+\w+)?\s*(?:\(|\b(?:select|values|default\s+values|overriding|with)\b)`)
)

func goesOn(verb, rest string) bool {
	switch strings.Fields(verb)[0] {
	case "update":
		return UpdateGoesOn.MatchString(rest)
	case "delete":
		return deleteGoesOn.MatchString(rest)
	case "insert":
		return insertGoesOn.MatchString(rest)
	}
	return false
}

// VerbOf is the verb a head's match spells, lower-cased, its words one space apart.
func VerbOf(text string) string {
	return strings.ToLower(strings.Join(strings.Fields(text), " "))
}

func concatenation(expression ast.Expr, inner map[*ast.BinaryExpr]bool) []ast.Expr {
	binary, ok := expression.(*ast.BinaryExpr)
	if !ok || binary.Op != token.ADD {
		return []ast.Expr{expression}
	}
	inner[binary] = true
	return append(concatenation(binary.X, inner), concatenation(binary.Y, inner)...)
}

func stringLiteral(expression ast.Expr) (*ast.BasicLit, string, bool) {
	literal, ok := expression.(*ast.BasicLit)
	if !ok || literal.Kind != token.STRING {
		return nil, "", false
	}
	text, err := strconv.Unquote(literal.Value)
	if err != nil {
		text = literal.Value
	}
	return literal, text, true
}

func (b *builder) literalAt(literal *ast.BasicLit, text string, offset int) Pos {
	at := b.pos(literal.Pos())
	if !strings.HasPrefix(literal.Value, "`") {
		return at
	}
	if newline := strings.LastIndexByte(text[:offset], '\n'); newline >= 0 {
		at.Line += strings.Count(text[:offset], "\n")
		at.Column = offset - newline
	}
	return at
}

func (b *builder) concatenatedTableWrites(parts []ast.Expr) []RuntimeWrite {
	var found []RuntimeWrite
	for index := range len(parts) - 1 {
		literal, text, ok := stringLiteral(parts[index])
		if !ok {
			continue
		}
		head := runtimeTableHead.FindStringSubmatchIndex(text)
		if head == nil {
			continue
		}
		var rest strings.Builder
		for _, part := range parts[index+2:] {
			if _, text, ok := stringLiteral(part); ok {
				rest.WriteString(text)
			} else {
				rest.WriteString("{" + types.ExprString(part) + "}")
			}
		}
		verb := VerbOf(text[head[2]:head[3]])
		if !goesOn(verb, rest.String()) {
			continue
		}
		found = append(found, RuntimeWrite{
			At: b.literalAt(literal, text, head[0]), Verb: verb, Table: types.ExprString(parts[index+1]), Rest: rest.String(),
		})
	}
	return found
}

func (b *builder) formattedTableWrites(call *ast.CallExpr) []RuntimeWrite {
	if len(call.Args) == 0 {
		return nil
	}
	literal, format, ok := stringLiteral(call.Args[0])
	if !ok {
		return nil
	}
	var found []RuntimeWrite
	var reading sqltext.Printf
	if !call.Ellipsis.IsValid() {
		reading = sqltext.NewPrintf(len(call.Args) - 1)
	}
	for at := 0; at < len(format); at++ {
		if format[at] != '%' {
			continue
		}
		directive, end, argument := reading.Directive(format, at)
		start := at
		at = end - 1
		if directive != 's' && directive != 'v' {
			continue
		}
		head := runtimeTableHead.FindStringSubmatchIndex(format[:start])
		if head == nil {
			continue
		}
		rest := format[end:]
		verb := VerbOf(format[head[2]:head[3]])
		if !goesOn(verb, rest) {
			continue
		}
		var table string
		switch {
		case argument < 0:
			table = "no argument: fmt refuses the verb's index"
		case 1+argument < len(call.Args):
			table = types.ExprString(call.Args[1+argument])
		default:
			table = "an argument the call does not pass"
		}
		found = append(found, RuntimeWrite{At: b.literalAt(literal, format, head[0]), Verb: verb, Table: table, Rest: rest})
	}
	return found
}
