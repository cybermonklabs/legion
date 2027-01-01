package store

import (
	"fmt"
	"slices"
	"strings"
)

func (l RowSecurityList) ownerGuardRowsFrom(name string, copied bool, read *stampSourceCache) (string, error) {
	table := l[name]
	var rows []string
	for _, parent := range table.Targets {
		if parent.Copy != copied {
			continue
		}
		above, found := l[parent.Table]
		if !found {
			return "", fmt.Errorf("%s has unknown target %s", name, parent.Table)
		}
		if !l.gives(parent) {
			continue
		}
		if !table.sessionTuplesBefore && parent.Table == "agent_sessions" && !parent.Second && !parent.Copy {
			named, _, err := namedSession(parent)
			if err != nil {
				return "", err
			}
			present := "exists (select from public.agent_sessions p where " + parent.On + ")"
			if read != nil {
				present = read.exists(parent, "")
			}
			rows = append(rows, "select '{}'::text[] as parties where ("+named+") and not "+present)
		}
		if parent.Second {
			if above.HasTargets() {
				row := "select p.target_parties as parties from public." + parent.Table + " p where " + parent.On + " and p.target_owner_required"
				if read != nil {
					row = read.rows(parent, "p.target_parties", "parties", "p.target_owner_required", stampParties)
				}
				rows = append(rows, row)
			}
		} else if l.HoldsOwner(parent.Table) {
			row := "select p." + above.PartiesColumn() + " as parties from public." + parent.Table + " p where " + parent.On + " and p." + above.KeyColumn() + " is null and p." + above.OwnerColumn() + " is not null"
			if read != nil {
				row = read.rows(parent, "p."+above.PartiesColumn(), "parties", "p."+above.KeyColumn()+" is null and p."+above.OwnerColumn()+" is not null", stampParties)
			}
			rows = append(rows, row)
		}
	}
	if len(rows) == 0 {
		return "select null::text[] as parties where false", nil
	}
	return strings.Join(rows, " union all "), nil
}

func ownerIntersection(rows string) string {
	return `array(select person from (select distinct unnest(parties) as person from (` + rows + `) source) candidates
		where not exists (select from (` + rows + `) required where not coalesce(candidates.person = any(required.parties), false)) order by person)`
}

func (l RowSecurityList) ownerGuard(name string, copying bool, read *stampSourceCache) (required, parties string, err error) {
	live, err := l.ownerGuardRowsFrom(name, false, read)
	if err != nil {
		return "", "", err
	}
	copied := "select t.copied_parties as parties where t.copied_owner_required"
	if !copying {
		source, err := l.ownerGuardRowsFrom(name, true, read)
		if err != nil {
			return "", "", err
		}
		copied += " union all select parties from (" + source + ") source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null"
	}
	rows := live + " union all " + copied
	return "exists(select from (" + rows + ") required)", ownerIntersection(rows), nil
}

func (l RowSecurityList) copiedSourcesReady(name string) string {
	return l.copiedSourcesReadyFrom(name, nil)
}

func (l RowSecurityList) copiedSourcesReadyFrom(name string, read *stampSourceCache) string {
	ready := l.sourcesReady(l[name].edges(), true, read)
	if missing := l.missingSource(edgesThatCopy(l[name].edges(), true), read); missing != "" {
		ready += " and not (" + missing + ")"
	}
	if name == "going_request_sources" || name == "going_events" || name == "going_request_posts" {
		ready = "(" + ready + ") and (" + goingEvidenceSourcePresent(l, name, read) + ")"
	}
	if slices.Contains(goingRunRecords, name) {
		run, noted := l[name].Parents[0], fmt.Sprintf("p.shape >= %d", GoingRunShapeWithSources)
		if read != nil {
			noted = read.exists(run, noted)
		} else {
			noted = "exists (select from public." + run.Table + " p where (" + run.On + ") and " + noted + ")"
		}
		ready = "(" + ready + ") and " + noted
	}
	return ready
}

func (l RowSecurityList) liveTargetsReady(name string, read *stampSourceCache) string {
	return l.sourcesReady(l[name].Targets, false, read)
}

func (l RowSecurityList) holdsNobody(edge RowSecurityParent) string {
	above := l[edge.Table]
	switch {
	case edge.Second && slices.Contains(l.reachableMarkers()[edge.Table], NobodyTarget):
		return above.holdsMarker("p."+above.TargetColumn(), []string{NobodyTarget})
	case !edge.Second && !above.TargetOnly && l.missingSource(above.Parents, nil) != "":
		return "p." + above.KeyColumn() + " = '" + NobodyTarget + "'"
	}
	return ""
}

func edgesThatCopy(edges []RowSecurityParent, copy bool) []RowSecurityParent {
	return slices.DeleteFunc(slices.Clone(edges), func(edge RowSecurityParent) bool { return edge.Copy != copy })
}

func (l RowSecurityList) missingSource(edges []RowSecurityParent, read *stampSourceCache) string {
	return l.missingSourceUsing(edges, func(edge RowSecurityParent) string {
		if read != nil {
			return read.present(edge)
		}
		return "exists (select from public." + edge.Table + " p where " + edge.On + ")"
	})
}

func (l RowSecurityList) missingSourceUsing(edges []RowSecurityParent, sourcePresent func(RowSecurityParent) string) string {
	var missing []string
	for _, edge := range edges {
		if edge.Required == "" || !l.gives(edge) {
			continue
		}
		if one := "(" + edge.Required + ") and not " + sourcePresent(edge); !slices.Contains(missing, one) {
			missing = append(missing, one)
		}
	}
	return strings.Join(missing, " or ")
}

func (l RowSecurityList) missingTarget(name string, read *stampSourceCache) string {
	missing := l.missingSource(edgesThatCopy(l[name].edges(), false), read)
	copied := l.missingSource(edgesThatCopy(l[name].edges(), true), read)
	if name == "going_request_sources" || name == "going_events" {
		copied = "not (" + goingEvidenceSourcePresent(l, name, read) + ")"
	}
	if copied == "" {
		return missing
	}
	if missing != "" {
		missing += " or "
	}
	return missing + "(t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and (" + copied + ")"
}

func (l RowSecurityList) sourcesReady(parents []RowSecurityParent, copied bool, read *stampSourceCache) string {
	var ready []string
	for _, parent := range parents {
		above := l[parent.Table]
		if parent.Copy != copied || !l.gives(parent) || !above.Keyed() || len(above.CustomKeyColumns) != 0 {
			continue
		}
		unready := l.unfilledKeys(parent.Table, "p")
		if held := l.holdsNobody(parent); copied && held != "" {
			unready = "(" + unready + ") or " + held
		}
		exists := "exists (select from public." + parent.Table + " p where (" + parent.On + ") and (" + unready + "))"
		if read != nil {
			exists = read.exists(parent, unready)
		}
		ready = append(ready, "not "+exists)
	}
	if len(ready) == 0 {
		return "true"
	}
	return strings.Join(ready, " and ")
}

func (l RowSecurityList) protectionColumns(name string) []string {
	table := l[name]
	var columns []string
	for _, column := range RowSecurityColumns(l, name) {
		columns = append(columns, column.Name)
	}
	if table.HasTargets() {
		columns = append(columns, "copied_project_keys", "copied_owner_required", "copied_parties")
	}
	if table.Writer {
		columns = append(columns, "writer_project", "writer_person", "writer_recorded", "writer_decides", "writer_project_known", "writer_origin", "recipient_project")
	}
	if table.Recipient != "" {
		for _, column := range recipientDecisionColumns {
			columns = append(columns, column.Name)
		}
	}
	return columns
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
` + RowSecurityClasses.commentSideTableWatermarkSQL(commentSideTables, map[string][]string{"comment_deliveries": {"error_author"}}), nil
}

// RowSecurityErrorAuthorMarkDownSQL renders that function as it was before.
func RowSecurityErrorAuthorMarkDownSQL() (string, error) {
	return RowSecurityClasses.commentSideTableWatermarkSQL(commentSideTables, nil), nil
}
