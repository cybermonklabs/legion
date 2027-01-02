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

var isLeft = `select case $1
		when '` + aRelation + `' then exists (select from pg_class c join pg_namespace n on n.oid = c.relnamespace
			where c.relname = $2 and c.relkind in ('r', 'p', 'v', 'm', 'f', 'S') and ` + userSchema("n.nspname") + `)
		when '` + aType + `' then exists (select from pg_type t join pg_namespace n on n.oid = t.typnamespace
			where t.typname = $2 and ` + userSchema("n.nspname") + `)
		when '` + aSchema + `' then exists (select from pg_namespace where nspname = $2)
		else exists (select from pg_proc p join pg_namespace n on n.oid = p.pronamespace
			where p.proname = $2 and ` + userSchema("n.nspname") + ` and ($3 or cardinality($4::text[]) = p.pronargs and not exists (
				select from unnest(p.proargtypes::oid[], $4::text[]) a (type, named)
					join pg_type t on t.oid = a.type left join pg_type e on e.typarray = t.oid
					where right(a.named, length('` + ofAColumn + `')) <> '` + ofAColumn + `' and a.named not in (t.typname, coalesce(e.typname || '[]', t.typname))))) end`

func isRevoke(statement string) bool {
	return strings.HasPrefix(strings.ToUpper(statement), "REVOKE")
}

func namesObjects(grant *pg_query.GrantStmt) bool {
	return grant.GetTargtype() == pg_query.GrantTargetType_ACL_TARGET_OBJECT && kindsWithRights[grant.GetObjtype()] != ""
}

func lineForTheReviewer(ctx context.Context, databaseURL, list, from, revoke string, later []pgmigrate.Migration, held []string) (string, error) {
	what := "The command did not look for what such a REVOKE names, so it cannot say what is left. Find it in the migrations"
	if namesObjects(rightOf(revoke)) {
		left, err := leftOf(ctx, databaseURL, revoke, later, held)
		if err != nil || len(left) == 0 {
			return "", err
		}
		what = "These objects that it names are left: " + strings.Join(left, ", ")
	} else if slices.Contains(held, revoke) {
		return "", nil
	}
	return fmt.Sprintf("the list %s holds a REVOKE of %s, so the new baseline does not repeat it. %s. The REVOKE is: %s. A migration must take the same right again from each object that is left. This line is for the reviewer of a cut. If you make a cut, find that migration, and write this line and the name of the migration into %s before you commit, because the commit takes that text",
		list, from, what, strings.Join(strings.Fields(revoke), " "), readsFile), nil
}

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
	kept, taken, _, err := followRevokes(source, math.MaxInt, nil, func(statement *pg_query.Node) bool { return namesObjects(statement.GetGrantStmt()) })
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
			if len(types) > 0 {
				types = types[:len(types)-1]
				if !ofAnyTypes {
					name += "(" + strings.Join(types, ", ") + ")"
				}
			}
			for _, named := range types {
				bare = append(bare, named[strings.LastIndex(named, ".")+1:])
			}
			var stands bool
			if err := conn.QueryRow(ctx, isLeft, kindsWithRights[followed.GetGrantStmt().Objtype], bareName(object), ofAnyTypes, bare).Scan(&stands); err != nil {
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
