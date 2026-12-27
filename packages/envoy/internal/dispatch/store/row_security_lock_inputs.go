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
}

// RowSecurityLockBodySQL renders a lock-only PL/pgSQL body for a fixed RETURNS void wrapper.
// It combines all inputs before ordering source rows, and takes no required-parent-only stamp locks.
// Call it after composing the registry, outside runtime writes; it neither creates a SQL type nor renders grants.
func RowSecurityLockBodySQL(classes RowSecurityList, inputs []RowSecurityLockInput) (string, error) {
	var tables []rowSecurityLockTable
	var sessions []string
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
		}
		plan, err := classes.stampSessionPlan(input.Table)
		if err != nil {
			return "", fmt.Errorf("row security: lock input %d (%s) sessions: %w", index, input.Table, err)
		}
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
		}
	}
	slices.SortFunc(tables, func(a, b rowSecurityLockTable) int { return cmp.Compare(a.rank, b.rank) })
	var body strings.Builder
	if len(sessions) != 0 {
		body.WriteString("declare\n  lock_input_session_id text;\n")
	}
	body.WriteString("begin\n")
	if len(sessions) != 0 {
		fmt.Fprintf(&body, `  for lock_input_session_id in
    select distinct named.id from (
%s
    ) named where named.id is not null order by named.id
  loop
    perform 1 from public.agent_sessions named where named.id = lock_input_session_id for key share;
    if not found then
      perform pg_advisory_xact_lock_shared(%d, hashtext(lock_input_session_id));
    end if;
  end loop;
`, strings.Join(sessions, "\nunion all\n"), SessionLockNamespace)
	}
	for _, table := range tables {
		order := make([]string, len(table.order))
		keys := make([]string, len(table.order))
		for index, column := range table.order {
			order[index] = "p." + pgx.Identifier{column}.Sanitize()
			keys[index] = pgx.Identifier{column}.Sanitize()
		}
		fmt.Fprintf(&body, `  perform 1 from %s p
  join (
    select distinct %s from (
%s
    ) candidates
  ) lock_input_keys using (%s)
  order by %s
  for key share of p;
`, pgx.Identifier{"public", table.name}.Sanitize(), strings.Join(keys, ", "), strings.Join(table.candidates, "\nunion all\n"), strings.Join(keys, ", "), strings.Join(order, ", "))
	}
	if len(tables) == 0 && len(sessions) == 0 {
		body.WriteString("  null;\n")
	}
	body.WriteString("end;\n")
	return body.String(), nil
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
