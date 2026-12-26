package contractstore

import (
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"

	pg "github.com/pganalyze/pg_query_go/v6"
	"github.com/sjawhar/envoy/internal/dispatch/tables/catalogstore"
	"github.com/sjawhar/envoy/internal/dispatch/tables/contractsource"
	"github.com/sjawhar/envoy/internal/dispatch/tables/sqltree"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/reflect/protoreflect"
)

type Use struct {
	Source string
	Change Change
}

var psqlParameter = regexp.MustCompile(`:'[A-Za-z_][A-Za-z0-9_]*'`)
var databaseProducer = regexp.MustCompile(`^(psycopg\w*|asyncpg|pg8000)(\.|$)`)
var producerSQLStart = regexp.MustCompile(`(?i)^\s*(select|insert|update|delete|with|copy|alter|create|drop|truncate|lock|execute|call|do)\b`)
var producerSQLFragment = regexp.MustCompile(`(?is)^\s*(select(?:\s+$|\s+.+(?:\s+from\b|,\s*$))|insert\s+into\b|update\s+\S+\s+set\b|delete\s+from\b|with\s+\S+\s+as\s*\(|copy\s+\S+\s+(from|to)\b|alter\s+table\b|create\s+(table|view|function)\b|drop\s+(table|view|column)\b|truncate\s+|lock\s+table\b|execute\s+|call\s+)`)

// Uses asks the PostgreSQL tree about one target, retaining ambiguous column references and
// whole-row dependencies rather than choosing an arbitrary table for them.
func Uses(sql string, change Change) (bool, error) {
	sql = psqlParameter.ReplaceAllString(sql, "'contract_value'")
	parsed, err := pgquery.Parse(sql)
	if err != nil {
		return false, err
	}
	for _, statement := range parsed.Stmts {
		if statement.Stmt.GetExecuteStmt() != nil || statement.Stmt.GetCallStmt() != nil {
			return false, fmt.Errorf("SQL-level prepared execution or procedure call has unresolved dependencies")
		}
		if block := statement.Stmt.GetDoStmt(); block != nil {
			used := false
			err := catalogstore.WalkBody(statement.Stmt, sql, func(nested string) error {
				found, err := Uses(nested, change)
				used = used || found
				return err
			}, func(tree protoreflect.Message) error {
				found, err := usesTree(tree, change)
				used = used || found
				return err
			})
			if err != nil || used {
				return used, err
			}
			continue
		}
		used, err := usesTree(statement.Stmt.ProtoReflect(), change)
		if err != nil || used {
			return used, err
		}
	}
	return false, nil
}

func cteNames(node any, ctes []string) []string {
	statement, ok := node.(interface{ GetWithClause() *pg.WithClause })
	if !ok || statement.GetWithClause() == nil {
		return ctes
	}
	result := slices.Clone(ctes)
	for _, definition := range statement.GetWithClause().Ctes {
		if name := definition.GetCommonTableExpr().GetCtename(); name != "" {
			result = append(result, name)
		}
	}
	return result
}

func isCTE(relation *pg.RangeVar, ctes []string) bool {
	return relation != nil && relation.Catalogname == "" && relation.Schemaname == "" && slices.Contains(ctes, relation.Relname)
}

func walkWithCTEs(tree protoreflect.Message, ctes []string, visit func(protoreflect.Message, []string) error) error {
	if err := visit(tree, ctes); err != nil {
		return err
	}
	node := tree.Interface()
	if statement, ok := node.(interface{ GetWithClause() *pg.WithClause }); ok && statement.GetWithClause() != nil {
		with := statement.GetWithClause()
		next := slices.Clone(ctes)
		if with.Recursive {
			next = cteNames(node, next)
		}
		for _, definition := range with.Ctes {
			if err := walkWithCTEs(definition.ProtoReflect(), next, visit); err != nil {
				return err
			}
			if !with.Recursive {
				if name := definition.GetCommonTableExpr().GetCtename(); name != "" {
					next = append(next, name)
				}
			}
		}
		return sqltree.WalkChildren(tree, "with_clause", func(child protoreflect.Message) error {
			return walkWithCTEs(child, next, visit)
		})
	}
	return sqltree.WalkChildren(tree, "", func(child protoreflect.Message) error {
		return walkWithCTEs(child, ctes, visit)
	})
}

func usesTree(tree protoreflect.Message, change Change) (bool, error) {
	aliases := map[string]bool{}
	tableUsed, allColumns := false, false
	err := walkWithCTEs(tree, nil, func(node protoreflect.Message, ctes []string) error {
		if relation, ok := node.Interface().(*pg.RangeVar); ok && !isCTE(relation, ctes) && targetIs(relation, change.Table) {
			tableUsed = true
			aliases[relation.Relname] = true
			if relation.Alias != nil {
				aliases[relation.Alias.Aliasname] = true
				allColumns = allColumns || len(relation.Alias.Colnames) != 0
			}
		}
		switch n := node.Interface().(type) {
		case *pg.InsertStmt:
			if targetIs(n.Relation, change.Table) {
				aliases["excluded"], aliases["old"], aliases["new"] = true, true, true
			}
		case *pg.UpdateStmt:
			if targetIs(n.Relation, change.Table) {
				aliases["old"], aliases["new"] = true, true
			}
		case *pg.TypeName:
			if len(n.Names) != 0 {
				last := n.Names[len(n.Names)-1].GetString_().GetSval()
				if last == change.Table && (len(n.Names) == 1 || n.Names[len(n.Names)-2].GetString_().GetSval() == "public") {
					tableUsed, allColumns = true, true
				}
			}
		case *pg.JoinExpr:
			allColumns = allColumns || n.IsNatural || n.Alias != nil || n.JoinUsingAlias != nil
		case *pg.AlterTableStmt, *pg.CreateStmt, *pg.CreateTrigStmt, *pg.TruncateStmt, *pg.LockStmt:
			allColumns = true
		case *pg.FuncCall:
			name, ok := sqltree.CallName(n)
			if !ok {
				return fmt.Errorf("SQL function name is unresolved")
			}
			switch name.Name {
			case "query_to_xml", "query_to_xmlschema", "query_to_xml_and_xmlschema", "cursor_to_xml", "cursor_to_xmlschema", "ts_stat", "dblink", "dblink_exec":
				return fmt.Errorf("SQL function %s has unresolved query-text dependencies", name.String())
			}
		}
		return nil
	})
	if err != nil || !tableUsed {
		return false, err
	}
	if change.Column == "" || allColumns {
		return true, nil
	}
	columnUsed := false
	err = sqltree.Walk(tree, func(node protoreflect.Message) error {
		switch n := node.Interface().(type) {
		case *pg.ColumnRef:
			fields := n.Fields
			if len(fields) == 0 {
				return nil
			}
			last := fields[len(fields)-1]
			if last.GetAStar() != nil {
				columnUsed = columnUsed || len(fields) == 1 || aliases[fields[len(fields)-2].GetString_().GetSval()]
			} else if last.GetString_().GetSval() == change.Column {
				columnUsed = columnUsed || len(fields) == 1 || aliases[fields[len(fields)-2].GetString_().GetSval()]
			} else if len(fields) == 1 && aliases[last.GetString_().GetSval()] {
				columnUsed = true
			}
		case *pg.InsertStmt:
			if targetIs(n.Relation, change.Table) {
				aliases["excluded"], aliases["old"], aliases["new"] = true, true, true
				columnUsed = columnUsed || len(n.Cols) == 0 || n.OnConflictClause.GetInfer().GetConname() != ""
				columnUsed = columnUsed || targetColumn(n.Cols, change.Column) || targetColumn(n.OnConflictClause.GetTargetList(), change.Column)
			}
		case *pg.UpdateStmt:
			if targetIs(n.Relation, change.Table) {
				aliases["old"], aliases["new"] = true, true
				columnUsed = columnUsed || targetColumn(n.TargetList, change.Column)
			}
		case *pg.MergeWhenClause:
			columnUsed = columnUsed || targetColumn(n.TargetList, change.Column)
			columnUsed = columnUsed || n.CommandType == pg.CmdType_CMD_INSERT && len(n.TargetList) == 0
		case *pg.IndexElem:
			columnUsed = columnUsed || n.Name == change.Column
		case *pg.JoinExpr:
			for _, item := range n.UsingClause {
				columnUsed = columnUsed || item.GetString_().GetSval() == change.Column
			}
		case *pg.CopyStmt:
			if targetIs(n.Relation, change.Table) {
				columnUsed = columnUsed || len(n.Attlist) == 0
				for _, item := range n.Attlist {
					columnUsed = columnUsed || item.GetString_().GetSval() == change.Column
				}
			}
		}
		return nil
	})
	return columnUsed, err
}

func targetIs(relation *pg.RangeVar, table string) bool {
	return relation != nil && relation.Relname == table && (relation.Schemaname == "" || relation.Schemaname == "public")
}

func targetColumn(columns []*pg.Node, column string) bool {
	return slices.ContainsFunc(columns, func(node *pg.Node) bool {
		return node.GetResTarget().GetName() == column
	})
}

func SnapshotUses(snapshot Snapshot, changes []Change) ([]Use, error) {
	var uses []Use
	for name, sql := range snapshot.Views {
		for _, change := range changes {
			used, err := Uses(sql, change)
			if err != nil {
				return nil, fmt.Errorf("view %s: %w", name, err)
			}
			if used {
				uses = append(uses, Use{Source: "view " + name, Change: change})
			}
		}
	}
	for name, definition := range snapshot.Functions {
		parsed, err := pgquery.Parse(definition)
		if err != nil || len(parsed.Stmts) != 1 {
			return nil, fmt.Errorf("function %s: cannot parse definition: %v", name, err)
		}
		visit := func(sql string) error {
			for _, change := range changes {
				used, err := Uses(sql, change)
				if err != nil {
					return err
				}
				if used {
					uses = append(uses, Use{Source: "function " + name, Change: change})
				}
			}
			return nil
		}
		err = catalogstore.WalkBody(parsed.Stmts[0].Stmt, definition, visit, func(tree protoreflect.Message) error {
			for _, change := range changes {
				used, err := usesTree(tree, change)
				if err != nil {
					return err
				}
				if used {
					uses = append(uses, Use{Source: "function " + name, Change: change})
				}
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("function %s: %w", name, err)
		}
	}
	sortUses(uses)
	return slices.Compact(uses), nil
}

// ArtifactUses consumes only execution facts from verified coverage. A query that did not parse,
// an unresolved receiver or a missing execution never turns into an absence of dependencies.
func ArtifactUses(artifact contractsource.Artifact, changes []Change) ([]Use, error) {
	if err := contractsource.VerifySummary(artifact.Summary, artifact.Coverage); err != nil {
		return nil, err
	}
	if len(artifact.Summary.Unknown) != 0 {
		return nil, fmt.Errorf("unresolved execution coverage: %s", strings.Join(artifact.Summary.Unknown, "; "))
	}
	var uses []Use
	for _, site := range artifact.Summary.Sites {
		source := fmt.Sprintf("%s:%d (%s)", site.Location.File, site.Location.Line, site.Location.Function)
		if len(site.Unknown) != 0 {
			return nil, fmt.Errorf("%s: unresolved SQL execution: %s", source, strings.Join(site.Unknown, "; "))
		}
		for _, change := range changes {
			used := false
			for _, dependency := range site.Dependencies {
				used = used || dependency.Table == change.Table && (change.Column == "" || dependency.AllColumns || slices.Contains(dependency.Columns, change.Column))
			}
			for _, sql := range site.Statements {
				found, err := Uses(sql, change)
				if err != nil {
					return nil, fmt.Errorf("%s: cannot verify %s because an operational query is incomplete or unresolved: %w", source, change.Target(), err)
				}
				if found && seedMark(site.Location.File, sql, change) {
					continue
				}
				used = used || found
			}
			if used {
				uses = append(uses, Use{Source: source, Change: change})
			}
		}
	}
	sortUses(uses)
	return slices.Compact(uses), nil
}

// ProducerUses keeps non-Go operational producers in scope. SQL generation and execution inputs
// without proved shell/Python dataflow retain source-site provenance errors for every contraction.
func ProducerUses(repo fs.FS, changes []Change) ([]Use, error) {
	if len(changes) == 0 {
		return nil, nil
	}
	var uses []Use
	err := fs.WalkDir(repo, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if contractsource.Excluded(name) {
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if entry.IsDir() || !entry.Type().IsRegular() || schemaInput(name) || testInput(name) {
			return nil
		}
		extension := path.Ext(name)
		if extension != ".sh" && extension != ".py" && extension != ".sql" {
			return nil
		}
		data, err := fs.ReadFile(repo, name)
		if err != nil {
			return err
		}
		text := string(data)
		if extension != ".sql" {
			if line := scriptProducerSite(text, extension); line != 0 {
				return fmt.Errorf("%s:%d: unsupported relevant shell/Python SQL producer provenance for %s: SQL generation or execution input is unresolved", name, line, changes[0].Target())
			}
			return nil
		}
		for _, change := range changes {
			used, err := Uses(text, change)
			if err != nil {
				return fmt.Errorf("%s: unsupported relevant SQL producer for %s: %w", name, change.Target(), err)
			}
			if used {
				uses = append(uses, Use{Source: name, Change: change})
			}
		}
		return nil
	})
	sortUses(uses)
	return slices.Compact(uses), err
}

func scriptProducerSite(text, extension string) int {
	shell := extension == ".sh"
	line := 1
	command, previous := "", ""
	for offset := 0; offset < len(text); {
		switch text[offset] {
		case ' ', '\t', '\r':
			offset++
			continue
		case '\n':
			line++
			command, previous = "", ""
			offset++
			continue
		case ';', '|', '&', '(', ')', '{', '}', '<', '>', '`':
			command, previous = "", ""
			offset++
			continue
		case '#':
			for offset < len(text) && text[offset] != '\n' {
				offset++
			}
			continue
		case '\\':
			if offset+1 < len(text) {
				if text[offset+1] == '\n' {
					line++
				}
				offset += 2
			} else {
				offset++
			}
			continue
		}
		start, siteLine := offset, line
		literal := text[offset] == '\'' || text[offset] == '"'
		value := ""
		if literal {
			quote, width := text[offset], 1
			if !shell && offset+2 < len(text) && text[offset+1] == quote && text[offset+2] == quote {
				width = 3
			}
			offset += width
			start = offset
			expansion := false
			for offset < len(text) {
				if shell && quote == '"' && strings.HasPrefix(text[offset:], "$(") {
					if sqlProducerText(text[start:offset]) {
						return siteLine
					}
					offset += 2
					command, previous = "", ""
					expansion = true
					break
				}
				if text[offset] == quote && (width == 1 || offset+2 < len(text) && text[offset+1] == quote && text[offset+2] == quote) {
					break
				}
				if text[offset] == '\\' && offset+1 < len(text) && (!shell || quote == '"') {
					offset++
				}
				if text[offset] == '\n' {
					line++
				}
				offset++
			}
			if expansion {
				continue
			}
			value = text[start:offset]
			if offset < len(text) {
				offset += width
			}
			if sqlProducerText(value) {
				return siteLine
			}
		} else {
			for offset < len(text) && !strings.ContainsRune(" \t\r\n;|&(){}<>'\"\\`=", rune(text[offset])) {
				offset++
			}
			value = text[start:offset]
			if offset < len(text) && text[offset] == '=' {
				offset++
				continue
			}
		}
		if !shell {
			if !literal && databaseProducer.MatchString(value) {
				return siteLine
			}
			continue
		}
		if command == "" {
			command = value
		}
		if command != "echo" && command != "printf" && command != "for" && !(command == "command" && previous == "-v") {
			if path.Base(value) == "psql" || value == "load-card-corpus" && previous != "" {
				return siteLine
			}
		}
		previous = value
	}
	return 0
}

func sqlProducerText(text string) bool {
	if !producerSQLStart.MatchString(text) {
		return false
	}
	if producerSQLFragment.MatchString(text) {
		return true
	}
	parsed, err := pgquery.Parse(text)
	return err == nil && len(parsed.Stmts) != 0
}

func schemaInput(name string) bool {
	for _, segment := range strings.Split(name, "/") {
		if segment == "migrations" || segment == "schema" {
			return true
		}
	}
	return strings.HasSuffix(name, ".up.sql") || strings.HasSuffix(name, ".down.sql")
}

func testInput(name string) bool {
	base := path.Base(name)
	if strings.HasSuffix(base, "_test.sh") || strings.HasSuffix(base, ".test.sh") || strings.HasSuffix(base, "_test.py") || strings.HasSuffix(base, ".test.py") || strings.HasPrefix(base, "test_") {
		return true
	}
	for _, part := range strings.Split(path.Dir(name), "/") {
		if part == "e2e" || part == "tests" || strings.HasSuffix(part, "test") {
			return true
		}
	}
	return false
}

func seedMark(source, sql string, change Change) bool {
	if !strings.HasPrefix(source, "packages/envoy/cmd/dispatch-seed/") {
		return false
	}
	parsed, err := pgquery.Parse(sql)
	if err != nil {
		return false
	}
	for _, statement := range parsed.Stmts {
		insert := statement.Stmt.GetInsertStmt()
		if insert == nil || !targetIs(insert.Relation, change.Table) {
			return false
		}
	}
	return len(parsed.Stmts) > 0 && (strings.HasSuffix(change.Table, "_fill") || strings.HasSuffix(change.Table, "_filled") || strings.HasSuffix(change.Table, "_backfill"))
}

func sortUses(uses []Use) {
	slices.SortFunc(uses, func(a, b Use) int {
		if n := strings.Compare(a.Source, b.Source); n != 0 {
			return n
		}
		if n := strings.Compare(a.Change.Table, b.Change.Table); n != 0 {
			return n
		}
		return strings.Compare(a.Change.Column, b.Change.Column)
	})
}
