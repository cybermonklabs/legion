package catalogstore

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	pg "github.com/pganalyze/pg_query_go/v6"
	"github.com/sjawhar/envoy/internal/dispatch/tables/sqltree"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/reflect/protoreflect"
)

var formatArgument = regexp.MustCompile(`%([0-9]+\$)?[-0-9*]*[sIL%]`)

// WalkMigrationBody reads SQL on paths that an empty migration database need not execute.
func WalkMigrationBody(stmt *pg.Node, source string, visitSQL func(string) error, visitTree func(protoreflect.Message) error) error {
	language := "plpgsql"
	if fn := stmt.GetCreateFunctionStmt(); fn != nil {
		if fn.SqlBody != nil {
			return WalkBody(stmt, source, visitSQL, visitTree)
		}
		language, _, _ = sqltree.FunctionBody(fn)
	} else if block := stmt.GetDoStmt(); block != nil {
		for _, option := range block.Args {
			if opt := option.GetDefElem(); opt.GetDefname() == "language" {
				language = opt.Arg.GetString_().GetSval()
			}
		}
	}
	if language != "plpgsql" {
		return WalkBody(stmt, source, visitSQL, visitTree)
	}
	tree, err := sqltree.ParsePLpgSQLFunction(source)
	if err != nil {
		return err
	}
	var walk func(any) error
	walk = func(value any) error {
		switch node := value.(type) {
		case []any:
			for _, child := range node {
				if err := walk(child); err != nil {
					return err
				}
			}
		case map[string]any:
			for key, child := range node {
				if key == "PLpgSQL_expr" {
					if err := plpgSQLVisitor(visitSQL).expression(child); err != nil {
						return err
					}
					continue
				}
				field := ""
				switch key {
				case "PLpgSQL_stmt_dynexecute", "PLpgSQL_stmt_dynfors":
					field = "query"
				case "PLpgSQL_stmt_return_query", "PLpgSQL_stmt_open":
					field = "dynquery"
				}
				if field == "" {
					if err := walk(child); err != nil {
						return err
					}
					continue
				}
				statement, _ := child.(map[string]any)
				wrapped, _ := statement[field].(map[string]any)
				if wrapped == nil {
					if field == "query" || statement[field] != nil {
						return errors.New("EXECUTE has no readable query")
					}
					if err := walk(statement); err != nil {
						return err
					}
					continue
				}
				expression, _ := wrapped["PLpgSQL_expr"].(map[string]any)
				query, _ := expression["query"].(string)
				sql, err := migrationExecute(query)
				if err != nil {
					return err
				}
				if err := visitSQL(sql); err != nil {
					return fmt.Errorf("EXECUTE %s: %w", query, err)
				}
				if err := visitSQL("select (" + query + "\n)"); err != nil {
					return err
				}
				for name, argument := range statement {
					if name != field {
						if err := walk(argument); err != nil {
							return err
						}
					}
				}
			}
		}
		return nil
	}
	return walk(tree)
}

func migrationExecute(expression string) (string, error) {
	tree, err := pgquery.Parse("select (" + expression + "\n)")
	if err != nil {
		return "", err
	}
	if len(tree.Stmts) != 1 {
		return "", errors.New("EXECUTE needs one expression")
	}
	targets := tree.Stmts[0].Stmt.GetSelectStmt().GetTargetList()
	if len(targets) != 1 {
		return "", errors.New("EXECUTE needs one expression")
	}
	value := targets[0].GetResTarget().GetVal()
	if text, ok := constantString(value); ok {
		return text, nil
	}
	call := value.GetFuncCall()
	if call == nil {
		return "", errors.New("EXECUTE needs constant text or a constant format template with a fixed table")
	}
	name, ok := sqltree.CallName(call)
	if !ok || name.Name != "format" || name.Schema != "" && name.Schema != "pg_catalog" || len(call.Args) == 0 {
		return "", errors.New("EXECUTE needs constant text or a constant format template with a fixed table")
	}
	template, ok := constantString(call.Args[0])
	if !ok {
		return "", errors.New("EXECUTE format template is not constant")
	}
	sample := formatArgument.ReplaceAllStringFunc(template, func(argument string) string {
		switch argument[len(argument)-1] {
		case '%':
			return "%"
		case 'I':
			return "__owner_format_identifier__"
		case 'L':
			return "'1'"
		default:
			return "1"
		}
	})
	parsed, err := pgquery.Parse(sample)
	if err != nil {
		return "", fmt.Errorf("EXECUTE template has no readable fixed table: %w", err)
	}
	err = sqltree.Walk(parsed.ProtoReflect(), func(node protoreflect.Message) error {
		if relation, ok := node.Interface().(*pg.RangeVar); ok &&
			(strings.Contains(relation.Relname, "__owner_format_identifier__") || strings.Contains(relation.Schemaname, "__owner_format_identifier__")) {
			return errors.New("EXECUTE format template takes its table from a placeholder")
		}
		return nil
	})
	return sample, err
}

// MigrationRowLocks returns relations explicitly locked by the function's constant SQL.
func MigrationRowLocks(stmt *pg.Node, source string) ([]string, error) {
	locked := map[string]bool{}
	visitTree := func(tree protoreflect.Message) error {
		return sqltree.Walk(tree, func(node protoreflect.Message) error {
			query, ok := node.Interface().(*pg.SelectStmt)
			if !ok || len(query.LockingClause) == 0 {
				return nil
			}
			from := map[string]string{}
			for _, item := range query.FromClause {
				if err := sqltree.Walk(item.ProtoReflect(), func(child protoreflect.Message) error {
					if relation, ok := child.Interface().(*pg.RangeVar); ok {
						alias := relation.Relname
						if relation.Alias != nil {
							alias = relation.Alias.Aliasname
						}
						from[alias] = sqltree.RelationName(relation)
					}
					return nil
				}); err != nil {
					return err
				}
			}
			for _, clause := range query.LockingClause {
				if names := clause.GetLockingClause().GetLockedRels(); len(names) != 0 {
					for _, name := range names {
						if table := from[name.GetRangeVar().GetRelname()]; table != "" {
							locked[table] = true
						}
					}
				} else {
					for _, table := range from {
						locked[table] = true
					}
				}
			}
			return nil
		})
	}
	visitSQL := func(sql string) error {
		tree, err := pgquery.Parse(sql)
		if err != nil {
			return err
		}
		return visitTree(tree.ProtoReflect())
	}
	if err := WalkMigrationBody(stmt, source, visitSQL, visitTree); err != nil {
		return nil, err
	}
	return slices.Sorted(maps.Keys(locked)), nil
}
