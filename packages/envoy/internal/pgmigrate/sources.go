package pgmigrate

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"unicode"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// TableColumn names one column of a table of schema public; Table is the table's name without
// its schema.
type TableColumn struct {
	Table, Column string
}

// ColumnSource is one place in a migration's file where a statement writes a value into a column.
// File is the migration's file name, Line the 1-based line of the file on which the written
// expression starts, and Text that line trimmed of surrounding space. Calls names each function the
// expression calls, in lower case and once each, in the order the text holds them; a qualified name
// by its last part, and a SQLValueFunction, such as current_timestamp, by its keyword.
type ColumnSource struct {
	File  string
	Line  int
	Text  string
	Calls []string
}

// ColumnSources answers, for each listed column, each place in the ordinary files of migrations
// whose statement can write a value into it, in the migrations' order and then the files' line
// order. A column of no place has no entry.
//
// A table is listed when it is named without a schema or in schema public. The places are an
// INSERT's expression at the column's position in its column list, in each row of its VALUES or
// at that position of its SELECT's targets, of every branch where the SELECT is a UNION, INTERSECT
// or EXCEPT; every expression of an INSERT with no column list, for each listed column of its
// table; the expression of the column's SET in an UPDATE or in an INSERT's ON CONFLICT DO UPDATE,
// the expression at the column's position where one SET assigns several columns; and the column's
// default or generated expression in a CREATE TABLE or an ALTER TABLE … ADD COLUMN, its ALTER
// COLUMN … SET DEFAULT, and its ALTER COLUMN … TYPE … USING. An INSERT or UPDATE inside a WITH
// clause is a place as the statement's own is. A function's body and a DO block are strings to the
// parser, so a statement inside one is no place.
//
// Each file is split into statements once, as Statements splits it, and only a statement whose
// text without comments names a listed table as a word, in any case, is parsed (parseTree), so a
// statement the parser cannot read stops the answer only where it names a listed table. Such a
// statement is an error naming its file and line, and so is a SELECT whose targets no position can
// match to the INSERT's column list, such as one that holds a *.
func ColumnSources(migrations []Migration, columns []TableColumn) (map[TableColumn][]ColumnSource, error) {
	listed := map[string][]string{}
	for _, column := range columns {
		if !slices.Contains(listed[column.Table], column.Column) {
			listed[column.Table] = append(listed[column.Table], column.Column)
		}
	}
	sources := map[TableColumn][]ColumnSource{}
	for _, migration := range migrations {
		if migration.Baseline != nil {
			continue
		}
		places, err := filePlaces(migration, listed)
		if err != nil {
			return nil, err
		}
		for _, place := range places {
			line, text := lineAt(migration.SQL, place.offset)
			sources[place.column] = append(sources[place.column], ColumnSource{
				File: migration.Name, Line: line, Text: text, Calls: place.calls,
			})
		}
	}
	return sources, nil
}

// columnPlace is one place a statement writes a listed column: the byte offset in its file of the
// written expression's start and the functions that expression calls.
type columnPlace struct {
	column TableColumn
	offset int
	calls  []string
}

// filePlaces reads every place of migration's file that writes a column of listed, a table's
// columns under its name, in the order of their offsets.
func filePlaces(migration Migration, listed map[string][]string) ([]columnPlace, error) {
	sql := migration.SQL
	blanked := WithoutComments(sql)
	var places []columnPlace
	for _, span := range statementSpans(sql) {
		from, to := span[0], span[1]
		if !namesListedTable(strings.ToLower(blanked[from:to]), listed) {
			continue
		}
		start := from + len(blanked[from:to]) - len(strings.TrimLeftFunc(blanked[from:to], unicode.IsSpace))
		line := 1 + strings.Count(sql[:start], "\n")
		tree, err := parseTree(sql[from:to])
		if err != nil {
			return nil, fmt.Errorf("migration %s line %d: parse a statement that names a listed table: %w", migration.Name, line, err)
		}
		statements, ok := statementsOf(sql[from:to], tree)
		if !ok {
			return nil, fmt.Errorf("migration %s line %d: the parser's tree of a statement that names a listed table does not fit the statement's text", migration.Name, line)
		}
		reader := placeReader{listed: listed, from: from, size: to - from, start: start}
		for _, statement := range statements {
			walk(statement.ProtoReflect(), reader.visit)
		}
		if reader.unplaced != "" {
			return nil, fmt.Errorf("migration %s line %d: cannot tell which expression the statement writes into %s: give the column list one target for each column, with no *", migration.Name, line, reader.unplaced)
		}
		places = append(places, reader.places...)
	}
	slices.SortStableFunc(places, func(a, b columnPlace) int { return cmp.Compare(a.offset, b.offset) })
	return places, nil
}

// statementSpans is the byte range in text of each statement, each running from just after the
// semicolon before it to its own semicolon or the end of text, split where Statements splits text.
func statementSpans(text string) [][2]int {
	var spans [][2]int
	from := 0
	lexSQL(text, true, func(token sqlToken) {
		if token.kind == sqlOther && text[token.start:token.end] == ";" {
			spans = append(spans, [2]int{from, token.start})
			from = token.end
		}
	}, nil)
	return append(spans, [2]int{from, len(text)})
}

// namesListedTable reports whether lower, a statement's text in lower case, holds the name of a
// table of listed as a word: one that no character an identifier continues with touches.
func namesListedTable(lower string, listed map[string][]string) bool {
	for table := range listed {
		word := strings.ToLower(table)
		for at := 0; word != ""; {
			i := strings.Index(lower[at:], word)
			if i < 0 {
				break
			}
			i += at
			end := i + len(word)
			if (i == 0 || !isIdentCont(lower[i-1])) && (end == len(lower) || !isIdentCont(lower[end])) {
				return true
			}
			at = i + 1
		}
	}
	return false
}

// placeReader collects the places of one parsed statement, whose text runs from byte from of its
// file for size bytes, its first byte that is no space at start.
type placeReader struct {
	listed            map[string][]string
	from, size, start int
	places            []columnPlace
	// unplaced names the first column of a table whose written expression no position matched.
	unplaced string
}

// visit reads the places of one node of the statement's tree.
func (r *placeReader) visit(m protoreflect.Message) {
	switch n := m.Interface().(type) {
	case *pg_query.InsertStmt:
		table, columns := r.columnsOf(n.GetRelation())
		if len(columns) == 0 {
			return
		}
		selected := n.GetSelectStmt().GetSelectStmt()
		if len(n.GetCols()) == 0 {
			expressions, _ := selectExpressions(selected, -1)
			for _, column := range columns {
				r.add(table, column, expressions...)
			}
		}
		for i, target := range n.GetCols() {
			column := target.GetResTarget().GetName()
			if !slices.Contains(columns, column) {
				continue
			}
			expressions, ok := selectExpressions(selected, i)
			if !ok {
				r.unplace(table, column)
			}
			r.add(table, column, expressions...)
		}
		r.addSets(table, columns, n.GetOnConflictClause().GetTargetList())
	case *pg_query.UpdateStmt:
		table, columns := r.columnsOf(n.GetRelation())
		r.addSets(table, columns, n.GetTargetList())
	case *pg_query.CreateStmt:
		table, columns := r.columnsOf(n.GetRelation())
		for _, element := range n.GetTableElts() {
			r.addColumnDef(table, columns, element.GetColumnDef())
		}
	case *pg_query.AlterTableStmt:
		table, columns := r.columnsOf(n.GetRelation())
		for _, node := range n.GetCmds() {
			command := node.GetAlterTableCmd()
			switch command.GetSubtype() {
			case pg_query.AlterTableType_AT_AddColumn:
				r.addColumnDef(table, columns, command.GetDef().GetColumnDef())
			case pg_query.AlterTableType_AT_ColumnDefault:
				if slices.Contains(columns, command.GetName()) && command.GetDef() != nil {
					r.add(table, command.GetName(), command.GetDef())
				}
			case pg_query.AlterTableType_AT_AlterColumnType:
				if using := command.GetDef().GetColumnDef().GetRawDefault(); using != nil && slices.Contains(columns, command.GetName()) {
					r.add(table, command.GetName(), using)
				}
			}
		}
	}
}

// columnsOf answers relation's name and its listed columns, none for a table of a schema other
// than public.
func (r *placeReader) columnsOf(relation *pg_query.RangeVar) (string, []string) {
	if schema := relation.GetSchemaname(); schema != "" && schema != "public" {
		return "", nil
	}
	return relation.GetRelname(), r.listed[relation.GetRelname()]
}

// addSets adds the expression each SET target of a listed column assigns.
func (r *placeReader) addSets(table string, columns []string, targets []*pg_query.Node) {
	for _, node := range targets {
		target := node.GetResTarget()
		if !slices.Contains(columns, target.GetName()) {
			continue
		}
		multiple := target.GetVal().GetMultiAssignRef()
		if multiple == nil {
			r.add(table, target.GetName(), target.GetVal())
			continue
		}
		at := int(multiple.GetColno()) - 1
		if row := multiple.GetSource().GetRowExpr(); row != nil {
			if at < 0 || at >= len(row.GetArgs()) {
				r.unplace(table, target.GetName())
				continue
			}
			r.add(table, target.GetName(), row.GetArgs()[at])
			continue
		}
		expressions, ok := selectExpressions(multiple.GetSource().GetSubLink().GetSubselect().GetSelectStmt(), at)
		if !ok {
			r.unplace(table, target.GetName())
		}
		r.add(table, target.GetName(), expressions...)
	}
}

// addColumnDef adds the default and the generated expression of definition where it defines a
// listed column.
func (r *placeReader) addColumnDef(table string, columns []string, definition *pg_query.ColumnDef) {
	if !slices.Contains(columns, definition.GetColname()) {
		return
	}
	for _, node := range definition.GetConstraints() {
		constraint := node.GetConstraint()
		switch constraint.GetContype() {
		case pg_query.ConstrType_CONSTR_DEFAULT, pg_query.ConstrType_CONSTR_GENERATED:
			if constraint.GetRawExpr() != nil {
				r.add(table, definition.GetColname(), constraint.GetRawExpr())
			}
		}
	}
}

// add records each of expressions as a place that writes column of table.
func (r *placeReader) add(table, column string, expressions ...*pg_query.Node) {
	for _, expression := range expressions {
		start, calls := expressionFacts(expression)
		offset := r.from + start
		// The parser gives a location to every expression it reads; the statement's start keeps
		// one that has none, or one outside the statement's text, on the statement's line.
		if start < 0 || start >= r.size {
			offset = r.start
		}
		r.places = append(r.places, columnPlace{column: TableColumn{Table: table, Column: column}, offset: offset, calls: calls})
	}
}

// unplace notes a column of table whose written expression no position matched.
func (r *placeReader) unplace(table, column string) {
	if r.unplaced == "" {
		r.unplaced = "column " + column + " of " + table
	}
}

// selectExpressions answers the expression at position at of each row selected writes: of each
// VALUES row, or of the targets, in each branch of a set operation. A negative at answers every
// expression of each row. ok is false where a row holds no expression at that position, or its
// targets hold a *, whose columns the parse tree does not count. A nil selected, as an INSERT …
// DEFAULT VALUES holds, writes no expression.
func selectExpressions(selected *pg_query.SelectStmt, at int) (expressions []*pg_query.Node, ok bool) {
	if selected == nil {
		return nil, true
	}
	if selected.GetLarg() != nil || selected.GetRarg() != nil {
		left, leftOK := selectExpressions(selected.GetLarg(), at)
		right, rightOK := selectExpressions(selected.GetRarg(), at)
		return append(left, right...), leftOK && rightOK
	}
	var rows [][]*pg_query.Node
	for _, row := range selected.GetValuesLists() {
		rows = append(rows, row.GetList().GetItems())
	}
	if targets := selected.GetTargetList(); len(targets) > 0 {
		values := make([]*pg_query.Node, len(targets))
		for i, target := range targets {
			values[i] = target.GetResTarget().GetVal()
			if at >= 0 && expandsStar(values[i]) {
				return nil, false
			}
		}
		rows = append(rows, values)
	}
	for _, row := range rows {
		if at < 0 {
			expressions = append(expressions, row...)
			continue
		}
		if at >= len(row) {
			return nil, false
		}
		expressions = append(expressions, row[at])
	}
	return expressions, true
}

// expandsStar reports whether target is a * or a name.* of a select's targets.
func expandsStar(target *pg_query.Node) bool {
	fields := target.GetColumnRef().GetFields()
	if indirection := target.GetAIndirection(); indirection != nil {
		fields = indirection.GetIndirection()
	}
	return len(fields) > 0 && fields[len(fields)-1].GetAStar() != nil
}

// expressionFacts answers where expression starts, the least location of any node under it, -1
// where none has one, and the names of the functions it calls, once each, by their locations. A
// node's own location can stand after its start, as an operator's or a cast's does.
func expressionFacts(expression *pg_query.Node) (start int, calls []string) {
	type call struct {
		at   int32
		name string
	}
	var found []call
	start = -1
	walk(expression.ProtoReflect(), func(m protoreflect.Message) {
		if field := m.Descriptor().Fields().ByName("location"); field != nil && field.Kind() == protoreflect.Int32Kind {
			if at := int(m.Get(field).Int()); at >= 0 && (start < 0 || at < start) {
				start = at
			}
		}
		switch n := m.Interface().(type) {
		case *pg_query.FuncCall:
			if names := n.GetFuncname(); len(names) > 0 {
				found = append(found, call{n.GetLocation(), strings.ToLower(names[len(names)-1].GetString_().GetSval())})
			}
		case *pg_query.SQLValueFunction:
			found = append(found, call{n.GetLocation(), sqlValueFunctionName(n.GetOp())})
		}
	})
	slices.SortStableFunc(found, func(a, b call) int { return cmp.Compare(a.at, b.at) })
	for _, c := range found {
		if !slices.Contains(calls, c.name) {
			calls = append(calls, c.name)
		}
	}
	return start, calls
}

// sqlValueFunctionName is the keyword a SQLValueFunction of op is written as. The op's names are
// Postgres's SVFOP_ constants, one for each keyword, with _N on the form that takes a precision.
func sqlValueFunctionName(op pg_query.SQLValueFunctionOp) string {
	return strings.ToLower(strings.TrimSuffix(strings.TrimPrefix(op.String(), "SVFOP_"), "_N"))
}

// walk calls visit with m and then with each message under it.
func walk(m protoreflect.Message, visit func(protoreflect.Message)) {
	visit(m)
	m.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
		switch {
		case field.Kind() != protoreflect.MessageKind:
		case field.IsList():
			list := value.List()
			for i := range list.Len() {
				walk(list.Get(i).Message(), visit)
			}
		default:
			walk(value.Message(), visit)
		}
		return true
	})
}

// lineAt answers the 1-based line of text that holds byte offset, and that line trimmed of
// surrounding space.
func lineAt(text string, offset int) (int, string) {
	start := strings.LastIndexByte(text[:offset], '\n') + 1
	end := len(text)
	if i := strings.IndexByte(text[offset:], '\n'); i >= 0 {
		end = offset + i
	}
	return 1 + strings.Count(text[:offset], "\n"), strings.TrimSpace(text[start:end])
}
