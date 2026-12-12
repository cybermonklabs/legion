package api

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func testRuleProjectProducerInputAnswers(t *testing.T, base *ruleProjectBaseline) {
	corpus := newRuleProjectCorpus(t)
	for _, private := range []string{"ACME", "BETA"} {
		t.Run(private+"_private", func(t *testing.T) {
			world := corpus.open(t)
			database := world.raw
			copiedProjectExec(t, database.Pool, `update projects set visibility=case when key=$1 then 'private' else 'public' end where key in ('ACME','BETA')`, private)
			message := world.values["producer"+private+"KeyedMessage"]
			if message == "" {
				t.Fatal("the real keyed source-message producer supplied no id")
			}
			var event int64
			if err := database.Pool.QueryRow(t.Context(), `select id from events where source_rule_project=$1 order by id limit 1`, private).Scan(&event); err != nil {
				t.Fatal(err)
			}
			rows, err := database.Pool.Query(t.Context(), `select table_name,array_agg(column_name::text order by column_name)
			from information_schema.columns where table_schema='public' and column_name in ('source_rule_project','from_source_rule_project','to_source_rule_project')
			group by table_name order by table_name`)
			if err != nil {
				t.Fatal(err)
			}
			type sourceTable struct {
				name    string
				columns []string
			}
			var tables []sourceTable
			for rows.Next() {
				var table sourceTable
				if err := rows.Scan(&table.name, &table.columns); err != nil {
					rows.Close()
					t.Fatal(err)
				}
				tables = append(tables, table)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			if len(tables) == 0 {
				t.Fatal("the catalog holds no source-project consumer")
			}
			for _, table := range tables {
				t.Run(table.name, func(t *testing.T) {
					var predicates []string
					for _, column := range table.columns {
						predicates = append(predicates, pgx.Identifier{column}.Sanitize()+"=$1")
					}
					countSQL := "select count(*) from public." + pgx.Identifier{table.name}.Sanitize() + " where " + strings.Join(predicates, " or ")
					var count int64
					if err := database.Pool.QueryRow(t.Context(), countSQL, private).Scan(&count); err != nil {
						t.Fatal(err)
					}
					if count == 0 {
						ruleProjectAttachSourceConsumer(t, database, table.name, message, event, private)
					}
					if err := database.Pool.QueryRow(t.Context(), countSQL, private).Scan(&count); err != nil {
						t.Fatal(err)
					}
					if count == 0 {
						t.Fatalf("%s has no meaningful %s source-project conjunction", table.name, private)
					}
					var fields []string
					for _, field := range base.columns[table.name] {
						fields = append(fields, pgx.Identifier{field}.Sanitize())
					}
					slices.Sort(fields)
					if len(fields) == 0 {
						t.Fatalf("%s has no base columns", table.name)
					}
					ruleProjectParityRead(t, database, base, "select "+strings.Join(fields, ",")+" from public."+pgx.Identifier{table.name}.Sanitize(), ruleProjectMixedViewers())
				})
			}
			for _, project := range []string{"ACME", "BETA"} {
				result := world.values["producer"+project+"Result"]
				if result == "" {
					t.Fatal("the real cross-project result producer supplied no id")
				}
				ruleProjectParityRead(t, database, base, `select kind,id from graph_nodes where kind='result'`, ruleProjectMixedViewers())
			}
		})
	}
}

func ruleProjectAttachSourceConsumer(t *testing.T, database *store.Store, table, message string, event int64, project string) {
	t.Helper()
	name := "public." + pgx.Identifier{table}.Sanitize()
	assignment := ""
	var args []any
	switch table {
	case "message_block_refs", "message_block_state", "message_blocks", "message_deliveries", "message_send_request_keys", "user_agent_thread_dismissed":
		assignment = "message_id=$1::uuid"
		args = []any{message}
	case "post_body_history":
		assignment = "comment_id=null,message_id=$1::uuid"
		args = []any{message}
	case "kept_delivery_expiries":
		assignment = "post_kind='message',post_id=$1::uuid"
		args = []any{message}
	case "embedding_window_states":
		assignment = "kind='message_block',owner_key='message/'||$1::text"
		args = []any{message}
	case "search_term_queue":
		assignment = "issue_key=null,artifact_id=null,kind='message',item_id=$1::uuid"
		args = []any{message}
	case "event_write_ids", "outbox_role_copy_expiries", "outbox_role_undelivered_notes", "project_access_changes":
		assignment = "event_id=$1"
		args = []any{event}
	case "refs":
		other := "ACME"
		if project == other {
			other = "BETA"
		}
		copiedProjectExec(t, database.Pool, `insert into refs(from_kind,from_id,to_kind,to_id)
			select 'message',$1,'issue',key from issues where project_key=$2 order by key limit 1 on conflict do nothing`, message, other)
		return
	default:
		t.Fatalf("the real producer supplied no %s source row for %s and no native-parent transplant applies", project, table)
	}
	tag, err := database.Pool.Exec(t.Context(), "update "+name+" set "+assignment+" where ctid=(select ctid from "+name+" order by ctid limit 1)", args...)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatal(fmt.Sprintf("attach real source to %s: rows=%d error=%v", table, tag.RowsAffected(), err))
	}
}
