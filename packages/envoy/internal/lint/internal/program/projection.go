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

// The writes of a projected table a function's body holds: each string literal that writes one of
// the tables censustest.ProjectedColumns names, and each write whose table is built at run time,
// the part of a + chain after a literal ending at a write's head or the argument of a fmt.Sprintf
// verb at one. What such a write sets, and whether a store write must cover it, is the rule's
// (projectionwrites) to read from the text kept here.

// ProjectionWriteHead matches the head of every statement that writes a projected table: an
// insert or a delete, which makes or unmakes a row, and an update, which changes columns of a row
// that is already there. The table may be qualified by ONLY and by its schema (tableSchema):
// `update only public.comments` writes comments. Its first group is the verb, its second the
// table.
var ProjectionWriteHead = regexp.MustCompile(`(?is)\b(insert\s+into|delete\s+from|update)\s+(?:only\s+)?(?:` +
	tableSchema + `)?(` + literalAlternation(slices.Sorted(maps.Keys(censustest.ProjectedColumns))) + `)\b`)

// tableSchema matches the schema a statement qualifies its table by, with its dot: a name
// (`public.`) or a quoted name (`"upkeep_proof".`).
const tableSchema = `(?:\w+|"[^"]+")\.`

// literalAlternation is a regular expression matching any one of words, each read literally.
func literalAlternation(words []string) string {
	quoted := make([]string, len(words))
	for index, word := range words {
		quoted[index] = regexp.QuoteMeta(word)
	}
	return strings.Join(quoted, "|")
}

// runtimeTableHead matches text that ends where a write's table begins: a literal of a
// concatenation, the expression after it naming that table, or the text of a format before the
// verb whose argument names it. Its second group is the schema the text qualifies that table by,
// with its dot, where it names one (`update public.` + name, `update public.%s`).
var runtimeTableHead = regexp.MustCompile(`(?is)\b(insert\s+into|delete\s+from|update)\s+(?:only\s+)?(` + tableSchema + `)?$`)

// How a statement's text goes on past its table, by its verb's first word: an update's alias and
// set (UpdateGoesOn, which ends at the set), a delete's alias and where, using or returning or
// nothing more, an insert's column list or rows. A head followed by anything else (`update %s:
// %w`, or a write step's description, `"update " + table + " anchor"`) is prose and no statement.
var (
	UpdateGoesOn = regexp.MustCompile(`(?is)^\s+(?:(?:as\s+)?\w+\s+)?set\b`)
	deleteGoesOn = regexp.MustCompile(`(?is)^(?:\s+(?:as\s+)?\w+)?\s*(?:$|;|\b(?:where|using|returning)\b)`)
	insertGoesOn = regexp.MustCompile(`(?is)^(?:\s+as\s+\w+)?\s*(?:\(|\b(?:select|values|default\s+values|overriding|with)\b)`)
)

// goesOn is whether rest, the text after a write's table, goes on as a statement of verb does.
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

// concatenation flattens the + chain at expression into its parts, marking each inner + of it.
func concatenation(expression ast.Expr, inner map[*ast.BinaryExpr]bool) []ast.Expr {
	binary, ok := expression.(*ast.BinaryExpr)
	if !ok || binary.Op != token.ADD {
		return []ast.Expr{expression}
	}
	inner[binary] = true
	return append(concatenation(binary.X, inner), concatenation(binary.Y, inner)...)
}

// stringLiteral is a string literal and its text, and false for any other expression.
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

// literalAt is the place of the text at offset in literal: the literal's own place, or, for a raw
// literal that spans lines and offset on one after its first, that line and offset's column in it.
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

// concatenatedTableWrites finds each write in a concatenation whose table is the part after a
// literal ending at a write's head: `update ` + tables.state + ` set ...`, `update public.` + name,
// or `update ` + schema + `.` + name, whose table is the part after the dot.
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
		table, after := types.ExprString(parts[index+1]), index+2
		if head[4] >= 0 {
			table = text[head[4]:head[5]] + table
		} else if after+1 < len(parts) {
			_, dot, dotted := stringLiteral(parts[after])
			_, _, spelled := stringLiteral(parts[after+1])
			if dotted && dot == "." && !spelled {
				table, after = table+"."+types.ExprString(parts[after+1]), after+2
			}
		}
		var rest strings.Builder
		for _, part := range parts[after:] {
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
			At: b.literalAt(literal, text, head[0]), Verb: verb, Table: table, Rest: rest.String(),
		})
	}
	return found
}

// formattedTableWrites finds each write in a fmt.Sprintf format whose table one of the format's
// %s or %v verbs names: `update %s set ...` or `update %[2]s set ...`, the table being the argument
// that verb takes as fmt reads the format (sqltext.Printf), qualified by the schema the format
// spells (`update public.%s`) or the argument of the %s or %v verb before it and its dot
// (`update %s.%s`).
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
	// previous is the last %s or %v verb read: where it starts and ends, and the name its argument
	// gives, the schema of a table whose verb follows it after a dot.
	var previous struct {
		start, end int
		name       string
		read       bool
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
		var name string
		switch {
		case argument < 0:
			name = "no argument: fmt refuses the verb's index"
		case 1+argument < len(call.Args):
			name = types.ExprString(call.Args[1+argument])
		default:
			name = "an argument the call does not pass"
		}
		schema := ""
		head := runtimeTableHead.FindStringSubmatchIndex(format[:start])
		if head != nil && head[4] >= 0 {
			schema = format[head[4]:head[5]]
		}
		if head == nil && previous.read && previous.end == start-1 && format[previous.end] == '.' {
			if before := runtimeTableHead.FindStringSubmatchIndex(format[:previous.start]); before != nil && before[4] < 0 {
				head, schema = before, previous.name+"."
			}
		}
		previous.start, previous.end, previous.name, previous.read = start, end, name, true
		if head == nil {
			continue
		}
		rest := format[end:]
		verb := VerbOf(format[head[2]:head[3]])
		if !goesOn(verb, rest) {
			continue
		}
		found = append(found, RuntimeWrite{At: b.literalAt(literal, format, head[0]), Verb: verb, Table: schema + name, Rest: rest})
	}
	return found
}
