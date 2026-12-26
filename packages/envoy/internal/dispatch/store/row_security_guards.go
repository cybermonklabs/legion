package store

import (
	"fmt"
	"slices"
	"strings"
)

func (l RowSecurityList) ownerGuardRows(name string, copied bool) (string, error) {
	return l.ownerGuardRowsFrom(name, copied, nil)
}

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
		if parent.Column != "" {
			row := "select p.previous_parties as parties from public." + parent.Table + " p where " + parent.On + " and p." + parent.Column + " is null and p.previous_parties is not null"
			if read != nil {
				row = read.rows(parent, "p.previous_parties", "parties", "p."+parent.Column+" is null and p.previous_parties is not null", stampParties)
			}
			rows = append(rows, row)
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
			row := "select p." + above.PartiesColumn() + " as parties from public." + parent.Table + " p where " + parent.On + " and p." + above.KeyColumn() + " is null and p.owner is not null"
			if read != nil {
				row = read.rows(parent, "p."+above.PartiesColumn(), "parties", "p."+above.KeyColumn()+" is null and p.owner is not null", stampParties)
			}
			rows = append(rows, row)
		}
		if above.Reader {
			row := "select array['person:' || p.reader_person] as parties from public." + parent.Table + " p where " + parent.On + " and p.reader_person is not null"
			if read != nil {
				row = read.rows(parent, "array['person:' || p.reader_person]", "parties", "p.reader_person is not null", stampParties)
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

func (l RowSecurityList) readerRows(name string, copied bool) string {
	return l.readerRowsFrom(name, copied, nil)
}

func (l RowSecurityList) readerRowsFrom(name string, copied bool, read *stampSourceCache) string {
	var readers []string
	for _, parent := range l[name].edges() {
		above := l[parent.Table]
		if parent.Copy == copied && parent.Column == "" && above.Reader && l.gives(parent) {
			rows := "select p.reader_person as person from public." + parent.Table + " p where " + parent.On + " and p.reader_person is not null"
			if read != nil {
				rows = read.rows(parent, "p.reader_person", "person", "p.reader_person is not null", stampPeople)
			}
			readers = append(readers, rows)
		}
	}
	if len(readers) == 0 {
		return "select null::text as person where false"
	}
	return strings.Join(readers, " union all ")
}

func (l RowSecurityList) readerOfRow(name string, copying bool, read *stampSourceCache) string {
	readers := []string{l.readerRowsFrom(name, false, read), "select unnest(t.copied_reader_people) as person"}
	if !copying {
		pending := "t.copied_reader_people is null"
		if l[name].HasTargets() {
			pending += " or array_position(t.copied_project_keys, null) is not null"
		}
		readers = append(readers, "select person from ("+l.readerRowsFrom(name, true, read)+") source where "+pending)
	}
	if name == "asks" || name == "comments" {
		kind := "ask"
		if name == "comments" {
			kind = "comment"
		}
		author := "select coalesce(nullif(public.user_threads_login(p.made_by ->> 'owner'), ''), case when p.made_by ->> 'kind' = 'user' then public.user_threads_login(p.made_by ->> 'id') end, '') as person from public.graph_nodes p where p.kind = '" + kind + "' and p.id = t.id::text and p.visibility = 'author'"
		if read != nil {
			author = read.auxiliaryRows(rowOf("graph_nodes", "p.kind = '"+kind+"' and p.id = t.id::text"), "coalesce(nullif(public.user_threads_login(p.made_by ->> 'owner'), ''), case when p.made_by ->> 'kind' = 'user' then public.user_threads_login(p.made_by ->> 'id') end, '')", "person", "p.visibility = 'author'", stampPeople)
		}
		readers = append(readers, "select t.reader_person as person where t.reader_person is not null", author)
	}
	return "(select case when count(distinct person) > 1 then '' else min(person) end from (" + strings.Join(readers, " union all ") + ") readers)"
}

func (l RowSecurityList) copiedSourcesReady(name string) string {
	return l.copiedSourcesReadyFrom(name, nil)
}

func (l RowSecurityList) copiedSourcesReadyFrom(name string, read *stampSourceCache) string {
	ready := l.sourcesReady(l[name].edges(), true, read)
	if name == "going_request_sources" || name == "going_events" || name == "going_request_posts" {
		ready = "(" + ready + ") and (" + goingEvidenceSourcePresentFrom(l, name, read) + ")"
	}
	if known := liveRowSecuritySourcesKnown(name, l[name], "t"); known != "" {
		ready = known + " and (" + ready + ")"
	}
	return ready
}

func (l RowSecurityList) liveTargetsReady(name string, read *stampSourceCache) string {
	parents := l[name].Targets
	if extra := l.laterReaderParents(name); len(extra) != 0 {
		parents = slices.Concat(parents, extra)
	}
	return l.sourcesReady(parents, false, read)
}

func (l RowSecurityList) laterReaderParents(name string) []RowSecurityParent {
	table := l[name]
	if table.TargetOnly {
		return nil
	}
	var parents []RowSecurityParent
	for index, parent := range table.Parents {
		if index == 0 || parent.Copy || parent.Column != "" || !l[parent.Table].Reader || !l.gives(parent) {
			continue
		}
		if slices.ContainsFunc(table.Targets, func(target RowSecurityParent) bool {
			return !target.Copy && target.Table == parent.Table && target.On == parent.On
		}) {
			continue
		}
		parents = append(parents, parent)
	}
	return parents
}

func (l RowSecurityList) sourcesReady(parents []RowSecurityParent, copied bool, read *stampSourceCache) string {
	var ready []string
	for _, parent := range parents {
		above := l[parent.Table]
		if parent.Copy != copied || parent.Column != "" || !l.gives(parent) || !above.Keyed() || len(above.CustomKeyColumns) != 0 {
			continue
		}
		exists := "exists (select from public." + parent.Table + " p where (" + parent.On + ") and (" + l.unfilledKeys(parent.Table, "p") + "))"
		if read != nil {
			exists = read.exists(parent, l.unfilledKeys(parent.Table, "p"))
		}
		ready = append(ready, "not "+exists)
	}
	if len(ready) == 0 {
		return "true"
	}
	return strings.Join(ready, " and ")
}

func (l RowSecurityList) semanticChange(name string) string {
	table := l[name]
	var columns []string
	for _, column := range RowSecurityColumns(l, name) {
		columns = append(columns, column.Name)
	}
	if table.HasTargets() {
		columns = append(columns, "copied_project_keys", "copied_owner_required", "copied_parties")
	}
	if table.Reader {
		columns = append(columns, "copied_reader_people")
	}
	if table.Writer {
		columns = append(columns, "writer_project", "writer_person", "writer_recorded", "writer_decides", "writer_project_known", "writer_origin", "recipient_project")
	}
	if table.decidesRecipient() {
		for _, column := range recipientDecisionColumns {
			columns = append(columns, column.Name)
		}
	}
	if name == "asks" || name == "comments" || name == "messages" {
		columns = append(columns, "previous_project_key", "previous_parties")
	}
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
        and (to_jsonb(new) is distinct from to_jsonb(old) or pg_trigger_depth() > 1) then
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
        and new.comment_id = old.comment_id and (to_jsonb(new) is distinct from to_jsonb(old) or pg_trigger_depth() > 1) then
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
			"comment_list_mark_scope(uuid[])",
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
	var unchanged []string
	for _, table := range []string{"comment_mentions", "comment_deliveries"} {
		if slices.Contains(tables, table) {
			unchanged = append(unchanged, "(tg_table_name = '"+table+"' and not ("+l.semanticChange(table)+"))")
		}
	}
	if len(unchanged) != 0 {
		fmt.Fprintf(&sql, `create or replace function public.comment_side_table_watermark() returns trigger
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
	return sql.String()
}
