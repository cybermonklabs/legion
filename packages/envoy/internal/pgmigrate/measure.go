package pgmigrate

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"
	pg_query "github.com/pganalyze/pg_query_go/v6"
)

// OnText, where set, runs a transactional file's statements in place of the one Exec of its text.
var OnText func(ctx context.Context, conn *pgx.Conn, migration Migration) error

// Part is one statement of a file as PostgreSQL's parser cuts it.
type Part struct {
	Kind, Sub, SQL string
	// Text is SQL from its first word on, and Offset is where that word stands in the file.
	Text   string
	Offset int
}

// Parts cuts sql with PostgreSQL's own parser and names the kind of each statement.
func Parts(sql string) ([]Part, error) {
	tree, err := parseTree(sql)
	if err != nil {
		return nil, err
	}
	parts := make([]Part, 0, len(tree.Stmts))
	for _, raw := range tree.Stmts {
		from := int(raw.StmtLocation)
		to := len(sql)
		if raw.StmtLen > 0 {
			to = from + int(raw.StmtLen)
		}
		text := sql[from:to]
		kind, sub := kindOf(raw.Stmt)
		lead := leading(text)
		parts = append(parts, Part{Kind: kind, Sub: sub, SQL: text, Text: text[lead:], Offset: from + lead})
	}
	return parts, nil
}

func leading(text string) int {
	at := 0
	for {
		trimmed := strings.TrimLeft(text[at:], " \t\r\n")
		at = len(text) - len(trimmed)
		if !strings.HasPrefix(trimmed, "--") {
			return at
		}
		end := strings.IndexByte(trimmed, '\n')
		if end < 0 {
			return at
		}
		at += end
	}
}

func kindOf(node *pg_query.Node) (kind, sub string) {
	switch n := node.Node.(type) {
	case *pg_query.Node_CreateStmt:
		return "create table", "create table"
	case *pg_query.Node_IndexStmt:
		if n.IndexStmt.Unique {
			return "create index", "unique, " + n.IndexStmt.AccessMethod
		}
		return "create index", n.IndexStmt.AccessMethod
	case *pg_query.Node_CreateFunctionStmt:
		return "function", "create function"
	case *pg_query.Node_CreateTrigStmt:
		if n.CreateTrigStmt.Isconstraint {
			return "trigger", "create constraint trigger"
		}
		return "trigger", "create trigger"
	case *pg_query.Node_CreatePolicyStmt:
		return "policy", "create policy"
	case *pg_query.Node_GrantStmt:
		verb := "revoke"
		if n.GrantStmt.IsGrant {
			verb = "grant"
		}
		if n.GrantStmt.Targtype == pg_query.GrantTargetType_ACL_TARGET_ALL_IN_SCHEMA {
			return "grant and revoke", verb + " on all in schema"
		}
		for _, p := range n.GrantStmt.Privileges {
			if len(p.GetAccessPriv().GetCols()) > 0 {
				return "grant and revoke", verb + " on columns"
			}
		}
		return "grant and revoke", verb + " on " + strings.ToLower(strings.TrimPrefix(n.GrantStmt.Objtype.String(), "OBJECT_"))
	case *pg_query.Node_AlterDefaultPrivilegesStmt:
		return "grant and revoke", "alter default privileges"
	case *pg_query.Node_GrantRoleStmt:
		return "grant and revoke", "grant role"
	case *pg_query.Node_InsertStmt:
		return "data", "insert"
	case *pg_query.Node_UpdateStmt:
		return "recomputing update", "update"
	case *pg_query.Node_SelectStmt:
		if strings.Contains(n.SelectStmt.String(), "setval") {
			return "data", "setval"
		}
		return "the rest", "select"
	case *pg_query.Node_AlterTableStmt:
		for _, c := range n.AlterTableStmt.Cmds {
			cmd := c.GetAlterTableCmd()
			name := strings.TrimPrefix(cmd.Subtype.String(), "AT_")
			switch {
			case cmd.Subtype == pg_query.AlterTableType_AT_AddConstraint:
				return "constraint", strings.ToLower(strings.TrimPrefix(cmd.Def.GetConstraint().Contype.String(), "CONSTR_"))
			case cmd.Subtype == pg_query.AlterTableType_AT_ValidateConstraint:
				return "constraint", "validate"
			case strings.Contains(name, "Trig"):
				return "trigger", "alter table " + name
			case strings.Contains(name, "RowSecurity"):
				return "policy", "alter table " + name
			default:
				return "the rest", "alter table " + name
			}
		}
	}
	name := node.ProtoReflect().WhichOneof(node.ProtoReflect().Descriptor().Oneofs().Get(0)).Name()
	return "the rest", string(name)
}
