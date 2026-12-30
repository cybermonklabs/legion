package main

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type frozenCopyForeignKey struct {
	table, ref string
	cols, refs []string
}

type frozenCopyIDSchema struct {
	projectCols, issueCols map[string][]string
	fks                    map[string][]frozenCopyForeignKey
	parted                 map[string]bool
	nodes                  map[string]string
}

func readFrozenCopyIDSchema(t *testing.T, ctx context.Context, pool *store.Pool) *frozenCopyIDSchema {
	t.Helper()
	s := &frozenCopyIDSchema{
		projectCols: map[string][]string{},
		issueCols:   map[string][]string{},
		fks:         map[string][]frozenCopyForeignKey{},
		parted:      map[string]bool{},
		nodes:       map[string]string{"graph_nodes": "graph_tuples", "priority_nodes": "priority_tuples", "workflow_nodes": "workflow_tuples"},
	}
	rows, err := pool.Query(ctx, `
		select c.conrelid::regclass::text, c.confrelid::regclass::text,
			array_agg(a.attname::text order by k.ord), array_agg(af.attname::text order by k.ord)
		from pg_constraint c
		cross join lateral unnest(c.conkey, c.confkey) with ordinality as k(col, fcol, ord)
		join pg_attribute a on a.attrelid = c.conrelid and a.attnum = k.col
		join pg_attribute af on af.attrelid = c.confrelid and af.attnum = k.fcol
		where c.contype = 'f' and c.connamespace = 'public'::regnamespace
		group by c.oid, c.conrelid, c.confrelid
		order by 1, 2, 3`)
	if err != nil {
		t.Fatal(err)
	}
	var f frozenCopyForeignKey
	if _, err := pgx.ForEachRow(rows, []any{&f.table, &f.ref, &f.cols, &f.refs}, func() error {
		s.fks[f.table] = append(s.fks[f.table], f)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	rows, err = pool.Query(ctx, `select c.relname::text from pg_class c where c.relnamespace = 'public'::regnamespace and c.relispartition`)
	if err != nil {
		t.Fatal(err)
	}
	parts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range parts {
		s.parted[table] = true
	}
	rows, err = pool.Query(ctx, `select table_name::text, column_name::text from information_schema.columns
		where table_schema = 'public' order by 1, 2`)
	if err != nil {
		t.Fatal(err)
	}
	present := map[string]map[string]bool{}
	var table, column string
	if _, err := pgx.ForEachRow(rows, []any{&table, &column}, func() error {
		if present[table] == nil {
			present[table] = map[string]bool{}
		}
		present[table][column] = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, owner := range []struct{ table, project, issue string }{
		{"architecture_snapshots", "project_key", ""},
		{"architecture_sources", "project_key", ""},
		{"artifacts", "project_key", "issue_key"},
		{"asks", "", "issue_key"},
		{"check_results", "", "issue_key"},
		{"check_state_pull_scope_owed", "", "issue_key"},
		{"check_state_serials", "", "issue_key"},
		{"check_state_sets", "", "issue_key"},
		{"check_states", "", "issue_key"},
		{"check_states_owed", "", "issue_key"},
		{"comment_list_marks", "", "issue_key"},
		{"comment_watermarks", "", "issue_key"},
		{"comments", "", "issue_key"},
		{"component_depends", "project_key", ""},
		{"component_facts", "project_key", ""},
		{"components", "project_key", ""},
		{"core_outage_effects", "project", ""},
		{"core_outage_items", "project", ""},
		{"definitions", "project", ""},
		{"delivery_pull_requests", "", "issue_key"},
		{"delivery_rank_issue_revisions", "", "issue_key"},
		{"delivery_rank_order_wakes", "project_key", ""},
		{"delivery_rank_project_revisions", "project_key", ""},
		{"design_gate_changes", "", "issue"},
		{"design_gate_publications", "", "issue"},
		{"design_gates", "", "issue"},
		{"embedding_issue_sources", "", "key"},
		{"embeddings", "project_key", ""},
		{"event_write_ids", "", "issue_key"},
		{"events", "project_key", "issue_key"},
		{"going_requests", "project", ""},
		{"graph_nodes", "project_key", ""},
		{"handoffs", "", "issue_key"},
		{"issue_close_requests", "", "issue_key"},
		{"issue_component_members", "project_key", "issue_key"},
		{"issue_components", "", "issue_key"},
		{"issue_external_links", "", "issue_key"},
		{"issue_facts", "project_key", "issue_key"},
		{"issue_facts_computed", "project_key", ""},
		{"issue_filings", "project_key", "issue_key"},
		{"issue_folds", "project_key", "key"},
		{"issue_last_event", "project_key", "key"},
		{"issue_links", "", "issue_key"},
		{"issue_resolved", "", "issue_key"},
		{"issue_role_holders", "", "issue_key"},
		{"issue_role_session_holders", "", "issue_key"},
		{"issue_sessions", "", "issue_key"},
		{"issue_sessions_fill", "", "issue_key"},
		{"issue_task_progress_rules", "", "issue_key"},
		{"issues", "project_key", "key"},
		{"issues_never_appended", "", "key"},
		{"legion_current", "project", "issue_key"},
		{"legion_event_cursors", "project", ""},
		{"legion_event_parts", "project", ""},
		{"legion_observations", "project", "issue_key"},
		{"legion_reads", "project", ""},
		{"legion_settings", "project", ""},
		{"meaning_vectors", "project_key", ""},
		{"meaning_vectors_default", "project_key", ""},
		{"meaning_vectors_repeat_queue", "project_key", ""},
		{"merge_bot_foreign_dequeues", "", "issue_key"},
		{"merge_bot_staging_left", "", "issue_key"},
		{"messages", "", "issue_key"},
		{"near_copy_checks", "project_key", "issue_key"},
		{"outbox_role_undelivered_notes", "", "issue_key"},
		{"person_answers", "project_key", "issue_key"},
		{"priority_members", "project_key", "issue_key"},
		{"project_access", "project_key", ""},
		{"project_controllers", "project_key", ""},
		{"project_privacy_acks", "project_key", ""},
		{"project_privacy_preparations", "project_key", ""},
		{"project_rank_orders", "project_key", ""},
		{"project_repository_ids", "project", ""},
		{"project_role_holder_marks", "project_key", ""},
		{"projects", "key", ""},
		{"pull_request_closes", "", "issue_key"},
		{"pull_request_heads", "", "issue_key"},
		{"question_owner_revisions", "", "issue_key"},
		{"question_project_revisions", "project_key", ""},
		{"related_checks", "project_key", "source_issue_key"},
		{"repo_projects", "project", ""},
		{"search_coverage_issues", "", "key"},
		{"search_items", "project_key", "issue_key"},
		{"search_term_queue", "", "issue_key"},
		{"search_term_stats", "project_key", ""},
		{"search_term_totals", "project_key", ""},
		{"search_text_versions", "project_key", "issue_key"},
		{"search_word_counts", "project_key", ""},
		{"search_word_projects", "project_key", ""},
		{"session_projects", "project_key", ""},
		{"session_reached_projects", "project_key", ""},
		{"spec_check_results", "project_key", ""},
		{"spec_check_run_reads", "project_key", ""},
		{"spec_sources", "project_key", ""},
		{"task_progress_owed", "", "issue_key"},
		{"user_issue_state", "", "issue_key"},
		{"user_threads", "project_key", "issue_key"},
		{"word_questions", "project", ""},
		{"workflow_people_waits", "", "issue_key"},
		{"workflow_run_launch_seals", "", "issue_key"},
		{"workflow_run_launches", "", "issue_key"},
		{"workflow_run_report_refusals", "", "issue_key"},
		{"workflow_run_reports", "", "issue_key"},
		{"workflow_task_attempt_inputs", "", "issue_key"},
		{"workflow_task_attempts", "", "issue_key"},
		{"workflow_task_carried_heads", "", "issue_key"},
		{"workflow_task_ci_failures", "", "issue_key"},
		{"workflow_task_defects", "", "issue_key"},
		{"workflow_task_failure_rounds", "", "issue_key"},
		{"workflow_task_github_readiness_owed", "", "issue_key"},
		{"workflow_task_import_continuations", "", "issue_key"},
		{"workflow_task_imports", "", "issue_key"},
		{"workflow_task_pull_requests", "", "issue_key"},
		{"workflow_task_slots", "", "issue_key"},
		{"workflow_task_take_requests", "", "issue_key"},
		{"workflow_task_waits", "", "issue_key"},
		{"write_suggestions", "", "source_issue_key"},
		{"writing_check_events", "project", ""},
	} {
		if !s.parted[owner.table] && present[owner.table][owner.project] {
			s.projectCols[owner.table] = append(s.projectCols[owner.table], owner.project)
		}
		if !s.parted[owner.table] && present[owner.table][owner.issue] {
			s.issueCols[owner.table] = append(s.issueCols[owner.table], owner.issue)
		}
	}
	return s
}

func frozenCopyWithTable(seen map[string]bool, table string) map[string]bool {
	out := map[string]bool{table: true}
	maps.Copy(out, seen)
	return out
}

var frozenCopyTupleNodes = map[string]string{
	"graph_tuples": "graph_nodes", "priority_tuples": "priority_nodes", "workflow_tuples": "workflow_nodes",
}

func (s *frozenCopyIDSchema) holdsPrivateRows(table string, seen map[string]bool) bool {
	if len(s.projectCols[table])+len(s.issueCols[table]) > 0 || s.nodes[table] != "" || frozenCopyTupleNodes[table] != "" {
		return true
	}
	if seen[table] {
		return false
	}
	seen = frozenCopyWithTable(seen, table)
	for _, f := range s.fks[table] {
		if f.ref != table && s.holdsPrivateRows(f.ref, seen) {
			return true
		}
	}
	return false
}

const frozenCopyIDDepth = 2

func (s *frozenCopyIDSchema) private(table, alias string, depth int, seen map[string]bool) string {
	seen = frozenCopyWithTable(seen, table)
	var privates []string
	if rule := frozenCopyPrivateWhere[table]; depth == 0 && alias == "t" && strings.TrimSpace(rule) != "" {
		privates = append(privates, "("+rule+")")
	}
	for _, col := range s.projectCols[table] {
		privates = append(privates, alias+"."+quoteIdent(col)+" = any($1::text[])")
	}
	for _, col := range s.issueCols[table] {
		c, i := alias+"."+quoteIdent(col), fmt.Sprintf("i%d", depth)
		privates = append(privates, fmt.Sprintf(`exists (select 1 from issues %[1]s where %[1]s.key = %[2]s and (%[1]s.project_key = any($1::text[])
			or exists (select 1 from graph_nodes gi where gi.kind = 'issue' and gi.id = %[1]s.key and gi.visibility = 'author')))`, i, c))
	}
	if tuples, ok := s.nodes[table]; ok {
		privates = append(privates, fmt.Sprintf("exists (select 1 from %s n where n.kind = %s.kind and n.id = %s.id and %s)",
			quoteIdent(table), alias, alias, frozenCopyPrivateNodeWhere(tuples, slices.Contains(s.projectCols[table], "project_key"))))
	}
	if nodes := frozenCopyTupleNodes[table]; nodes != "" && !seen[nodes] && depth < frozenCopyIDDepth {
		node := fmt.Sprintf("n%d", depth)
		privates = append(privates, fmt.Sprintf("exists (select 1 from %[1]s %[2]s where %[2]s.kind = %[3]s.from_kind and %[2]s.id = %[3]s.from_id and %[4]s)",
			quoteIdent(nodes), node, alias, s.private(nodes, node, depth+1, seen)))
	}
	if depth < frozenCopyIDDepth {
		for i, f := range s.fks[table] {
			if seen[f.ref] || !s.holdsPrivateRows(f.ref, nil) {
				continue
			}
			parent := fmt.Sprintf("p%d_%d", depth, i)
			on := make([]string, len(f.cols))
			for j := range f.cols {
				on[j] = fmt.Sprintf("%s.%s = %s.%s", parent, quoteIdent(f.refs[j]), alias, quoteIdent(f.cols[j]))
			}
			privates = append(privates, fmt.Sprintf("exists (select 1 from %s %s where %s and %s)",
				quoteIdent(f.ref), parent, strings.Join(on, " and "), s.private(f.ref, parent, depth+1, seen)))
		}
	}
	if len(privates) == 0 {
		return "false"
	}
	return "(" + strings.Join(privates, " or ") + ")"
}

func frozenCopyPrivateNodeWhere(tuples string, hasProjectKey bool) string {
	clauses := []string{`n.visibility = 'author'`}
	if hasProjectKey {
		clauses = append(clauses, `n.project_key = any($1::text[])`)
	}
	clauses = append(clauses, fmt.Sprintf(`exists (
			select 1 from %s p join issues i on i.key = p.to_id
			where p.from_kind = n.kind and p.from_id = n.id and p.kind = '%s' and p.to_kind = 'issue'
			  and (i.project_key = any($1::text[])
			    or exists (select 1 from graph_nodes gi where gi.kind = 'issue' and gi.id = i.key and gi.visibility = 'author')))`,
		quoteIdent(tuples), "part_of"))
	return "(" + strings.Join(clauses, " or ") + ")"
}

var frozenCopyPrivateWhere = map[string]string{
	"search_text_versions": `(t.project_key = any($1::text[]) or exists (
			select 1 from graph_nodes gn
			where gn.visibility = 'author' and (
				(t.kind in ('issue', 'comment', 'message', 'ask') and gn.kind = t.kind and gn.id = t.id)
				or (t.issue_key is not null and gn.kind = 'issue' and gn.id = t.issue_key)
			)
		))`,
	"pull_request_texts": `(
			exists (select 1 from delivery_pull_requests d join issues i on i.key = d.issue_key where d.repo = t.repo and d.number = t.number and i.project_key = any($1::text[]))
			or exists (select 1 from pull_request_heads h join issues i on i.key = h.issue_key where h.repo = t.repo and h.number = t.number and i.project_key = any($1::text[]))
		)`,
	"delivery_pull_requests": `(exists (select 1 from issues i where i.key = t.issue_key and i.project_key = any($1::text[])) or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = t.issue_key and gn.visibility = 'author'))`,
	"pull_request_heads": `(exists (select 1 from issues i where i.key = t.issue_key and i.project_key = any($1::text[])) or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = t.issue_key and gn.visibility = 'author'))`,
	"merge_bot_pull_request_claims": `(exists (select 1 from issues i where i.key = t.body_issue_key and i.project_key = any($1::text[])) or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = t.body_issue_key and gn.visibility = 'author'))`,
	"going_requests": `true`,
	"going_events": `true`,
	"going_request_sources": `true`,
	"legion_event_parts": `(t.project = any($1::text[]))`,
	"search_records": `(
			exists (select 1 from jsonb_array_elements_text(coalesce(t.filters->'projects', '[]'::jsonb)) p(key) where p.key = any($1::text[]))
			or t.filters->>'number_project' = any($1::text[])
			or (t.filters ?| array['projects', 'project_count'] and not exists (
				select 1 from generate_series(0, (select count(*) from jsonb_array_elements(coalesce(t.filters->'projects', '[]'::jsonb)))) whole(n)
				where t.filters->'project_count' = to_jsonb(whole.n)
			))
			or exists (
				select 1 from unnest(t.result_kinds, t.result_ids) as r(kind, id)
				where (r.kind = 'issue' and exists (select 1 from issues i where i.key = r.id and i.project_key = any($1::text[])))
				   or (r.kind in ('document', 'artifact') and exists (select 1 from artifacts a where a.id::text = r.id and a.project_key = any($1::text[])))
				   or (r.kind = 'comment' and exists (select 1 from comments c left join issues i on i.key = c.issue_key left join artifacts a on a.id = c.artifact_id where c.id::text = r.id and coalesce(i.project_key, a.project_key) = any($1::text[])))
				   or (r.kind = 'ask' and exists (select 1 from asks k left join issues i on i.key = k.issue_key left join artifacts a on a.id = k.artifact_id where k.id::text = r.id and coalesce(i.project_key, a.project_key) = any($1::text[])))
				   or (r.kind = 'message' and exists (select 1 from messages m join issues i on i.key = m.issue_key where m.id::text = r.id and i.project_key = any($1::text[])))
			)
		)`,
	"issues": `(t.project_key = any($1::text[]) or exists (
			select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = t.key and gn.visibility = 'author'
		))`,
	"artifacts": `(
			t.project_key = any($1::text[])
			or exists (select 1 from issues i where i.key = t.issue_key and i.project_key = any($1::text[]))
			or exists (select 1 from graph_nodes gn where gn.kind = 'artifact' and gn.id = t.ref_key and gn.visibility = 'author')
			or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = t.issue_key and gn.visibility = 'author')
		)`,
	"artifact_versions": `exists (
			select 1 from artifacts a left join issues i on i.key = a.issue_key
			where a.id = t.artifact_id and (
				coalesce(a.project_key, i.project_key) = any($1::text[])
				or exists (select 1 from graph_nodes gn where gn.kind = 'artifact' and gn.id = a.ref_key and gn.visibility = 'author')
				or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = a.issue_key and gn.visibility = 'author')
			)
		)`,
	"artifact_version_forms": `exists (
			select 1 from artifact_versions v join artifacts a on a.id = v.artifact_id left join issues i on i.key = a.issue_key
			where v.id = t.version_id and (
				coalesce(a.project_key, i.project_key) = any($1::text[])
				or exists (select 1 from graph_nodes gn where gn.kind = 'artifact' and gn.id = a.ref_key and gn.visibility = 'author')
				or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = a.issue_key and gn.visibility = 'author')
			)
		)`,
	"artifact_reviews": `exists (
			select 1 from artifacts a left join issues i on i.key = a.issue_key
			where a.id = t.artifact_id and (
				coalesce(a.project_key, i.project_key) = any($1::text[])
				or exists (select 1 from graph_nodes gn where gn.kind = 'artifact' and gn.id = a.ref_key and gn.visibility = 'author')
				or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = a.issue_key and gn.visibility = 'author')
			)
		)`,
	"document_blocks": `(
			exists (
				select 1 from artifacts a left join issues i on i.key = a.issue_key
				where a.id = t.artifact_id and (
					coalesce(a.project_key, i.project_key) = any($1::text[])
					or exists (select 1 from graph_nodes gn where gn.kind = 'artifact' and gn.id = a.ref_key and gn.visibility = 'author')
					or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = a.issue_key and gn.visibility = 'author')
				)
			)
			or exists (select 1 from graph_nodes gn where gn.kind = t.node_kind and gn.id = t.node_address and gn.visibility = 'author')
		)`,
	"document_block_texts": `exists (
			select 1 from artifacts a left join issues i on i.key = a.issue_key
			where a.id = t.artifact_id and (
				coalesce(a.project_key, i.project_key) = any($1::text[])
				or exists (select 1 from graph_nodes gn where gn.kind = 'artifact' and gn.id = a.ref_key and gn.visibility = 'author')
				or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = a.issue_key and gn.visibility = 'author')
				or exists (select 1 from graph_nodes gn where gn.kind = 'block' and gn.id = a.ref_key || '#' || t.block_id and gn.visibility = 'author')
			)
		)`,
	"comments": `(
			exists (select 1 from issues i where i.key = t.issue_key and i.project_key = any($1::text[]))
			or exists (select 1 from artifacts a where a.id = t.artifact_id and a.project_key = any($1::text[]))
			or exists (select 1 from graph_nodes gn where gn.kind = 'comment' and gn.id = t.id::text and gn.visibility = 'author')
			or exists (select 1 from graph_nodes gn where gn.kind = t.node_kind and gn.id = t.node_address and gn.visibility = 'author')
			or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = t.issue_key and gn.visibility = 'author')
		)`,
	"comment_blocks": `exists (
			select 1 from comments c left join issues i on i.key = c.issue_key left join artifacts a on a.id = c.artifact_id
			where c.id = t.comment_id and (
				coalesce(i.project_key, a.project_key) = any($1::text[])
				or exists (select 1 from graph_nodes gn where gn.kind = 'comment' and gn.id = c.id::text and gn.visibility = 'author')
				or exists (select 1 from graph_nodes gn where gn.kind = 'comment_block' and gn.id = 'comment/' || c.id::text || '#' || t.block_id and gn.visibility = 'author')
			)
		)`,
	"comment_block_texts": `exists (
			select 1 from comments c left join issues i on i.key = c.issue_key left join artifacts a on a.id = c.artifact_id
			where c.id = t.comment_id and (
				coalesce(i.project_key, a.project_key) = any($1::text[])
				or exists (select 1 from graph_nodes gn where gn.kind = 'comment' and gn.id = c.id::text and gn.visibility = 'author')
				or exists (select 1 from graph_nodes gn where gn.kind = 'comment_block' and gn.id = 'comment/' || c.id::text || '#' || t.block_id and gn.visibility = 'author')
			)
		)`,
	"comment_deliveries": `exists (
			select 1 from comments c left join issues i on i.key = c.issue_key left join artifacts a on a.id = c.artifact_id
			where c.id = t.comment_id and (
				coalesce(i.project_key, a.project_key) = any($1::text[])
				or exists (select 1 from graph_nodes gn where gn.kind = 'comment' and gn.id = c.id::text and gn.visibility = 'author')
			)
		)`,
	"asks": `(
			exists (select 1 from issues i where i.key = t.issue_key and i.project_key = any($1::text[]))
			or exists (select 1 from artifacts a where a.id = t.artifact_id and a.project_key = any($1::text[]))
			or exists (select 1 from graph_nodes gn where gn.kind = 'ask' and gn.id = t.id::text and gn.visibility = 'author')
			or exists (select 1 from graph_nodes gn where gn.kind = t.node_kind and gn.id = t.node_address and gn.visibility = 'author')
			or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = t.issue_key and gn.visibility = 'author')
		)`,
	"ask_blocks": `exists (
			select 1 from asks k left join issues i on i.key = k.issue_key left join artifacts a on a.id = k.artifact_id
			where k.id = t.ask_id and (
				coalesce(i.project_key, a.project_key) = any($1::text[])
				or exists (select 1 from graph_nodes gn where gn.kind = 'ask' and gn.id = k.id::text and gn.visibility = 'author')
				or exists (select 1 from graph_nodes gn where gn.kind = 'ask_block' and gn.id = 'ask/' || k.id::text || '#' || t.block_id and gn.visibility = 'author')
			)
		)`,
	"ask_block_texts": `exists (
			select 1 from asks k left join issues i on i.key = k.issue_key left join artifacts a on a.id = k.artifact_id
			where k.id = t.ask_id and (
				coalesce(i.project_key, a.project_key) = any($1::text[])
				or exists (select 1 from graph_nodes gn where gn.kind = 'ask' and gn.id = k.id::text and gn.visibility = 'author')
				or exists (select 1 from graph_nodes gn where gn.kind = 'ask_block' and gn.id = 'ask/' || k.id::text || '#' || t.block_id and gn.visibility = 'author')
			)
		)`,
	"messages": `(
			exists (select 1 from issues i where i.key = t.issue_key and i.project_key = any($1::text[]))
			or exists (select 1 from graph_nodes gn where gn.kind = 'message' and gn.id = t.id::text and gn.visibility = 'author')
			or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = t.issue_key and gn.visibility = 'author')
		)`,
	"message_blocks": `exists (
			select 1 from messages m left join issues i on i.key = m.issue_key
			where m.id = t.message_id and (
				i.project_key = any($1::text[])
				or exists (select 1 from graph_nodes gn where gn.kind = 'message' and gn.id = m.id::text and gn.visibility = 'author')
				or exists (select 1 from graph_nodes gn where gn.kind = 'message_block' and gn.id = 'message/' || m.id::text || '#' || t.block_id and gn.visibility = 'author')
			)
		)`,
	"message_deliveries": `exists (
			select 1 from messages m left join issues i on i.key = m.issue_key
			where m.id = t.message_id and (
				i.project_key = any($1::text[])
				or exists (select 1 from graph_nodes gn where gn.kind = 'message' and gn.id = m.id::text and gn.visibility = 'author')
			)
		)`,
	"post_body_history": `(
			exists (
				select 1 from comments c left join issues i on i.key = c.issue_key left join artifacts a on a.id = c.artifact_id
				where c.id = t.comment_id and (
					coalesce(i.project_key, a.project_key) = any($1::text[])
					or exists (select 1 from graph_nodes gn where gn.kind = 'comment' and gn.id = c.id::text and gn.visibility = 'author')
				)
			)
			or exists (
				select 1 from messages m left join issues i on i.key = m.issue_key
				where m.id = t.message_id and (
					i.project_key = any($1::text[])
					or exists (select 1 from graph_nodes gn where gn.kind = 'message' and gn.id = m.id::text and gn.visibility = 'author')
				)
			)
		)`,
	"handoffs": `(
			exists (select 1 from issues i where i.key = t.issue_key and i.project_key = any($1::text[]))
			or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = t.issue_key and gn.visibility = 'author')
		)`,
	"events": `(
			t.project_key = any($1::text[])
			or exists (select 1 from issues i where i.key = t.issue_key and i.project_key = any($1::text[]))
			or exists (select 1 from artifacts a where a.id = t.artifact_id and a.project_key = any($1::text[]))
			or exists (select 1 from issues i where i.key = t.payload->>'issue' and (
				i.project_key = any($1::text[])
				or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = i.key and gn.visibility = 'author')))
			or exists (select 1 from graph_nodes gn where gn.source_event = t.id and gn.visibility = 'author')
			or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = t.issue_key and gn.visibility = 'author')
		)`,
	"check_results": `(
			exists (select 1 from issues i where i.key in (t.issue_key, t.check_issue_key) and i.project_key = any($1::text[]))
			or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id in (t.issue_key, t.check_issue_key) and gn.visibility = 'author')
		)`,
	"check_result_retractions": `exists (
			select 1 from check_results cr join issues i on i.key = cr.issue_key
			where cr.id = t.result_id and (
				i.project_key = any($1::text[])
				or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = i.key and gn.visibility = 'author')
			)
		)`,
	"refs": `(
			(t.from_kind = 'issue' and exists (select 1 from issues i where i.key = t.from_id and i.project_key = any($1::text[])))
			or (t.to_kind = 'issue' and exists (select 1 from issues i where i.key = t.to_id and i.project_key = any($1::text[])))
			or (t.from_kind = 'artifact' and exists (select 1 from artifacts a left join issues i on i.key = a.issue_key where (a.ref_key = t.from_id or a.id::text = t.from_id) and coalesce(a.project_key, i.project_key) = any($1::text[])))
			or (t.to_kind = 'artifact' and exists (select 1 from artifacts a left join issues i on i.key = a.issue_key where (a.ref_key = t.to_id or a.id::text = t.to_id) and coalesce(a.project_key, i.project_key) = any($1::text[])))
			or (t.from_kind = 'comment' and exists (select 1 from comments c left join issues i on i.key = c.issue_key left join artifacts a on a.id = c.artifact_id where c.id::text = t.from_id and coalesce(i.project_key, a.project_key) = any($1::text[])))
			or (t.from_kind = 'ask' and exists (select 1 from asks k left join issues i on i.key = k.issue_key left join artifacts a on a.id = k.artifact_id where k.id::text = t.from_id and coalesce(i.project_key, a.project_key) = any($1::text[])))
			or (t.from_kind = 'message' and exists (select 1 from messages m left join issues i on i.key = m.issue_key where m.id::text = t.from_id and i.project_key = any($1::text[])))
			or exists (select 1 from graph_nodes gn where gn.kind = t.from_kind and gn.id = t.from_id and gn.visibility = 'author')
			or exists (select 1 from graph_nodes gn where gn.kind = t.to_kind and gn.id = t.to_id and gn.visibility = 'author')
		)`,
	"graph_nodes": `(t.project_key = any($1::text[]) or t.visibility = 'author')`,
	"embeddings": `(
			t.project_key = any($1::text[])
			or (t.kind = 'issue' and exists (select 1 from issues i where i.key = t.id and i.project_key = any($1::text[])))
			or (t.kind = 'issue' and exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = t.id and gn.visibility = 'author'))
			or exists (
				select 1 from graph_nodes gn
				where gn.visibility = 'author' and (
					(t.kind = 'document_block' and gn.kind = 'artifact' and gn.id = split_part(t.id, '#', 1))
					or (t.kind = 'document_block' and gn.kind = 'block' and gn.id = t.id)
					or (t.kind = 'comment_block' and gn.kind = 'comment' and gn.id = split_part(split_part(t.id, '#', 1), '/', 2))
					or (t.kind = 'comment_block' and gn.kind = 'comment_block' and gn.id = t.id)
					or (t.kind = 'ask_part' and gn.kind = 'ask' and gn.id = split_part(split_part(t.id, '#', 1), '/', 2))
					or (t.kind = 'message_block' and gn.kind = 'message' and gn.id = split_part(split_part(t.id, '#', 1), '/', 2))
				)
			)
		)`,
	"session_titles": `(
			exists (select 1 from session_projects sp where sp.session_id = t.session_id and sp.project_key = any($1::text[]))
			or exists (select 1 from session_reached_projects srp where srp.session_id = t.session_id and srp.project_key = any($1::text[]))
			or exists (select 1 from artifacts a left join issues i on i.key = a.issue_key where a.session_id = t.session_id and coalesce(a.project_key, i.project_key) = any($1::text[]))
			or exists (select 1 from events e left join issues i on i.key = e.issue_key left join artifacts a on a.id = e.artifact_id where e.actor->>'id' = t.session_id and coalesce(e.project_key, i.project_key, a.project_key) = any($1::text[]))
		)`,
	"write_suggestions": `(
			exists (select 1 from issues i where i.key in (t.source_issue_key, t.suggested_issue_key) and i.project_key = any($1::text[]))
			or exists (select 1 from artifacts a where a.id = t.source_artifact_id and a.project_key = any($1::text[]))
			or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id in (t.source_issue_key, t.suggested_issue_key) and gn.visibility = 'author')
			or exists (select 1 from graph_nodes gn where gn.kind = 'ask' and gn.id = t.source_ask_id::text and gn.visibility = 'author')
		)`,
	"index_upkeep_tables": `exists (select 1 from unnest($1::text[]) k (key)
			where t.table_name = 'public.' || public.meaning_vectors_partition_name(k.key)
			   or lower(coalesce(t.held::text, '')) ~ (public.meaning_vectors_partition_name(k.key) || '([^a-z0-9]|$)'))`,
}

func seedCopyRecursiveOwnership(t *testing.T, ctx context.Context, database *store.Store) {
	t.Helper()
	for _, stmt := range []string{
		`insert into projects (key, name, default_assignee, visibility) values
			('RPUB', 'Public', 'alice', 'public'), ('RPRIV', 'Private', 'alice', 'private')`,
		`insert into issues (key, project_key, number, title, status, created_by, rank) values
			('RPUB-1', 'RPUB', 1, 'Public', 'todo', '{"kind":"user","id":"alice"}', 'a'),
			('RPRIV-1', 'RPRIV', 1, 'Private', 'todo', '{"kind":"user","id":"alice"}', 'a')`,
		`insert into comments (id, issue_key, author, body) values
			('10000000-0000-4000-8000-000000000001', 'RPUB-1', '{"kind":"user","id":"alice"}', 'Author text'),
			('10000000-0000-4000-8000-000000000002', 'RPUB-1', '{"kind":"user","id":"alice"}', 'Public text'),
			('10000000-0000-4000-8000-000000000003', 'RPRIV-1', '{"kind":"user","id":"alice"}', 'Private text')`,
		`insert into comment_mentions (comment_id, target, delivery, resolved_session_id) values
			('10000000-0000-4000-8000-000000000001', 'session:wrenrecursive', 'steer', 'wrenrecursive'),
			('10000000-0000-4000-8000-000000000001', 'session:gullshared', 'steer', 'gullshared'),
			('10000000-0000-4000-8000-000000000002', 'session:gullpublic', 'steer', 'gullpublic'),
			('10000000-0000-4000-8000-000000000002', 'session:gullshared', 'steer', 'gullshared'),
			('10000000-0000-4000-8000-000000000003', 'session:ternproject', 'steer', 'ternproject')`,
		`insert into asks (id, issue_key, author, question, state, answer) values
			('20000000-0000-4000-8000-000000000001', 'RPUB-1', '{"kind":"user","id":"alice"}', 'Author question', 'answered', '{"user":"gullanswerer","at":"2026-12-01T12:00:00Z","selected":[],"text":"Answer"}'),
			('20000000-0000-4000-8000-000000000002', 'RPUB-1', '{"kind":"user","id":"alice"}', 'Public question', 'answered', '{"user":"gullanswerer","at":"2026-12-01T12:00:00Z","selected":[],"text":"Answer"}'),
			('20000000-0000-4000-8000-000000000003', 'RPRIV-1', '{"kind":"user","id":"alice"}', 'Private question', 'answered', '{"user":"ternanswerer","at":"2026-12-01T12:00:00Z","selected":[],"text":"Answer"}'),
			('20000000-0000-4000-8000-000000000004', 'RPRIV-1', '{"kind":"user","id":"alice"}', 'Shared answerer', 'answered', '{"user":"gullanswerer","at":"2026-12-01T12:00:00Z","selected":[],"text":"Answer"}')`,
		`insert into ask_followers (ask_id, session_id) values
			('20000000-0000-4000-8000-000000000001', 'wrenrecursive'),
			('20000000-0000-4000-8000-000000000002', 'gullpublic'),
			('20000000-0000-4000-8000-000000000003', 'ternproject')`,
		`insert into artifacts (id, project_key, created_by, kind, name, slug) values
			('30000000-0000-4000-8000-000000000001', 'RPUB', '{"kind":"user","id":"alice"}', 'file', 'Author file', 'authorfile'),
			('30000000-0000-4000-8000-000000000002', 'RPUB', '{"kind":"user","id":"alice"}', 'file', 'Public file', 'publicfile'),
			('30000000-0000-4000-8000-000000000003', 'RPRIV', '{"kind":"user","id":"alice"}', 'file', 'Private file', 'privatefile')`,
		`insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, created_version) values
			('30000000-0000-4000-8000-000000000001', 'wrenblock', 'wrenblock', 'issue', 'RPUB-1', 1),
			('30000000-0000-4000-8000-000000000002', 'gullblock', 'gullblock', 'issue', 'RPUB-1', 1),
			('30000000-0000-4000-8000-000000000003', 'ternblock', 'ternblock', 'issue', 'RPRIV-1', 1)`,
		`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key) values
			('comment', '10000000-0000-4000-8000-000000000001', 'comment', 'author', 'live', '{}', now(), '{"kind":"user","id":"alice"}', 0, 'RPUB'),
			('ask', '20000000-0000-4000-8000-000000000001', 'ask', 'author', 'live', '{}', now(), '{"kind":"user","id":"alice"}', 0, 'RPUB')`,
		`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
			select 'artifact', ref_key, 'artifact', 'author', 'live', '{}', now(), '{"kind":"user","id":"alice"}', 0, 'RPUB'
			from artifacts where id = '30000000-0000-4000-8000-000000000001'`,
		`insert into events (issue_key, seq, type, actor, payload, notify)
			select a.issue_key, 1000 + row_number() over (order by a.id),
				'ask.answered', jsonb_build_object('kind', 'user', 'id', a.answer->>'user'), jsonb_build_object('id', a.id::text, 'answer', a.answer), false from asks a`,
		`update graph_nodes n set source_event = e.id from events e
			where n.kind = 'ask' and n.id = e.payload->>'id' and e.type = 'ask.answered'`,
		`insert into search_records (id, searched_at, source, caller_kind, caller_id, client, words, words_cut, filters, keywords_only, page_limit, page_offset, broadened, shape, result_kinds, result_ids, steps, total_us, status, http_status, pipeline_version) values
			('40000000-0000-4000-8000-000000000001', now(), '/api/v1/search', 'user', 'ternsearch', 'gullsearchshared', 'Private words', false, '{"projects":["RPRIV"],"project_count":1}', true, 20, 0, false, 'keyword', '{}', '{}', '[]', 100, 'ok', 200, '1'),
			('40000000-0000-4000-8000-000000000002', now(), '/api/v1/search', 'user', 'gullsearch', 'gullsearchshared', 'Public words', false, '{"projects":["RPUB"],"project_count":1}', true, 20, 0, false, 'keyword', '{}', '{}', '[]', 100, 'ok', 200, '1')`,
		`insert into search_opened_hits (search_id, rank, kind, item_id) values
			('40000000-0000-4000-8000-000000000001', 1, 'issue', 'ternhit'),
			('40000000-0000-4000-8000-000000000002', 1, 'issue', 'gullhit')`,
		`insert into refs (from_kind, from_id, to_kind, to_id) values
			('comment', '10000000-0000-4000-8000-000000000001', 'session', 'wrenref'),
			('comment', '10000000-0000-4000-8000-000000000002', 'session', 'gullref')`,
		`insert into artifact_versions (id, artifact_id, number) values
			('50000000-0000-4000-8000-000000000001', '30000000-0000-4000-8000-000000000001', 1),
			('50000000-0000-4000-8000-000000000002', '30000000-0000-4000-8000-000000000002', 1)`,
		`insert into artifact_version_forms (version_id, task_run_starts) values
			('50000000-0000-4000-8000-000000000001', '{"wrenform":1}'),
			('50000000-0000-4000-8000-000000000002', '{"gullform":1}')`,
		`insert into session_titles (session_id, title, titled_at) values ('ternsession', 'Private title', now()), ('gullsession', 'Public title', now())`,
		`insert into session_projects (session_id, project_key) values ('ternsession', 'RPRIV'), ('gullsession', 'RPUB')`,
	} {
		if _, err := database.Pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("fixture: %s: %v", stmt, err)
		}
	}
}

func TestCopyPrivateRowsIncludeFrozenBaseAndCustomRules(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedCopyRecursiveOwnership(t, ctx, database)
	if _, err := database.Pool.Exec(ctx, `insert into index_upkeep_tables (table_name, first_seen_option_off, held) values
		('public.copy_oracle_private', false, jsonb_build_object('table', public.meaning_vectors_partition_name('RPRIV'))),
		('public.copy_oracle_public', false, jsonb_build_object('table', public.meaning_vectors_partition_name('RPUB')))`); err != nil {
		t.Fatal(err)
	}
	base := readFrozenCopyIDSchema(t, ctx, database.Pool)
	candidate, err := readCopyIDSchema(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := database.Pool.Query(ctx, `select c.relname::text, coalesce(array_agg(a.attname::text order by k.ord) filter (where a.attname is not null), '{}')
		from pg_class c
		left join pg_index i on i.indrelid = c.oid and i.indisprimary
		left join lateral unnest(i.indkey) with ordinality k(attnum, ord) on true
		left join pg_attribute a on a.attrelid = c.oid and a.attnum = k.attnum
		where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p') and not c.relispartition
		group by c.oid, c.relname order by c.relname`)
	if err != nil {
		t.Fatal(err)
	}
	type tableKey struct {
		name string
		cols []string
	}
	var tables []tableKey
	var key tableKey
	if _, err := pgx.ForEachRow(rows, []any{&key.name, &key.cols}, func() error {
		tables = append(tables, key)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	seeded := []string{"projects", "issues", "comments", "comment_mentions", "asks", "ask_followers", "artifacts", "block_refs", "graph_nodes", "events", "search_records", "search_opened_hits", "refs", "artifact_versions", "artifact_version_forms", "session_titles", "session_projects", "index_upkeep_tables"}
	baseSeeded := []string{"projects", "issues", "comments", "comment_mentions", "asks", "ask_followers", "artifacts", "block_refs", "graph_nodes", "events", "artifact_versions", "session_projects"}
	customSeeded := []string{"issues", "comments", "asks", "artifacts", "graph_nodes", "events", "search_records", "refs", "artifact_versions", "artifact_version_forms", "session_titles", "index_upkeep_tables"}
	var populated, empty, customPopulated, customEmpty, visited []string
	for _, table := range tables {
		rule, ok := copyRules[table.name]
		if !ok || rule.Table != copyRuleReplicate && rule.Table != copyRuleGlobal {
			continue
		}
		visited = append(visited, table.name)
		t.Run(table.name, func(t *testing.T) {
			projection, identity := "to_jsonb(t)::text", "whole-row multiset"
			if len(table.cols) > 0 {
				var columns []string
				for _, col := range table.cols {
					columns = append(columns, "t."+quoteIdent(col)+"::text")
				}
				projection, identity = "jsonb_build_array("+strings.Join(columns, ", ")+")::text", "primary key "+strings.Join(table.cols, ", ")
			}
			before := "false"
			if base.holdsPrivateRows(table.name, nil) {
				before = base.private(table.name, "t", 0, nil)
			}
			direct := "false"
			custom := strings.TrimSpace(rule.PrivateScrubWhere) != ""
			if custom {
				var err error
				direct, err = scrubWhereClause(rule)
				if err != nil {
					t.Fatal(err)
				}
			}
			selectRows := func(where string) string {
				return "select " + projection + " as row_key from " + quoteIdent(table.name) + " t where (" + where + ") and ($1::text[] is null or true)"
			}
			query := "with base_rows as materialized (" + selectRows(before) + "), candidate_rows as materialized (" + selectRows(candidate.private(table.name, "t", 0, nil)) +
				"), custom_rows as materialized (" + selectRows(direct) + ") select (select count(*) from " + quoteIdent(table.name) + "), " +
				"(select count(*) from base_rows), (select count(*) from candidate_rows), (select count(*) from custom_rows), " +
				"array(select row_key from (select row_key from base_rows except all select row_key from candidate_rows) missing order by row_key), " +
				"array(select row_key from (select row_key from custom_rows except all select row_key from candidate_rows) missing order by row_key)"
			var total, oldPrivate, newPrivate, directPrivate int64
			var missingBase, missingCustom []string
			if err := database.Pool.QueryRow(ctx, query, []string{"RPRIV"}).Scan(&total, &oldPrivate, &newPrivate, &directPrivate, &missingBase, &missingCustom); err != nil {
				t.Fatal(err)
			}
			t.Logf("identity=%s rows=%d base_private=%d candidate_private=%d custom_private=%d", identity, total, oldPrivate, newPrivate, directPrivate)
			if total > 0 {
				populated = append(populated, table.name)
			} else {
				empty = append(empty, table.name)
			}
			if custom {
				if directPrivate > 0 {
					customPopulated = append(customPopulated, table.name)
				} else {
					customEmpty = append(customEmpty, table.name)
				}
			}
			if len(missingBase) > 0 {
				t.Errorf("frozen base private rows became public: %q", missingBase)
			}
			if len(missingCustom) > 0 {
				t.Errorf("direct custom private rows became public: %q", missingCustom)
			}
			if slices.Contains(seeded, table.name) && total == 0 {
				t.Error("seeded row control is empty")
			}
			if slices.Contains(baseSeeded, table.name) && oldPrivate == 0 {
				t.Error("frozen base selected no private row from its seeded control")
			}
			if slices.Contains(customSeeded, table.name) && directPrivate == 0 {
				t.Error("direct custom rule selected no private row from its seeded control")
			}
		})
	}
	for _, table := range seeded {
		if !slices.Contains(visited, table) {
			t.Errorf("seeded table %s received no row comparison", table)
		}
	}
	t.Logf("row comparisons populated=%q empty=%q", populated, empty)
	t.Logf("custom inclusion populated=%q empty=%q", customPopulated, customEmpty)
	for _, check := range []struct {
		table, key, privateKey, publicKey string
	}{
		{"search_records", "t.id::text", "40000000-0000-4000-8000-000000000001", "40000000-0000-4000-8000-000000000002"},
		{"search_opened_hits", "t.search_id::text || ':' || t.rank::text", "40000000-0000-4000-8000-000000000001:1", "40000000-0000-4000-8000-000000000002:1"},
		{"refs", "t.from_kind || ':' || t.from_id || ':' || t.to_kind || ':' || t.to_id", "comment:10000000-0000-4000-8000-000000000001:session:wrenref", "comment:10000000-0000-4000-8000-000000000002:session:gullref"},
		{"artifact_version_forms", "t.version_id::text", "50000000-0000-4000-8000-000000000001", "50000000-0000-4000-8000-000000000002"},
		{"session_titles", "t.session_id", "ternsession", "gullsession"},
		{"index_upkeep_tables", "t.table_name", "public.copy_oracle_private", "public.copy_oracle_public"},
	} {
		t.Run("literal keys/"+check.table, func(t *testing.T) {
			query := "select " + check.key + " from " + quoteIdent(check.table) + " t where " + candidate.private(check.table, "t", 0, nil) + " order by 1"
			rows, err := database.Pool.Query(ctx, query, []string{"RPRIV"})
			if err != nil {
				t.Fatal(err)
			}
			selected, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(selected, []string{check.privateKey}) {
				t.Errorf("private keys=%q, want [%q]; public twin=%q", selected, check.privateKey, check.publicKey)
			}
			var publicRows int
			if err := database.Pool.QueryRow(ctx, "select count(*) from "+quoteIdent(check.table)+" t where "+check.key+" = $1", check.publicKey).Scan(&publicRows); err != nil || publicRows != 1 {
				t.Errorf("public twin %q occurs %d times: %v", check.publicKey, publicRows, err)
			}
		})
	}
	t.Run("literal keys/search_records by project count", func(t *testing.T) {
		var want []string
		for i, record := range []struct {
			filters   string
			protected bool
		}{
			{`{}`, false},
			{`{"number_project":"RPUB"}`, false},
			{`{"projects":["RPUB"],"project_count":1}`, false},
			{`{"projects":["RPUB","RPUB2"],"project_count":2}`, false},
			{`{"project_count":0}`, false},
			{`{"projects":["RPUB"],"project_count":2}`, true},
			{`{"projects":["RPUB"],"project_count":11}`, true},
			{`{"projects":["RPUB"]}`, true},
			{`{"projects":["RPUB"],"project_count":0.5}`, true},
			{`{"projects":["RPUB"],"project_count":"1"}`, true},
			{`{"projects":["RPUB"],"project_count":"one"}`, true},
			{`{"projects":["RPUB"],"project_count":null}`, true},
			{`{"projects":["RPUB"],"project_count":[1]}`, true},
			{`{"project_count":3}`, true},
			{`{"projects":["RPUB","RPRIV"],"project_count":2}`, true},
		} {
			id := fmt.Sprintf("41000000-0000-4000-8000-%012d", i)
			if _, err := database.Pool.Exec(ctx, `insert into search_records (id, searched_at, source, caller_kind, caller_id, client, words, words_cut, filters, keywords_only, page_limit, page_offset, broadened, shape, result_kinds, result_ids, steps, total_us, status, http_status, pipeline_version)
				values ($1::uuid, now(), '/api/v1/search', 'user', 'gullsearch', 'web', 'lane', false, $2::jsonb, true, 20, 0, false, 'keyword', '{}', '{}', '[]', 100, 'ok', 200, '1')`, id, record.filters); err != nil {
				t.Fatal(err)
			}
			if record.protected {
				want = append(want, id)
			}
		}
		for rule, where := range map[string]string{"the frozen rule": base.private("search_records", "t", 0, nil), "the copy's rule": candidate.private("search_records", "t", 0, nil)} {
			rows, err := database.Pool.Query(ctx, "select t.id::text from search_records t where t.id::text like '41%' and "+where+" order by 1", []string{"RPRIV"})
			if err != nil {
				t.Fatal(err)
			}
			selected, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(selected, want) {
				t.Errorf("%s protects %q, want %q", rule, selected, want)
			}
		}
	})
}
