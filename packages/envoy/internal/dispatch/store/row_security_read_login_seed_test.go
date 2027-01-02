//go:build testhooks

package store

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// bareTablesSQL lets every table of a migrated database take any row: no constraint, no trigger and no column that wants
// a value. Each table also gets the column read_login_row, which the read login may read, for what a row stands for.
// It commits after each table, so that it never holds the locks of all of them.
const bareTablesSQL = `do $bare$
declare
  held record;
  part record;
begin
  for held in select con.conrelid::regclass as name, con.conname from pg_constraint con join pg_class c on c.oid = con.conrelid
      where c.relnamespace = 'public'::regnamespace and con.contype = 'f' and con.conparentid = 0 loop
    execute format('alter table %s drop constraint %I', held.name, held.conname);
  end loop;
  commit;
  for held in select c.oid, c.oid::regclass as name, c.relispartition from pg_class c
      where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p') order by c.relispartition, c.oid loop
    for part in select con.conname from pg_constraint con where con.conrelid = held.oid and con.contype in ('p', 'u', 'x', 'c') and con.coninhcount = 0 loop
      execute format('alter table %s drop constraint %I cascade', held.name, part.conname);
    end loop;
    for part in select i.indexrelid::regclass as name from pg_index i where i.indrelid = held.oid and i.indisunique
        and not exists (select from pg_inherits h where h.inhrelid = i.indexrelid) loop
      execute format('drop index %s', part.name);
    end loop;
    if not held.relispartition then
      for part in select a.attname from pg_attribute a where a.attrelid = held.oid and a.attnum > 0 and not a.attisdropped and a.attnotnull and a.attidentity = '' loop
        execute format('alter table %s alter column %I drop not null', held.name, part.attname);
      end loop;
      execute format('alter table %s add column read_login_row text', held.name);
    end if;
    execute format('alter table %s disable trigger user', held.name);
    execute format('grant select (read_login_row) on %s to dispatch_reader', held.name);
    commit;
  end loop;
end
$bare$`

// The projects of the seed. readLoginPrivate turns private in the last state, and every row that the word private, target
// or names stands for belongs to it or names it.
const (
	readLoginPublic  = "PUBLIC"
	readLoginPrivate = "VELLUM"
)

// readLoginRowsOf gives the rows that the seed writes into a table, by what they stand for, each as the SQL values of its
// key columns: for a table that is judged by its keys a public row, one of the project that turns private, one that
// names that project beside its own, one without its keys, and one that belongs to a person. Any other table has one.
func (l RowSecurityList) readLoginRowsOf(name string) map[string]map[string]string {
	if _, listed := readLoginTables[name]; listed || !l.judgedByKeys(name) {
		return map[string]map[string]string{"any": {}}
	}
	table := l[name]
	row := func(project, owner, target string) map[string]string {
		keys := map[string]string{table.KeyColumn(): project}
		if l.HoldsOwner(name) {
			keys[table.OwnerColumn()], keys[table.PartiesColumn()] = owner, "null"
			if owner != "null" {
				keys[table.PartiesColumn()] = "array[" + owner + "]"
			}
		}
		if table.HasTargets() {
			if table.EachTarget {
				target = "array_remove(array[" + target + "], '')"
			}
			keys[table.TargetColumn()], keys["target_owner_required"], keys["target_parties"] = target, "false", "'{}'"
		}
		return keys
	}
	public, private := "'"+readLoginPublic+"'", "'"+readLoginPrivate+"'"
	rows := map[string]map[string]string{"public": row(public, "null", "''"), "private": row(private, "null", "''"), "unfilled": row("null", "null", "''")}
	if table.HasTargets() {
		rows["target"] = row(public, "null", private)
		for _, column := range []string{table.TargetColumn(), "target_owner_required", "target_parties"} {
			rows["unfilled"][column] = "null"
		}
	}
	if l.HoldsOwner(name) {
		rows["owner"] = row("null", "'person:carol'", "''")
	}
	if name == "projects" {
		delete(rows, "unfilled")
		for _, row := range rows {
			row["visibility"] = "'public'"
		}
	}
	return rows
}

// readLoginInsertSQL writes one row into a table, with the values that its rule asks for and that no key column holds.
func readLoginInsertSQL(name, word string, held map[string]string) string {
	values := map[string]string{"read_login_row": QuoteLiteral(word)}
	switch name {
	case "events":
		values["type"] = "'issue.updated'"
	case "project_privacy_preparations":
		values["state"], values["revision"] = "'cancelled'", "1"
	case "text_trees":
		values["version"] = "0"
	case "write_suggestions":
		values["suggested_kind"] = "'issue'"
	}
	maps.Copy(values, held)
	columns := slices.Sorted(maps.Keys(values))
	written := make([]string, len(columns))
	for i, column := range columns {
		written[i] = values[column]
	}
	return fmt.Sprintf("insert into public.%s (%s) values (%s);\n", name, strings.Join(columns, ", "), strings.Join(written, ", "))
}

// readLoginSeedSQL writes the rows of readLoginRowsOf into each table that has a rule. The row of the switch stands
// already, and a second one would count as a switch that is on.
func (l RowSecurityList) readLoginSeedSQL() string {
	var sql strings.Builder
	sql.WriteString("update public.row_security_switch set read_login_row = 'any';\n")
	for _, name := range slices.Sorted(maps.Keys(l)) {
		table := l[name]
		if table.View || table.PartitionOf != "" || table.Class == RowSecurityNone || name == "row_security_switch" {
			continue
		}
		rows := l.readLoginRowsOf(name)
		for _, word := range slices.Sorted(maps.Keys(rows)) {
			sql.WriteString(readLoginInsertSQL(name, word, rows[word]))
		}
	}
	return sql.String()
}

// readLoginViewRowsSQL gives each view rows that it shows, of both projects where a row has one.
const readLoginViewRowsSQL = `insert into public.events (read_login_row, id, issue_key, seq, type, subject_project, target_project_keys, target_owner_required, target_parties, actor, payload, created_at, published_at)
  select 'view', 1000 + n, key || '-1', n, 'issue.updated', key, '{}', false, '{}', '{"kind":"user","id":"carol"}', '{"legion_label_change":"removed"}', now(), null
  from unnest(array['PUBLIC', 'VELLUM']) with ordinality project(key, n);
insert into public.event_delivery_state (read_login_row, id, published_at, attempt_count) select 'view', id, now(), 1 from public.events where read_login_row = 'view';
insert into public.event_delivery_queue (read_login_row, id, owner) select 'view', id, issue_key from public.events where read_login_row = 'view';
insert into public.event_delivery_publications (read_login_row, id, published_at) select 'view', id, now() from public.events where read_login_row = 'view';
update public.event_delivery_rollout set seeded = true;
insert into public.agreements (read_login_row, login, ask_id, project_key) select 'view', 'carol', gen_random_uuid(), key from unnest(array['PUBLIC', 'VELLUM']) key;
insert into public.document_block_texts (read_login_row, artifact_id, block_id, version, text, project_key) select 'view', gen_random_uuid(), key, 1, key, key from unnest(array['PUBLIC', 'VELLUM']) key;
insert into public.workflow_step_order (read_login_row, issue, task, generation, id) select 'view', key || '-1', 'build', 1, gen_random_uuid() from unnest(array['PUBLIC', 'VELLUM']) key;
insert into public.graph_nodes (read_login_row, kind, id, state, made_by, attributes, project_key) select 'view', 'interaction', key, 'open', '{"kind":"user","id":"carol"}', jsonb_build_object('source', 'going_requests', 'words', key), key from unnest(array['PUBLIC', 'VELLUM']) key;
insert into public.graph_tuples (read_login_row, from_kind, from_id, kind, to_kind, to_id, asserted, at) select 'view', 'interaction', key, 'frame', 'value', jsonb_build_object('sequence', 1, 'name', 'item', 'data', key)::text, true, now() from unnest(array['PUBLIC', 'VELLUM']) key;
insert into public.issue_links (read_login_row, issue_key, target_key, kind, project_key, target_project_key, target_owner_required, target_parties) select 'view', key || '-1', key || '-2', 'blocked_by', key, '', false, '{}' from unnest(array['PUBLIC', 'VELLUM']) key;
-- The merge window leaves out the list of a base that moved.
insert into public.pull_request_window_files (read_login_row, repo, number, head_sha, base_ref) values ('view', 'acme/widgets', 1, 'head', 'main'), ('view', 'acme/widgets', 2, 'other', 'moved');
insert into public.merge_window_base_moves_owed (read_login_row, repo, base_ref) values ('view', 'acme/widgets', 'moved');
-- A receipt that a delivery has answered is no longer uncovered.
insert into public.ci_receipt_debts (read_login_row, repo, head_sha, kind, raw_seq, answered_through, delivery_guid)
  values ('view', 'acme/widgets', 'late', 'run', 2, 1, 'open'), ('view', 'acme/widgets', 'late', 'run', 2, 1, 'answered');
insert into public.applied_deliveries (read_login_row, delivery_id, effect) values ('view', 'answered', 'ci_run');
-- A check run of an open pull request without its text has to be read again.
insert into public.pull_request_heads (read_login_row, repo, number, head_sha, state) values ('view', 'acme/widgets', 1, 'head', 'open');
insert into public.ci_check_runs (read_login_row, check_run_id, repo, head_sha, stub, body_omitted, gone, status, first_stored_at) values ('view', 1, 'acme/widgets', 'head', false, true, false, 'completed', now());
-- The stored checks count while their evidence is the newest.
insert into public.ci_lane_controls (read_login_row, generation, op, serving, backfill_completed_at) values ('view', 1000000, 'activate', true, now());
insert into public.ci_head_evidence (read_login_row, repo, head_sha, generation) values ('view', 'acme/widgets', 'head', 7);
insert into public.pull_request_event_window_checks (read_login_row, repo, number, head_sha, settlement)
  values ('view', 'acme/widgets', 1, 'head', '{"evidence":{"generation":7,"repository_id":0,"lane_generation":1000000},"stream_epoch":1000000}'),
    ('view', 'acme/widgets', 1, 'head', '{"evidence":{"generation":6,"repository_id":0,"lane_generation":1000000},"stream_epoch":1000000}');
insert into public.workflow_task_attempts (read_login_row, id, issue_key, task_key, task) select 'view', uuid_in(md5(key)::cstring), key || '-1', 'review', '{"role":"reviewer"}' from unnest(array['PUBLIC', 'VELLUM']) key;
insert into public.workflow_task_slots (read_login_row, issue_key, task_key, attempt, cancelled) select 'view', issue_key, task_key, id, false from public.workflow_task_attempts where read_login_row = 'view';
insert into public.workflow_run_launches (read_login_row, issue_key, run_id, launch, retired, placement, project_key) select 'view', issue_key, id, 1, false, '{"repository":"acme/widgets","revision":"head"}', split_part(issue_key, '-', 1) from public.workflow_task_attempts where read_login_row = 'view';
insert into public.workflow_run_reports (read_login_row, issue_key, run_id, launch, task_decision, verdict, state, commit_id, project_key) select 'view', issue_key, run_id, launch, 'waiting', 'pass', 'accepted', 'head', project_key from public.workflow_run_launches where read_login_row = 'view';
`
