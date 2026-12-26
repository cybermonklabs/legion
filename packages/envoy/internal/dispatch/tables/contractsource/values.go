package contractsource

import (
	"fmt"
	"go/constant"
	"slices"

	pg "github.com/pganalyze/pg_query_go/v6"
	"github.com/sjawhar/envoy/internal/dispatch/tables/sqltree"
	pgquery "github.com/wasilibs/go-pgquery"
	"golang.org/x/tools/go/ssa"
	"google.golang.org/protobuf/reflect/protoreflect"
)

func constantSQL(value ssa.Value) (string, bool) {
	literal, ok := value.(*ssa.Const)
	if !ok || literal.Value == nil || literal.Value.Kind() != constant.String {
		return "", false
	}
	return constant.StringVal(literal.Value), true
}

type sqlReader struct {
	dependencies map[string]*Dependency
	tables       []string
	aliases      map[string][]string
	columns      []*pg.ColumnRef
	using        []string
	all          bool
	unknown      []string
}

func sqlDependencies(text string) ([]Dependency, []string) {
	parsed, err := pgquery.Parse(text)
	if err != nil {
		return nil, []string{"SQL parse failed: " + err.Error()}
	}
	dependencies := make(map[string]*Dependency)
	var unknown []string
	for _, statement := range parsed.Stmts {
		r := sqlReader{dependencies: dependencies, aliases: make(map[string][]string)}
		r.walk(statement.Stmt.ProtoReflect(), nil)
		r.resolve()
		unknown = append(unknown, r.unknown...)
	}
	result := make([]Dependency, 0, len(dependencies))
	for _, dependency := range dependencies {
		dependency.Columns = sortedUnique(dependency.Columns)
		result = append(result, *dependency)
	}
	slices.SortFunc(result, func(a, b Dependency) int {
		if a.Table < b.Table {
			return -1
		}
		if a.Table > b.Table {
			return 1
		}
		return 0
	})
	return result, sortedUnique(unknown)
}

func (r *sqlReader) table(relation *pg.RangeVar) *Dependency {
	if relation == nil || relation.Relname == "" {
		r.unknown = append(r.unknown, "SQL relation is unresolved")
		return nil
	}
	name := sqltree.RelationName(relation)
	dependency := r.dependencies[name]
	if dependency == nil {
		dependency = &Dependency{Table: name}
		r.dependencies[name] = dependency
	}
	if !slices.Contains(r.tables, name) {
		r.tables = append(r.tables, name)
	}
	alias := relation.Relname
	if relation.Alias != nil {
		alias = relation.Alias.Aliasname
		if len(relation.Alias.Colnames) != 0 {
			dependency.AllColumns = true
		}
	}
	if !slices.Contains(r.aliases[alias], name) {
		r.aliases[alias] = append(r.aliases[alias], name)
	}
	return dependency
}

func cteRelation(relation *pg.RangeVar, ctes []string) bool {
	return relation != nil && relation.Catalogname == "" && relation.Schemaname == "" && slices.Contains(ctes, relation.Relname)
}

func (r *sqlReader) walk(tree protoreflect.Message, ctes []string) error {
	node := tree.Interface()
	if statement, ok := node.(interface{ GetWithClause() *pg.WithClause }); ok {
		if with := statement.GetWithClause(); with != nil {
			ctes = slices.Clone(ctes)
			if with.Recursive {
				for _, definition := range with.Ctes {
					ctes = append(ctes, definition.GetCommonTableExpr().Ctename)
				}
			}
			for _, definition := range with.Ctes {
				r.walk(definition.ProtoReflect(), ctes)
				if !with.Recursive {
					ctes = append(ctes, definition.GetCommonTableExpr().Ctename)
				}
			}
		}
	}
	if kind := sqltree.StatementKind(node); kind != "" {
		switch node.(type) {
		case *pg.SelectStmt, *pg.InsertStmt, *pg.UpdateStmt, *pg.DeleteStmt, *pg.MergeStmt, *pg.CopyStmt, *pg.TruncateStmt:
		default:
			r.unknown = append(r.unknown, "SQL statement is unresolved: "+kind+"; freshness and effects are unproved")
		}
	}
	switch n := node.(type) {
	case *pg.RangeVar:
		if !cteRelation(n, ctes) {
			r.table(n)
		}
	case *pg.ColumnRef:
		r.columns = append(r.columns, n)
	case *pg.SelectStmt:
		if n.IntoClause != nil {
			r.unknown = append(r.unknown, "SELECT INTO freshness and effects are unproved")
		}
		if bareStar(n.TargetList) {
			for _, source := range n.FromClause {
				r.star(source, ctes)
			}
		}
	case *pg.InsertStmt:
		if target := r.table(n.Relation); target != nil {
			target.AllColumns = target.AllColumns || len(n.Cols) == 0 || n.OnConflictClause.GetInfer().GetConname() != ""
			writeColumns(target, n.Cols)
			writeColumns(target, n.OnConflictClause.GetTargetList())
			r.aliases["excluded"] = append(r.aliases["excluded"], target.Table)
			if bareStar(n.ReturningList) {
				target.AllColumns = true
			}
		}
	case *pg.UpdateStmt:
		if target := r.table(n.Relation); target != nil {
			writeColumns(target, n.TargetList)
		}
		r.all = r.all || bareStar(n.ReturningList)
	case *pg.DeleteStmt:
		r.table(n.Relation)
		r.all = r.all || bareStar(n.ReturningList)
	case *pg.MergeStmt:
		if target := r.table(n.Relation); target != nil {
			for _, clause := range n.MergeWhenClauses {
				when := clause.GetMergeWhenClause()
				writeColumns(target, when.GetTargetList())
				if when.GetCommandType() == pg.CmdType_CMD_INSERT && len(when.GetTargetList()) == 0 {
					target.AllColumns = true
				}
			}
		}
		r.all = r.all || bareStar(n.ReturningList)
	case *pg.CopyStmt:
		if n.Relation != nil {
			target := r.table(n.Relation)
			target.AllColumns = target.AllColumns || len(n.Attlist) == 0
			for _, column := range n.Attlist {
				target.Columns = append(target.Columns, column.GetString_().GetSval())
			}
		}
	case *pg.JoinExpr:
		r.all = r.all || n.IsNatural
		for _, column := range n.UsingClause {
			r.using = append(r.using, column.GetString_().GetSval())
		}
		if n.Alias != nil || n.JoinUsingAlias != nil {
			r.unknown = append(r.unknown, "SQL join alias column mapping is unresolved")
		}
	case *pg.IndexElem:
		if n.Name != "" {
			r.using = append(r.using, n.Name)
		}
	case *pg.RangeSubselect:
		r.unknown = append(r.unknown, "SQL subquery output column mapping is unresolved")
	case *pg.RangeFunction:
		r.unknown = append(r.unknown, "SQL table function dependency is unresolved")
	case *pg.TypeName:
		r.unknown = append(r.unknown, "SQL type or whole-row type dependency is unresolved")
	case *pg.FuncCall:
		name, ok := sqltree.CallName(n)
		if !ok {
			r.unknown = append(r.unknown, "SQL function name is unresolved")
		} else {
			r.unknown = append(r.unknown, fmt.Sprintf("SQL function effects are unresolved: %s", name.String()))
		}
	}
	return sqltree.WalkChildren(tree, "with_clause", func(child protoreflect.Message) error {
		return r.walk(child, ctes)
	})
}

func writeColumns(target *Dependency, columns []*pg.Node) {
	for _, column := range columns {
		if name := column.GetResTarget().GetName(); name != "" {
			target.Columns = append(target.Columns, name)
		}
	}
}

func bareStar(targets []*pg.Node) bool {
	for _, target := range targets {
		fields := target.GetResTarget().GetVal().GetColumnRef().GetFields()
		if len(fields) == 1 && fields[0].GetAStar() != nil {
			return true
		}
	}
	return false
}

func (r *sqlReader) star(source *pg.Node, ctes []string) {
	if relation := source.GetRangeVar(); relation != nil {
		if !cteRelation(relation, ctes) {
			if target := r.table(relation); target != nil {
				target.AllColumns = true
			}
		}
	} else if join := source.GetJoinExpr(); join != nil {
		r.star(join.Larg, ctes)
		r.star(join.Rarg, ctes)
	} else if sample := source.GetRangeTableSample(); sample != nil {
		r.star(sample.Relation, ctes)
	}
}

func (r *sqlReader) resolve() {
	for _, name := range r.tables {
		target := r.dependencies[name]
		target.AllColumns = target.AllColumns || r.all
		target.Columns = append(target.Columns, r.using...)
	}
	for _, reference := range r.columns {
		fields := reference.Fields
		if len(fields) == 0 {
			r.unknown = append(r.unknown, "SQL column reference is unresolved")
			continue
		}
		last := fields[len(fields)-1]
		column := last.GetString_().GetSval()
		star := last.GetAStar() != nil
		if len(fields) == 1 && star {
			continue
		}
		tables := r.tables
		if len(fields) > 1 {
			if matched := r.aliases[fields[len(fields)-2].GetString_().GetSval()]; len(matched) != 0 {
				tables = matched
			}
		} else {
			for _, table := range r.aliases[column] {
				r.dependencies[table].AllColumns = true
			}
		}
		for _, table := range tables {
			target := r.dependencies[table]
			if star {
				target.AllColumns = true
			} else if column != "" {
				target.Columns = append(target.Columns, column)
			}
		}
	}
}
