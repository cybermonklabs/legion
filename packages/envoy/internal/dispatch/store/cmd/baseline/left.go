package main

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/proto"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

var (
	callable  = []pg_query.ObjectType{pg_query.ObjectType_OBJECT_FUNCTION, pg_query.ObjectType_OBJECT_PROCEDURE, pg_query.ObjectType_OBJECT_ROUTINE}
	revocable = append([]pg_query.ObjectType{pg_query.ObjectType_OBJECT_TABLE, pg_query.ObjectType_OBJECT_SEQUENCE}, callable...)
)

var isLeft = `select case when $1 then exists (select from pg_class c join pg_namespace n on n.oid = c.relnamespace
			where c.relname = $2 and c.relkind in ('r', 'p', 'v', 'm', 'f', 'S') and ` + userSchema("n.nspname") + `)
		else exists (select from pg_proc p join pg_namespace n on n.oid = p.pronamespace
			where p.proname = $2 and ` + userSchema("n.nspname") + ` and ($3 or $4::text[] = array(
				select coalesce(e.typname || '[]', t.typname)::text from unnest(p.proargtypes::oid[]) with ordinality a (type, place)
					join pg_type t on t.oid = a.type left join pg_type e on e.typarray = t.oid order by a.place))) end`

// leftOf names each table, sequence and function that revoke names and that the database
// databaseURL names still holds after the files later, except an object for which held, the
// statements of the new baseline, makes the same REVOKE. It follows a DROP and a new name outside a
// DO block, and finds an object in another schema by its name. It does not know the new name that a
// block gave to an object, or that a file gave to the type of an argument, and it answers nothing
// for a REVOKE on a type, on a schema or on all objects of a schema.
func leftOf(ctx context.Context, databaseURL, revoke string, later []pgmigrate.Migration, held []string) ([]string, error) {
	const declared = "the declared REVOKE"
	repeated := map[string]bool{}
	for _, statement := range held {
		if grant := rightOf(statement); grant != nil && !grant.IsGrant {
			for _, object := range grant.Objects {
				text, err := revokeOn(grant, object)
				if err != nil {
					return nil, err
				}
				repeated[text] = true
			}
		}
	}
	source := append([]pgmigrate.Migration{{Name: declared, SQL: revoke}}, later...)
	kept, taken, _, err := followRevokes(source, math.MaxInt, nil, func(statement *pg_query.Node) bool {
		grant := statement.GetGrantStmt()
		return grant.Targtype == pg_query.GrantTargetType_ACL_TARGET_OBJECT && slices.Contains(revocable, grant.Objtype)
	})
	if err != nil {
		return nil, err
	}
	conn, err := testdb.Connect(ctx, urlFlag, databaseURL)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close(ctx) }()
	var left []string
	for _, followed := range kept {
		if taken[followed].file != declared {
			continue
		}
		for _, object := range followed.GetGrantStmt().Objects {
			text, err := revokeOn(followed.GetGrantStmt(), object)
			if err != nil {
				return nil, err
			}
			if repeated[text] {
				continue
			}
			name, types, ofAnyTypes := objectOf(object)
			bare := []string{}
			for _, named := range types {
				if named != "()" {
					bare = append(bare, named[strings.LastIndex(named, ".")+1:])
				}
			}
			var stands bool
			if err := conn.QueryRow(ctx, isLeft, object.GetRangeVar() != nil, bareName(object), ofAnyTypes, bare).Scan(&stands); err != nil {
				return nil, fmt.Errorf("look for %s: %w", name, err)
			}
			if stands && !slices.Contains(left, name) {
				left = append(left, name)
			}
		}
	}
	return left, nil
}

func revokeOn(revoke *pg_query.GrantStmt, object *pg_query.Node) (string, error) {
	alone := proto.Clone(revoke).(*pg_query.GrantStmt)
	alone.Objects = []*pg_query.Node{object}
	text, err := pgquery.Deparse(&pg_query.ParseResult{Stmts: []*pg_query.RawStmt{{Stmt: &pg_query.Node{Node: &pg_query.Node_GrantStmt{GrantStmt: alone}}}}})
	if err != nil {
		return "", fmt.Errorf("write a revoke again: %w", err)
	}
	return text, nil
}

func namesLeftOf(list, from string, left []string, revoke string) string {
	return fmt.Sprintf("the list %s holds a REVOKE of %s, so the new baseline does not repeat it, and these objects that it names are left: %s. The REVOKE is: %s. A migration must take the same right from each of them again. This line is for the reviewer of a cut. If you make a cut, find that migration, and write this line and the name of the migration into %s before you commit, because the commit takes that text",
		list, from, strings.Join(left, ", "), strings.Join(strings.Fields(revoke), " "), readsFile)
}
