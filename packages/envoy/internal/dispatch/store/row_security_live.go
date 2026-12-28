package store

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

type liveRowSecurityChange struct {
	before           RowSecurityTable
	addedTargets     []RowSecurityParent
	addedCopyChanges []string
	reader           bool
}

var liveRowSecurityChanges map[string]liveRowSecurityChange
var liveRowSecurityReached []string
var liveMigrationRegistry RowSecurityList

func init() {
	before := maps.Clone(RowSecurityClasses)
	notes := RowSecurityClasses["outbox_role_undelivered_notes"]
	notes.Class, notes.Unkeyed, notes.Activated = RowSecurityLink, false, true
	notes.EachTarget, notes.Reader = true, true
	notes.Targets = copiedRowsOf(from{
		requiredRowOf("events", "p.id = t.event_id", "true"),
		secondProjectOf(requiredRowOf("events", "p.id = t.event_id", "true")),
		documentOf("artifact_id"), secondProjectOf(documentOf("artifact_id")),
	})
	notes.CopyChanges = []string{"event_id", "artifact_id"}
	RowSecurityClasses["outbox_role_undelivered_notes"] = notes
	messages := RowSecurityClasses["messages"]
	note := rowOf("outbox_role_undelivered_notes", "p.role = t.undelivered_role and p.event_id = any(t.undelivered_event_ids)")
	note.RepairedBy = "liveRowSecurityKeyFills"
	messages.Targets = append(slices.Clone(messages.Targets), copiedRowOf(note), copiedRowOf(secondProjectOf(note)))
	messages.CopyChanges = append(slices.Clone(messages.CopyChanges), "undelivered_role", "undelivered_event_ids")
	RowSecurityClasses["messages"] = messages
	events := RowSecurityClasses["events"]
	source := requiredRowOf("events", "p.id = case when t.type = 'role.undelivered' and t.payload ->> 'event_id' ~ '^[0-9]{1,18}$' then (t.payload ->> 'event_id')::bigint end", "t.type = 'role.undelivered'")
	events.Targets = append(slices.Clone(events.Targets), copiedRowOf(source), copiedRowOf(secondProjectOf(source)))
	RowSecurityClasses["events"] = events
	for changed := true; changed; {
		changed = false
		for name, table := range RowSecurityClasses {
			if table.Reader || !table.Keyed() || len(table.CustomKeyColumns) != 0 {
				continue
			}
			for _, parent := range slices.Concat(table.Parents, table.Targets) {
				if RowSecurityClasses[parent.Table].Reader {
					table.Reader, changed = true, true
					RowSecurityClasses[name] = table
					break
				}
			}
		}
	}
	liveRowSecurityChanges = make(map[string]liveRowSecurityChange)
	for name, table := range RowSecurityClasses {
		old := before[name]
		change := liveRowSecurityChange{before: old, reader: table.Reader && !old.Reader}
		for _, target := range table.Targets {
			if !slices.Contains(old.Targets, target) {
				change.addedTargets = append(change.addedTargets, target)
			}
		}
		for _, column := range table.CopyChanges {
			if !slices.Contains(old.CopyChanges, column) {
				change.addedCopyChanges = append(change.addedCopyChanges, column)
			}
		}
		if change.reader || len(change.addedTargets) != 0 || len(change.addedCopyChanges) != 0 {
			liveRowSecurityChanges[name] = change
		}
	}
	liveRowSecurityReached = liveRowSecurityReach(RowSecurityClasses)
}

func liveRowSecurityRegistry(installed RowSecurityList) RowSecurityList {
	classes := maps.Clone(installed)
	for _, name := range slices.Concat([]string{"search_term_queue", "comment_list_marks", "comment_watermarks", "issue_sessions"}, retainedDocumentRevisionTables) {
		table := contentMigrationRegistry[name]
		current := classes[name]
		table.Surface, table.Unkeyed, table.Activated = current.Surface, current.Unkeyed, current.Activated
		classes[name] = table
	}
	for name, table := range classes {
		table.sessionTuplesBefore = true
		classes[name] = table
	}
	return cloneRowSecurityClasses(classes)
}

func liveRowSecurityReach(classes RowSecurityList) []string {
	reached := map[string]bool{"outbox_role_undelivered_notes": true, "messages": true, "events": true}
	for changed := true; changed; {
		changed = false
		for name, table := range classes {
			if reached[name] || !table.Keyed() || table.View || len(table.CustomKeyColumns) != 0 {
				continue
			}
			for _, parent := range slices.Concat(table.Parents, table.Targets) {
				if reached[parent.Table] {
					reached[name], changed = true, true
					break
				}
			}
		}
	}
	return slices.Sorted(maps.Keys(reached))
}

func withoutLiveRowSecurity(classes RowSecurityList) {
	for name, change := range liveRowSecurityChanges {
		table := classes[name]
		if change.reader {
			table.Reader = false
		}
		table.Targets = slices.DeleteFunc(slices.Clone(table.Targets), func(parent RowSecurityParent) bool {
			return slices.Contains(change.addedTargets, parent)
		})
		table.CopyChanges = slices.DeleteFunc(slices.Clone(table.CopyChanges), func(column string) bool {
			return slices.Contains(change.addedCopyChanges, column)
		})
		if name == "outbox_role_undelivered_notes" {
			table.Class, table.EachTarget = change.before.Class, change.before.EachTarget
		}
		classes[name] = table
	}
}

func liveRowSecurityTables() []string {
	return slices.DeleteFunc(liveRowSecurityReach(liveMigrationRegistry), func(name string) bool {
		table := liveMigrationRegistry[name]
		return table.Unkeyed || table.Surface != "" && !table.Activated || table.PartitionOf != ""
	})
}

// RowSecurityLiveSQL renders every live-source stage in migration order.
func RowSecurityLiveSQL() (string, error) {
	migrations, err := RowSecurityLiveMigrations()
	if err != nil {
		return "", err
	}
	var sql strings.Builder
	for _, migration := range migrations {
		sql.WriteString(migration.Up)
	}
	return sql.String(), nil
}

var liveIsolatedTables = []string{
	"artifact_versions", "artifacts", "ask_block_refs", "ask_block_texts", "ask_blocks", "asks",
	"block_refs", "comment_block_refs", "comment_block_texts", "comment_blocks", "comments",
	"components", "document_block_texts", "document_blocks", "document_search", "embeddings",
	"events", "graph_nodes", "graph_tuples", "issue_component_members", "issue_components",
	"issue_links", "issues", "message_block_refs", "message_blocks", "messages", "projects", "refs",
}

func liveColumnMigrationName(index int, table string) string {
	return fmt.Sprintf("202612252249%02d_live_columns_%s", index+1, table)
}

func livePolicyMigrationName(index int, table string) string {
	return fmt.Sprintf("202612252251%02d_live_policy_%s", index+1, table)
}

// RowSecurityLiveMigrations installs all source columns before stampers and isolates held-table locks.
func RowSecurityLiveMigrations() ([]RowSecurityMigration, error) {
	statements, err := rowSecuritySQL(liveMigrationRegistry, liveRowSecurityTables())
	if err != nil {
		return nil, err
	}
	statements.Columns["messages"] += "alter table public.messages add column if not exists undelivered_role text, add column if not exists undelivered_event_ids bigint[];\n"
	for name, policy := range statements.Policies {
		if policy == "" {
			continue
		}
		relation := pgx.Identifier{"public", name}.Sanitize()
		var sql strings.Builder
		fmt.Fprintf(&sql, "drop policy if exists %s on %s;\ndrop policy if exists dispatch_other_roles on %s;\n", RowSecurityPolicyName, relation, relation)
		if evidence, found := goingEvidenceReadPolicy(name); found {
			fmt.Fprintf(&sql, "drop policy if exists %s on %s;\n", evidence.Name, relation)
			fmt.Fprintf(&sql, "drop policy if exists %s on %s;\n", goingEvidenceReaderPolicy(name).Name, relation)
		}
		if marks, found := ownAgentMarkReadPolicy(name); found {
			fmt.Fprintf(&sql, "drop policy if exists %s on %s;\n", marks.Name, relation)
		}
		sql.WriteString(policy)
		statements.Policies[name] = sql.String()
	}
	for _, name := range []string{"messages", "message_blocks"} {
		var sql strings.Builder
		trigger := pgx.Identifier{"dispatch_kept_source_" + name + "_update"}.Sanitize()
		relation := pgx.Identifier{"public", name}.Sanitize()
		fmt.Fprintf(&sql, "drop trigger if exists %s on %s;\n", trigger, relation)
		fmt.Fprintf(&sql, "create trigger %s after update on %s for each row when (%s) execute function public.dispatch_kept_count_source_changed();\n",
			trigger, relation, RowSecurityReadRestrictionChanged(liveMigrationRegistry[name]))
		fmt.Fprintf(&sql, "alter table %s enable always trigger %s;\n", relation, trigger)
		statements.Policies[name] += sql.String()
	}
	var migrations []RowSecurityMigration
	add := func(name, description, table, sql string) {
		if sql == "" {
			return
		}
		var up strings.Builder
		fmt.Fprintf(&up, "-- %s\nset local lock_timeout = '500ms';\n", description)
		if table != "" {
			fmt.Fprintf(&up, "lock table only %s in access exclusive mode nowait;\n", pgx.Identifier{"public", table}.Sanitize())
		}
		up.WriteString(sql)
		migrations = append(migrations, RowSecurityMigration{Name: name, Up: up.String()})
	}
	isolate := func(parts map[string]string, columns bool) {
		for index, table := range liveIsolatedTables {
			sql, found := parts[table]
			if !found {
				continue
			}
			name := livePolicyMigrationName(index, table)
			description := "Live-source policies and reader-change triggers lock only " + table + "."
			if columns {
				name = liveColumnMigrationName(index, table)
				description = "Nullable live-source columns on " + table + " precede every dependent stamper."
			}
			add(name, description, table, sql)
			delete(parts, table)
		}
	}
	isolate(statements.Columns, true)
	var remaining strings.Builder
	for _, table := range slices.Sorted(maps.Keys(statements.Columns)) {
		remaining.WriteString(statements.Columns[table])
	}
	add("20261225224940_live_columns_other", "Nullable live-source columns precede every dependent stamper.", "", remaining.String())
	add("20261225225000_live_undelivered_source_protection", "Undelivered role notices retain every copied source's project, owner and reader protection.", "",
		statements.Stamps)
	isolate(statements.Policies, false)
	remaining.Reset()
	for _, table := range slices.Sorted(maps.Keys(statements.Policies)) {
		remaining.WriteString(statements.Policies[table])
	}
	add("20261225225140_live_policy_other", "Live-source policies preserve every copied-source restriction.", "", remaining.String())
	add("20261225225141_live_reader_columns", "Named operator grants follow the policies that protect their rows.", "",
		statements.Grants+readerColumnGrantsSQL("    grant select (undelivered_role, undelivered_event_ids) on public.messages to dispatch_reader;\n")+
			"insert into public.backlink_pending (kind, key) values ('everything', '');\n")
	slices.SortFunc(migrations, func(left, right RowSecurityMigration) int { return strings.Compare(left.Name, right.Name) })
	return migrations, nil
}

func liveRowSecuritySourcesKnown(name string, table RowSecurityTable, alias string) string {
	if name != "messages" || !slices.Contains(table.CopyChanges, "undelivered_event_ids") {
		return ""
	}
	if alias != "" {
		alias += "."
	}
	return "(coalesce(" + alias + "author ->> 'kind', '') <> 'system' or coalesce(" + alias + "author ->> 'id', '') <> 'dispatch-outbox' or (" +
		alias + "undelivered_role is not null and " + alias + "undelivered_event_ids is not null))"
}

func liveRowSecuritySourceGuard(name string, table RowSecurityTable) string {
	if name == "messages" && slices.Contains(table.CopyChanges, "undelivered_event_ids") {
		return `if (new.undelivered_role is null) <> (new.undelivered_event_ids is null) then
  raise exception 'undelivered message sources require both role and event ids' using errcode = 'foreign_key_violation';
end if;
if new.undelivered_role is not null and (tg_op = 'INSERT' or copy_replacing and not (new.undelivered_role = '' and new.undelivered_event_ids = '{}')) then
  if btrim(new.undelivered_role) = '' or new.issue_key is null or cardinality(new.undelivered_event_ids) = 0
    or new.undelivered_event_ids is distinct from array(select distinct event_id from unnest(new.undelivered_event_ids) event_id where event_id > 0 order by event_id) then
    raise exception 'undelivered message sources require canonical event ids and an issue' using errcode = 'foreign_key_violation';
  end if;
  perform 1 from public.outbox_role_undelivered_notes p where p.role = new.undelivered_role and p.event_id = any(new.undelivered_event_ids) for key share;
  if exists (select from unnest(new.undelivered_event_ids) named(event_id) where not exists (
    select from public.outbox_role_undelivered_notes p join public.events original on original.id = p.event_id
    where p.event_id = named.event_id and p.role = new.undelivered_role
      and p.issue_key = new.issue_key and (p.message_id is null or p.message_id = new.id))) then
    raise exception 'an undelivered message source is missing or belongs to another issue or message' using errcode = 'foreign_key_violation';
  end if;
end if;
`
	}
	if name == "outbox_role_undelivered_notes" && table.Activated {
		return `if tg_op = 'INSERT' or copy_replacing then
  perform 1 from public.events p where p.id = new.event_id for key share;
end if;
if (tg_op = 'INSERT' or copy_replacing) and not exists (select from public.events p where p.id = new.event_id and
  (p.issue_key = new.issue_key or (p.issue_key is null and exists (select from public.artifacts a where a.id = p.artifact_id and a.issue_key = new.issue_key)))) then
  raise exception 'the undelivered note source is missing or belongs to another issue' using errcode = 'foreign_key_violation';
end if;
`
	}
	return ""
}
