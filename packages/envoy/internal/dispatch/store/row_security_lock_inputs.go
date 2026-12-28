package store

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// RowSecurityLockInput specifies one fixed wrapper's child rows at SQL generation time.
// Rows is a trusted SELECT whose named outputs are actual child-column values, not a runtime argument.
// The wrapper accepts primitive typed values and owns its SECURITY DEFINER settings and execution grants.
type RowSecurityLockInput struct {
	Table, Rows string
}

type rowSecurityLockTable struct {
	name       string
	order      []string
	rank       int
	candidates []string
	reaches    []string
}

// RowSecurityLockBodySQL renders a lock-only PL/pgSQL body for a fixed RETURNS void wrapper.
// It combines all inputs before ordering source rows, and takes no required-parent-only stamp locks.
// Each statement runs only where an input can name a row of its source, since one that finds no row still locks the
// whole table. The guards read the inputs alone.
// Call it after composing the registry, outside runtime writes; it neither creates a SQL type nor renders grants.
func RowSecurityLockBodySQL(classes RowSecurityList, inputs []RowSecurityLockInput) (string, error) {
	return rowSecurityLockBody(classes, inputs, true)
}

func rowSecurityLockBody(classes RowSecurityList, inputs []RowSecurityLockInput, guarded bool) (string, error) {
	var tables []rowSecurityLockTable
	var sessions, sessionReaches []string
	for index, input := range inputs {
		input.Rows = strings.TrimSuffix(strings.TrimSpace(input.Rows), ";")
		sources, err := RowSecurityInsertSources(classes, input.Table)
		if err != nil {
			return "", fmt.Errorf("row security: lock input %d (%s): %w", index, input.Table, err)
		}
		columns, err := rowSecurityLockInputColumns(input.Rows)
		if err != nil {
			return "", fmt.Errorf("row security: lock input %d (%s): %w", index, input.Table, err)
		}
		require := func(expression string) error {
			read, err := columnsRead(expression, "t")
			if err != nil {
				return err
			}
			for _, column := range read {
				if !slices.Contains(columns, column) {
					return fmt.Errorf("Rows does not expose required child column %s", column)
				}
			}
			return nil
		}
		reaching := func(conditions []string) string {
			return "select from (\n" + input.Rows + "\n) t where " + strings.Join(conditions, " or ")
		}
		reached := map[int][]string{}
		for _, source := range sources {
			if err := require(source.When + " and " + source.On); err != nil {
				return "", fmt.Errorf("row security: lock input %d (%s), source %s: %w", index, input.Table, source.Table, err)
			}
			at := slices.IndexFunc(tables, func(table rowSecurityLockTable) bool { return table.name == source.Table })
			if at < 0 {
				for _, table := range tables {
					if table.rank == source.LockOrder {
						return "", fmt.Errorf("row security: lock sources %s and %s share LockOrder %d", table.name, source.Table, source.LockOrder)
					}
				}
				tables = append(tables, rowSecurityLockTable{name: source.Table, order: source.KeyColumns, rank: source.LockOrder})
				at = len(tables) - 1
			}
			order := make([]string, len(source.KeyColumns))
			for index, column := range source.KeyColumns {
				order[index] = "p." + pgx.Identifier{column}.Sanitize()
			}
			candidate := "select " + strings.Join(order, ", ") + " from (\n" + input.Rows + "\n) t join " +
				pgx.Identifier{"public", source.Table}.Sanitize() + " p on (" + source.On + ") where (" + source.When + ")"
			if !slices.Contains(tables[at].candidates, candidate) {
				tables[at].candidates = append(tables[at].candidates, candidate)
			}
			condition, err := rowSecurityLockReach(source.When, source.On)
			if err != nil {
				return "", fmt.Errorf("row security: lock input %d (%s), source %s: %w", index, input.Table, source.Table, err)
			}
			if !slices.Contains(reached[at], condition) {
				reached[at] = append(reached[at], condition)
			}
		}
		for at, conditions := range reached {
			tables[at].reaches = append(tables[at].reaches, reaching(conditions))
		}
		plan, err := classes.stampSessionPlan(input.Table)
		if err != nil {
			return "", fmt.Errorf("row security: lock input %d (%s) sessions: %w", index, input.Table, err)
		}
		var named []string
		for _, session := range plan {
			if !classes.sourceLock(session.Source, classes.stampGuardsParent(input.Table)).orders {
				continue
			}
			if err := require(session.Named + " and (" + session.Session + ") is not null"); err != nil {
				return "", fmt.Errorf("row security: lock input %d (%s) session: %w", index, input.Table, err)
			}
			candidate := "select (" + session.Session + ")::text as id from (\n" + input.Rows + "\n) t where " + session.Named
			if !slices.Contains(sessions, candidate) {
				sessions = append(sessions, candidate)
			}
			condition, _, err := splitStampSource(session.Named)
			if err != nil {
				return "", fmt.Errorf("row security: lock input %d (%s) session: %w", index, input.Table, err)
			}
			if condition = "(" + condition + ")"; !slices.Contains(named, condition) {
				named = append(named, condition)
			}
		}
		if len(named) != 0 {
			sessionReaches = append(sessionReaches, reaching(named))
		}
	}
	slices.SortFunc(tables, func(a, b rowSecurityLockTable) int { return cmp.Compare(a.rank, b.rank) })
	var body strings.Builder
	if len(sessions) != 0 {
		body.WriteString("declare\n  lock_input_session_id text;\n")
	}
	body.WriteString("begin\n")
	lock := func(reaches []string, statement string) {
		if guarded {
			statement = "  if exists (\n" + strings.Join(reaches, "\nunion all\n") + "\n  ) then\n" + statement + "  end if;\n"
		}
		body.WriteString(statement)
	}
	if len(sessions) != 0 {
		lock(sessionReaches, fmt.Sprintf(`  for lock_input_session_id in
    select distinct named.id from (
%s
    ) named where named.id is not null order by named.id
  loop
    perform 1 from public.agent_sessions named where named.id = lock_input_session_id for key share;
    if not found then
      perform pg_advisory_xact_lock_shared(%d, hashtext(lock_input_session_id));
    end if;
  end loop;
`, strings.Join(sessions, "\nunion all\n"), SessionLockNamespace))
	}
	for _, table := range tables {
		order := make([]string, len(table.order))
		keys := make([]string, len(table.order))
		for index, column := range table.order {
			order[index] = "p." + pgx.Identifier{column}.Sanitize()
			keys[index] = pgx.Identifier{column}.Sanitize()
		}
		lock(table.reaches, fmt.Sprintf(`  perform 1 from %s p
  join (
    select distinct %s from (
%s
    ) candidates
  ) lock_input_keys using (%s)
  order by %s
  for key share of p;
`, pgx.Identifier{"public", table.name}.Sanitize(), strings.Join(keys, ", "), strings.Join(table.candidates, "\nunion all\n"), strings.Join(keys, ", "), strings.Join(order, ", ")))
	}
	if len(tables) == 0 && len(sessions) == 0 {
		body.WriteString("  null;\n")
	}
	body.WriteString("end;\n")
	return body.String(), nil
}

// rowSecurityLockReach is the condition on an input row t without which when and on join it to no row p. It leaves out
// what of on it cannot decide from t, so it never excludes a row that they join.
func rowSecurityLockReach(when, on string) (string, error) {
	tree, err := pgquery.Parse("select where " + on)
	if err != nil {
		return "", fmt.Errorf("read the source condition %q: %w", on, err)
	}
	conditions := []string{when}
	var read func(*pg_query.Node)
	read = func(node *pg_query.Node) {
		if all := node.GetBoolExpr(); all.GetBoolop() == pg_query.BoolExprType_AND_EXPR {
			for _, part := range all.GetArgs() {
				read(part)
			}
			return
		}
		equal := node.GetAExpr()
		if equal.GetKind() != pg_query.A_Expr_Kind_AEXPR_OP || len(equal.GetName()) != 1 || equal.GetName()[0].GetString_().GetSval() != "=" {
			return
		}
		for _, side := range []*pg_query.Node{equal.GetLexpr(), equal.GetRexpr()} {
			if fields := side.GetColumnRef().GetFields(); len(fields) == 2 && fields[0].GetString_().GetSval() == "t" {
				conditions = append(conditions, "t."+fields[1].GetString_().GetSval()+" is not null")
			}
		}
	}
	read(tree.GetStmts()[0].GetStmt().GetSelectStmt().GetWhereClause())
	if conditions[0] == "true" && len(conditions) > 1 {
		conditions = conditions[1:]
	}
	return "(" + strings.Join(conditions, " and ") + ")", nil
}

func rowSecurityLockInputColumns(rows string) ([]string, error) {
	tree, err := pgquery.Parse(rows)
	if err != nil {
		return nil, fmt.Errorf("invalid Rows SELECT: %w", err)
	}
	if len(tree.GetStmts()) != 1 || tree.GetStmts()[0].GetStmt().GetSelectStmt() == nil {
		return nil, fmt.Errorf("Rows must contain exactly one SELECT")
	}
	var invalid bool
	var inspect func(protoreflect.Message)
	inspect = func(message protoreflect.Message) {
		switch node := message.Interface().(type) {
		case *pg_query.InsertStmt, *pg_query.UpdateStmt, *pg_query.DeleteStmt, *pg_query.MergeStmt:
			invalid = true
		case *pg_query.SelectStmt:
			invalid = invalid || node.GetIntoClause() != nil || len(node.GetLockingClause()) != 0
		}
		message.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
			if field.IsList() && field.Kind() == protoreflect.MessageKind {
				list := value.List()
				for index := range list.Len() {
					inspect(list.Get(index).Message())
				}
			} else if field.Kind() == protoreflect.MessageKind && !field.IsMap() {
				inspect(value.Message())
			}
			return true
		})
	}
	inspect(tree.ProtoReflect())
	if invalid {
		return nil, fmt.Errorf("Rows must be a read-only SELECT without row locks")
	}
	return rowSecurityLockSelectColumns(tree.GetStmts()[0].GetStmt().GetSelectStmt(), true)
}

func rowSecurityLockSelectColumns(statement *pg_query.SelectStmt, named bool) ([]string, error) {
	if statement.GetLarg() != nil {
		columns, err := rowSecurityLockSelectColumns(statement.GetLarg(), named)
		if err != nil {
			return nil, err
		}
		right, err := rowSecurityLockSelectColumns(statement.GetRarg(), false)
		if err != nil {
			return nil, err
		}
		if len(columns) != len(right) {
			return nil, fmt.Errorf("Rows set-operation arms expose different column counts")
		}
		return columns, nil
	}
	var columns []string
	for _, node := range statement.GetTargetList() {
		target := node.GetResTarget()
		name := target.GetName()
		if ref := target.GetVal().GetColumnRef(); ref != nil {
			fields := ref.GetFields()
			if len(fields) == 0 || fields[len(fields)-1].GetString_() == nil {
				return nil, fmt.Errorf("Rows must expose named child columns, not a whole row")
			}
			if name == "" {
				name = fields[len(fields)-1].GetString_().GetSval()
			}
		}
		if name == "" && named {
			return nil, fmt.Errorf("Rows expression must have a child-column alias")
		}
		if named && slices.Contains(columns, name) {
			return nil, fmt.Errorf("Rows exposes child column %s more than once", name)
		}
		columns = append(columns, name)
	}
	return columns, nil
}
