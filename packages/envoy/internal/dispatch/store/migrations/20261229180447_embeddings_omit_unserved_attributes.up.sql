-- Embedded document and issue text omits reader-scoped plan bindings and unserved block attributes.
-- Roll back the image alone; keep these functions and the owed-window marks.
-- The repair reads current plan_task and ask block texts by their history keys, marks only changed
-- documents, and deletes their windows through embeddings_window_owner before another answer can commit.

set local lock_timeout = '500ms';

create function public.document_without_unserved_attributes(markdown text) returns text
language sql immutable parallel safe strict as $function$
  select case when strpos(markdown, ':::') = 0 then markdown else (
    select string_agg(case
      when line ~ $opener$^[[:blank:]>]*(?:(?:[-+*]|[0-9]{1,9}[.)])[[:blank:]>]+)*:{3,}plan_task[{].*[}][[:blank:]\r]*$$opener$
      then public.search_without_plan_bindings(line)
      when line ~ $opener$^[[:blank:]>]*(?:(?:[-+*]|[0-9]{1,9}[.)])[[:blank:]>]+)*:{3,}ask[{].*[}][[:blank:]\r]*$$opener$
      then regexp_replace(line, $attribute$([[:blank:]{])(?:state|answered_by|answered_at|selected|answer|invalid|copied_from|copied_from_document)[[:blank:]]*=[[:blank:]]*"[^"]*"|("[^"]*")$attribute$, '\1\2', 'g')
      when line ~ $opener$^[[:blank:]>]*(?:(?:[-+*]|[0-9]{1,9}[.)])[[:blank:]>]+)*:{3,}decision[{].*[}][[:blank:]\r]*$$opener$
      then regexp_replace(line, $attribute$([[:blank:]{])(?:decided_by|kept_by|kept_text_sum)[[:blank:]]*=[[:blank:]]*"[^"]*"|("[^"]*")$attribute$, '\1\2', 'g')
      else line end, chr(10) order by position)
    from string_to_table(markdown, chr(10)) with ordinality as lines(line, position)
  ) end
$function$;

create or replace function public.issue_embedding_text(title text, spec text) returns text
language sql immutable parallel safe as $$
  select case when cleaned is null or cleaned !~ '[^[:space:]]' then title else title || E'\n\n' || cleaned end
  from (select public.document_without_unserved_attributes(spec) as cleaned) s
$$;

create function public.embeddings_enqueue_document_window(p_kind text, p_id text, p_text text, p_covers text[]) returns void
language plpgsql as $$
declare
  v_hash text := encode(sha256(convert_to(p_text, 'UTF8')), 'hex');
begin
  insert into public.embeddings (kind, id, text_snapshot, content_hash, covers, project_key)
  values (p_kind, p_id, p_text, v_hash, p_covers, public.embeddings_owner_project_key(p_kind, p_id))
  on conflict (kind, id) do update
    set text_snapshot = excluded.text_snapshot,
        content_hash = excluded.content_hash,
        covers = excluded.covers,
        project_key = excluded.project_key,
        attempt_count = 0,
        confirmed_failures = 0,
        next_attempt_at = now(),
        dead = false,
        dead_model = null,
        pending_since = now()
    where embeddings.content_hash is distinct from excluded.content_hash;
  if found then
    perform pg_notify('dispatch_embeddings', '');
  end if;
end;
$$;

create or replace function public.embeddings_enqueue_window(p_kind text, p_id text, p_text text, p_covers text[]) returns void
language plpgsql as $$
begin
  if p_kind = 'document_block' and exists (
    select from public.document_blocks b
    where b.artifact_id = split_part(p_id, '#', 1)::uuid and b.type in ('plan_task', 'ask')
  ) then
    raise exception 'document windows require the current attribute reader' using errcode = '55000';
  end if;
  perform public.embeddings_enqueue_document_window(p_kind, p_id, p_text, p_covers);
end;
$$;

create temporary table embedding_attribute_documents on commit drop as
select distinct b.artifact_id
from public.document_blocks b
join public.document_block_history h
  on h.artifact_id = b.artifact_id and h.block_id = b.block_id and h.version = b.changed_version
where b.type in ('plan_task', 'ask')
  and h.text is distinct from public.document_without_unserved_attributes(h.text);

update public.document_block_versions v
set windows_owed_at = coalesce(v.windows_owed_at, now())
from embedding_attribute_documents d
where v.artifact_id = d.artifact_id;

delete from public.embeddings e using embedding_attribute_documents d
where e.kind = 'document_block'
  and e.kind in ('document_block', 'comment_block', 'message_block', 'ask_part')
  and split_part(e.id, '#', 1) = d.artifact_id::text;

update public.embeddings e
set text_snapshot = s.text,
    content_hash = encode(sha256(convert_to(s.text, 'UTF8')), 'hex'),
    embedding = null, embedded_hash = null, model = null,
    attempt_count = 0, confirmed_failures = 0, next_attempt_at = now(),
    dead = false, dead_model = null, pending_since = now()
from public.issues i
cross join lateral (select public.issue_embedding_text(i.title, public.issue_embedding_spec(i.key)) as text offset 0) s
where e.kind = 'issue' and e.id = i.key and e.text_snapshot is distinct from s.text;

select pg_notify('dispatch_embeddings', '');
