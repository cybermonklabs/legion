package store

import "strings"

func searchTermQueueSourceMatchSQL() string {
	return `s.id = t.id and s.xid = t.xid and s.kind = t.kind
		and s.issue_key is not distinct from t.issue_key
		and s.artifact_id is not distinct from t.artifact_id
		and s.item_id is not distinct from t.item_id
		and s.old_search is not distinct from t.old_search`
}

func searchTermQueueExpectedKeysSQL() string {
	return `select p.project_key as key_project_key, p.owner as key_owner, p.parties as key_parties,
		p.target_project_keys as key_target_project_keys, p.target_owner_required as key_target_owner_required,
		p.target_parties as key_target_parties, p.reader_person as key_reader_person
		from public.search_term_queue_sources s
		cross join lateral jsonb_to_record(public.dispatch_search_term_protection(s.source_before, s.source_after))
			as p(project_key text, owner text, parties text[], target_project_keys text[], target_owner_required boolean,
				target_parties text[], reader_person text)
		where ` + searchTermQueueSourceMatchSQL()
}

func searchTermQueueCompleteSQL() string {
	return `exists (select from public.search_term_queue_sources s where ` + searchTermQueueSourceMatchSQL() + `
		and public.dispatch_search_term_protection_complete(s.source_before, s.source_after))`
}

func searchTermQueueFillStatementSQL() string {
	return `select public.dispatch_search_term_fill($1::tid, $2::tid)`
}

func searchTermQueueStampSQL() string {
	return `create or replace function public.search_term_queue_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.search_term_queue;
  k record;
begin
  if tg_op = 'UPDATE' then
    if (new.id, new.xid, new.kind, new.issue_key, new.artifact_id, new.item_id, new.old_search)
      is distinct from (old.id, old.xid, old.kind, old.issue_key, old.artifact_id, old.item_id, old.old_search) then
      raise exception 'queued search source identity is immutable' using errcode = 'check_violation';
    end if;
  end if;
  perform public.dispatch_search_term_capture_live(new);
  t := new;
  select * into k from (` + searchTermQueueExpectedKeysSQL() + `) expected;
  if not found then
    if tg_op = 'INSERT' then
      raise exception 'the actual source of search_term_queue is missing' using errcode = 'foreign_key_violation';
    end if;
    return old;
  end if;
  new.project_key := k.key_project_key;
  new.owner := k.key_owner;
  new.parties := k.key_parties;
  new.target_project_keys := k.key_target_project_keys;
  new.target_owner_required := k.key_target_owner_required;
  new.target_parties := k.key_target_parties;
  new.reader_person := k.key_reader_person;
  new.copied_project_keys := k.key_target_project_keys;
  new.copied_owner_required := k.key_target_owner_required;
  new.copied_parties := k.key_target_parties;
  new.copied_reader_people := case when k.key_reader_person is null then '{}'::text[] else array[k.key_reader_person] end;
  return new;
end $$;
revoke all on function public.search_term_queue_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update on public.search_term_queue
  for each row execute function public.search_term_queue_row_security_stamp();
alter table public.search_term_queue enable trigger zz_row_security_stamp;
`
}

// RowSecurityRetainedSearchMaintenanceSQL renders the final queue and coverage contracts after source capture exists.
func RowSecurityRetainedSearchMaintenanceSQL(classes RowSecurityList) (string, error) {
	predicate, err := RowSecurityPredicate(classes, "search_term_queue", "", RowSecurityViewer{
		Projects: "(select public.dispatch_viewer_projects())",
		Open:     "(select public.dispatch_viewer_open())",
		Parties:  "(select public.dispatch_viewer_parties())",
	})
	if err != nil {
		return "", err
	}
	var sql strings.Builder
	sql.WriteString(searchTermQueueStampSQL())
	sql.WriteString("drop policy if exists dispatch_row_security on public.search_term_queue;\ncreate policy dispatch_row_security on public.search_term_queue to dispatch_app using (")
	sql.WriteString(predicate)
	sql.WriteString(") with check (")
	sql.WriteString(predicate)
	sql.WriteString(");\n")
	coverage, err := classes.stampSQL("search_coverage_issues")
	if err != nil {
		return "", err
	}
	sql.WriteString(coverage)
	return sql.String(), nil
}

// RetainedSearchMaintenanceIdentity names the source-capture and coverage-serialization objects.
func RetainedSearchMaintenanceIdentity() StorageIdentity {
	return StorageIdentity{
		Tables: []string{"public.search_term_queue", "public.search_term_queue_sources", "public.search_coverage_issues"},
		Triggers: []StorageTrigger{
			{Table: "public.search_term_queue", Name: "search_term_queue_source_drain"},
			{Table: "public.search_term_queue", Name: "search_term_queue_source_truncate"},
		},
		Parts: []string{`select case when count(*) = 10 then string_agg(concat_ws(' ', t.tgrelid, t.tgname, t.oid, t.xmin, p.oid, p.xmin), ',' order by t.tgrelid, t.tgname) end
			from (values ('public.asks', 'asks_search_term_queue_delete'), ('public.comments', 'comments_search_term_queue_delete'),
				('public.issues', 'issues_search_term_queue_delete'), ('public.messages', 'messages_search_term_queue_delete'),
				('public.asks', 'asks_search_term_queue'), ('public.comments', 'comments_search_term_queue'),
				('public.issues', 'issues_search_term_queue'), ('public.messages', 'messages_search_term_queue'),
				('public.document_search', 'document_search_term_queue'), ('public.search_term_queue', 'zz_row_security_stamp')) kept(relation, name)
			join pg_trigger t on t.tgrelid = kept.relation::regclass and t.tgname = kept.name and t.tgenabled = 'O'
			join pg_proc p on p.oid = t.tgfoid`},
		Definitions: []string{
			"public.dispatch_search_term_source_keys(jsonb)",
			"public.dispatch_search_term_protection(jsonb,jsonb)",
			"public.dispatch_search_term_protection_complete(jsonb,jsonb)",
			"public.dispatch_search_term_enqueue(text,text,uuid,uuid,tsvector,jsonb,jsonb)",
			"public.dispatch_search_term_capture_live(public.search_term_queue)",
			"public.dispatch_search_term_fill(tid,tid)",
			"public.dispatch_search_term_source_drain()",
			"public.dispatch_search_term_source_truncate()",
			"public.search_term_queue_row_security_stamp()",
			"public.asks_search_term_queue()",
			"public.comments_search_term_queue()",
			"public.issues_search_term_queue()",
			"public.messages_search_term_queue()",
			"public.document_search_term_queue()",
			"public.search_coverage_issue_refresh(text)",
		},
	}
}
