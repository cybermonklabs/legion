// Package columnsource finds each statement of a migration set that writes a column a caller
// lists, and the functions its expression calls, from libpg_query's typed parse tree.
//
// It is a package of its own, apart from pgmigrate, because the typed tree's package,
// github.com/pganalyze/pg_query_go/v6, compiles under cgo with libpg_query's C parser, whose init
// runs in every process that links it; pgmigrate, which every Dispatch and broker binary and their
// tests link, reads libpg_query's JSON instead. Each parse runs under pgmigrate.GuardParse, so a
// trap of the parser here or in pgmigrate refuses every later parse in the process.
package columnsource

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"unicode"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

type TableColumn struct {
	Table, Column string
}

type Source struct {
	File  string
	Line  int
	Text  string
	Calls []string
}

func Find(migrations []pgmigrate.Migration, columns []TableColumn) (map[TableColumn][]Source, error) {
	listed := map[string][]string{}
	for _, column := range columns {
		if !slices.Contains(listed[column.Table], column.Column) {
			listed[column.Table] = append(listed[column.Table], column.Column)
		}
	}
	sources := map[TableColumn][]Source{}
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
			sources[place.column] = append(sources[place.column], Source{
				File: migration.Name, Line: line, Text: text, Calls: place.calls,
			})
		}
	}
	return sources, nil
}

type columnPlace struct {
	column TableColumn
	offset int
	calls  []string
}

func filePlaces(migration pgmigrate.Migration, listed map[string][]string) ([]columnPlace, error) {
	sql := migration.SQL
	blanked := pgmigrate.WithoutComments(sql)
	var places []columnPlace
	for _, span := range pgmigrate.StatementSpans(sql) {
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

func parseTree(sql string) (*pg_query.ParseResult, error) {
	var tree *pg_query.ParseResult
	err := pgmigrate.GuardParse(sql, func(sql string) error {
		var err error
		tree, err = pgquery.Parse(sql)
		return err
	})
	if err != nil {
		return nil, err
	}
	return tree, nil
}

func statementsOf(sql string, tree *pg_query.ParseResult) ([]*pg_query.Node, bool) {
	statements := make([]*pg_query.Node, len(tree.GetStmts()))
	for i, s := range tree.GetStmts() {
		location := int(s.GetStmtLocation())
		end := len(sql)
		if s.GetStmtLen() > 0 {
			end = location + int(s.GetStmtLen())
		}
		if s.GetStmt().GetNode() == nil || location < 0 || location > end || end > len(sql) {
			return nil, false
		}
		statements[i] = s.GetStmt()
	}
	return statements, true
}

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

type placeReader struct {
	listed            map[string][]string
	from, size, start int
	places            []columnPlace
	unplaced          string
}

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

func (r *placeReader) columnsOf(relation *pg_query.RangeVar) (string, []string) {
	if schema := relation.GetSchemaname(); schema != "" && schema != "public" {
		return "", nil
	}
	return relation.GetRelname(), r.listed[relation.GetRelname()]
}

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

func (r *placeReader) add(table, column string, expressions ...*pg_query.Node) {
	for _, expression := range expressions {
		start, calls := expressionFacts(expression)
		offset := r.from + start
		if start < 0 || start >= r.size {
			offset = r.start
		}
		r.places = append(r.places, columnPlace{column: TableColumn{Table: table, Column: column}, offset: offset, calls: calls})
	}
}

func (r *placeReader) unplace(table, column string) {
	if r.unplaced == "" {
		r.unplaced = "column " + column + " of " + table
	}
}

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

func expandsStar(target *pg_query.Node) bool {
	fields := target.GetColumnRef().GetFields()
	if indirection := target.GetAIndirection(); indirection != nil {
		fields = indirection.GetIndirection()
	}
	return len(fields) > 0 && fields[len(fields)-1].GetAStar() != nil
}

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

func sqlValueFunctionName(op pg_query.SQLValueFunctionOp) string {
	return strings.ToLower(strings.TrimSuffix(strings.TrimPrefix(op.String(), "SVFOP_"), "_N"))
}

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

func isIdentCont(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || c == '_' || c >= 0x80 || '0' <= c && c <= '9' || c == '$'
}

func lineAt(text string, offset int) (int, string) {
	start := strings.LastIndexByte(text[:offset], '\n') + 1
	end := len(text)
	if i := strings.IndexByte(text[offset:], '\n'); i >= 0 {
		end = offset + i
	}
	return 1 + strings.Count(text[:offset], "\n"), strings.TrimSpace(text[start:end])
}
