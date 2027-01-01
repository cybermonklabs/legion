//go:build testhooks

package store

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// OwnedBySession says whether a row of the table can belong to a session, which its owner then names as session:<id>: by
// the table's own rule, or because the row takes its owner from a row that can. A row that only names such a row as a
// second item takes its persons, never its owner. It reads tables and no conditions, so it can also name a table that takes
// only rows with a project from such a one, and it misses none.
func (l RowSecurityList) OwnedBySession(name string) bool {
	seen := map[string]bool{}
	var owned func(string) bool
	owned = func(name string) bool {
		if seen[name] || !l.HoldsOwner(name) {
			return false
		}
		seen[name] = true
		return strings.Contains(l[name].Owner, "'session:'") || slices.ContainsFunc(l[name].Parents, func(parent RowSecurityParent) bool { return owned(parent.Table) })
	}
	return owned(name)
}

// RegisterRowSecuritySurface activates the relations annotated with surface after its migration is included.
func RegisterRowSecuritySurface(classes RowSecurityList, surface string) {
	for name, table := range classes {
		if table.Surface == surface {
			table.Unkeyed, table.Activated = table.TargetOnly, true
			classes[name] = table
		}
	}
}

// RowSecurityErrorAuthorMarkDownSQL renders that function as it was before.
func RowSecurityErrorAuthorMarkDownSQL() (string, error) {
	return beforeDirectPosts(RowSecurityClasses).commentSideTableWatermarkSQL(commentSideTables, nil), nil
}

func functionsAhead(sql string, replaced []string) (added, rest string) {
	starts := functionStart.FindAllStringSubmatchIndex(sql, -1)
	if len(starts) == 0 {
		return "", sql
	}
	rest = sql[:starts[0][0]]
	for index, start := range starts {
		end := len(sql)
		if index+1 < len(starts) {
			end = starts[index+1][0]
		}
		if part := sql[start[0]:end]; sql[start[2]:start[3]] == "alter" || slices.Contains(replaced, sql[start[4]:start[5]]) {
			rest += part
		} else {
			added += part
		}
	}
	return added, rest
}

var functionStart = regexp.MustCompile(`(?m)^(create|alter) (?:or replace )?function (?:public\.)?(\w+)`)

const nodeChangedKeysHead = `-- 20261230165500_node_changed_event_keys.up.sql: an event about an issue's requirements and checks takes the keys of its issue.
-- node.changed names nodes of the event's own issue alone, so it joins the event types that events_row_security_stamp judges.
-- An event of a type outside that list is for readers of every project. This replaces the function's body and locks no table.
`

const nodeChangedKeysDownHead = `-- Puts back events_row_security_stamp as 20261229080210 made it: a node.changed written after this is for readers of every
-- project alone. Run it only once no process serves a build that writes node.changed.
`

// RowSecurityNodeChangedSQL replaces the stamp of events by one that judges node.changed.
func RowSecurityNodeChangedSQL() (string, error) {
	return eventsStampSQL(nodeChangedKeysHead, beforeOnePlan(beforeRoleFailed(beforeDirectPosts(RowSecurityClasses))))
}

// RowSecurityNodeChangedDownSQL puts back the stamp of events that stood before.
func RowSecurityNodeChangedDownSQL() (string, error) {
	return eventsStampSQL(nodeChangedKeysDownHead, contentFinalRegistry())
}

func eventsStampSQL(head string, classes RowSecurityList) (string, error) {
	stamp, err := classes.stampSQL("events")
	if err != nil {
		return "", err
	}
	function, _, _ := strings.Cut(stamp, "\ncreate or replace trigger ")
	return head + strings.TrimRight(function, "\n") + "\n", nil
}

var contentStampsAlone = tableStage{
	Step: "content_row_security", First: "20261229080212", Wait: "1500ms",
	About: "The stored keys of %s are stamped from here on. One table alone can wait for its writers.",
}

// RowSecurityContentMigrations renders the functions and the triggers that fill the key columns, in that order.
func RowSecurityContentMigrations() ([]RowSecurityMigration, error) {
	classes := contentSQLRegistry()
	statements, err := rowSecuritySQL(classes, contentSQLTables(), contentStampedLater...)
	if err != nil {
		return nil, err
	}
	goingLocks, err := rowSecurityGoingLocks(classes)
	if err != nil {
		return nil, err
	}
	writerKeys, err := writerKeysSQL(classes)
	if err != nil {
		return nil, err
	}
	functions, triggers, alone := contentStamps(statements.Stamps + goingLocks)
	stamps, err := classes.tableMigrations(contentStampsAlone, alone)
	if err != nil {
		return nil, err
	}
	return append([]RowSecurityMigration{
		{Name: "20261229080205_content_writer_keys", Up: writerKeys},
		{Name: "20261229080210_content_row_security_functions", Up: functions},
		{Name: "20261229080211_content_row_security", Up: triggers},
	}, stamps...), nil
}

var contentReplacedFunctions = []string{"comment_list_marks_guard", "comment_side_table_watermark", "comment_watermarks_guard", "comments_watermark"}

var contentStampedAlone = []string{
	"doc_updates", "document_block_versions", "embedding_window_states", "embeddings", "events", "search_items", "write_suggestions",
}

func contentStamps(sql string) (functions, triggers string, alone map[string]string) {
	var installed strings.Builder
	alone = map[string]string{}
	sql = installedTrigger.ReplaceAllStringFunc(sql, func(trigger string) string {
		if table := installedTrigger.FindStringSubmatch(trigger)[1]; slices.Contains(contentStampedAlone, table) {
			alone[table] += trigger
		} else {
			installed.WriteString(trigger)
		}
		return ""
	})
	added, rest := functionsAhead(sql, contentReplacedFunctions)
	return contentFunctionsHeader + added, triggersAtOnce(contentStampsHeader + rest + installed.String()), alone
}

const (
	contentFunctionsHeader = "-- The functions of the next file's triggers. They lock no table, so a refused try of its locks makes none of them again.\n"
	contentStampsHeader    = "-- Stored content keys are stamped and propagated only after all protection columns exist.\nset local lock_timeout = '500ms';\n"
)

// copyKeys updates the live parent and target keys of rows below one row of parent, and the rows
// below each row it changes, in q's transaction. The registry defines those relationships.
// Copied words retain the keys stored with them. row names each identifying column and its value as text.
// Where parent holds no such row, as for a repository that no project owns, the rows below take
// what they hold without it. The caller writes the parent's own key first.
//
// A trigger that copies a key at an insert must lock the parent's row for share, so that the insert
// commits before the parent's key changes, or reads the new key. Stored keys are kept current only
// for writers at read committed: a writer with a fixed snapshot can keep a key its parent has left.
func (l RowSecurityList) copyKeys(ctx context.Context, q Queryer, parent string, row map[string]string) error {
	if err := l.validateCopyKeys(parent, row); err != nil {
		return err
	}
	if tx, ok := q.(pgx.Tx); ok {
		return l.copyKeysInTx(ctx, tx, parent, row)
	}
	pool, ok := q.(*Pool)
	if !ok {
		return fmt.Errorf("copy keys: %T is neither a transaction nor a pool", q)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := l.copyKeysInTx(ctx, tx, parent, row); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func copyStaleKeys(ctx context.Context, tx pgx.Tx, statement string, identity []byte) (bool, error) {
	changed := false
	for {
		var stale int64
		if err := tx.QueryRow(ctx, statement, "(0,0)", "(4294967295,0)", identity).Scan(&stale); err != nil {
			return false, err
		}
		if stale == 0 {
			return changed, nil
		}
		changed = true
	}
}

func (l RowSecurityList) validateCopyKeys(parent string, row map[string]string) error {
	table, found := l[parent]
	if !found || !table.Keyed() || table.View || table.PartitionOf != "" || len(table.CustomKeyColumns) != 0 || !l.givesKeys(parent) {
		return fmt.Errorf("copy keys: %q is not a keyed parent table", parent)
	}
	if len(row) == 0 {
		return fmt.Errorf("copy keys: name the row of %s whose key moved", parent)
	}
	return nil
}

func (l RowSecurityList) givesKeys(parent string) bool {
	live := func(from RowSecurityParent) bool { return from.Table == parent && !from.Copy }
	for _, table := range l {
		if slices.ContainsFunc(table.edges(), live) {
			return true
		}
	}
	return false
}

func (l RowSecurityList) copyKeysInTx(ctx context.Context, tx pgx.Tx, parent string, row map[string]string) error {
	identity, err := json.Marshal(row)
	if err != nil {
		return fmt.Errorf("name the row of %s whose key moved: %w", parent, err)
	}
	matches := make([]string, 0, len(row))
	for _, column := range slices.Sorted(maps.Keys(row)) {
		name := pgx.Identifier{column}.Sanitize()
		matches = append(matches, `standing.`+name+` = (named.given).`+name)
	}
	rows := `select (coalesce(standing, named.given)).*
		from (select jsonb_populate_record(null::public.` + parent + `, $3::jsonb) as given) named
		left join public.` + parent + ` standing on ` + strings.Join(matches, " and ")

	var below func(parent, rows string, path []string) error
	below = func(parent, rows string, path []string) error {
		path = append(slices.Clone(path), parent)
		for _, child := range slices.Sorted(maps.Keys(l)) {
			table := l[child]
			seen := 0
			for _, passed := range path {
				if passed == child {
					seen++
				}
			}
			if !table.installed() || len(table.CustomKeyColumns) != 0 || seen > 1 {
				continue
			}
			for _, from := range table.edges() {
				if from.Table != parent || from.Copy || l[parent].TargetOnly && !from.Second {
					continue
				}
				on := from.On
				if from.Lookup != "" {
					on = from.Lookup + " and (" + on + ")"
				}
				children := `select t.ctid as row_place, t.* from (` + rows + `) p join public.` + child + ` t on ` + on
				statement, err := l.keyStatement(child, children, true)
				if err != nil {
					return err
				}
				changed, err := copyStaleKeys(ctx, tx, statement, identity)
				if err != nil {
					return fmt.Errorf("copy the key of a row of %s to %s: %w", parent, child, err)
				}
				if changed {
					if err := below(child, children, path); err != nil {
						return err
					}
				}
			}
		}
		return nil
	}
	return below(parent, rows, nil)
}

func (l RowSecurityList) keysOfRow(name string, copying bool) (string, error) {
	return l.keysOfRowFrom(name, copying, copying, true, false, nil)
}

func (t RowSecurityTable) sourceRuled() bool {
	return t.SourceRule && t.SourceRuleFor == "" && t.Class != RowSecurityServer
}

const unnamedHolderStep = `if new.kind = 'issue' and (was_unfilled or copy_replacing or copy_pending) and new.target_project_keys is not null
  and (exists (select from public.issues held where held.key = new.item_id and held.claimed_by ->> 'kind' = 'session')
    or tg_op = 'UPDATE' and not copy_replacing and old.target_project_keys is null and old.copied_project_keys is not null)
  and not exists (select from public.going_request_sources agent where agent.request_id = new.request_id and agent.kind = 'session') then
  new.target_project_keys := null;
end if;
`

func contentSQLTables() []string {
	names := slices.Clone(contentRelations)
	for name, table := range droppedTables {
		if table.Surface == "content" {
			names = append(names, name)
		}
	}
	return slices.DeleteFunc(names, func(name string) bool {
		return len(RowSecurityClasses[name].CustomKeyColumns) != 0
	})
}

var rowSecurityInitialActivation = func() map[string]bool {
	initial := make(map[string]bool, len(RowSecurityClasses))
	for name, table := range RowSecurityClasses {
		initial[name] = table.Unkeyed
	}
	return initial
}()

func contentOnlyRegistry(source RowSecurityList) RowSecurityList {
	classes := cloneRowSecurityClasses(source)
	for name, table := range classes {
		surface := RowSecurityClasses[name].Surface
		if surface != "" && surface != "content" {
			table.Activated, table.TargetOnly = false, false
			if initial, ok := rowSecurityInitialActivation[name]; ok {
				table.Unkeyed = initial
			} else {
				table.Unkeyed = true
			}
			classes[name] = table
		}
	}
	return classes
}

func contentSQLRegistry() RowSecurityList {
	return contentOnlyRegistry(contentMigrationRegistry())
}

// contentFinalRegistry is what the files up to 20261229080306_doc_room_state_keys install.
func contentFinalRegistry() RowSecurityList {
	return contentOnlyRegistry(contentInstalledRegistry())
}

// contentNewestRegistry is what every file together installs. The joined stage has no file yet.
func contentNewestRegistry() RowSecurityList {
	return contentOnlyRegistry(withDeclaredSurfaces(beforeJoinedStage(RowSecurityClasses)))
}

func activePropagationTables(classes RowSecurityList) []string {
	var active []string
	for _, name := range slices.Sorted(maps.Keys(classes)) {
		table := classes[name]
		if table.installed() && len(table.CustomKeyColumns) == 0 {
			active = append(active, name)
		}
	}
	return active
}

func (l RowSecurityList) semanticChange(name string, beside ...string) string {
	columns := append(l.protectionColumns(name), beside...)
	excluded := "array['" + strings.Join(columns, "', '") + "']::text[]"
	return "(to_jsonb(old) - " + excluded + ") is distinct from (to_jsonb(new) - " + excluded + ")"
}

func (l RowSecurityList) commentWatermarkSQL(tables []string) string {
	var sql strings.Builder
	if slices.Contains(tables, "comments") {
		sql.WriteString(`create or replace function public.comment_watermarks_guard() returns trigger
language plpgsql set search_path = pg_catalog, public, pg_temp as $$
begin
    if tg_op = 'DELETE' then
        raise exception 'a comment list''s watermark is never deleted';
    end if;
    if new.seq = old.seq and new.issue_key is not distinct from old.issue_key and new.artifact_id is not distinct from old.artifact_id
        and (to_jsonb(new) is distinct from to_jsonb(old) or pg_trigger_depth() > 1
            or current_setting('dispatch.key_fill', true) = 'comment_watermarks') then
        return new;
    end if;
    if new.seq <= old.seq or new.issue_key is distinct from old.issue_key or new.artifact_id is distinct from old.artifact_id then
        raise exception 'a comment list''s watermark only rises, and keeps its list';
    end if;
    return new;
end
$$;
revoke all on function public.comment_watermarks_guard() from public;

create or replace function public.comment_list_marks_guard() returns trigger
language plpgsql set search_path = pg_catalog, public, pg_temp as $$
begin
    if tg_op = 'DELETE' then
        raise exception 'a comment''s mark is never deleted';
    end if;
    if new.seq = old.seq and new.issue_key is not distinct from old.issue_key and new.artifact_id is not distinct from old.artifact_id
        and new.comment_id = old.comment_id and (to_jsonb(new) is distinct from to_jsonb(old) or pg_trigger_depth() > 1
            or current_setting('dispatch.key_fill', true) = 'comment_list_marks') then
        return new;
    end if;
    if new.seq <= old.seq or new.issue_key is distinct from old.issue_key or new.artifact_id is distinct from old.artifact_id
        or new.comment_id <> old.comment_id then
        raise exception 'a comment''s mark only rises, and keeps its list and its comment';
    end if;
    return new;
end
$$;
revoke all on function public.comment_list_marks_guard() from public;
`)
		fmt.Fprintf(&sql, `create or replace function public.comments_watermark() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op = 'UPDATE' and not (%s) then return null; end if;
  if tg_op <> 'INSERT' then
    perform public.comment_list_mark(old.issue_key, old.artifact_id, old.id);
  end if;
  if tg_op <> 'DELETE' then
    perform public.comment_list_mark(new.issue_key, new.artifact_id, new.id);
  end if;
  return null;
end
$$;
revoke all on function public.comments_watermark() from public;
`, l.semanticChange("comments"))
		for _, signature := range []string{
			"comment_list_mark_below(uuid[])",
			"comment_list_mark_document(uuid,text)",
			"comments_scope_marks()",
			"asks_scope_marks()",
			"messages_scope_marks()",
			"artifacts_scope_marks()",
			"graph_nodes_scope_marks()",
		} {
			fmt.Fprintf(&sql, `alter function public.%[1]s security definer;
alter function public.%[1]s set search_path = pg_catalog, public, pg_temp;
revoke all on function public.%[1]s from public, dispatch_row_limited, dispatch_app;
`, signature)
		}
	}
	sql.WriteString(l.commentSideTableWatermarkSQL(tables, nil))
	return sql.String()
}

func (l RowSecurityList) commentSideTableWatermarkSQL(tables []string, beside map[string][]string) string {
	var unchanged []string
	for _, table := range commentSideTables {
		if slices.Contains(tables, table) {
			unchanged = append(unchanged, "(tg_table_name = '"+table+"' and not ("+l.semanticChange(table, beside[table]...)+"))")
		}
	}
	if len(unchanged) == 0 {
		return ""
	}
	return fmt.Sprintf(`create or replace function public.comment_side_table_watermark() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  written uuid[] := array[]::uuid[];
  written_comment uuid;
  list record;
begin
  if tg_op = 'UPDATE' and (%s) then return null; end if;
  if tg_op <> 'INSERT' then
    written := written || old.comment_id;
  end if;
  if tg_op <> 'DELETE' then
    written := written || new.comment_id;
  end if;
  foreach written_comment in array written loop
    for list in select c.issue_key, c.artifact_id from public.comments c where c.id = written_comment loop
      perform public.comment_list_mark(list.issue_key, list.artifact_id, written_comment);
    end loop;
  end loop;
  return null;
end
$$;
revoke all on function public.comment_side_table_watermark() from public;
`, strings.Join(unchanged, " or "))
}

var commentSideTables = []string{"comment_mentions", "comment_deliveries"}

// RowSecurityErrorAuthorMarkSQL renders the trigger function that passes over a change of error_author alone.
func RowSecurityErrorAuthorMarkSQL() (string, error) {
	return `-- No comment list shows who wrote a delivery's error text. So a change of error_author alone, which the key fill makes on
-- older rows, leaves the list's mark and its ETag as they were.
` + beforeDirectPosts(RowSecurityClasses).commentSideTableWatermarkSQL(commentSideTables, map[string][]string{"comment_deliveries": {"error_author"}}), nil
}

func issueRowSecurityMetadata(classes RowSecurityList) (RowSecurityMetadata, error) {
	expected, err := RowSecurityExpectedKeys(classes, "issues")
	if err != nil {
		return RowSecurityMetadata{}, err
	}
	columns := RowSecurityColumns(classes, "issues")
	if len(columns) != 1 || columns[0].Name != "project_key" || columns[0].Type != "text" {
		return RowSecurityMetadata{}, fmt.Errorf("row security: issues require project_key as their only stored text key")
	}
	_, complete, ok := RowSecurityKeyCheck(classes, "issues")
	if !ok || complete == "" {
		return RowSecurityMetadata{}, fmt.Errorf("row security: issues has no stored-key completeness rule")
	}
	return RowSecurityMetadata{
		Columns:      columns,
		Complete:     complete,
		ExpectedKeys: expected,
		Placement:    classes.placementOfRow("issues"),
		Policies: []RowSecurityPolicy{
			{
				Name:       "issue_viewer",
				Command:    "ALL",
				Permissive: true,
				Roles:      []string{RequestRole},
				Using:      requestRowViewer.AllPublic + " or project_key in (select unnest(" + requestRowViewer.Projects + "))",
				WithCheck:  requestRowViewer.AllPublic + " or project_key in (select unnest(" + requestRowViewer.Projects + "))",
			},
			{
				Name:       "issue_other_logins",
				Command:    "ALL",
				Permissive: true,
				Roles:      []string{"public"},
				Using:      notARequest,
				WithCheck:  notARequest,
			},
			openRolePolicy,
		}}, nil
}

func documentRevisionSourceComplete(name string) string {
	document := "(exists (select from public.artifacts source where source.id = t.artifact_id and num_nonnulls(source.subject_project, source.owner) = 1) or (not exists (select from public.artifacts source where source.id = t.artifact_id) and " + documentRevisionRemovalSource() + "))"
	if name == "question_owner_revisions" {
		return "((t.issue_key is not null and exists (select from public.issues source where source.key = t.issue_key and source.project_key is not null)) or (t.issue_key is null and " + document + "))"
	}
	return document
}

func quotedColumns(columns []string) string {
	return `"` + strings.Join(columns, `", "`) + `"`
}

func bareColumn(column string) string { return column }

func sourceRuleKeyCheck(table RowSecurityTable) string {
	target := pgx.Identifier{table.TargetColumn()}.Sanitize()
	return target + " is not null and array_position(" + target + ", null) is null and not ('' = any(" + target + "))" +
		" and target_owner_required is not null and target_parties is not null and source_rule_required is not null and words_unread is not null"
}

func sourceRuleFill(name string) string { return name + "_source_rule" }

func (l RowSecurityList) leftToFill(name string) string {
	if !l[name].SourceRule || !slices.ContainsFunc(l[name].edges(), func(edge RowSecurityParent) bool { return l[edge.Table].LeavesUnfilled }) {
		return ""
	}
	return "tg_op = 'UPDATE' and (" + l.unfilledRow(name, "old") + ") and current_setting('" + keyFillTable + "', true) is distinct from '" + name +
		"' and not exists (select from public.key_fills fill where fill.table_name = '" + sourceRuleFill(name) + "' and fill.done_at is not null)"
}

func (l RowSecurityList) betweenWalks(parent string, steps []propagationStep) string {
	var waiting strings.Builder
	for _, step := range steps {
		if !step.above && l[parent].SourceRule && l[step.table].SourceRuleFor != "" {
			fmt.Fprintf(&waiting, " and not (fill.table_name = '%s' and fill.done_at is not null and not exists (select from public.key_fills own where own.table_name = '%s' and own.started_at is not null))",
				step.table, sourceRuleFill(step.table))
		}
	}
	return waiting.String()
}

// declaredRowSecurityClasses is the registry before its init functions change it.
var declaredRowSecurityClasses = cloneRowSecurityClasses(RowSecurityClasses)

var droppedTables = RowSecurityList{
	"search_builtin_ranking": {Class: RowSecurityServer, Holds: "that a boot ranked keyword search with PostgreSQL's built-in text search", Surface: "relationships", Activated: true},
	"word_records_cursor":    {Class: RowSecurityServer, Holds: "the event that a pass reached", Surface: "content", Activated: true},
}

// contentInstalledRegistry is the registry that the installed content stages were rendered from.
func contentInstalledRegistry() RowSecurityList {
	classes := beforeLaterStages(beforeDirectPosts(RowSecurityClasses))
	maps.Copy(classes, droppedTables)
	return classes
}

// contentMigrationRegistry is the registry that the files of the content stages are rendered from.
func contentMigrationRegistry() RowSecurityList {
	classes := beforeDirectPosts(RowSecurityClasses)
	for name, table := range classes {
		table.ParentGuard = false
		classes[name] = table
	}
	for _, name := range retainedDocumentRevisionTables {
		table, declared := classes[name], declaredRowSecurityClasses[name]
		table.Parents, table.Owner, table.Unfound = declared.Parents, declared.Owner, declared.Unfound
		classes[name] = table
	}
	classes = beforeLaterStages(beforeIssueNames(classes))
	delete(classes, "check_ins")
	maps.Copy(classes, droppedTables)
	classes[documentRoomState] = RowSecurityTable{Class: RowSecurityOpen}
	classes["check_result_supersessions"] = RowSecurityTable{Class: RowSecurityOpen}
	classes[roleHolderRevisions] = RowSecurityTable{Class: RowSecurityOpen}
	return classes
}

func beforeLaterStages(source RowSecurityList) RowSecurityList {
	return withDeclaredSurfaces(beforeInsertPass(beforeLeftToFill(beforeNodeChanged(beforeJoinedStage(beforeOnePlan(source))))))
}

func withDeclaredSurfaces(classes RowSecurityList) RowSecurityList {
	for _, name := range relationshipRelations {
		if table, found := classes[name]; found {
			table.Surface = declaredRowSecurityClasses[name].Surface
			classes[name] = table
		}
	}
	return classes
}

func beforeJoinedStage(source RowSecurityList) RowSecurityList {
	classes := cloneRowSecurityClasses(source)
	components, versions, suggestions := classes["components"], classes["artifact_versions"], classes["write_suggestions"]
	components.FixedKeys, components.StoredAgain, suggestions.OneArtifactSearch = "", false, true
	classes["components"], classes["artifact_versions"], classes["write_suggestions"] = components, versions, suggestions
	for name, table := range classes {
		for _, edges := range []from{table.Parents, table.Targets} {
			for index := range edges {
				if edges[index].Table == "issues" && edges[index].Required != "" {
					edges[index].Late = false
				}
			}
		}
		classes[name] = table
	}
	return classes
}

func cloneRowSecurityClasses(source RowSecurityList) RowSecurityList {
	classes := maps.Clone(source)
	for name, table := range classes {
		table.Parents = slices.Clone(table.Parents)
		table.Targets = slices.Clone(table.Targets)
		table.Changes = slices.Clone(table.Changes)
		table.CustomKeyColumns = slices.Clone(table.CustomKeyColumns)
		table.CopyChanges = slices.Clone(table.CopyChanges)
		table.KeyOrder = slices.Clone(table.KeyOrder)
		classes[name] = table
	}
	return classes
}

func beforeNodeChanged(classes RowSecurityList) RowSecurityList {
	return beforeCheckIns(classes, "node.changed", roleFailedEventType)
}

var checkInEventTypes = []string{"check_in.changed", "check_in.reminded"}

func beforeCheckIns(classes RowSecurityList, other ...string) RowSecurityList {
	return beforeEventTypes(classes, slices.Concat([]string{milestoneRecordType}, checkInEventTypes, other)...)
}

func beforeEventTypes(classes RowSecurityList, kinds ...string) RowSecurityList {
	without := func(types []string) []string {
		return slices.DeleteFunc(slices.Clone(types), func(kind string) bool { return slices.Contains(kinds, kind) })
	}
	ownerless := ownerlessEventTypes
	if classes.holdDirectPosts() {
		ownerless = slices.Concat(ownerless, directPostEventTypes)
	}
	events := classes["events"]
	events.EveryProjectWhen = eventsOfEveryProject(without(judgedEventTypes), without(ownerless))
	events.Parents = withRecordParent(events.Parents, without(recordEventTypes))
	classes["events"] = events
	return classes
}

const checkInTableMigration = "20270101114856_check_ins"

func checkInRowSecuritySQL() (string, error) {
	const name = "check_ins"
	classes := RowSecurityList{name: RowSecurityClasses[name], "issues": RowSecurityClasses["issues"]}
	statements, err := rowSecuritySQL(classes, []string{name})
	if err != nil {
		return "", err
	}
	policies, err := rowSecurityPolicySQL(classes, name)
	if err != nil {
		return "", err
	}
	return statements.Columns[name] + statements.Grants + statements.Stamps + policies, nil
}

const checkInRowSecurityStart = "-- The stored project of a check-in comes from its issue.\n"

const checkInKeyFillDone = `
-- Every row is stamped from the first insert, so there is no earlier row for the key fill.
insert into public.key_fills (table_name, started_at, done_at) values ('check_ins', now(), now());
`

const checkInEventsMigration = "20270101114857_events_check_in_judged"

// RowSecurityCheckInEventsSQL renders the stamp that judges both check-in events.
func RowSecurityCheckInEventsSQL() (string, error) {
	const head = "-- " + checkInEventsMigration + ".up.sql: the stamp of events judges check_in.changed and check_in.reminded,\n" +
		"-- so that an event of these types takes the project of its issue: check_in.changed by its issue_key, and\n" +
		"-- check_in.reminded, a record that no issue owns, by the issue that its payload names. The stamp before\n" +
		"-- gave each type that nobody judged to the readers of every project.\n" +
		"--\n" +
		"-- Locks: none on a table. The function reads the same columns as before, so the triggers that the\n" +
		"-- content stages made stay as they are.\n"
	return eventsStampSQL(head, beforeDirectPosts(RowSecurityClasses))
}

// RowSecurityCheckInEventsDownSQL restores the stamp installed by the role-failure migration.
func RowSecurityCheckInEventsDownSQL() (string, error) {
	const head = "-- Restores events_row_security_stamp as 20261231093547 made it, including issue.role_failed.\n" +
		"-- Run it only once no process serves a build that writes check-in events.\n"
	return eventsStampSQL(head, beforeCheckIns(beforeDirectPosts(RowSecurityClasses)))
}

const milestoneEventsMigration = "20270101192950_events_milestone_judged"

// RowSecurityMilestoneEventsSQL renders the stamp that takes the project of a milestone record from the issue it names.
func RowSecurityMilestoneEventsSQL() (string, error) {
	const head = "-- " + milestoneEventsMigration + ".up.sql: a milestone record takes the project of the issue in its payload.\n" +
		"-- This replaces the stamp function and takes no locks on tables.\n"
	return eventsStampSQL(head, contentNewestRegistry())
}

// RowSecurityMilestoneEventsDownSQL restores the stamp installed by the reply preview migration.
func RowSecurityMilestoneEventsDownSQL() (string, error) {
	const head = "-- Restores events_row_security_stamp as " + replyPreviewKeysMigration + ".up.sql made it.\n" +
		"-- Run it only once no process serves a build that writes milestone.recorded.\n"
	return eventsStampSQL(head, beforeEventTypes(contentNewestRegistry(), milestoneRecordType))
}

func withRecordParent(parents from, types []string) from {
	parents = slices.Clone(parents)
	for index, parent := range parents {
		if parent.Table == "issues" && strings.HasSuffix(parent.On, recordIssueOn) {
			parents[index].On = recordParent(types).On
		}
	}
	return parents
}
