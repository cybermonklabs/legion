//go:build testhooks

package store

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

type contentPolicyProbe struct {
	table, authorized, hidden string
}

func requireContentPolicyRows(t *testing.T, database *Store, required map[string]bool) {
	t.Helper()
	probes := seedContentPolicyProbes(t, database, required)
	for _, probe := range probes {
		t.Run("effective-RLS/"+probe.table, func(t *testing.T) {
			ctx := t.Context()
			conn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig.Copy())
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close(context.Background())
			if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
				ownerWant := []string{"authorized", "hidden"}
				if probe.hidden == "" {
					ownerWant = []string{"authorized"}
				}
				if _, err := readContentPolicyProbe(ctx, tx, probe, ownerWant); err != nil {
					return fmt.Errorf("owner marker control: %w", err)
				}
				var neverInstalled bool
				if err := tx.QueryRow(ctx, `select
					current_setting('dispatch.viewer_sees', true) is null and
					current_setting('dispatch.viewer_person', true) is null and
					current_setting('dispatch.viewer_session', true) is null and
					current_setting('dispatch.viewer_project', true) is null and
					current_setting('dispatch.viewer_open', true) is null`).Scan(&neverInstalled); err != nil {
					return err
				}
				if !neverInstalled {
					return fmt.Errorf("%s unset-viewer probe requires a fresh session with no viewer settings", probe.table)
				}
				if _, err := tx.Exec(ctx, `set local role dispatch_app`); err != nil {
					return err
				}
				if _, err := readContentPolicyProbe(ctx, tx, probe, nil); err != nil {
					return fmt.Errorf("unset viewer: %w", err)
				}
				viewer := Viewer{Person: "carol", Sees: []string{"SEEDA"}}
				if probe.table == "route_roster" {
					viewer.Open = true
				}
				if err := SetViewer(ctx, tx, viewer); err != nil {
					return err
				}
				if _, err := readContentPolicyProbe(ctx, tx, probe, []string{"authorized"}); err != nil {
					return fmt.Errorf("authorized viewer: %w", err)
				}
				switch probe.table {
				case "user_agent_pin", "user_agent_read", "user_agent_reply_read", "user_agent_state", "user_agents", "search_records", "search_opened_hits":
					viewer.Sees = []string{"SEEDA", "SEEDB"}
					if err := SetViewer(ctx, tx, viewer); err != nil {
						return err
					}
					if _, err := readContentPolicyProbe(ctx, tx, probe, []string{"authorized"}); err != nil {
						return fmt.Errorf("same grants retain caller ownership: %w", err)
					}
					viewer.Person = "dave"
					if err := SetViewer(ctx, tx, viewer); err != nil {
						return err
					}
					if _, err := readContentPolicyProbe(ctx, tx, probe, []string{"hidden"}); err != nil {
						return fmt.Errorf("other caller positive control: %w", err)
					}
				case "route_roster":
					if err := SetViewer(ctx, tx, Viewer{Person: "dave", Sees: []string{"SEEDA", "SEEDB"}}); err != nil {
						return err
					}
					if _, err := readContentPolicyProbe(ctx, tx, probe, nil); err != nil {
						return fmt.Errorf("restricted singleton reader: %w", err)
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func readContentPolicyProbe(ctx context.Context, tx pgx.Tx, probe contentPolicyProbe, want []string) ([]string, error) {
	var got []string
	statement := `select coalesce(array_agg(marker.name order by marker.name), '{}')
		from ` + pgx.Identifier{"public", probe.table}.Sanitize() + ` t
		join (values ('authorized', $1::jsonb), ('hidden', nullif($2, '')::jsonb)) marker(name, data)
			on to_jsonb(t) = marker.data`
	if err := tx.QueryRow(ctx, statement, probe.authorized, probe.hidden).Scan(&got); err != nil {
		return nil, err
	}
	if !slices.Equal(got, want) {
		return got, fmt.Errorf("%s reads markers %v, want %v", probe.table, got, want)
	}
	return got, nil
}

func seedContentPolicyProbes(t *testing.T, database *Store, required map[string]bool) []contentPolicyProbe {
	t.Helper()
	ctx := t.Context()
	seedContentProjects(t, database)
	contentExec(t, database, `insert into issues (key, project_key, number, title, rank, created_by) values
		('KEYCASE-3', 'SEEDA', 3, 'authorized link target', '00000000000000000003', '{"kind":"user","id":"carol"}'),
		('KEYCASE-4', 'SEEDB', 4, 'hidden link target', '00000000000000000004', '{"kind":"user","id":"dave"}')`)
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	tables, err := seedTables(ctx, conn.Conn())
	if err != nil {
		t.Fatal(err)
	}
	var allocated []string
	for _, name := range slices.Sorted(maps.Keys(required)) {
		entry, found := RowSecurityClasses[name]
		if !found {
			t.Fatalf("allocated content relation %s has no canonical class for its row probe", name)
		}
		if entry.Class != RowSecurityServer && entry.Keyed() {
			if entry.Unkeyed {
				t.Fatalf("allocated content relation %s is unkeyed; its row probe cannot be omitted", name)
			}
			allocated = append(allocated, name)
		}
	}
	needed := map[string]*seedTable{}
	var add func(string)
	add = func(name string) {
		if needed[name] != nil {
			return
		}
		if tables[name] == nil {
			t.Fatalf("content policy source fixture %s is absent from the migrated catalog", name)
		}
		table := *tables[name]
		table.columns = slices.Clone(table.columns)
		if name == "asks" || name == "comments" || name == "ask_followers" {
			table.columns = slices.DeleteFunc(table.columns, func(column seedColumn) bool { return column.name == "node_kind" || column.name == "node_address" })
		}
		needed[name] = &table
		for _, key := range table.keys {
			add(key.parent)
		}
		entry := RowSecurityClasses[name]
		for _, parent := range slices.Concat(entry.Parents, entry.Targets) {
			if !RowSecurityClasses[parent.Table].View {
				add(parent.Table)
			}
		}
	}
	parents := []string{"projects", "issues", "agent_sessions", "artifacts", "artifact_versions", "asks", "comments", "messages", "broadcasts", "definitions", "events", "going_requests", "going_runs", "going_plans", "check_results", "search_records"}
	for _, name := range append(slices.Clone(allocated), parents...) {
		add(name)
	}
	for name, table := range needed {
		entry := RowSecurityClasses[name]
		if entry.Keyed() && !entry.Unkeyed {
			_, stripped := rowSecurityStoredProtection(t, database, name)
			table.columns = slices.DeleteFunc(table.columns, func(column seedColumn) bool { return slices.Contains(stripped, column.name) })
		}
	}
	order, err := seedOrder(needed)
	if err != nil {
		t.Fatal(err)
	}
	for side := range 2 {
		for _, name := range parents {
			seedContentPolicyTable(t, ctx, conn.Conn(), needed[name], side)
		}
		for _, table := range order {
			seedContentPolicyTable(t, ctx, conn.Conn(), table, side)
		}
	}
	probes := make([]contentPolicyProbe, 0, len(allocated))
	for _, name := range allocated {
		probe := contentPolicyProbe{table: name}
		for side, marker := range []*string{&probe.authorized, &probe.hidden} {
			if name == "route_roster" && side == 1 {
				continue
			}
			statement := "select to_jsonb(t)::text from " + pgx.Identifier{"public", name}.Sanitize() + " t where " + contentPolicySeedWhere(name, side) + " order by to_jsonb(t)::text limit 1"
			if err := conn.QueryRow(ctx, statement).Scan(marker); err != nil {
				t.Fatalf("content policy %s has no %s source-consistent marker: %v", name, []string{"authorized", "hidden"}[side], err)
			}
		}
		if probe.authorized == probe.hidden {
			t.Fatalf("content policy %s uses the same row for authorized and hidden markers", name)
		}
		probes = append(probes, probe)
	}
	return probes
}

func contentPolicySeedWhere(name string, side int) string {
	project := []string{"SEEDA", "SEEDB"}[side]
	person := []string{"carol", "dave"}[side]
	entry := RowSecurityClasses[name]
	switch name {
	case "issues":
		return "t.key = " + QuoteLiteral([]string{"KEYCASE-1", "KEYCASE-2"}[side])
	case "route_roster":
		return "t.id and t.project_key is null and t.owner = 'deployment'"
	case "search_records", "search_opened_hits":
		return "t.filter_project_keys = array[" + QuoteLiteral(project) + "]::text[] and t.maker_key = " + QuoteLiteral("person:"+person)
	case "user_agent_pin", "user_agent_read", "user_agent_reply_read", "user_agent_state", "user_agents":
		return "t.project_key is null and t.owner = " + QuoteLiteral("person:"+person)
	}
	if entry.Keyed() && !entry.Unkeyed && entry.Class != RowSecurityServer {
		return "t." + pgx.Identifier{entry.KeyColumn()}.Sanitize() + " = " + QuoteLiteral(project)
	}
	return "true"
}

func seedContentPolicyTable(t *testing.T, ctx context.Context, conn *pgx.Conn, table *seedTable, side int) {
	t.Helper()
	where := contentPolicySeedWhere(table.name, side)
	var held bool
	if err := conn.QueryRow(ctx, "select exists(select from "+table.name+" t where "+where+")").Scan(&held); err != nil {
		t.Fatalf("read %s policy fixture: %v", table.name, err)
	}
	if held {
		return
	}
	rows, _ := seedEntryRows(table.name)
	row := map[string]string{}
	if len(rows) != 0 {
		maps.Copy(row, rows[0])
	}
	maps.Copy(row, contentSeedOverrides(table.name))
	project, issue, person, session := []string{"SEEDA", "SEEDB"}[side], []string{"KEYCASE-1", "KEYCASE-2"}[side], []string{"carol", "dave"}[side], []string{"catalog-session", "policy-hidden-session"}[side]
	artifact := "(select id from artifacts t where t.project_key = " + QuoteLiteral(project) + " order by id limit 1)"
	message := "(select id from messages t where t.issue_key = " + QuoteLiteral(issue) + " order by id limit 1)"
	ask := "(select id from asks t where t.issue_key = " + QuoteLiteral(issue) + " order by id limit 1)"
	replace := strings.NewReplacer("SEEDA", project, "KEYCASE-1", issue, "catalog-session", session, "carol", person,
		"(select id from artifacts order by id limit 1)", artifact,
		"(select id from messages order by id limit 1)", message,
		"(select id from comments order by id limit 1)", "(select id from comments t where t.issue_key = "+QuoteLiteral(issue)+" order by id limit 1)",
		"(select id from asks order by id limit 1)", ask,
		"(select id from artifact_versions order by id limit 1)", "(select id from artifact_versions where artifact_id = "+artifact+" order by id limit 1)",
		"(select id::text from definitions order by id limit 1)", "(select id::text from definitions where artifact_id = "+artifact+" order by id limit 1)",
		"(select ref_key from artifacts order by id limit 1)", "(select ref_key from artifacts where id = "+artifact+")")
	for column, value := range row {
		row[column] = replace.Replace(value)
	}
	for _, column := range table.columns {
		switch column.name {
		case "issue_key", "check_issue_key":
			if row[column.name] != "null" {
				row[column.name] = QuoteLiteral(issue)
			}
		}
	}
	switch table.name {
	case "issue_links":
		row["target_key"] = QuoteLiteral([]string{"KEYCASE-3", "KEYCASE-4"}[side])
	case "going_request_sources":
		row["kind"], row["item_id"] = "'issue'", QuoteLiteral(issue)
	case "going_plan_landings":
		row["effect"] = QuoteLiteral(`{"kind":"patch","item":"` + issue + `","fields":["title"],"before":{"title":"before"},"after":{"title":"after"},"sequence":1}`)
	case "artifact_versions":
		row["markdown"] = QuoteLiteral([]string{"authorized version marker", "hidden version marker"}[side])
		row["number"] = "1"
	case "ask_blocks":
		row["node_id"] = "'ask/' || " + ask + "::text || '#seed-1'"
		row["position"] = "1"
	case "document_block_texts":
		row["block_id"] = "'seed-1'"
	case "document_blocks":
		row["changed_version"] = "1"
	case "comment_blocks", "message_blocks":
		row["position"] = "1"
	case "ask_rewrites":
		row["finished_at"] = "'2026-01-02'"
	case "comment_fallback_copies":
		row["session_id"] = QuoteLiteral(session)
	case "message_deliveries":
		row["accepted_at"] = "'2026-01-02'"
		row["command_outcome_at"] = "'2026-01-02'"
	case "legion_reads":
		row["ok"] = "true"
		row["kind"] = "'read'"
	case "outbox_role_copy_expiries":
		row["event_id"] = "(select id from events t where " + contentPolicySeedWhere("events", side) + " order by id limit 1)"
		row["settled_at"] = "'2026-01-02'"
	case "document_edit_notices":
		row["editors"], row["last_editor"], row["due_at"] = "'[]'", "null", "null"
	case "embeddings":
		row["owner_id"] = QuoteLiteral(issue)
	case "session_titles":
		row["session_id"] = QuoteLiteral(session)
		row["writer_actor"] = QuoteLiteral(`{"kind":"user","id":"` + person + `","project":"` + project + `"}`)
	case "delivery_intents":
		row["post_kind"], row["post_id"] = "'message'", message
	case "near_copy_checks":
		row["issue_key"] = QuoteLiteral(issue)
		row["read_ms"] = "1"
	case "check_results":
		row["id"] = QuoteLiteral([]string{seenResult, hiddenResult}[side])
		row["check_version"] = "1"
		row["check_artifact_id"] = artifact
	case "user_issue_state", "user_ask_snooze", "user_document_reads", "user_threads", "user_agent_thread_dismissed", "user_agent_comment_thread_dismissed":
		row["login"] = QuoteLiteral(person)
	case "search_text_versions":
		row["id"], row["issue_key"] = QuoteLiteral(issue), QuoteLiteral(issue)
	case "search_records":
		row["caller_kind"], row["caller_id"] = "'user'", QuoteLiteral(person)
		row["filters"] = QuoteLiteral(`{"projects":["` + project + `"]}`)
		row["result_kinds"], row["result_ids"], row["steps"] = "'{issue}'", QuoteLiteral("{"+issue+"}"), "'[]'"
		row["embedder"], row["text_version"] = "null", "null"
	case "search_opened_hits":
		row["search_id"] = "(select id from search_records t where " + contentPolicySeedWhere("search_records", side) + " order by id limit 1)"
		row["kind"], row["item_id"] = "'issue'", QuoteLiteral(issue)
	}
	if table.name == "check_result_supersessions" {
		first, second := []string{seenResult, hiddenResult}[side], []string{seenAgain, hiddenAfterSeen}[side]
		if err := storeSecondResult(ctx, conn, project, second); err != nil {
			t.Fatal(err)
		}
		row["later_result_id"], row["earlier_result_id"] = QuoteLiteral(second), QuoteLiteral(first)
	}
	parents := map[string][][]string{}
	for _, key := range table.keys {
		if key.parent == table.name {
			continue
		}
		columns := make([]string, len(key.parentColumns))
		present := make([]string, len(key.parentColumns))
		for index, column := range key.parentColumns {
			quoted := "t." + pgx.Identifier{column}.Sanitize()
			columns[index] = quoted + "::text"
			present[index] = quoted + " is not null"
		}
		read, err := conn.Query(ctx, "select array["+strings.Join(columns, ", ")+"] from "+key.parent+" t where ("+contentPolicySeedWhere(key.parent, side)+") and "+strings.Join(present, " and ")+" order by 1 limit 1")
		if err != nil {
			t.Fatalf("read %s policy source %s: %v", table.name, key.parent, err)
		}
		parents[key.name], err = pgx.CollectRows(read, pgx.RowTo[[]string])
		if err != nil {
			t.Fatal(err)
		}
	}
	statement, args, err := seedInsert(table, row, side+1, parents)
	if err != nil {
		t.Fatalf("prepare %s policy marker %d: %v", table.name, side, err)
	}
	if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if event, owed := contentSeedEvents[table.name]; owed {
			if _, err := tx.Exec(ctx, replace.Replace(event)); err != nil {
				return fmt.Errorf("seed the event behind it: %w", err)
			}
		}
		if _, err := tx.Exec(ctx, statement, args...); err != nil {
			return err
		}
		return facts.Follow(ctx, tx)
	}); err != nil {
		t.Fatalf("seed %s policy marker %d from its source: %v", table.name, side, err)
	}
}

func TestContentPolicyProofDetectsHiddenRowsFromBroadenedPolicy(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	facts.LoadHandWrittenRows(t, database.Pool)
	probes := seedContentPolicyProbes(t, database, map[string]bool{"messages": true})
	probe := probes[0]
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := readContentPolicyProbe(ctx, tx, probe, []string{"authorized", "hidden"}); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `set local role dispatch_app`); err != nil {
		t.Fatal(err)
	}
	if err := SetViewer(ctx, tx, Viewer{Person: "carol", Sees: []string{"SEEDA"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := readContentPolicyProbe(ctx, tx, probe, []string{"authorized"}); err != nil {
		t.Fatalf("unmodified policy positive and hidden controls: %v", err)
	}
	if _, err := tx.Exec(ctx, `reset role; alter policy dispatch_row_security on public.messages using (true); set local role dispatch_app`); err != nil {
		t.Fatal(err)
	}
	got, err := readContentPolicyProbe(ctx, tx, probe, []string{"authorized"})
	if err == nil || !slices.Equal(got, []string{"authorized", "hidden"}) {
		t.Fatalf("broadened policy returned markers %v with proof error %v, want both markers and a detected mismatch", got, err)
	}
}
