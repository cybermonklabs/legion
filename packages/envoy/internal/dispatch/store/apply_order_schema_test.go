package store

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
)

func TestTheApplyOrderSchemaNormalizerPreservesOtherText(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"column-order", "column-order-complex"} {
		t.Run(name, func(t *testing.T) {
			before, after := pgdumpFixture(t, name+".before.sql"), pgdumpFixture(t, name+".after.sql")
			if before == after {
				t.Fatal("captured physical column layouts are equal")
			}
			one, err := normalizeApplyOrderSchema(before)
			if err != nil {
				t.Fatal(err)
			}
			other, err := normalizeApplyOrderSchema(after)
			if err != nil {
				t.Fatal(err)
			}
			if one != other {
				t.Fatalf("captured position-only pair differs: %s", schemaDiff(one, other))
			}
			if again, err := normalizeApplyOrderSchema(one); err != nil || again != one {
				t.Fatalf("normalization is not stable: %v", err)
			}
			if name == "column-order" {
				want := strings.Replace(after, "    id integer NOT NULL,\n    a_text text DEFAULT 'alpha'::text NOT NULL,\n    z_text text DEFAULT 'zulu'::text NOT NULL",
					"    a_text text DEFAULT 'alpha'::text NOT NULL,\n    id integer NOT NULL,\n    z_text text DEFAULT 'zulu'::text NOT NULL", 1)
				if other != want {
					t.Fatalf("normalization changed bytes beyond column payloads: %s", schemaDiff(want, other))
				}
			} else {
				for _, span := range [][2]string{
					{"--\n-- Name: s.é;", "--\n-- Name: t.dot; Type: TABLE;"},
					{"    CONSTRAINT text_check CHECK (", "\n);"},
					{"--\n-- Name: CONSTRAINT text_check", "--\n-- Name: t.dot a_serial; Type: DEFAULT;"},
					{"--\n-- Name: t.dot t.dot_pkey;", "--\n-- Name: COLUMN \"t.dot\".\"a.text\"; Type: ACL;"},
				} {
					from := strings.Index(after, span[0])
					if from < 0 {
						t.Fatalf("captured dump lacks %q", span[0])
					}
					to := strings.Index(after[from:], span[1])
					if to < 0 || !strings.Contains(other, after[from:from+to]) {
						t.Fatalf("normalization changed unrelated captured span %q", span[0])
					}
				}
				for _, payload := range []string{
					`"a.text" text DEFAULT 'alpha'::text CONSTRAINT "a.required" NOT NULL`,
					`amount numeric(12,3) DEFAULT round(1.2345, 3)`,
					`tags text[] DEFAULT ARRAY['one,two'::text, 'three'::text]`,
					`generated text GENERATED ALWAYS AS ((("a.text" || ','::text) || "z.列")) STORED`,
				} {
					if !strings.Contains(other, payload) {
						t.Errorf("normalization changed column payload %q", payload)
					}
				}
			}
			bad := strings.Replace(after, "\\restrict dispatchtest\n", "\\restrict unsupported\n", 1)
			at := strings.LastIndex(bad, "\\unrestrict dispatchtest\n")
			if at < 0 {
				t.Fatal("accepted capture lacks terminal comparison envelope")
			}
			bad = bad[:at] + strings.Replace(bad[at:], "\\unrestrict dispatchtest\n", "\\unrestrict unsupported\n", 1)
			if _, err := normalizeApplyOrderSchema(bad); !errors.Is(err, errApplyOrderEnvelope) {
				t.Fatalf("unsupported outer keys were not rejected as an envelope: %v", err)
			}
		})
	}
}

func TestTheApplyOrderSchemaNormalizerKeepsACLUnitOrder(t *testing.T) {
	t.Parallel()
	dump := pgdumpFixture(t, "column-order-complex.after.sql")
	const before = `GRANT SELECT("a.text") ON TABLE "s.é"."t.dot" TO column_order_reader WITH GRANT OPTION;
SET SESSION AUTHORIZATION column_order_reader;
GRANT SELECT("a.text") ON TABLE "s.é"."t.dot" TO column_order_delegate;
RESET SESSION AUTHORIZATION;`
	const after = `SET SESSION AUTHORIZATION column_order_reader;
GRANT SELECT("a.text") ON TABLE "s.é"."t.dot" TO column_order_delegate;
RESET SESSION AUTHORIZATION;
GRANT SELECT("a.text") ON TABLE "s.é"."t.dot" TO column_order_reader WITH GRANT OPTION;`
	if strings.Count(dump, before) != 1 {
		t.Fatal("capture lacks the ordered ACL grant unit")
	}
	changed := strings.Replace(dump, before, after, 1)
	one, err := normalizeApplyOrderSchema(dump)
	if err != nil {
		t.Fatal(err)
	}
	other, err := normalizeApplyOrderSchema(changed)
	if err != nil {
		t.Fatal(err)
	}
	if one == other || !strings.Contains(other, after) || !strings.Contains(one, before) {
		t.Fatal("normalizer changed or erased internal column grant order")
	}
}

var errApplyOrderEnvelope = errors.New("unsupported apply-order dump envelope")

type applySchemaTable struct{ schema, table string }

type applySchemaColumns struct {
	names   map[string]bool
	notNull map[string]string
}

type applySchemaSpan struct{ start, end int }

type applySchemaEdit struct {
	applySchemaSpan
	text string
}

type applySchemaStatement struct {
	applySchemaSpan
	node   *pg_query.Node
	tokens []*pg_query.ScanToken
}

type applySchemaEntry struct {
	start, end int
	statements []applySchemaStatement
}

type applySchemaUnit struct {
	applySchemaSpan
	column string
}

type applySchemaFamily struct {
	table   applySchemaTable
	kind    string
	context int
}

func normalizeApplyOrderSchema(dump string) (normalized string, err error) {
	defer func() {
		if value := recover(); value != nil {
			normalized, err = "", fmt.Errorf("apply-order schema parser panicked: %v", value)
		}
	}()
	const header = "--\n-- PostgreSQL database dump\n--\n\n"
	const restrict = "\\restrict dispatchtest"
	const footer = "--\n-- PostgreSQL database dump complete\n--\n\n\\unrestrict dispatchtest\n\n"
	if !utf8.ValidString(dump) || !strings.HasPrefix(dump, header+restrict+"\n") || !strings.HasSuffix(dump, footer) {
		return "", errApplyOrderEnvelope
	}
	parserText := []byte(dump)
	for _, span := range []applySchemaSpan{
		{len(header), len(header) + len(restrict)},
		{len(dump) - len("\n\n") - len("\\unrestrict dispatchtest"), len(dump) - len("\n\n")},
	} {
		for i := span.start; i < span.end; i++ {
			parserText[i] = ' '
		}
	}
	source := string(parserText)
	tree, err := pgquery.Parse(source)
	if err != nil {
		return "", fmt.Errorf("parse apply-order dump: %w", err)
	}
	scan, err := pgquery.Scan(source)
	if err != nil {
		return "", fmt.Errorf("scan apply-order dump: %w", err)
	}
	tokens := scan.GetTokens()
	previous := 0
	for _, token := range tokens {
		start, end := int(token.GetStart()), int(token.GetEnd())
		if start < previous || start >= end || end > len(source) {
			return "", fmt.Errorf("invalid apply-order scanner range [%d,%d)", start, end)
		}
		previous = end
	}
	statements, err := applySchemaStatements(source, tree.GetStmts(), tokens)
	if err != nil {
		return "", err
	}
	tables := map[applySchemaTable]applySchemaColumns{}
	var edits []applySchemaEdit
	for _, statement := range statements {
		created := statement.node.GetCreateStmt()
		if created == nil {
			continue
		}
		table, err := applySchemaTableOf(created.GetRelation())
		if err != nil {
			return "", err
		}
		if _, exists := tables[table]; exists {
			return "", fmt.Errorf("duplicate CREATE TABLE for %q", table)
		}
		columns, columnEdits, err := applySchemaColumnEdits(dump, statement, created)
		if err != nil {
			return "", fmt.Errorf("columns of %q: %w", table, err)
		}
		tables[table] = columns
		edits = append(edits, columnEdits...)
	}
	entries, err := applySchemaEntries(source, statements, tokens)
	if err != nil {
		return "", err
	}
	families := map[applySchemaFamily][]applySchemaUnit{}
	seen := map[applySchemaFamily]map[string]bool{}
	context := 0
	for _, entry := range entries {
		family, unit, selected, err := applySchemaColumnEntry(entry, tables)
		if err != nil {
			return "", err
		}
		if selected {
			if seen[family][unit.column] {
				return "", fmt.Errorf("duplicate %s unit for %q.%s", family.kind, family.table, unit.column)
			}
			if seen[family] == nil {
				seen[family] = map[string]bool{}
			}
			seen[family][unit.column] = true
			family.context = context
			families[family] = append(families[family], unit)
		}
		postludes, err := applySchemaPostludes(dump, entry, tables)
		if err != nil {
			return "", err
		}
		edits = append(edits, postludes...)
		if !selected {
			for _, statement := range entry.statements {
				if statement.node.GetVariableSetStmt() != nil {
					context++
				}
			}
		}
	}
	for _, units := range families {
		edits = append(edits, applySchemaPermutation(dump, units)...)
	}
	slices.SortFunc(edits, func(a, b applySchemaEdit) int { return cmp.Compare(a.start, b.start) })
	var output strings.Builder
	written := 0
	for _, edit := range edits {
		if edit.start < written || edit.start >= edit.end || edit.end > len(dump) {
			return "", fmt.Errorf("overlapping or invalid apply-order edit [%d,%d)", edit.start, edit.end)
		}
		output.WriteString(dump[written:edit.start])
		output.WriteString(edit.text)
		written = edit.end
	}
	if len(edits) == 0 {
		return dump, nil
	}
	output.WriteString(dump[written:])
	return output.String(), nil
}

func applySchemaComment(token *pg_query.ScanToken) bool {
	return token.GetToken() == pg_query.Token_SQL_COMMENT || token.GetToken() == pg_query.Token_C_COMMENT
}

func applySchemaStatements(source string, raw []*pg_query.RawStmt, tokens []*pg_query.ScanToken) ([]applySchemaStatement, error) {
	var statements []applySchemaStatement
	previous := 0
	for i, statement := range raw {
		start, end := int(statement.GetStmtLocation()), len(source)
		if statement.GetStmtLen() > 0 {
			end = start + int(statement.GetStmtLen())
		}
		if start < previous || start > end || end > len(source) || statement.GetStmt().GetNode() == nil {
			return nil, fmt.Errorf("invalid apply-order statement range [%d,%d)", start, end)
		}
		var selected []*pg_query.ScanToken
		first := sortApplySchemaToken(tokens, start)
		for _, token := range tokens[first:] {
			at := int(token.GetStart())
			if at > end || (at == end && token.GetToken() != pg_query.Token_ASCII_59) {
				break
			}
			if int(token.GetEnd()) > end && at != end {
				return nil, fmt.Errorf("statement ends inside a token at %d", end)
			}
			if !applySchemaComment(token) {
				selected = append(selected, token)
			}
		}
		if len(selected) == 0 || selected[len(selected)-1].GetToken() != pg_query.Token_ASCII_59 {
			return nil, fmt.Errorf("apply-order statement %d has no terminal semicolon", i)
		}
		start, end = int(selected[0].GetStart()), int(selected[len(selected)-1].GetEnd())
		if i+1 < len(raw) && end > int(raw[i+1].GetStmtLocation()) {
			return nil, fmt.Errorf("apply-order statements overlap at %d", end)
		}
		statements = append(statements, applySchemaStatement{applySchemaSpan{start, end}, statement.GetStmt(), selected})
		previous = end
	}
	for _, token := range tokens {
		if applySchemaComment(token) {
			continue
		}
		at := int(token.GetStart())
		index, _ := slices.BinarySearchFunc(statements, at, func(s applySchemaStatement, at int) int {
			if s.end <= at {
				return -1
			}
			if s.start > at {
				return 1
			}
			return 0
		})
		if index == len(statements) || at < statements[index].start || int(token.GetEnd()) > statements[index].end {
			return nil, fmt.Errorf("unmapped apply-order token at %d", at)
		}
	}
	return statements, nil
}

func sortApplySchemaToken(tokens []*pg_query.ScanToken, at int) int {
	index, _ := slices.BinarySearchFunc(tokens, at, func(token *pg_query.ScanToken, at int) int {
		return cmp.Compare(int(token.GetStart()), at)
	})
	return index
}

func applySchemaTableOf(relation *pg_query.RangeVar) (applySchemaTable, error) {
	if relation == nil || relation.GetCatalogname() != "" || relation.GetSchemaname() == "" || relation.GetRelname() == "" {
		return applySchemaTable{}, fmt.Errorf("apply-order table is not explicitly schema-qualified")
	}
	return applySchemaTable{relation.GetSchemaname(), relation.GetRelname()}, nil
}

func applySchemaColumnEdits(dump string, statement applySchemaStatement, created *pg_query.CreateStmt) (applySchemaColumns, []applySchemaEdit, error) {
	columns := applySchemaColumns{names: map[string]bool{}, notNull: map[string]string{}}
	elements := created.GetTableElts()
	if len(elements) == 0 {
		return columns, nil, nil
	}
	if created.GetOfTypename() != nil {
		return columns, nil, fmt.Errorf("typed table elements are unsupported")
	}
	open := -1
	for i, token := range statement.tokens {
		if token.GetToken() == pg_query.Token_ASCII_40 {
			open = i
			break
		}
	}
	if open < 0 {
		return columns, nil, fmt.Errorf("table elements have no outer list")
	}
	var spans []applySchemaSpan
	from := int(statement.tokens[open].GetEnd())
	depth, brackets, closed := 1, 0, false
	for _, token := range statement.tokens[open+1:] {
		switch token.GetToken() {
		case pg_query.Token_ASCII_40:
			depth++
		case pg_query.Token_ASCII_41:
			depth--
			if depth == 0 {
				if brackets != 0 {
					return columns, nil, fmt.Errorf("unbalanced column brackets")
				}
				spans = append(spans, applySchemaSpan{from, int(token.GetStart())})
				closed = true
			}
		case pg_query.Token_ASCII_91:
			brackets++
		case pg_query.Token_ASCII_93:
			brackets--
		case pg_query.Token_ASCII_44:
			if depth == 1 && brackets == 0 {
				spans = append(spans, applySchemaSpan{from, int(token.GetStart())})
				from = int(token.GetEnd())
			}
		}
		if brackets < 0 || depth < 0 {
			return columns, nil, fmt.Errorf("unbalanced column list")
		}
		if closed {
			break
		}
	}
	if !closed || len(spans) != len(elements) {
		return columns, nil, fmt.Errorf("table has %d parsed elements and %d source elements", len(elements), len(spans))
	}
	var units []applySchemaUnit
	for i, element := range elements {
		span := spans[i]
		payload := strings.Trim(dump[span.start:span.end], " \t\n\r\f\v")
		if payload == "" {
			return columns, nil, fmt.Errorf("empty table element")
		}
		span.start += strings.Index(dump[span.start:span.end], payload)
		span.end = span.start + len(payload)
		var first *pg_query.ScanToken
		for _, token := range statement.tokens {
			if int(token.GetStart()) >= span.start {
				first = token
				break
			}
		}
		if first == nil || int(first.GetEnd()) > span.end {
			return columns, nil, fmt.Errorf("table element has no source token")
		}
		column := element.GetColumnDef()
		if column == nil {
			constraint := element.GetConstraint()
			if constraint == nil || int(constraint.GetLocation()) != int(first.GetStart()) {
				return columns, nil, fmt.Errorf("unsupported or unmapped table element")
			}
			continue
		}
		name := column.GetColname()
		if name == "" || columns.names[name] || int(column.GetLocation()) != int(first.GetStart()) {
			return columns, nil, fmt.Errorf("duplicate or unmapped column %q", name)
		}
		columns.names[name] = true
		for _, node := range column.GetConstraints() {
			constraint := node.GetConstraint()
			if constraint == nil {
				return columns, nil, fmt.Errorf("unsupported constraint on column %q", name)
			}
			if constraint.GetContype() == pg_query.ConstrType_CONSTR_NOTNULL && constraint.GetConname() != "" {
				if _, exists := columns.notNull[constraint.GetConname()]; exists {
					return columns, nil, fmt.Errorf("ambiguous NOT NULL constraint %q", constraint.GetConname())
				}
				columns.notNull[constraint.GetConname()] = name
			}
		}
		units = append(units, applySchemaUnit{span, name})
	}
	return columns, applySchemaPermutation(dump, units), nil
}

func applySchemaPermutation(dump string, units []applySchemaUnit) []applySchemaEdit {
	ordered := slices.Clone(units)
	slices.SortStableFunc(ordered, func(a, b applySchemaUnit) int { return strings.Compare(a.column, b.column) })
	var edits []applySchemaEdit
	for i, destination := range units {
		source := ordered[i]
		if source.column != destination.column {
			edits = append(edits, applySchemaEdit{destination.applySchemaSpan, dump[source.start:source.end]})
		}
	}
	return edits
}

func applySchemaEntries(source string, statements []applySchemaStatement, tokens []*pg_query.ScanToken) ([]applySchemaEntry, error) {
	var boundaries []int
headers:
	for i := 1; i+1 < len(tokens); i++ {
		token := tokens[i]
		if token.GetToken() != pg_query.Token_SQL_COMMENT {
			continue
		}
		start, end := int(token.GetStart()), int(token.GetEnd())
		if !strings.HasPrefix(source[start:end], "-- Name: ") {
			continue
		}
		for _, statement := range statements {
			if start >= statement.start && start < statement.end {
				continue headers
			}
		}
		before, after := tokens[i-1], tokens[i+1]
		if before.GetToken() != pg_query.Token_SQL_COMMENT || after.GetToken() != pg_query.Token_SQL_COMMENT ||
			source[before.GetStart():before.GetEnd()] != "--" || source[after.GetStart():after.GetEnd()] != "--" ||
			source[before.GetEnd():start] != "\n" || source[end:after.GetStart()] != "\n" {
			return nil, fmt.Errorf("ambiguous pg_dump entry header at %d", start)
		}
		boundaries = append(boundaries, int(before.GetStart()))
	}
	var entries []applySchemaEntry
	for i, start := range boundaries {
		end := len(source)
		if i+1 < len(boundaries) {
			end = boundaries[i+1]
		}
		entry := applySchemaEntry{start: start, end: end}
		for _, statement := range statements {
			if statement.start < start || statement.start >= end {
				continue
			}
			if statement.end > end {
				return nil, fmt.Errorf("pg_dump entry boundary splits a statement")
			}
			entry.statements = append(entry.statements, statement)
		}
		owned := len(entry.statements)
		for owned > 0 {
			setting := entry.statements[owned-1].node.GetVariableSetStmt()
			if setting == nil || (setting.GetName() != "default_tablespace" && setting.GetName() != "default_table_access_method") {
				break
			}
			if setting.GetKind() != pg_query.VariableSetKind_VAR_SET_VALUE || setting.GetIsLocal() ||
				len(setting.GetArgs()) != 1 || setting.GetArgs()[0].GetAConst().GetSval() == nil {
				return nil, fmt.Errorf("unsupported pg_dump output state at %d", entry.statements[owned-1].start)
			}
			owned--
		}
		if owned < len(entry.statements) {
			state := applySchemaEntry{start: entry.statements[owned].start, end: entry.end, statements: entry.statements[owned:]}
			entry.end, entry.statements = state.start, entry.statements[:owned]
			entries = append(entries, entry, state)
			continue
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

func applySchemaObjectName(object *pg_query.Node) ([]string, error) {
	list := object.GetList()
	if list == nil {
		return nil, fmt.Errorf("column object has no typed name list")
	}
	var names []string
	for _, item := range list.GetItems() {
		if item.GetString_() == nil || item.GetString_().GetSval() == "" {
			return nil, fmt.Errorf("column object has an invalid name")
		}
		names = append(names, item.GetString_().GetSval())
	}
	if len(names) != 3 {
		return nil, fmt.Errorf("column object has %d name parts, want schema, table and column", len(names))
	}
	return names, nil
}

func applySchemaRegistered(tables map[applySchemaTable]applySchemaColumns, table applySchemaTable, column string) (bool, error) {
	columns, exists := tables[table]
	if !exists {
		return false, nil
	}
	if !columns.names[column] {
		return false, fmt.Errorf("column effect names missing column %q of %q", column, table)
	}
	return true, nil
}

func applySchemaColumnEntry(entry applySchemaEntry, tables map[applySchemaTable]applySchemaColumns) (applySchemaFamily, applySchemaUnit, bool, error) {
	var family applySchemaFamily
	var column string
	set := func(kind string, table applySchemaTable, name string) error {
		if column != "" && (family != (applySchemaFamily{table: table, kind: kind}) || column != name) {
			return fmt.Errorf("ambiguous column-owned dump entry at %d", entry.start)
		}
		family, column = applySchemaFamily{table: table, kind: kind}, name
		return nil
	}
	wrapped, grants := false, 0
	for _, statement := range entry.statements {
		node := statement.node
		if comment := node.GetCommentStmt(); comment != nil {
			if len(entry.statements) != 1 {
				return family, applySchemaUnit{}, false, nil
			}
			if comment.GetObjtype() != pg_query.ObjectType_OBJECT_COLUMN && comment.GetObjtype() != pg_query.ObjectType_OBJECT_TABCONSTRAINT {
				return family, applySchemaUnit{}, false, nil
			}
			names, err := applySchemaObjectName(comment.GetObject())
			if err != nil {
				return family, applySchemaUnit{}, false, err
			}
			table, name, kind := applySchemaTable{names[0], names[1]}, names[2], "comment"
			if comment.GetObjtype() == pg_query.ObjectType_OBJECT_TABCONSTRAINT {
				name = tables[table].notNull[name]
				kind = "not-null-comment"
				if name == "" {
					return family, applySchemaUnit{}, false, nil
				}
			}
			registered, err := applySchemaRegistered(tables, table, name)
			if err != nil || !registered {
				return family, applySchemaUnit{}, false, err
			}
			if err := set(kind, table, name); err != nil {
				return family, applySchemaUnit{}, false, err
			}
			continue
		}
		if altered := node.GetAlterTableStmt(); altered != nil {
			if len(entry.statements) != 1 || len(altered.GetCmds()) != 1 {
				return family, applySchemaUnit{}, false, nil
			}
			command := altered.GetCmds()[0].GetAlterTableCmd()
			if command == nil || command.GetSubtype() != pg_query.AlterTableType_AT_ColumnDefault || command.GetDef() == nil || command.GetName() == "" {
				return family, applySchemaUnit{}, false, nil
			}
			table, err := applySchemaTableOf(altered.GetRelation())
			if err != nil {
				return family, applySchemaUnit{}, false, err
			}
			registered, err := applySchemaRegistered(tables, table, command.GetName())
			if err != nil || !registered {
				return family, applySchemaUnit{}, false, err
			}
			if err := set("default", table, command.GetName()); err != nil {
				return family, applySchemaUnit{}, false, err
			}
			continue
		}
		if grant := node.GetGrantStmt(); grant != nil {
			if grant.GetObjtype() != pg_query.ObjectType_OBJECT_TABLE || grant.GetTargtype() != pg_query.GrantTargetType_ACL_TARGET_OBJECT ||
				len(grant.GetObjects()) != 1 || len(grant.GetPrivileges()) == 0 {
				return family, applySchemaUnit{}, false, nil
			}
			table, err := applySchemaTableOf(grant.GetObjects()[0].GetRangeVar())
			if err != nil {
				return family, applySchemaUnit{}, false, err
			}
			for _, privilege := range grant.GetPrivileges() {
				access := privilege.GetAccessPriv()
				if access == nil || len(access.GetCols()) == 0 {
					return family, applySchemaUnit{}, false, nil
				}
				if len(access.GetCols()) != 1 || access.GetCols()[0].GetString_() == nil {
					return family, applySchemaUnit{}, false, fmt.Errorf("ambiguous column ACL at %d", entry.start)
				}
				name := access.GetCols()[0].GetString_().GetSval()
				registered, err := applySchemaRegistered(tables, table, name)
				if err != nil || !registered {
					return family, applySchemaUnit{}, false, err
				}
				if err := set("acl", table, name); err != nil {
					return family, applySchemaUnit{}, false, err
				}
			}
			grants++
			continue
		}
		if setting := node.GetVariableSetStmt(); setting != nil && setting.GetName() == "session_authorization" && !setting.GetIsLocal() {
			switch setting.GetKind() {
			case pg_query.VariableSetKind_VAR_SET_VALUE:
				if wrapped || len(setting.GetArgs()) != 1 || setting.GetArgs()[0].GetAConst().GetSval() == nil {
					return family, applySchemaUnit{}, false, fmt.Errorf("invalid column ACL authorization wrapper")
				}
				wrapped = true
			case pg_query.VariableSetKind_VAR_RESET:
				if !wrapped || len(setting.GetArgs()) != 0 {
					return family, applySchemaUnit{}, false, fmt.Errorf("unbalanced column ACL authorization wrapper")
				}
				wrapped = false
			default:
				return family, applySchemaUnit{}, false, fmt.Errorf("unsupported column ACL authorization wrapper")
			}
			continue
		}
		return family, applySchemaUnit{}, false, nil
	}
	if wrapped {
		return family, applySchemaUnit{}, false, fmt.Errorf("unclosed column ACL authorization wrapper")
	}
	if column == "" || (family.kind == "acl" && grants == 0) {
		return family, applySchemaUnit{}, false, nil
	}
	end := entry.statements[len(entry.statements)-1].end
	return family, applySchemaUnit{applySchemaSpan{entry.start, end}, column}, true, nil
}

func applySchemaPostludes(dump string, entry applySchemaEntry, tables map[applySchemaTable]applySchemaColumns) ([]applySchemaEdit, error) {
	var table applySchemaTable
	created := false
	for _, statement := range entry.statements {
		if definition := statement.node.GetCreateStmt(); definition != nil {
			if created {
				return nil, fmt.Errorf("multiple tables in one pg_dump entry")
			}
			var err error
			table, err = applySchemaTableOf(definition.GetRelation())
			if err != nil {
				return nil, err
			}
			created = true
		}
	}
	if !created {
		return nil, nil
	}
	var bundles []applySchemaUnit
	seen := map[string]bool{}
	for _, statement := range entry.statements {
		altered := statement.node.GetAlterTableStmt()
		if altered == nil || len(altered.GetCmds()) != 1 {
			continue
		}
		command := altered.GetCmds()[0].GetAlterTableCmd()
		if command == nil {
			continue
		}
		switch command.GetSubtype() {
		case pg_query.AlterTableType_AT_SetStatistics, pg_query.AlterTableType_AT_SetStorage,
			pg_query.AlterTableType_AT_SetCompression, pg_query.AlterTableType_AT_SetOptions,
			pg_query.AlterTableType_AT_ResetOptions:
		default:
			continue
		}
		target, err := applySchemaTableOf(altered.GetRelation())
		if err != nil {
			return nil, err
		}
		if target != table {
			return nil, fmt.Errorf("column postlude in another table's entry")
		}
		name := command.GetName()
		registered, err := applySchemaRegistered(tables, table, name)
		if err != nil {
			return nil, err
		}
		if !registered {
			return nil, fmt.Errorf("unmapped postlude column %q of %q", name, table)
		}
		if len(bundles) > 0 && bundles[len(bundles)-1].column == name {
			last := &bundles[len(bundles)-1]
			if strings.Trim(dump[last.end:statement.start], " \t\n\r\f\v") != "" {
				return nil, fmt.Errorf("interleaved column postlude bundle for %q", name)
			}
			last.end = statement.end
			continue
		}
		if seen[name] {
			return nil, fmt.Errorf("duplicate column postlude bundle for %q", name)
		}
		seen[name] = true
		bundles = append(bundles, applySchemaUnit{statement.applySchemaSpan, name})
	}
	return applySchemaPermutation(dump, bundles), nil
}
