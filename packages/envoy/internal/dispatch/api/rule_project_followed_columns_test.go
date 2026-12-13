package api

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func testCopiedFollowedColumns(t *testing.T) {
	database := storetest.Open(t)
	reads, _ := lookupDependencies(t, database)
	columns := map[tableColumn]bool{}
	for _, input := range reads {
		for _, column := range input {
			columns[column] = true
		}
	}
	for _, column := range slices.SortedFunc(maps.Keys(columns), func(a, b tableColumn) int { return strings.Compare(a.String(), b.String()) }) {
		if column.table == "graph_nodes" {
			t.Logf("%s: graph source updates have no SQL cascade under P12; graphstore's project-fill lock is driven separately", column)
			continue
		}
		t.Run(column.String(), func(t *testing.T) {
			database := storetest.Open(t)
			prepareCopiedSource(t, database, column.table)
			clearCopiedSourceChildren(t, database, column.table)
			predicate := copiedSourcePredicate(column.table)
			if column.table == "events" && column.column == "source_rule_project" {
				copiedProjectExec(t, database.Pool, `update messages set source_project='ACME' where id=$1::uuid`, copiedFixtureMessage)
				copiedProjectExec(t, database.Pool, `update events set issue_key=null,project_key=null,artifact_id=null,type='message.created',payload=jsonb_build_object('message_id',$1::text,'session_id','fixture-session') where type='fixture'`, copiedFixtureMessage)
				predicate = `type='message.created'`
			}
			if column.table == "document_blocks" && column.column == "artifact_id" {
				copiedProjectExec(t, database.Pool, `insert into artifacts(id,issue_key,project_key,slug,name,kind,created_by) values ('00000000-0000-4000-8000-000000000043','BETA-1','BETA','other','Other','doc','{}')`)
			}
			var location string
			if err := database.Pool.QueryRow(t.Context(), "select ctid::text from public."+pgx.Identifier{column.table}.Sanitize()+" where "+predicate).Scan(&location); err != nil {
				t.Fatal(err)
			}
			isCopy := strings.HasSuffix(column.column, "rule_project")
			if isCopy {
				copiedProjectExec(t, database.Pool, "alter table public."+pgx.Identifier{column.table}.Sanitize()+" disable trigger a_rule_project_copy")
				if err := database.Pool.QueryRow(t.Context(), "update public."+pgx.Identifier{column.table}.Sanitize()+" set "+pgx.Identifier{column.column}.Sanitize()+"=null where ctid=$1::tid returning ctid::text", location).Scan(&location); err != nil {
					t.Fatal(err)
				}
				copiedProjectExec(t, database.Pool, "alter table public."+pgx.Identifier{column.table}.Sanitize()+" enable trigger a_rule_project_copy")
			}
			tx, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(t.Context())
			old := copiedProjectValue(t, tx, "select "+pgx.Identifier{column.column}.Sanitize()+"::text from public."+pgx.Identifier{column.table}.Sanitize()+" where ctid=$1::tid", location)
			assignment := copiedFollowedAssignment(column)
			newValue := copiedProjectValue(t, tx, "update public."+pgx.Identifier{column.table}.Sanitize()+" set "+assignment+" where ctid=$1::tid returning "+pgx.Identifier{column.column}.Sanitize()+"::text", location)
			if old == newValue {
				t.Fatalf("%s did not change: %q", column, old)
			}
			probe, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer probe.Rollback(t.Context())
			_, err = probe.Exec(t.Context(), "select from public."+pgx.Identifier{column.table}.Sanitize()+" where ctid=$1::tid for key share nowait", location)
			if copiedProjectSQLState(err) != "55P03" {
				t.Fatalf("%s is not held FOR UPDATE: %v", column, err)
			}
		})
	}
}

func clearCopiedSourceChildren(t *testing.T, database *store.Store, table string) {
	t.Helper()
	// A foreign-key cycle would make a cascading truncate erase the source fixture too.
	rows, err := database.Pool.Query(t.Context(), `with recursive source_parents(id) as (
		select $1::regclass::oid
		union select c.confrelid from source_parents p join pg_constraint c on c.contype='f' and c.conrelid=p.id
	), children(id) as (
		select conrelid from pg_constraint where contype='f' and confrelid=$1::regclass and conrelid<>$1::regclass
		union select c.conrelid from children p join pg_constraint c on c.contype='f' and c.confrelid=p.id where c.conrelid<>$1::regclass
	) select distinct id::regclass::text from children
		where id not in (select id from source_parents) order by 1`, "public."+table)
	if err != nil {
		t.Fatal(err)
	}
	var children []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		children = append(children, name)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(children) > 0 {
		copiedProjectExec(t, database.Pool, "truncate "+strings.Join(children, ",")+" cascade")
	}
}

func copiedFollowedAssignment(column tableColumn) string {
	name := pgx.Identifier{column.column}.Sanitize()
	if strings.HasSuffix(column.column, "rule_project") {
		return name + "='BETA'"
	}
	switch column.column {
	case "key":
		return name + "='ACME-2'"
	case "id":
		if column.table == "events" {
			return name + "=1000000"
		}
		if column.table == "workflow_nodes" {
			return name + "='renamed-step'"
		}
		return name + "='00000000-0000-4000-8000-000000000041'"
	case "project_key":
		if column.table == "events" {
			return "project_key='BETA',issue_key=null,artifact_id=null"
		}
		return name + "='BETA'"
	case "project":
		return name + "='BETA'"
	case "issue_key", "check_issue_key":
		return name + "='BETA-1'"
	case "artifact_id":
		if column.table == "asks" || column.table == "comments" {
			return "artifact_id='" + copiedFixtureArtifact + "',issue_key=null"
		}
		if column.table == "events" {
			return "artifact_id='" + copiedFixtureArtifact + "',issue_key=null,project_key=null"
		}
		return name + "='00000000-0000-4000-8000-000000000043'"
	case "ref_key":
		return "slug='renamed'"
	case "source_project":
		return name + "='BETA'"
	case "type":
		return name + "='changed'"
	case "payload":
		return name + "='{\"changed\":true}'::jsonb"
	case "node_id":
		return name + "='ACME-1/fixture#changed'"
	case "repo":
		return name + "='acme/renamed'"
	case "number":
		return name + "=2"
	case "attributes":
		return name + "='{\"issue\":\"BETA-1\"}'::jsonb"
	case "seq":
		return name + "=seq+1000000"
	case "from_kind":
		return name + "='changed-step'"
	case "from_id":
		return name + "='changed-step-id'"
	case "kind":
		return name + "='changed-kind'"
	case "to_kind":
		return name + "='value'"
	case "to_id":
		return name + "='BETA-1'"
	default:
		panic(fmt.Sprintf("no followed-column drive for %s", column))
	}
}

func testCopiedSourceLockNegativeControl(t *testing.T) {
	t.Run("pull_request_heads_issue_key_without_the_lock_trigger", func(t *testing.T) {
		database := storetest.Open(t)
		prepareCopiedSource(t, database, "pull_request_heads")
		copiedProjectExec(t, database.Pool, `alter table pull_request_heads disable trigger z_rule_project_lock`)
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(t.Context())
		copiedProjectExec(t, tx, `update pull_request_heads set issue_key='BETA-1' where repo='acme/fixture' and number=1`)
		probe, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer probe.Rollback(t.Context())
		copiedProjectExec(t, probe, `select from pull_request_heads where repo='acme/fixture' and number=1 for key share nowait`)
	})
}
