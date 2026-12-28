package store

import (
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

type liveRowSecurityChange struct {
	before           RowSecurityTable
	addedTargets     []RowSecurityParent
	addedCopyChanges []string
}

var liveRowSecurityChanges map[string]liveRowSecurityChange
var liveRowSecurityReached []string
var liveMigrationRegistry RowSecurityList

func init() {
	before := maps.Clone(RowSecurityClasses)
	notes := RowSecurityClasses["outbox_role_undelivered_notes"]
	notes.Class, notes.Unkeyed, notes.Activated = RowSecurityLink, false, true
	notes.EachTarget = true
	notes.Targets = copiedRowsOf(from{
		requiredRowOf("events", "p.id = t.event_id", "true"),
		secondProjectOf(requiredRowOf("events", "p.id = t.event_id", "true")),
		documentOf("artifact_id"), secondProjectOf(documentOf("artifact_id")),
	})
	notes.CopyChanges = []string{"event_id", "artifact_id"}
	RowSecurityClasses["outbox_role_undelivered_notes"] = notes
	messages := RowSecurityClasses["messages"]
	note := rowOf("outbox_role_undelivered_notes", "p.role = t.undelivered_role and p.event_id = any(t.undelivered_event_ids)")
	messages.Targets = append(slices.Clone(messages.Targets), copiedRowOf(note), copiedRowOf(secondProjectOf(note)))
	messages.CopyChanges = append(slices.Clone(messages.CopyChanges), "undelivered_role", "undelivered_event_ids")
	RowSecurityClasses["messages"] = messages
	liveRowSecurityChanges = make(map[string]liveRowSecurityChange)
	for name, table := range RowSecurityClasses {
		old := before[name]
		change := liveRowSecurityChange{before: old}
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
		if len(change.addedTargets) != 0 || len(change.addedCopyChanges) != 0 {
			liveRowSecurityChanges[name] = change
		}
	}
	liveRowSecurityReached = liveRowSecurityReach(RowSecurityClasses)
}

func liveRowSecurityRegistry(installed RowSecurityList) RowSecurityList {
	classes := maps.Clone(installed)
	for _, name := range slices.Concat([]string{"issue_sessions", "search_coverage_issues"}, retainedDocumentRevisionTables) {
		table := contentMigrationRegistry[name]
		current := classes[name]
		table.Surface, table.Unkeyed, table.Activated = current.Surface, current.Unkeyed, current.Activated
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

// liveRowSecurityTables are the tables whose own stamp takes an undelivered source.
func liveRowSecurityTables() []string { return slices.Sorted(maps.Keys(liveRowSecurityChanges)) }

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

var (
	liveColumns = tableStage{
		Step: "live_columns", First: "20261225224901", Other: "20261225224940", Wait: "3s",
		About:      "%s stores what an undelivered notice took from its sources.",
		AboutOther: "The notes of undelivered notices store what they took from their sources.",
	}
	livePolicies = tableStage{
		Step: "live_policy", First: "20261225225101", Other: "20261225225140", Wait: "3s",
		About:      "A request reads a row of %s where it may read each source that the row copies.",
		AboutOther: "A request reads the note of an undelivered notice where it may read each source that the note copies.",
	}
)

const liveRowSecurity = "20261225225000_live_undelivered_source_protection"

// RowSecurityLiveMigrations adds every source column before the stamps, and restates each policy that the sources change.
func RowSecurityLiveMigrations() ([]RowSecurityMigration, error) {
	return rowSecurityLiveMigrations(migrationFiles)
}

func rowSecurityLiveMigrations(files fs.FS) ([]RowSecurityMigration, error) {
	classes := beforeSessionTuples(liveMigrationRegistry)
	statements, err := rowSecuritySQL(classes, liveRowSecurityTables())
	if err != nil {
		return nil, err
	}
	_, standing, err := installedObjects(files, "20261225224959")
	if err != nil {
		return nil, err
	}
	columns := map[string]string{"messages": "alter table public.messages add column undelivered_role text, add column undelivered_event_ids bigint[];\n"}
	for name, added := range statements.Columns {
		if name != "messages" {
			columns[name] = added
		}
	}
	changed := map[string]string{}
	for name, sql := range statements.Policies {
		if strings.Contains(standing, sql) {
			continue
		}
		policies, err := rowSecurityPolicies(classes, name)
		if err != nil {
			return nil, err
		}
		for _, policy := range policies {
			changed[name] += fmt.Sprintf("drop policy if exists %s on %s;\n", policy.Name, pgx.Identifier{"public", name}.Sanitize())
		}
		changed[name] += sql
	}
	added, err := classes.tableMigrations(liveColumns, columns)
	if err != nil {
		return nil, err
	}
<<<<<<< a1e1690b9f169dd82decaf54a11f955a42114bcb
	add(liveRowSecurity, "Undelivered role notices retain every copied source's project and owner protection.", "", beforeMarkEnd(stamps))
	isolate(statements.Policies, false)
	remaining.Reset()
	for _, table := range slices.Sorted(maps.Keys(statements.Policies)) {
		remaining.WriteString(statements.Policies[table])
||||||| refs/scratch/i20now
	add(liveRowSecurity, "Undelivered role notices retain every copied source's project and owner protection.", "", stamps)
	isolate(statements.Policies, false)
	remaining.Reset()
	for _, table := range slices.Sorted(maps.Keys(statements.Policies)) {
		remaining.WriteString(statements.Policies[table])
=======
	stamps, err := stageStamps(files, "20261225224959", liveRowSecurity, "Undelivered role notices retain every copied source's project and owner protection.", statements.Stamps)
	if err != nil {
		return nil, err
>>>>>>> c61646089d
	}
	policies, err := classes.tableMigrations(livePolicies, changed)
	if err != nil {
		return nil, err
	}
	migrations := slices.Concat(added, stamps, policies, []RowSecurityMigration{{
		Name: "20261225225141_live_reader_columns",
		Up: "-- Named operator grants follow the policies that protect their rows.\nset local lock_timeout = '500ms';\n" + statements.Grants +
			readerColumnGrantsSQL("    grant select (undelivered_role, undelivered_event_ids) on public.messages to dispatch_reader;\n") +
			"insert into public.backlink_pending (kind, key) values ('everything', '');\n",
	}})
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
if new.undelivered_role is not null and (tg_op = 'INSERT' or copy_replacing` + undeliveredMarkEnd + `) then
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
