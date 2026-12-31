-- No comment list shows who wrote a delivery's error text. So a change of error_author alone, which the key fill makes on
-- older rows, leaves the list's mark and its ETag as they were.
create or replace function public.comment_side_table_watermark() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  written uuid[] := array[]::uuid[];
  written_comment uuid;
  list record;
begin
  if tg_op = 'UPDATE' and ((tg_table_name = 'comment_mentions' and not ((to_jsonb(old) - array['project_key']::text[]) is distinct from (to_jsonb(new) - array['project_key']::text[]))) or (tg_table_name = 'comment_deliveries' and not ((to_jsonb(old) - array['project_key', 'target_project_keys', 'target_owner_required', 'target_parties', 'copied_project_keys', 'copied_owner_required', 'copied_parties', 'error_author']::text[]) is distinct from (to_jsonb(new) - array['project_key', 'target_project_keys', 'target_owner_required', 'target_parties', 'copied_project_keys', 'copied_owner_required', 'copied_parties', 'error_author']::text[])))) then return null; end if;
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
