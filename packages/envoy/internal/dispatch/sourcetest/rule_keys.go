package sourcetest

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
)

type catalogQueryer interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

// RuleKeys reads the walk's primary keys and the base viewer policy's row inputs. A lookup
// mirrors those row inputs; a derived key is followed through its own source, not read from a
// plan's list. The four tables without a primary key use section 6's cursor expressions.
func RuleKeys(t testing.TB, q catalogQueryer) (walk, inputs map[string]map[string]bool) {
	t.Helper()
	read := func(sql string) map[string]map[string]bool {
		rows, err := q.Query(context.Background(), sql)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		out := map[string]map[string]bool{}
		for rows.Next() {
			var table, column string
			if err := rows.Scan(&table, &column); err != nil {
				t.Fatal(err)
			}
			if out[table] == nil {
				out[table] = map[string]bool{}
			}
			out[table][column] = true
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}
	walk = read(`select c.relname::text,a.attname::text from pg_index x join pg_class c on c.oid=x.indrelid cross join lateral unnest(x.indkey) k(attnum) join pg_attribute a on a.attrelid=c.oid and a.attnum=k.attnum where x.indisprimary and c.relnamespace='public'::regnamespace order by 1,2`)
	inputs = read(`select distinct c.relname::text,a.attname::text from pg_policy p join pg_class c on c.oid=p.polrelid join pg_depend d on d.classid='pg_policy'::regclass and d.objid=p.oid and d.refclassid='pg_class'::regclass and d.refobjid=c.oid join pg_attribute a on a.attrelid=c.oid and a.attnum=d.refobjsubid where p.polname='viewer' and c.relnamespace='public'::regnamespace order by 1,2`)
	walk["comment_watermarks"] = map[string]bool{"issue_key": true, "artifact_id": true}
	walk["doc_ask_block_authors"] = map[string]bool{"artifact_id": true, "block_id": true}
	walk["going_events"] = map[string]bool{"request_id": true, "sequence": true}
	walk["going_request_posts"] = map[string]bool{"request_id": true, "ctid": true}
	return walk, inputs
}

// WalkUpdateProblems holds every spelled non-lookup cursor update to the two rename paths.
// Callers pass generated rename statements too, so a runtime table parameter cannot hide one.
func WalkUpdateProblems(statement Statement, class map[string]bool, walk, inputs map[string]map[string]bool) []string {
	updates, err := Updates(statement.SQL)
	if err != nil {
		return nil
	} // value fragments are held by the source assignment inventories
	var problems []string
	for _, update := range updates {
		if !class[update.Table] {
			continue
		}
		for _, column := range update.Columns {
			if !walk[update.Table][column] || inputs[update.Table][column] {
				continue
			}
			if statement.Path == "internal/dispatch/store/repo_rename_pass.go" && ((update.Table == "issue_external_links" && column == "url") || (update.Table == "pull_request_attribution_moves" && column == "repo")) {
				continue
			}
			problems = append(problems, statement.Site()+": unreviewed walk-key update "+update.Table+"."+column)
		}
	}
	return problems
}
