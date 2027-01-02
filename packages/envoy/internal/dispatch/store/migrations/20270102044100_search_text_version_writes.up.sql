-- 20270102044100_search_text_version_writes.up.sql — the two functions that write a row of search_text_versions.
--
-- The words of a row stand in its event, its comment or message, or the row that kept them, and each read takes them
-- from there. The column body still has them too, because the server of the release before reads it. Only these two
-- functions name it: the keyword fill gives them the words, and the release that takes the column away replaces them,
-- while servers that call them still run.
--
-- search_text_version_add writes a new row and answers whether it did. Where again is true it passes over a row that
-- stands already, and otherwise such a row fails the call. search_text_version_rewrite gives a row other words, and
-- answers whether the row is there. Both take the vector from the caller, who makes it from the same words, and both run
-- with the rights of their caller, so each policy of the table holds.
--
-- The release before calls neither and writes the table itself, so a rollback is an image rollback.
create function public.search_text_version_add(
  p_kind text, p_id text, p_issue_key text, p_project_key text, p_event_id bigint, p_event_seq integer, p_started_at timestamptz,
  p_words text, p_body_from text, p_spec_artifact_id uuid, p_spec_version integer, p_search tsvector, again boolean) returns boolean
language plpgsql
set search_path = pg_catalog
as $$
begin
  if again and exists (select from public.search_text_versions v where v.kind = p_kind and v.id = p_id and v.event_seq = p_event_seq) then
    return false;
  end if;
  insert into public.search_text_versions
         (kind, id, issue_key, project_key, event_id, event_seq, started_at, body, body_from, spec_artifact_id, spec_version, search)
  values (p_kind, p_id, p_issue_key, p_project_key, p_event_id, p_event_seq, p_started_at, p_words, p_body_from, p_spec_artifact_id,
          p_spec_version, p_search);
  return true;
end
$$;

create function public.search_text_version_rewrite(
  p_kind text, p_id text, p_event_seq integer, p_words text, p_body_from text, p_search tsvector) returns boolean
language plpgsql
set search_path = pg_catalog
as $$
begin
  update public.search_text_versions v set body = p_words, body_from = p_body_from, search = p_search
   where v.kind = p_kind and v.id = p_id and v.event_seq = p_event_seq;
  return found;
end
$$;

revoke execute on function
  public.search_text_version_add(text, text, text, text, bigint, integer, timestamptz, text, text, uuid, integer, tsvector, boolean),
  public.search_text_version_rewrite(text, text, integer, text, text, tsvector) from public;
grant execute on function
  public.search_text_version_add(text, text, text, text, bigint, integer, timestamptz, text, text, uuid, integer, tsvector, boolean),
  public.search_text_version_rewrite(text, text, integer, text, text, tsvector) to dispatch_app;
