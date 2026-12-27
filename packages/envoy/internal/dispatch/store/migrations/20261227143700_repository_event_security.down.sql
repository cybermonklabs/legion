set local lock_timeout = '500ms';
create or replace function public.dispatch_person_words_event_keys(topic text, since timestamptz, through timestamptz) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select t.id
    from public.events t
   where t.actor->>'kind' = 'user' and t.type in ('ask.answered', 'comment.created', 'message.created', 'message.answered', 'ask.resolved')
     and t.published_destinations @> array[topic]
     and t.created_at >= since and t.created_at <= through
     and (not (select public.dispatch_request_role()) or ((("t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("t"."reader_person" is null or ('person:' || "t"."reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open()))))))
$$;
revoke all on function public.dispatch_person_words_event_keys(text, timestamptz, timestamptz) from public;
grant execute on function public.dispatch_person_words_event_keys(text, timestamptz, timestamptz) to dispatch_app;
create or replace function public.dispatch_session_write_event_keys(written_on text, session_id text, after_id bigint, left_out_comments text[], most integer) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select t.id
    from public.events t
   where t.actor->>'kind' = 'session' and t.type in ('message.created', 'comment.created', 'ask.opened') and t.issue_key is not null
     and t.issue_key = written_on
     and t.actor->>'id' = session_id
     and t.id > after_id
     and (t.type <> 'comment.created' or not coalesce(split_part(t.payload->>'body', E'\n', 1) ~ any(left_out_comments), false))
     and (not (select public.dispatch_request_role()) or ((("t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("t"."reader_person" is null or ('person:' || "t"."reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open()))))))
   order by t.id desc
   limit most
$$;
revoke all on function public.dispatch_session_write_event_keys(text, text, bigint, text[], integer) from public;
grant execute on function public.dispatch_session_write_event_keys(text, text, bigint, text[], integer) to dispatch_app;
create or replace function public.dispatch_session_failed_delivery_event_keys(session_id text, since timestamptz, through timestamptz) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select t.id
    from public.events t
   where t.actor->>'kind' = 'session' and t.type = 'message.delivery' and t.payload->>'state' = 'failed'
     and t.actor->>'id' = session_id
     and t.created_at >= since and t.created_at <= through
     and (not (select public.dispatch_request_role()) or ((("t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("t"."reader_person" is null or ('person:' || "t"."reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open()))))))
$$;
revoke all on function public.dispatch_session_failed_delivery_event_keys(text, timestamptz, timestamptz) from public;
grant execute on function public.dispatch_session_failed_delivery_event_keys(text, timestamptz, timestamptz) to dispatch_app;
create or replace function public.dispatch_session_last_event_keys(session_ids text[]) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select newest.id
    from (select distinct s.id from unnest(session_ids) s(id)) s
    cross join lateral (
      select t.id
        from public.events t
       where t.actor->>'kind' = 'session' and t.actor->>'id' = s.id
         and (not (select public.dispatch_request_role()) or ((("t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("t"."reader_person" is null or ('person:' || "t"."reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open()))))))
       order by t.created_at desc
       limit 1
    ) newest
$$;
revoke all on function public.dispatch_session_last_event_keys(text[]) from public;
grant execute on function public.dispatch_session_last_event_keys(text[]) to dispatch_app;
create or replace function public.dispatch_issue_blocker_event_keys(blocker_key text, through timestamptz) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select t.id
    from public.events t
   where t.type in ('issue.created', 'issue.updated', 'issue.closed')
     and t.payload->'blocked_by' @> jsonb_build_array(blocker_key)
     and t.created_at <= through
     and (not (select public.dispatch_request_role()) or ((("t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("t"."reader_person" is null or ('person:' || "t"."reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open()))))))
$$;
revoke all on function public.dispatch_issue_blocker_event_keys(text, timestamptz) from public;
grant execute on function public.dispatch_issue_blocker_event_keys(text, timestamptz) to dispatch_app;
create or replace function public.dispatch_issue_parent_event_keys(parent_keys text[], through timestamptz) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select t.id
    from public.events t
   where t.type in ('issue.created', 'issue.updated', 'issue.closed')
     and t.payload->>'parent' is not null
     and t.payload->>'parent' = any(parent_keys)
     and t.created_at <= through
     and (not (select public.dispatch_request_role()) or ((("t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("t"."reader_person" is null or ('person:' || "t"."reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open()))))))
$$;
revoke all on function public.dispatch_issue_parent_event_keys(text[], timestamptz) from public;
grant execute on function public.dispatch_issue_parent_event_keys(text[], timestamptz) to dispatch_app;
create or replace function public.dispatch_artifact_deleted_event_keys(artifact_ids text[]) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select t.id
    from public.events t
   where t.type in ('artifact.removed', 'artifact.restored')
     and t.payload->'artifact'->>'id' = any(artifact_ids)
     and (not (select public.dispatch_request_role()) or ((("t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("t"."reader_person" is null or ('person:' || "t"."reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open()))))))
$$;
revoke all on function public.dispatch_artifact_deleted_event_keys(text[]) from public;
grant execute on function public.dispatch_artifact_deleted_event_keys(text[]) to dispatch_app;
create or replace function public.dispatch_artifact_renamed_event_keys(artifact_ids text[]) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select t.id
    from public.events t
   where t.type = 'artifact.renamed'
     and t.payload->'artifact'->>'id' = any(artifact_ids)
     and (not (select public.dispatch_request_role()) or ((("t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("t"."reader_person" is null or ('person:' || "t"."reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open()))))))
$$;
revoke all on function public.dispatch_artifact_renamed_event_keys(text[]) from public;
grant execute on function public.dispatch_artifact_renamed_event_keys(text[]) to dispatch_app;
create or replace function public.dispatch_artifact_version_event_keys(artifact_ids text[], version_numbers text[]) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select found.id
    from (select distinct k.artifact, k.number from unnest(artifact_ids, version_numbers) k(artifact, number)) k
    cross join lateral (
      select t.id
        from public.events t
       where t.type = 'artifact.version'
         and t.payload->>'artifact_id' = k.artifact and t.payload->'version'->>'number' = k.number
         and (not (select public.dispatch_request_role()) or ((("t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("t"."reader_person" is null or ('person:' || "t"."reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open()))))))
       offset 0
    ) found
$$;
revoke all on function public.dispatch_artifact_version_event_keys(text[], text[]) from public;
grant execute on function public.dispatch_artifact_version_event_keys(text[], text[]) to dispatch_app;
create or replace function public.dispatch_message_state_event_keys(message_ids text[]) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select t.id
    from public.events t
   where t.type in ('message.created', 'message.answered', 'message.edited', 'message.deleted')
     and t.payload->>'id' = any(message_ids)
     and (not (select public.dispatch_request_role()) or ((("t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("t"."reader_person" is null or ('person:' || "t"."reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open()))))))
$$;
revoke all on function public.dispatch_message_state_event_keys(text[]) from public;
grant execute on function public.dispatch_message_state_event_keys(text[]) to dispatch_app;
create or replace function public.dispatch_comment_state_event_keys(comment_ids text[]) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select t.id
    from public.events t
   where t.type in ('comment.created', 'comment.answered', 'comment.edited', 'comment.deleted', 'comment.resolved', 'comment.reopened', 'comment.anchor_refreshed', 'suggestion.accepted', 'suggestion.rejected')
     and t.payload->>'id' = any(comment_ids)
     and (not (select public.dispatch_request_role()) or ((("t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("t"."reader_person" is null or ('person:' || "t"."reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open()))))))
$$;
revoke all on function public.dispatch_comment_state_event_keys(text[]) from public;
grant execute on function public.dispatch_comment_state_event_keys(text[]) to dispatch_app;
create or replace function public.dispatch_comment_created_event_keys(comment_ids text[]) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select t.id
    from public.events t
   where t.type = 'comment.created'
     and t.payload->>'id' = any(comment_ids)
     and (not (select public.dispatch_request_role()) or ((("t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("t"."reader_person" is null or ('person:' || "t"."reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open()))))))
$$;
revoke all on function public.dispatch_comment_created_event_keys(text[]) from public;
grant execute on function public.dispatch_comment_created_event_keys(text[]) to dispatch_app;
create or replace function public.dispatch_approval_document_event_keys(document_ids text[]) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select t.id
    from public.events t
   where t.type in ('ask.opened', 'ask.answered', 'ask.edited', 'ask.resolved', 'ask.handed_back', 'ask.asked_of', 'ask.anchor_refreshed')
     and t.payload ? 'approval'
     and (jsonb_path_query_array(t.payload, '$.approval.documents[*].artifact_id') ||
          jsonb_path_query_array(t.payload, '$.approval.artifact_id')) ?| document_ids
     and (not (select public.dispatch_request_role()) or ((("t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("t"."reader_person" is null or ('person:' || "t"."reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open()))))))
$$;
revoke all on function public.dispatch_approval_document_event_keys(text[]) from public;
grant execute on function public.dispatch_approval_document_event_keys(text[]) to dispatch_app;
create or replace function public.dispatch_ask_follower_event_keys(ask_ids text[]) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select t.id
    from public.events t
   where t.type in ('ask.follower_added', 'ask.follower_removed')
     and t.payload->>'ask_id' = any(ask_ids)
     and (not (select public.dispatch_request_role()) or ((("t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("t"."reader_person" is null or ('person:' || "t"."reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open()))))))
$$;
revoke all on function public.dispatch_ask_follower_event_keys(text[]) from public;
grant execute on function public.dispatch_ask_follower_event_keys(text[]) to dispatch_app;
create or replace function public.dispatch_ask_state_event_keys(ask_ids text[]) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select t.id
    from public.events t
   where t.type in ('ask.opened', 'ask.answered', 'ask.edited', 'ask.resolved', 'ask.handed_back', 'ask.asked_of', 'ask.anchor_refreshed')
     and t.created_at > '-infinity'
     and t.payload->>'id' = any(ask_ids)
     and (not (select public.dispatch_request_role()) or ((("t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("t"."reader_person" is null or ('person:' || "t"."reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open()))))))
$$;
revoke all on function public.dispatch_ask_state_event_keys(text[]) from public;
grant execute on function public.dispatch_ask_state_event_keys(text[]) to dispatch_app;
create or replace function public.dispatch_ask_event_keys(ask_ids text[]) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select t.id
    from public.events t
   where t.type in ('ask.opened', 'ask.answered', 'ask.resolved', 'ask.edited')
     and t.payload->>'id' = any(ask_ids)
     and (not (select public.dispatch_request_role()) or ((("t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("t"."reader_person" is null or ('person:' || "t"."reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and (("t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open()))))))
$$;
revoke all on function public.dispatch_ask_event_keys(text[]) from public;
grant execute on function public.dispatch_ask_event_keys(text[]) to dispatch_app;
drop trigger zz_row_security_propagate on public.deploys;
create or replace trigger zz_row_security_stamp_unfilled before update on public.events for each row when (((old.subject_project is null and old.owner is null) or old.target_project_keys is null) and ((new.subject_project is null and new.owner is null) or new.target_project_keys is null)) execute function public.events_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "actor", "artifact_id", "copied_owner_required", "copied_parties", "copied_project_keys", "copied_reader_people", "issue_key", "owner", "parties", "payload", "project_key", "reader_person", "recipient_project", "subject_project", "target_owner_required", "target_parties", "target_project_keys", "type", "writer_decides", "writer_origin", "writer_person", "writer_project", "writer_project_known", "writer_recorded" on public.events for each row execute function public.events_row_security_stamp();
create or replace function public.pull_request_items_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[];
begin
if tg_op = 'INSERT' then
else
  if not (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.number is distinct from old.number or new.repo is distinct from old.repo) then return null; end if;
  perform 1 from public.pull_request_items held where held.ctid = new.ctid for update;
  if old.target_project_keys is null and new.target_project_keys is not null then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (started is null or 'pull_request_item_heads' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform 1 from public.pull_request_item_heads t, (select (new).*) p where p.repo = t.repo and p.number = t.number order by t.repo, t.number, t.head_sha, t.head_ref, t.read_via for update of t;
end if;
update public.pull_request_item_heads t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.repo = t.repo and p.number = t.number;
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_item_heads' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform 1 from public.pull_request_item_heads t, (select (old).*) p where p.repo = t.repo and p.number = t.number order by t.repo, t.number, t.head_sha, t.head_ref, t.read_via for update of t;
end if;
update public.pull_request_item_heads t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.repo = t.repo and p.number = t.number;
end if;
if (started is null or 'delivery_runs' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform 1 from public.delivery_runs t, (select (new).*) p where p.number = t.pr_number and p.repo = lower(t.repo) order by t.repo, t.run_id for update of t;
end if;
update public.delivery_runs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.pr_number and p.repo = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'delivery_runs' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform 1 from public.delivery_runs t, (select (old).*) p where p.number = t.pr_number and p.repo = lower(t.repo) order by t.repo, t.run_id for update of t;
end if;
update public.delivery_runs t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.pr_number and p.repo = lower(t.repo);
end if;
if (started is null or 'merge_window_merge_groups' = any(started)) then
update public.merge_window_merge_groups t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.repo = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(to_jsonb(array_remove(array[substring(t.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null))) listed(number)) and substring(t.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-') = p.number::text;
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_window_merge_groups' = any(started)) then
update public.merge_window_merge_groups t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.repo = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(to_jsonb(array_remove(array[substring(t.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null))) listed(number)) and substring(t.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-') = p.number::text;
end if;
if (started is null or 'merge_bot_groups' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform 1 from public.merge_bot_groups t, (select (new).*) p where p.repo = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower') || jsonb_path_query_array(t.left_out, '$[*].number') || jsonb_path_query_array(t.left_out, '$[*].behind') || jsonb_path_query_array(t.verdicts, '$[*].number')) listed(number)) and (jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower') || jsonb_path_query_array(t.left_out, '$[*].number') || jsonb_path_query_array(t.left_out, '$[*].behind') || jsonb_path_query_array(t.verdicts, '$[*].number')) @> jsonb_build_array(p.number) order by t.repo, t.id for update of t;
end if;
update public.merge_bot_groups t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.repo = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower') || jsonb_path_query_array(t.left_out, '$[*].number') || jsonb_path_query_array(t.left_out, '$[*].behind') || jsonb_path_query_array(t.verdicts, '$[*].number')) listed(number)) and (jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower') || jsonb_path_query_array(t.left_out, '$[*].number') || jsonb_path_query_array(t.left_out, '$[*].behind') || jsonb_path_query_array(t.verdicts, '$[*].number')) @> jsonb_build_array(p.number);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_groups' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform 1 from public.merge_bot_groups t, (select (old).*) p where p.repo = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower') || jsonb_path_query_array(t.left_out, '$[*].number') || jsonb_path_query_array(t.left_out, '$[*].behind') || jsonb_path_query_array(t.verdicts, '$[*].number')) listed(number)) and (jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower') || jsonb_path_query_array(t.left_out, '$[*].number') || jsonb_path_query_array(t.left_out, '$[*].behind') || jsonb_path_query_array(t.verdicts, '$[*].number')) @> jsonb_build_array(p.number) order by t.repo, t.id for update of t;
end if;
update public.merge_bot_groups t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.repo = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower') || jsonb_path_query_array(t.left_out, '$[*].number') || jsonb_path_query_array(t.left_out, '$[*].behind') || jsonb_path_query_array(t.verdicts, '$[*].number')) listed(number)) and (jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower') || jsonb_path_query_array(t.left_out, '$[*].number') || jsonb_path_query_array(t.left_out, '$[*].behind') || jsonb_path_query_array(t.verdicts, '$[*].number')) @> jsonb_build_array(p.number);
end if;
if (started is null or 'merge_bot_stagings' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform 1 from public.merge_bot_stagings t, (select (new).*) p where p.repo = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) listed(number)) and (jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) @> jsonb_build_array(p.number) order by t.repo, t.id for update of t;
end if;
update public.merge_bot_stagings t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.repo = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) listed(number)) and (jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) @> jsonb_build_array(p.number);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_stagings' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform 1 from public.merge_bot_stagings t, (select (old).*) p where p.repo = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) listed(number)) and (jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) @> jsonb_build_array(p.number) order by t.repo, t.id for update of t;
end if;
update public.merge_bot_stagings t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.repo = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) listed(number)) and (jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) @> jsonb_build_array(p.number);
end if;
if (started is null or 'ci_merged_head_runs' = any(started)) then
update public.ci_merged_head_runs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.pull_request and p.repo = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'ci_merged_head_runs' = any(started)) then
update public.ci_merged_head_runs t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.pull_request and p.repo = lower(t.repo);
end if;
if (started is null or 'delivery_changes' = any(started)) then
update public.delivery_changes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where t.kind = 'pull_request' and p.repo = lower(t.repo) and p.number::text = t.ref;
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'delivery_changes' = any(started)) then
update public.delivery_changes t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where t.kind = 'pull_request' and p.repo = lower(t.repo) and p.number::text = t.ref;
end if;
if (started is null or 'merge_bot_merges' = any(started)) then
update public.merge_bot_merges t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.repo = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.layers, '$[*].number')) listed(number)) and (jsonb_path_query_array(t.layers, '$[*].number')) @> jsonb_build_array(p.number);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_merges' = any(started)) then
update public.merge_bot_merges t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.repo = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.layers, '$[*].number')) listed(number)) and (jsonb_path_query_array(t.layers, '$[*].number')) @> jsonb_build_array(p.number);
end if;
if (started is null or 'merge_bot_outcomes' = any(started)) then
update public.merge_bot_outcomes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_outcomes' = any(started)) then
update public.merge_bot_outcomes t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (started is null or 'merge_bot_pull_request_claims' = any(started)) then
update public.merge_bot_pull_request_claims t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_pull_request_claims' = any(started)) then
update public.merge_bot_pull_request_claims t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (started is null or 'merge_bot_queue_reads' = any(started)) then
update public.merge_bot_queue_reads t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.repo = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.groups, '$[*].entries[*].number') || jsonb_path_query_array(coalesce(t.entries, '[]'::jsonb), '$[*].number')) listed(number)) and (jsonb_path_query_array(t.groups, '$[*].entries[*].number') || jsonb_path_query_array(coalesce(t.entries, '[]'::jsonb), '$[*].number')) @> jsonb_build_array(p.number);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_queue_reads' = any(started)) then
update public.merge_bot_queue_reads t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.repo = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.groups, '$[*].entries[*].number') || jsonb_path_query_array(coalesce(t.entries, '[]'::jsonb), '$[*].number')) listed(number)) and (jsonb_path_query_array(t.groups, '$[*].entries[*].number') || jsonb_path_query_array(coalesce(t.entries, '[]'::jsonb), '$[*].number')) @> jsonb_build_array(p.number);
end if;
if (started is null or 'merge_bot_run_causes' = any(started)) then
update public.merge_bot_run_causes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.repo = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(to_jsonb(t.named) || coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb) || coalesce((select to_jsonb(array_remove(array[substring(group_row.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null)) from public.merge_window_merge_groups group_row where group_row.repo = t.repo and group_row.head_sha = t.group_sha), '[]'::jsonb)) listed(number)) and (t.named @> array[p.number] or t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.pr_number = p.number)) or t.group_sha = any(array(select group_row.head_sha from public.merge_window_merge_groups group_row where substring(group_row.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-') = p.number::text)));
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_run_causes' = any(started)) then
update public.merge_bot_run_causes t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.repo = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(to_jsonb(t.named) || coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb) || coalesce((select to_jsonb(array_remove(array[substring(group_row.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null)) from public.merge_window_merge_groups group_row where group_row.repo = t.repo and group_row.head_sha = t.group_sha), '[]'::jsonb)) listed(number)) and (t.named @> array[p.number] or t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.pr_number = p.number)) or t.group_sha = any(array(select group_row.head_sha from public.merge_window_merge_groups group_row where substring(group_row.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-') = p.number::text)));
end if;
if (started is null or 'merge_bot_staging_cancels' = any(started)) then
update public.merge_bot_staging_cancels t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.repo = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number)) and t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.pr_number = p.number));
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_staging_cancels' = any(started)) then
update public.merge_bot_staging_cancels t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.repo = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number)) and t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.pr_number = p.number));
end if;
if (started is null or 'merge_bot_staging_left' = any(started)) then
update public.merge_bot_staging_left t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_staging_left' = any(started)) then
update public.merge_bot_staging_left t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (started is null or 'merge_bot_staging_pushes' = any(started)) then
update public.merge_bot_staging_pushes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.repo = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number)) and t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.pr_number = p.number));
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_staging_pushes' = any(started)) then
update public.merge_bot_staging_pushes t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.repo = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number)) and t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.pr_number = p.number));
end if;
if (started is null or 'merge_bot_tells' = any(started)) then
update public.merge_bot_tells t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_tells' = any(started)) then
update public.merge_bot_tells t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (started is null or 'merge_bot_tree_checks' = any(started)) then
update public.merge_bot_tree_checks t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.repo = lower(t.repo) and exists (select 1
	from jsonb_array_elements(case when jsonb_typeof(t.members) = 'array' then t.members else '[]'::jsonb end) member
	where case when (member ->> 'number') ~ '^[0-9]{1,18}$' then (member ->> 'number')::bigint = p.number else false end)) or (p.number = t.number and p.repo = lower(t.repo));
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_tree_checks' = any(started)) then
update public.merge_bot_tree_checks t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where (p.repo = lower(t.repo) and exists (select 1
	from jsonb_array_elements(case when jsonb_typeof(t.members) = 'array' then t.members else '[]'::jsonb end) member
	where case when (member ->> 'number') ~ '^[0-9]{1,18}$' then (member ->> 'number')::bigint = p.number else false end)) or (p.number = t.number and p.repo = lower(t.repo));
end if;
if (started is null or 'merge_window_events' = any(started)) then
update public.merge_window_events t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_window_events' = any(started)) then
update public.merge_window_events t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (started is null or 'merge_window_label_writes' = any(started)) then
update public.merge_window_label_writes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_window_label_writes' = any(started)) then
update public.merge_window_label_writes t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (started is null or 'merge_window_stack_lending' = any(started)) then
update public.merge_window_stack_lending t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.number = t.lower_pr and p.repo = lower(t.repo)) or (p.number = t.lender_pr and p.repo = lower(t.repo));
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_window_stack_lending' = any(started)) then
update public.merge_window_stack_lending t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where (p.number = t.lower_pr and p.repo = lower(t.repo)) or (p.number = t.lender_pr and p.repo = lower(t.repo));
end if;
if (started is null or 'pull_request_attribution_moves' = any(started)) then
update public.pull_request_attribution_moves t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_attribution_moves' = any(started)) then
update public.pull_request_attribution_moves t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (started is null or 'pull_request_event_window_checks' = any(started)) then
update public.pull_request_event_window_checks t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_event_window_checks' = any(started)) then
update public.pull_request_event_window_checks t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (started is null or 'pull_request_former_heads' = any(started)) then
update public.pull_request_former_heads t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_former_heads' = any(started)) then
update public.pull_request_former_heads t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (started is null or 'pull_request_link_reads' = any(started)) then
update public.pull_request_link_reads t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_link_reads' = any(started)) then
update public.pull_request_link_reads t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (started is null or 'pull_request_reads_owed' = any(started)) then
update public.pull_request_reads_owed t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_reads_owed' = any(started)) then
update public.pull_request_reads_owed t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (started is null or 'pull_request_reviews' = any(started)) then
update public.pull_request_reviews t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_reviews' = any(started)) then
update public.pull_request_reviews t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (started is null or 'pull_request_window_checks' = any(started)) then
update public.pull_request_window_checks t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_window_checks' = any(started)) then
update public.pull_request_window_checks t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (started is null or 'pull_request_window_facts' = any(started)) then
update public.pull_request_window_facts t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_window_facts' = any(started)) then
update public.pull_request_window_facts t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (started is null or 'pull_request_window_files' = any(started)) then
update public.pull_request_window_files t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_window_files' = any(started)) then
update public.pull_request_window_files t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and p.repo = lower(t.repo);
end if;
end if;
return null;
end
$$;
revoke all on function public.pull_request_items_row_security_propagate() from public;
create or replace function public.pull_request_item_heads_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[];
begin
if tg_op = 'INSERT' then
else
  if not (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) then return null; end if;
  perform 1 from public.pull_request_item_heads held where held.ctid = new.ctid for update;
  if old.target_project_keys is null and new.target_project_keys is not null then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (started is null or 'delivery_runs' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) then
  perform 1 from public.delivery_runs t, (select (new).*) p where t.pr_number is null and p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)) and t.head_sha = any(array[p.head_sha]) order by t.repo, t.run_id for update of t;
end if;
update public.delivery_runs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where t.pr_number is null and p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)) and t.head_sha = any(array[p.head_sha]);
end if;
if (new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'delivery_runs' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) then
  perform 1 from public.delivery_runs t, (select (old).*) p where t.pr_number is null and p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)) and t.head_sha = any(array[p.head_sha]) order by t.repo, t.run_id for update of t;
end if;
update public.delivery_runs t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where t.pr_number is null and p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)) and t.head_sha = any(array[p.head_sha]);
end if;
if (started is null or 'ci_workflow_runs' = any(started)) then
update public.ci_workflow_runs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'ci_workflow_runs' = any(started)) then
update public.ci_workflow_runs t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (started is null or 'merge_window_merge_groups' = any(started)) then
update public.merge_window_merge_groups t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)) and t.head_sha = any(array[p.head_sha]);
end if;
if (new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'merge_window_merge_groups' = any(started)) then
update public.merge_window_merge_groups t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)) and t.head_sha = any(array[p.head_sha]);
end if;
if (started is null or 'merge_bot_stagings' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) then
  perform 1 from public.merge_bot_stagings t, (select (new).*) p where p.head_sha = t.sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)) and t.sha = any(array[p.head_sha]) order by t.repo, t.id for update of t;
end if;
update public.merge_bot_stagings t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.head_sha = t.sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)) and t.sha = any(array[p.head_sha]);
end if;
if (new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'merge_bot_stagings' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) then
  perform 1 from public.merge_bot_stagings t, (select (old).*) p where p.head_sha = t.sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)) and t.sha = any(array[p.head_sha]) order by t.repo, t.id for update of t;
end if;
update public.merge_bot_stagings t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.head_sha = t.sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)) and t.sha = any(array[p.head_sha]);
end if;
if (started is null or 'branch_commits' = any(started)) then
update public.branch_commits t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.head_sha = t.sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)) and t.sha = any(array[p.head_sha]);
end if;
if (new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'branch_commits' = any(started)) then
update public.branch_commits t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.head_sha = t.sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)) and t.sha = any(array[p.head_sha]);
end if;
if (started is null or 'ci_check_map_heads' = any(started)) then
update public.ci_check_map_heads t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.head_sha = t.commit_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)) and t.commit_sha = any(array[p.head_sha]);
end if;
if (new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'ci_check_map_heads' = any(started)) then
update public.ci_check_map_heads t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.head_sha = t.commit_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)) and t.commit_sha = any(array[p.head_sha]);
end if;
if (started is null or 'ci_check_maps' = any(started)) then
update public.ci_check_maps t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.head_sha = t.commit_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)) and t.commit_sha = any(array[p.head_sha]);
end if;
if (new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'ci_check_maps' = any(started)) then
update public.ci_check_maps t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.head_sha = t.commit_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)) and t.commit_sha = any(array[p.head_sha]);
end if;
if (started is null or 'ci_check_runs' = any(started)) then
update public.ci_check_runs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'ci_check_runs' = any(started)) then
update public.ci_check_runs t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (started is null or 'ci_check_suites' = any(started)) then
update public.ci_check_suites t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'ci_check_suites' = any(started)) then
update public.ci_check_suites t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (started is null or 'ci_commit_statuses' = any(started)) then
update public.ci_commit_statuses t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'ci_commit_statuses' = any(started)) then
update public.ci_commit_statuses t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (started is null or 'ci_workflow_jobs' = any(started)) then
update public.ci_workflow_jobs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'ci_workflow_jobs' = any(started)) then
update public.ci_workflow_jobs t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (started is null or 'commit_holds' = any(started)) then
update public.commit_holds t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.head_sha = t.commit_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)) and t.commit_sha = any(array[p.head_sha])) or (p.head_sha = t.merge_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)) and t.merge_sha = any(array[p.head_sha]));
end if;
if (new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'commit_holds' = any(started)) then
update public.commit_holds t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where (p.head_sha = t.commit_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)) and t.commit_sha = any(array[p.head_sha])) or (p.head_sha = t.merge_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)) and t.merge_sha = any(array[p.head_sha]));
end if;
if (started is null or 'commit_pull_reads' = any(started)) then
update public.commit_pull_reads t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.head_sha = t.sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)) and t.sha = any(array[p.head_sha]);
end if;
if (new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'commit_pull_reads' = any(started)) then
update public.commit_pull_reads t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.head_sha = t.sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)) and t.sha = any(array[p.head_sha]);
end if;
if (started is null or 'deploys' = any(started)) then
update public.deploys t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.head_sha = t.commit_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)) and t.commit_sha = any(array[p.head_sha]);
end if;
if (new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'deploys' = any(started)) then
update public.deploys t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.head_sha = t.commit_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)) and t.commit_sha = any(array[p.head_sha]);
end if;
if (started is null or 'merge_bot_run_causes' = any(started)) then
update public.merge_bot_run_causes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.head_sha = t.group_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)) and t.group_sha = any(array[p.head_sha])) or (p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))) and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)) and t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.head_sha = any(array[p.head_sha]) union all select run_row.run_id from public.ci_workflow_runs run_row where run_row.head_sha = any(array[p.head_sha]))));
end if;
if (new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'merge_bot_run_causes' = any(started)) then
update public.merge_bot_run_causes t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where (p.head_sha = t.group_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)) and t.group_sha = any(array[p.head_sha])) or (p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))) and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)) and t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.head_sha = any(array[p.head_sha]) union all select run_row.run_id from public.ci_workflow_runs run_row where run_row.head_sha = any(array[p.head_sha]))));
end if;
if (started is null or 'merge_bot_staging_cancels' = any(started)) then
update public.merge_bot_staging_cancels t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))) and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)) and t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.head_sha = any(array[p.head_sha]) union all select run_row.run_id from public.ci_workflow_runs run_row where run_row.head_sha = any(array[p.head_sha])));
end if;
if (new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'merge_bot_staging_cancels' = any(started)) then
update public.merge_bot_staging_cancels t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))) and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)) and t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.head_sha = any(array[p.head_sha]) union all select run_row.run_id from public.ci_workflow_runs run_row where run_row.head_sha = any(array[p.head_sha])));
end if;
if (started is null or 'merge_bot_staging_pushes' = any(started)) then
update public.merge_bot_staging_pushes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))) and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)) and t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.head_sha = any(array[p.head_sha]) union all select run_row.run_id from public.ci_workflow_runs run_row where run_row.head_sha = any(array[p.head_sha])));
end if;
if (new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'merge_bot_staging_pushes' = any(started)) then
update public.merge_bot_staging_pushes t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))) and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo)) and t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.head_sha = any(array[p.head_sha]) union all select run_row.run_id from public.ci_workflow_runs run_row where run_row.head_sha = any(array[p.head_sha])));
end if;
if (started is null or 'merge_bot_tree_checks' = any(started)) then
update public.merge_bot_tree_checks t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
if (new.head_sha is distinct from old.head_sha or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'merge_bot_tree_checks' = any(started)) then
update public.merge_bot_tree_checks t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.head_sha = t.head_sha and (p.repo = lower(t.repo) or p.read_via <> '' and p.read_via = lower(t.repo));
end if;
end if;
return null;
end
$$;
revoke all on function public.pull_request_item_heads_row_security_propagate() from public;
create or replace function public.pull_request_heads_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[];
begin
if tg_op = 'INSERT' then
else
  if not (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.head_sha is distinct from old.head_sha or new.number is distinct from old.number or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) then return null; end if;
  perform 1 from public.pull_request_heads held where held.ctid = new.ctid for update;
  if old.target_project_keys is null and new.target_project_keys is not null then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (started is null or 'delivery_runs' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.head_sha is distinct from old.head_sha or new.number is distinct from old.number or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) then
  perform 1 from public.delivery_runs t, (select (new).*) p where (p.number = t.pr_number and lower(p.repo) = lower(t.repo)) or (t.pr_number is null and lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.head_sha)) and t.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number))) or (t.pr_number is null and p.read_via is not null and lower(p.read_via) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number and former.head_sha = t.head_sha)) and t.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number))) order by t.repo, t.run_id for update of t;
end if;
update public.delivery_runs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.number = t.pr_number and lower(p.repo) = lower(t.repo)) or (t.pr_number is null and lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.head_sha)) and t.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number))) or (t.pr_number is null and p.read_via is not null and lower(p.read_via) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number and former.head_sha = t.head_sha)) and t.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number)));
end if;
if (new.head_sha is distinct from old.head_sha or new.number is distinct from old.number or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'delivery_runs' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.head_sha is distinct from old.head_sha or new.number is distinct from old.number or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) then
  perform 1 from public.delivery_runs t, (select (old).*) p where (p.number = t.pr_number and lower(p.repo) = lower(t.repo)) or (t.pr_number is null and lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.head_sha)) and t.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number))) or (t.pr_number is null and p.read_via is not null and lower(p.read_via) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number and former.head_sha = t.head_sha)) and t.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number))) order by t.repo, t.run_id for update of t;
end if;
update public.delivery_runs t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where (p.number = t.pr_number and lower(p.repo) = lower(t.repo)) or (t.pr_number is null and lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.head_sha)) and t.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number))) or (t.pr_number is null and p.read_via is not null and lower(p.read_via) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number and former.head_sha = t.head_sha)) and t.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number)));
end if;
if (started is null or 'ci_workflow_runs' = any(started)) then
update public.ci_workflow_runs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.head_sha)) and t.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number))) or (p.read_via is not null and lower(p.read_via) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number and former.head_sha = t.head_sha)) and t.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number)));
end if;
if (new.head_sha is distinct from old.head_sha or new.number is distinct from old.number or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'ci_workflow_runs' = any(started)) then
update public.ci_workflow_runs t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where (lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.head_sha)) and t.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number))) or (p.read_via is not null and lower(p.read_via) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number and former.head_sha = t.head_sha)) and t.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number)));
end if;
if (started is null or 'merge_window_merge_groups' = any(started)) then
update public.merge_window_merge_groups t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (lower(p.repo) = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(to_jsonb(array_remove(array[substring(t.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null))) listed(number)) and substring(t.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-') = p.number::text) or (lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.head_sha)) and t.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number))) or (p.read_via is not null and lower(p.read_via) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number and former.head_sha = t.head_sha)) and t.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number)));
end if;
if (new.head_sha is distinct from old.head_sha or new.number is distinct from old.number or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'merge_window_merge_groups' = any(started)) then
update public.merge_window_merge_groups t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where (lower(p.repo) = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(to_jsonb(array_remove(array[substring(t.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null))) listed(number)) and substring(t.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-') = p.number::text) or (lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.head_sha)) and t.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number))) or (p.read_via is not null and lower(p.read_via) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number and former.head_sha = t.head_sha)) and t.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number)));
end if;
if (started is null or 'merge_bot_groups' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.head_sha is distinct from old.head_sha or new.number is distinct from old.number or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) then
  perform 1 from public.merge_bot_groups t, (select (new).*) p where lower(p.repo) = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower') || jsonb_path_query_array(t.left_out, '$[*].number') || jsonb_path_query_array(t.left_out, '$[*].behind') || jsonb_path_query_array(t.verdicts, '$[*].number')) listed(number)) and (jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower') || jsonb_path_query_array(t.left_out, '$[*].number') || jsonb_path_query_array(t.left_out, '$[*].behind') || jsonb_path_query_array(t.verdicts, '$[*].number')) @> jsonb_build_array(p.number) order by t.repo, t.id for update of t;
end if;
update public.merge_bot_groups t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where lower(p.repo) = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower') || jsonb_path_query_array(t.left_out, '$[*].number') || jsonb_path_query_array(t.left_out, '$[*].behind') || jsonb_path_query_array(t.verdicts, '$[*].number')) listed(number)) and (jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower') || jsonb_path_query_array(t.left_out, '$[*].number') || jsonb_path_query_array(t.left_out, '$[*].behind') || jsonb_path_query_array(t.verdicts, '$[*].number')) @> jsonb_build_array(p.number);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_groups' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.head_sha is distinct from old.head_sha or new.number is distinct from old.number or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) then
  perform 1 from public.merge_bot_groups t, (select (old).*) p where lower(p.repo) = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower') || jsonb_path_query_array(t.left_out, '$[*].number') || jsonb_path_query_array(t.left_out, '$[*].behind') || jsonb_path_query_array(t.verdicts, '$[*].number')) listed(number)) and (jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower') || jsonb_path_query_array(t.left_out, '$[*].number') || jsonb_path_query_array(t.left_out, '$[*].behind') || jsonb_path_query_array(t.verdicts, '$[*].number')) @> jsonb_build_array(p.number) order by t.repo, t.id for update of t;
end if;
update public.merge_bot_groups t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where lower(p.repo) = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower') || jsonb_path_query_array(t.left_out, '$[*].number') || jsonb_path_query_array(t.left_out, '$[*].behind') || jsonb_path_query_array(t.verdicts, '$[*].number')) listed(number)) and (jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower') || jsonb_path_query_array(t.left_out, '$[*].number') || jsonb_path_query_array(t.left_out, '$[*].behind') || jsonb_path_query_array(t.verdicts, '$[*].number')) @> jsonb_build_array(p.number);
end if;
if (started is null or 'merge_bot_stagings' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.head_sha is distinct from old.head_sha or new.number is distinct from old.number or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) then
  perform 1 from public.merge_bot_stagings t, (select (new).*) p where (lower(p.repo) = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) listed(number)) and (jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) @> jsonb_build_array(p.number)) or (lower(p.repo) = lower(t.repo) and (p.head_sha = t.sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.sha)) and t.sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number))) or (p.read_via is not null and lower(p.read_via) = lower(t.repo) and (p.head_sha = t.sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number and former.head_sha = t.sha)) and t.sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number))) order by t.repo, t.id for update of t;
end if;
update public.merge_bot_stagings t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (lower(p.repo) = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) listed(number)) and (jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) @> jsonb_build_array(p.number)) or (lower(p.repo) = lower(t.repo) and (p.head_sha = t.sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.sha)) and t.sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number))) or (p.read_via is not null and lower(p.read_via) = lower(t.repo) and (p.head_sha = t.sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number and former.head_sha = t.sha)) and t.sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number)));
end if;
if (new.head_sha is distinct from old.head_sha or new.number is distinct from old.number or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'merge_bot_stagings' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.head_sha is distinct from old.head_sha or new.number is distinct from old.number or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) then
  perform 1 from public.merge_bot_stagings t, (select (old).*) p where (lower(p.repo) = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) listed(number)) and (jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) @> jsonb_build_array(p.number)) or (lower(p.repo) = lower(t.repo) and (p.head_sha = t.sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.sha)) and t.sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number))) or (p.read_via is not null and lower(p.read_via) = lower(t.repo) and (p.head_sha = t.sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number and former.head_sha = t.sha)) and t.sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number))) order by t.repo, t.id for update of t;
end if;
update public.merge_bot_stagings t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where (lower(p.repo) = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) listed(number)) and (jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) @> jsonb_build_array(p.number)) or (lower(p.repo) = lower(t.repo) and (p.head_sha = t.sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.sha)) and t.sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number))) or (p.read_via is not null and lower(p.read_via) = lower(t.repo) and (p.head_sha = t.sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number and former.head_sha = t.sha)) and t.sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number)));
end if;
if (started is null or 'branch_commits' = any(started)) then
update public.branch_commits t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (lower(p.repo) = lower(t.repo) and (p.head_sha = t.sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.sha)) and t.sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number))) or (p.read_via is not null and lower(p.read_via) = lower(t.repo) and (p.head_sha = t.sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number and former.head_sha = t.sha)) and t.sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number)));
end if;
if (new.head_sha is distinct from old.head_sha or new.number is distinct from old.number or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'branch_commits' = any(started)) then
update public.branch_commits t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where (lower(p.repo) = lower(t.repo) and (p.head_sha = t.sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.sha)) and t.sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number))) or (p.read_via is not null and lower(p.read_via) = lower(t.repo) and (p.head_sha = t.sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number and former.head_sha = t.sha)) and t.sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number)));
end if;
if (started is null or 'ci_check_map_heads' = any(started)) then
update public.ci_check_map_heads t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (lower(p.repo) = lower(t.repo) and (p.head_sha = t.commit_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.commit_sha)) and t.commit_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number))) or (p.read_via is not null and lower(p.read_via) = lower(t.repo) and (p.head_sha = t.commit_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number and former.head_sha = t.commit_sha)) and t.commit_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number)));
end if;
if (new.head_sha is distinct from old.head_sha or new.number is distinct from old.number or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'ci_check_map_heads' = any(started)) then
update public.ci_check_map_heads t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where (lower(p.repo) = lower(t.repo) and (p.head_sha = t.commit_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.commit_sha)) and t.commit_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number))) or (p.read_via is not null and lower(p.read_via) = lower(t.repo) and (p.head_sha = t.commit_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number and former.head_sha = t.commit_sha)) and t.commit_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number)));
end if;
if (started is null or 'ci_check_maps' = any(started)) then
update public.ci_check_maps t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (lower(p.repo) = lower(t.repo) and (p.head_sha = t.commit_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.commit_sha)) and t.commit_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number))) or (p.read_via is not null and lower(p.read_via) = lower(t.repo) and (p.head_sha = t.commit_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number and former.head_sha = t.commit_sha)) and t.commit_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number)));
end if;
if (new.head_sha is distinct from old.head_sha or new.number is distinct from old.number or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'ci_check_maps' = any(started)) then
update public.ci_check_maps t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where (lower(p.repo) = lower(t.repo) and (p.head_sha = t.commit_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.commit_sha)) and t.commit_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number))) or (p.read_via is not null and lower(p.read_via) = lower(t.repo) and (p.head_sha = t.commit_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number and former.head_sha = t.commit_sha)) and t.commit_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number)));
end if;
if (started is null or 'ci_check_runs' = any(started)) then
update public.ci_check_runs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.head_sha)) and t.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number))) or (p.read_via is not null and lower(p.read_via) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number and former.head_sha = t.head_sha)) and t.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number)));
end if;
if (new.head_sha is distinct from old.head_sha or new.number is distinct from old.number or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'ci_check_runs' = any(started)) then
update public.ci_check_runs t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where (lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.head_sha)) and t.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number))) or (p.read_via is not null and lower(p.read_via) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number and former.head_sha = t.head_sha)) and t.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number)));
end if;
if (started is null or 'ci_check_suites' = any(started)) then
update public.ci_check_suites t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.head_sha)) and t.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number))) or (p.read_via is not null and lower(p.read_via) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number and former.head_sha = t.head_sha)) and t.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number)));
end if;
if (new.head_sha is distinct from old.head_sha or new.number is distinct from old.number or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'ci_check_suites' = any(started)) then
update public.ci_check_suites t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where (lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.head_sha)) and t.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number))) or (p.read_via is not null and lower(p.read_via) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number and former.head_sha = t.head_sha)) and t.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number)));
end if;
if (started is null or 'ci_commit_statuses' = any(started)) then
update public.ci_commit_statuses t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.head_sha)) and t.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number))) or (p.read_via is not null and lower(p.read_via) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number and former.head_sha = t.head_sha)) and t.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number)));
end if;
if (new.head_sha is distinct from old.head_sha or new.number is distinct from old.number or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'ci_commit_statuses' = any(started)) then
update public.ci_commit_statuses t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where (lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.head_sha)) and t.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number))) or (p.read_via is not null and lower(p.read_via) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number and former.head_sha = t.head_sha)) and t.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number)));
end if;
if (started is null or 'ci_merged_head_runs' = any(started)) then
update public.ci_merged_head_runs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.pull_request and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'ci_merged_head_runs' = any(started)) then
update public.ci_merged_head_runs t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.pull_request and lower(p.repo) = lower(t.repo);
end if;
if (started is null or 'ci_workflow_jobs' = any(started)) then
update public.ci_workflow_jobs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.head_sha)) and t.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number))) or (p.read_via is not null and lower(p.read_via) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number and former.head_sha = t.head_sha)) and t.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number)));
end if;
if (new.head_sha is distinct from old.head_sha or new.number is distinct from old.number or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'ci_workflow_jobs' = any(started)) then
update public.ci_workflow_jobs t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where (lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.head_sha)) and t.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number))) or (p.read_via is not null and lower(p.read_via) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number and former.head_sha = t.head_sha)) and t.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number)));
end if;
if (started is null or 'commit_holds' = any(started)) then
update public.commit_holds t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (lower(p.repo) = lower(t.repo) and (p.head_sha = t.commit_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.commit_sha)) and t.commit_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number))) or (p.read_via is not null and lower(p.read_via) = lower(t.repo) and (p.head_sha = t.commit_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number and former.head_sha = t.commit_sha)) and t.commit_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number))) or (lower(p.repo) = lower(t.repo) and (p.head_sha = t.merge_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.merge_sha)) and t.merge_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number))) or (p.read_via is not null and lower(p.read_via) = lower(t.repo) and (p.head_sha = t.merge_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number and former.head_sha = t.merge_sha)) and t.merge_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number)));
end if;
if (new.head_sha is distinct from old.head_sha or new.number is distinct from old.number or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'commit_holds' = any(started)) then
update public.commit_holds t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where (lower(p.repo) = lower(t.repo) and (p.head_sha = t.commit_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.commit_sha)) and t.commit_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number))) or (p.read_via is not null and lower(p.read_via) = lower(t.repo) and (p.head_sha = t.commit_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number and former.head_sha = t.commit_sha)) and t.commit_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number))) or (lower(p.repo) = lower(t.repo) and (p.head_sha = t.merge_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.merge_sha)) and t.merge_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number))) or (p.read_via is not null and lower(p.read_via) = lower(t.repo) and (p.head_sha = t.merge_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number and former.head_sha = t.merge_sha)) and t.merge_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number)));
end if;
if (started is null or 'commit_pull_reads' = any(started)) then
update public.commit_pull_reads t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (lower(p.repo) = lower(t.repo) and (p.head_sha = t.sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.sha)) and t.sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number))) or (p.read_via is not null and lower(p.read_via) = lower(t.repo) and (p.head_sha = t.sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number and former.head_sha = t.sha)) and t.sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number)));
end if;
if (new.head_sha is distinct from old.head_sha or new.number is distinct from old.number or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'commit_pull_reads' = any(started)) then
update public.commit_pull_reads t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where (lower(p.repo) = lower(t.repo) and (p.head_sha = t.sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.sha)) and t.sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number))) or (p.read_via is not null and lower(p.read_via) = lower(t.repo) and (p.head_sha = t.sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number and former.head_sha = t.sha)) and t.sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number)));
end if;
if (started is null or 'delivery_changes' = any(started)) then
update public.delivery_changes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where t.kind = 'pull_request' and lower(p.repo) = lower(t.repo) and p.number::text = t.ref;
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'delivery_changes' = any(started)) then
update public.delivery_changes t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where t.kind = 'pull_request' and lower(p.repo) = lower(t.repo) and p.number::text = t.ref;
end if;
if (started is null or 'deploys' = any(started)) then
update public.deploys t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (lower(p.repo) = lower(t.repo) and (p.head_sha = t.commit_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.commit_sha)) and t.commit_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number))) or (p.read_via is not null and lower(p.read_via) = lower(t.repo) and (p.head_sha = t.commit_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number and former.head_sha = t.commit_sha)) and t.commit_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number)));
end if;
if (new.head_sha is distinct from old.head_sha or new.number is distinct from old.number or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'deploys' = any(started)) then
update public.deploys t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where (lower(p.repo) = lower(t.repo) and (p.head_sha = t.commit_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.commit_sha)) and t.commit_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number))) or (p.read_via is not null and lower(p.read_via) = lower(t.repo) and (p.head_sha = t.commit_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number and former.head_sha = t.commit_sha)) and t.commit_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number)));
end if;
if (started is null or 'merge_bot_merges' = any(started)) then
update public.merge_bot_merges t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where lower(p.repo) = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.layers, '$[*].number')) listed(number)) and (jsonb_path_query_array(t.layers, '$[*].number')) @> jsonb_build_array(p.number);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_merges' = any(started)) then
update public.merge_bot_merges t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where lower(p.repo) = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.layers, '$[*].number')) listed(number)) and (jsonb_path_query_array(t.layers, '$[*].number')) @> jsonb_build_array(p.number);
end if;
if (started is null or 'merge_bot_outcomes' = any(started)) then
update public.merge_bot_outcomes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_outcomes' = any(started)) then
update public.merge_bot_outcomes t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (started is null or 'merge_bot_pull_request_claims' = any(started)) then
update public.merge_bot_pull_request_claims t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_pull_request_claims' = any(started)) then
update public.merge_bot_pull_request_claims t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (started is null or 'merge_bot_queue_reads' = any(started)) then
update public.merge_bot_queue_reads t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where lower(p.repo) = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.groups, '$[*].entries[*].number') || jsonb_path_query_array(coalesce(t.entries, '[]'::jsonb), '$[*].number')) listed(number)) and (jsonb_path_query_array(t.groups, '$[*].entries[*].number') || jsonb_path_query_array(coalesce(t.entries, '[]'::jsonb), '$[*].number')) @> jsonb_build_array(p.number);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_queue_reads' = any(started)) then
update public.merge_bot_queue_reads t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where lower(p.repo) = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.groups, '$[*].entries[*].number') || jsonb_path_query_array(coalesce(t.entries, '[]'::jsonb), '$[*].number')) listed(number)) and (jsonb_path_query_array(t.groups, '$[*].entries[*].number') || jsonb_path_query_array(coalesce(t.entries, '[]'::jsonb), '$[*].number')) @> jsonb_build_array(p.number);
end if;
if (started is null or 'merge_bot_run_causes' = any(started)) then
update public.merge_bot_run_causes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (lower(p.repo) = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(to_jsonb(t.named) || coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb) || coalesce((select to_jsonb(array_remove(array[substring(group_row.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null)) from public.merge_window_merge_groups group_row where group_row.repo = t.repo and group_row.head_sha = t.group_sha), '[]'::jsonb)) listed(number)) and (t.named @> array[p.number] or t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.pr_number = p.number)) or t.group_sha = any(array(select group_row.head_sha from public.merge_window_merge_groups group_row where substring(group_row.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-') = p.number::text)))) or (lower(p.repo) = lower(t.repo) and (p.head_sha = t.group_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.group_sha)) and t.group_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number))) or (p.read_via is not null and lower(p.read_via) = lower(t.repo) and (p.head_sha = t.group_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number and former.head_sha = t.group_sha)) and t.group_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number))) or (lower(p.repo) = lower(t.repo) and (p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)))
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))))) and t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number)) union all select run_row.run_id from public.ci_workflow_runs run_row where run_row.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number))))) or (p.read_via is not null and lower(p.read_via) = lower(t.repo) and (p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)))
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number and former.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))))) and t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number)) union all select run_row.run_id from public.ci_workflow_runs run_row where run_row.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number)))));
end if;
if (new.head_sha is distinct from old.head_sha or new.number is distinct from old.number or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'merge_bot_run_causes' = any(started)) then
update public.merge_bot_run_causes t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where (lower(p.repo) = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(to_jsonb(t.named) || coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb) || coalesce((select to_jsonb(array_remove(array[substring(group_row.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null)) from public.merge_window_merge_groups group_row where group_row.repo = t.repo and group_row.head_sha = t.group_sha), '[]'::jsonb)) listed(number)) and (t.named @> array[p.number] or t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.pr_number = p.number)) or t.group_sha = any(array(select group_row.head_sha from public.merge_window_merge_groups group_row where substring(group_row.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-') = p.number::text)))) or (lower(p.repo) = lower(t.repo) and (p.head_sha = t.group_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.group_sha)) and t.group_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number))) or (p.read_via is not null and lower(p.read_via) = lower(t.repo) and (p.head_sha = t.group_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number and former.head_sha = t.group_sha)) and t.group_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number))) or (lower(p.repo) = lower(t.repo) and (p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)))
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))))) and t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number)) union all select run_row.run_id from public.ci_workflow_runs run_row where run_row.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number))))) or (p.read_via is not null and lower(p.read_via) = lower(t.repo) and (p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)))
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number and former.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))))) and t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number)) union all select run_row.run_id from public.ci_workflow_runs run_row where run_row.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number)))));
end if;
if (started is null or 'merge_bot_staging_cancels' = any(started)) then
update public.merge_bot_staging_cancels t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (lower(p.repo) = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number)) and t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.pr_number = p.number))) or (lower(p.repo) = lower(t.repo) and (p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)))
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))))) and t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number)) union all select run_row.run_id from public.ci_workflow_runs run_row where run_row.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number))))) or (p.read_via is not null and lower(p.read_via) = lower(t.repo) and (p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)))
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number and former.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))))) and t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number)) union all select run_row.run_id from public.ci_workflow_runs run_row where run_row.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number)))));
end if;
if (new.head_sha is distinct from old.head_sha or new.number is distinct from old.number or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'merge_bot_staging_cancels' = any(started)) then
update public.merge_bot_staging_cancels t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where (lower(p.repo) = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number)) and t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.pr_number = p.number))) or (lower(p.repo) = lower(t.repo) and (p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)))
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))))) and t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number)) union all select run_row.run_id from public.ci_workflow_runs run_row where run_row.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number))))) or (p.read_via is not null and lower(p.read_via) = lower(t.repo) and (p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)))
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number and former.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))))) and t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number)) union all select run_row.run_id from public.ci_workflow_runs run_row where run_row.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number)))));
end if;
if (started is null or 'merge_bot_staging_left' = any(started)) then
update public.merge_bot_staging_left t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_staging_left' = any(started)) then
update public.merge_bot_staging_left t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (started is null or 'merge_bot_staging_pushes' = any(started)) then
update public.merge_bot_staging_pushes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (lower(p.repo) = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number)) and t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.pr_number = p.number))) or (lower(p.repo) = lower(t.repo) and (p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)))
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))))) and t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number)) union all select run_row.run_id from public.ci_workflow_runs run_row where run_row.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number))))) or (p.read_via is not null and lower(p.read_via) = lower(t.repo) and (p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)))
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number and former.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))))) and t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number)) union all select run_row.run_id from public.ci_workflow_runs run_row where run_row.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number)))));
end if;
if (new.head_sha is distinct from old.head_sha or new.number is distinct from old.number or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'merge_bot_staging_pushes' = any(started)) then
update public.merge_bot_staging_pushes t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where (lower(p.repo) = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number)) and t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.pr_number = p.number))) or (lower(p.repo) = lower(t.repo) and (p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)))
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))))) and t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number)) union all select run_row.run_id from public.ci_workflow_runs run_row where run_row.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number))))) or (p.read_via is not null and lower(p.read_via) = lower(t.repo) and (p.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)))
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number and former.head_sha = coalesce((select max(run_row.head_sha) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo)), (select max(run_row.head_sha) from public.ci_workflow_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo))))) and t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number)) union all select run_row.run_id from public.ci_workflow_runs run_row where run_row.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number)))));
end if;
if (started is null or 'merge_bot_tells' = any(started)) then
update public.merge_bot_tells t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_tells' = any(started)) then
update public.merge_bot_tells t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (started is null or 'merge_bot_tree_checks' = any(started)) then
update public.merge_bot_tree_checks t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.head_sha)) and t.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number))) or (p.read_via is not null and lower(p.read_via) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number and former.head_sha = t.head_sha)) and t.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number))) or (lower(p.repo) = lower(t.repo) and exists (select 1
	from jsonb_array_elements(case when jsonb_typeof(t.members) = 'array' then t.members else '[]'::jsonb end) member
	where case when (member ->> 'number') ~ '^[0-9]{1,18}$' then (member ->> 'number')::bigint = p.number else false end)) or (p.number = t.number and lower(p.repo) = lower(t.repo));
end if;
if (new.head_sha is distinct from old.head_sha or new.number is distinct from old.number or new.read_via is distinct from old.read_via or new.repo is distinct from old.repo) and (started is null or 'merge_bot_tree_checks' = any(started)) then
update public.merge_bot_tree_checks t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where (lower(p.repo) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(t.repo) and former.number = p.number and former.head_sha = t.head_sha)) and t.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number))) or (p.read_via is not null and lower(p.read_via) = lower(t.repo) and (p.head_sha = t.head_sha
	or exists (select 1 from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number and former.head_sha = t.head_sha)) and t.head_sha = any(array(select p.head_sha union all select former.head_sha from public.pull_request_former_heads former where lower(former.repo) = lower(p.repo) and former.number = p.number))) or (lower(p.repo) = lower(t.repo) and exists (select 1
	from jsonb_array_elements(case when jsonb_typeof(t.members) = 'array' then t.members else '[]'::jsonb end) member
	where case when (member ->> 'number') ~ '^[0-9]{1,18}$' then (member ->> 'number')::bigint = p.number else false end)) or (p.number = t.number and lower(p.repo) = lower(t.repo));
end if;
if (started is null or 'merge_window_events' = any(started)) then
update public.merge_window_events t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_window_events' = any(started)) then
update public.merge_window_events t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (started is null or 'merge_window_label_writes' = any(started)) then
update public.merge_window_label_writes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_window_label_writes' = any(started)) then
update public.merge_window_label_writes t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (started is null or 'merge_window_stack_lending' = any(started)) then
update public.merge_window_stack_lending t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.number = t.lower_pr and lower(p.repo) = lower(t.repo)) or (p.number = t.lender_pr and lower(p.repo) = lower(t.repo));
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_window_stack_lending' = any(started)) then
update public.merge_window_stack_lending t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where (p.number = t.lower_pr and lower(p.repo) = lower(t.repo)) or (p.number = t.lender_pr and lower(p.repo) = lower(t.repo));
end if;
if (started is null or 'pull_request_attribution_moves' = any(started)) then
update public.pull_request_attribution_moves t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_attribution_moves' = any(started)) then
update public.pull_request_attribution_moves t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (started is null or 'pull_request_event_window_checks' = any(started)) then
update public.pull_request_event_window_checks t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_event_window_checks' = any(started)) then
update public.pull_request_event_window_checks t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (started is null or 'pull_request_former_heads' = any(started)) then
update public.pull_request_former_heads t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_former_heads' = any(started)) then
update public.pull_request_former_heads t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (started is null or 'pull_request_link_reads' = any(started)) then
update public.pull_request_link_reads t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_link_reads' = any(started)) then
update public.pull_request_link_reads t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (started is null or 'pull_request_reads_owed' = any(started)) then
update public.pull_request_reads_owed t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_reads_owed' = any(started)) then
update public.pull_request_reads_owed t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (started is null or 'pull_request_reviews' = any(started)) then
update public.pull_request_reviews t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_reviews' = any(started)) then
update public.pull_request_reviews t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (started is null or 'pull_request_window_checks' = any(started)) then
update public.pull_request_window_checks t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_window_checks' = any(started)) then
update public.pull_request_window_checks t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (started is null or 'pull_request_window_facts' = any(started)) then
update public.pull_request_window_facts t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_window_facts' = any(started)) then
update public.pull_request_window_facts t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (started is null or 'pull_request_window_files' = any(started)) then
update public.pull_request_window_files t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_window_files' = any(started)) then
update public.pull_request_window_files t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
end if;
return null;
end
$$;
revoke all on function public.pull_request_heads_row_security_propagate() from public;
create or replace function public.merge_bot_groups_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[];
begin
if tg_op = 'INSERT' then
if tg_op = 'INSERT' then
  perform 1 from public.merge_bot_stagings p, (select (new).*) t where p.repo = t.repo and p.group_id = t.id order by p.repo, p.id for update of p;
end if;
update public.merge_bot_stagings p set "target_project_keys" = p."target_project_keys" from (select (new).*) t where p.repo = t.repo and p.group_id = t.id;
else
  if not (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.id is distinct from old.id or new.repo is distinct from old.repo) then return null; end if;
  perform 1 from public.merge_bot_groups held where held.ctid = new.ctid for update;
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.id is distinct from old.id or new.repo is distinct from old.repo) then
  perform 1 from public.merge_bot_stagings p, (select (new).*) t where p.repo = t.repo and p.group_id = t.id order by p.repo, p.id for update of p;
end if;
update public.merge_bot_stagings p set "target_project_keys" = p."target_project_keys" from (select (new).*) t where p.repo = t.repo and p.group_id = t.id;
if (new.id is distinct from old.id or new.repo is distinct from old.repo) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.id is distinct from old.id or new.repo is distinct from old.repo) then
  perform 1 from public.merge_bot_stagings p, (select (old).*) t where p.repo = t.repo and p.group_id = t.id order by p.repo, p.id for update of p;
end if;
update public.merge_bot_stagings p set "target_project_keys" = p."target_project_keys" from (select (old).*) t where p.repo = t.repo and p.group_id = t.id;
end if;
end if;
return null;
end
$$;
revoke all on function public.merge_bot_groups_row_security_propagate() from public;
create or replace function public.events_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[];
begin
if tg_op = 'INSERT' then
else
  if not (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then return null; end if;
  perform 1 from public.events held where held.ctid = new.ctid for update;
  if old.subject_project is null and old.owner is null and (new.subject_project is not null or new.owner is not null) then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (started is null or 'outbox_role_copy_expiries' = any(started)) then
update public.outbox_role_copy_expiries t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.event_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'outbox_role_copy_expiries' = any(started)) then
update public.outbox_role_copy_expiries t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.event_id;
end if;
if (started is null or 'project_access_changes' = any(started)) then
update public.project_access_changes t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.event_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'project_access_changes' = any(started)) then
update public.project_access_changes t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.event_id;
end if;
if (started is null or 'word_questions' = any(started)) then
update public.word_questions t set "project" = t."project" from (select (new).*) p where t.source = 'event' and p.id = t.event_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'word_questions' = any(started)) then
update public.word_questions t set "project" = t."project" from (select (old).*) p where t.source = 'event' and p.id = t.event_id;
end if;
end if;
return null;
end
$$;
revoke all on function public.events_row_security_propagate() from public;
drop function public.deploys_row_security_propagate();
create or replace function public.delivery_pull_requests_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[];
begin
if tg_op = 'INSERT' then
else
  if not (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.number is distinct from old.number or new.repo is distinct from old.repo) then return null; end if;
  perform 1 from public.delivery_pull_requests held where held.ctid = new.ctid for update;
  if old.target_project_keys is null and new.target_project_keys is not null then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (started is null or 'delivery_runs' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform 1 from public.delivery_runs t, (select (new).*) p where p.number = t.pr_number and lower(p.repo) = lower(t.repo) order by t.repo, t.run_id for update of t;
end if;
update public.delivery_runs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.pr_number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'delivery_runs' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform 1 from public.delivery_runs t, (select (old).*) p where p.number = t.pr_number and lower(p.repo) = lower(t.repo) order by t.repo, t.run_id for update of t;
end if;
update public.delivery_runs t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.pr_number and lower(p.repo) = lower(t.repo);
end if;
if (started is null or 'merge_window_merge_groups' = any(started)) then
update public.merge_window_merge_groups t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where lower(p.repo) = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(to_jsonb(array_remove(array[substring(t.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null))) listed(number)) and substring(t.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-') = p.number::text;
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_window_merge_groups' = any(started)) then
update public.merge_window_merge_groups t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where lower(p.repo) = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(to_jsonb(array_remove(array[substring(t.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null))) listed(number)) and substring(t.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-') = p.number::text;
end if;
if (started is null or 'merge_bot_groups' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform 1 from public.merge_bot_groups t, (select (new).*) p where lower(p.repo) = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower') || jsonb_path_query_array(t.left_out, '$[*].number') || jsonb_path_query_array(t.left_out, '$[*].behind') || jsonb_path_query_array(t.verdicts, '$[*].number')) listed(number)) and (jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower') || jsonb_path_query_array(t.left_out, '$[*].number') || jsonb_path_query_array(t.left_out, '$[*].behind') || jsonb_path_query_array(t.verdicts, '$[*].number')) @> jsonb_build_array(p.number) order by t.repo, t.id for update of t;
end if;
update public.merge_bot_groups t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where lower(p.repo) = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower') || jsonb_path_query_array(t.left_out, '$[*].number') || jsonb_path_query_array(t.left_out, '$[*].behind') || jsonb_path_query_array(t.verdicts, '$[*].number')) listed(number)) and (jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower') || jsonb_path_query_array(t.left_out, '$[*].number') || jsonb_path_query_array(t.left_out, '$[*].behind') || jsonb_path_query_array(t.verdicts, '$[*].number')) @> jsonb_build_array(p.number);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_groups' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform 1 from public.merge_bot_groups t, (select (old).*) p where lower(p.repo) = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower') || jsonb_path_query_array(t.left_out, '$[*].number') || jsonb_path_query_array(t.left_out, '$[*].behind') || jsonb_path_query_array(t.verdicts, '$[*].number')) listed(number)) and (jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower') || jsonb_path_query_array(t.left_out, '$[*].number') || jsonb_path_query_array(t.left_out, '$[*].behind') || jsonb_path_query_array(t.verdicts, '$[*].number')) @> jsonb_build_array(p.number) order by t.repo, t.id for update of t;
end if;
update public.merge_bot_groups t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where lower(p.repo) = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower') || jsonb_path_query_array(t.left_out, '$[*].number') || jsonb_path_query_array(t.left_out, '$[*].behind') || jsonb_path_query_array(t.verdicts, '$[*].number')) listed(number)) and (jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower') || jsonb_path_query_array(t.left_out, '$[*].number') || jsonb_path_query_array(t.left_out, '$[*].behind') || jsonb_path_query_array(t.verdicts, '$[*].number')) @> jsonb_build_array(p.number);
end if;
if (started is null or 'merge_bot_stagings' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform 1 from public.merge_bot_stagings t, (select (new).*) p where lower(p.repo) = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) listed(number)) and (jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) @> jsonb_build_array(p.number) order by t.repo, t.id for update of t;
end if;
update public.merge_bot_stagings t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where lower(p.repo) = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) listed(number)) and (jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) @> jsonb_build_array(p.number);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_stagings' = any(started)) then
if (new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.source_rule_required is distinct from old.source_rule_required or new.words_unread is distinct from old.words_unread or new.number is distinct from old.number or new.repo is distinct from old.repo) then
  perform 1 from public.merge_bot_stagings t, (select (old).*) p where lower(p.repo) = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) listed(number)) and (jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) @> jsonb_build_array(p.number) order by t.repo, t.id for update of t;
end if;
update public.merge_bot_stagings t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where lower(p.repo) = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) listed(number)) and (jsonb_path_query_array(t.members, '$[*].number') || jsonb_path_query_array(t.members, '$[*].lower')) @> jsonb_build_array(p.number);
end if;
if (started is null or 'ci_merged_head_runs' = any(started)) then
update public.ci_merged_head_runs t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.pull_request and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'ci_merged_head_runs' = any(started)) then
update public.ci_merged_head_runs t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.pull_request and lower(p.repo) = lower(t.repo);
end if;
if (started is null or 'delivery_changes' = any(started)) then
update public.delivery_changes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where t.kind = 'pull_request' and lower(p.repo) = lower(t.repo) and p.number::text = t.ref;
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'delivery_changes' = any(started)) then
update public.delivery_changes t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where t.kind = 'pull_request' and lower(p.repo) = lower(t.repo) and p.number::text = t.ref;
end if;
if (started is null or 'merge_bot_merges' = any(started)) then
update public.merge_bot_merges t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where lower(p.repo) = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.layers, '$[*].number')) listed(number)) and (jsonb_path_query_array(t.layers, '$[*].number')) @> jsonb_build_array(p.number);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_merges' = any(started)) then
update public.merge_bot_merges t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where lower(p.repo) = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.layers, '$[*].number')) listed(number)) and (jsonb_path_query_array(t.layers, '$[*].number')) @> jsonb_build_array(p.number);
end if;
if (started is null or 'merge_bot_outcomes' = any(started)) then
update public.merge_bot_outcomes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_outcomes' = any(started)) then
update public.merge_bot_outcomes t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (started is null or 'merge_bot_pull_request_claims' = any(started)) then
update public.merge_bot_pull_request_claims t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_pull_request_claims' = any(started)) then
update public.merge_bot_pull_request_claims t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (started is null or 'merge_bot_queue_reads' = any(started)) then
update public.merge_bot_queue_reads t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where lower(p.repo) = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.groups, '$[*].entries[*].number') || jsonb_path_query_array(coalesce(t.entries, '[]'::jsonb), '$[*].number')) listed(number)) and (jsonb_path_query_array(t.groups, '$[*].entries[*].number') || jsonb_path_query_array(coalesce(t.entries, '[]'::jsonb), '$[*].number')) @> jsonb_build_array(p.number);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_queue_reads' = any(started)) then
update public.merge_bot_queue_reads t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where lower(p.repo) = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(jsonb_path_query_array(t.groups, '$[*].entries[*].number') || jsonb_path_query_array(coalesce(t.entries, '[]'::jsonb), '$[*].number')) listed(number)) and (jsonb_path_query_array(t.groups, '$[*].entries[*].number') || jsonb_path_query_array(coalesce(t.entries, '[]'::jsonb), '$[*].number')) @> jsonb_build_array(p.number);
end if;
if (started is null or 'merge_bot_run_causes' = any(started)) then
update public.merge_bot_run_causes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where lower(p.repo) = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(to_jsonb(t.named) || coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb) || coalesce((select to_jsonb(array_remove(array[substring(group_row.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null)) from public.merge_window_merge_groups group_row where group_row.repo = t.repo and group_row.head_sha = t.group_sha), '[]'::jsonb)) listed(number)) and (t.named @> array[p.number] or t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.pr_number = p.number)) or t.group_sha = any(array(select group_row.head_sha from public.merge_window_merge_groups group_row where substring(group_row.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-') = p.number::text)));
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_run_causes' = any(started)) then
update public.merge_bot_run_causes t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where lower(p.repo) = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(to_jsonb(t.named) || coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb) || coalesce((select to_jsonb(array_remove(array[substring(group_row.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-')::numeric], null)) from public.merge_window_merge_groups group_row where group_row.repo = t.repo and group_row.head_sha = t.group_sha), '[]'::jsonb)) listed(number)) and (t.named @> array[p.number] or t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.pr_number = p.number)) or t.group_sha = any(array(select group_row.head_sha from public.merge_window_merge_groups group_row where substring(group_row.head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-') = p.number::text)));
end if;
if (started is null or 'merge_bot_staging_cancels' = any(started)) then
update public.merge_bot_staging_cancels t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where lower(p.repo) = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number)) and t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.pr_number = p.number));
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_staging_cancels' = any(started)) then
update public.merge_bot_staging_cancels t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where lower(p.repo) = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number)) and t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.pr_number = p.number));
end if;
if (started is null or 'merge_bot_staging_left' = any(started)) then
update public.merge_bot_staging_left t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_staging_left' = any(started)) then
update public.merge_bot_staging_left t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (started is null or 'merge_bot_staging_pushes' = any(started)) then
update public.merge_bot_staging_pushes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where lower(p.repo) = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number)) and t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.pr_number = p.number));
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_staging_pushes' = any(started)) then
update public.merge_bot_staging_pushes t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where lower(p.repo) = lower(t.repo) and p.number in (select case when listed.number::text ~ '^[0-9]{1,9}$' then listed.number::text::integer end from jsonb_array_elements(coalesce((select jsonb_agg(run_row.pr_number) from public.delivery_runs run_row where run_row.run_id = t.run and lower(run_row.repo) = lower(t.repo) and run_row.pr_number is not null), '[]'::jsonb)) listed(number)) and t.run = any(array(select run_row.run_id from public.delivery_runs run_row where run_row.pr_number = p.number));
end if;
if (started is null or 'merge_bot_tells' = any(started)) then
update public.merge_bot_tells t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_tells' = any(started)) then
update public.merge_bot_tells t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (started is null or 'merge_bot_tree_checks' = any(started)) then
update public.merge_bot_tree_checks t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (lower(p.repo) = lower(t.repo) and exists (select 1
	from jsonb_array_elements(case when jsonb_typeof(t.members) = 'array' then t.members else '[]'::jsonb end) member
	where case when (member ->> 'number') ~ '^[0-9]{1,18}$' then (member ->> 'number')::bigint = p.number else false end)) or (p.number = t.number and lower(p.repo) = lower(t.repo));
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_bot_tree_checks' = any(started)) then
update public.merge_bot_tree_checks t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where (lower(p.repo) = lower(t.repo) and exists (select 1
	from jsonb_array_elements(case when jsonb_typeof(t.members) = 'array' then t.members else '[]'::jsonb end) member
	where case when (member ->> 'number') ~ '^[0-9]{1,18}$' then (member ->> 'number')::bigint = p.number else false end)) or (p.number = t.number and lower(p.repo) = lower(t.repo));
end if;
if (started is null or 'merge_window_events' = any(started)) then
update public.merge_window_events t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_window_events' = any(started)) then
update public.merge_window_events t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (started is null or 'merge_window_label_writes' = any(started)) then
update public.merge_window_label_writes t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_window_label_writes' = any(started)) then
update public.merge_window_label_writes t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (started is null or 'merge_window_stack_lending' = any(started)) then
update public.merge_window_stack_lending t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where (p.number = t.lower_pr and lower(p.repo) = lower(t.repo)) or (p.number = t.lender_pr and lower(p.repo) = lower(t.repo));
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'merge_window_stack_lending' = any(started)) then
update public.merge_window_stack_lending t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where (p.number = t.lower_pr and lower(p.repo) = lower(t.repo)) or (p.number = t.lender_pr and lower(p.repo) = lower(t.repo));
end if;
if (started is null or 'pull_request_attribution_moves' = any(started)) then
update public.pull_request_attribution_moves t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_attribution_moves' = any(started)) then
update public.pull_request_attribution_moves t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (started is null or 'pull_request_event_window_checks' = any(started)) then
update public.pull_request_event_window_checks t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_event_window_checks' = any(started)) then
update public.pull_request_event_window_checks t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (started is null or 'pull_request_former_heads' = any(started)) then
update public.pull_request_former_heads t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_former_heads' = any(started)) then
update public.pull_request_former_heads t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (started is null or 'pull_request_link_reads' = any(started)) then
update public.pull_request_link_reads t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_link_reads' = any(started)) then
update public.pull_request_link_reads t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (started is null or 'pull_request_reads_owed' = any(started)) then
update public.pull_request_reads_owed t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_reads_owed' = any(started)) then
update public.pull_request_reads_owed t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (started is null or 'pull_request_reviews' = any(started)) then
update public.pull_request_reviews t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_reviews' = any(started)) then
update public.pull_request_reviews t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (started is null or 'pull_request_window_checks' = any(started)) then
update public.pull_request_window_checks t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_window_checks' = any(started)) then
update public.pull_request_window_checks t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (started is null or 'pull_request_window_facts' = any(started)) then
update public.pull_request_window_facts t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_window_facts' = any(started)) then
update public.pull_request_window_facts t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (started is null or 'pull_request_window_files' = any(started)) then
update public.pull_request_window_files t set "target_project_keys" = t."target_project_keys" from (select (new).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
if (new.number is distinct from old.number or new.repo is distinct from old.repo) and (started is null or 'pull_request_window_files' = any(started)) then
update public.pull_request_window_files t set "target_project_keys" = t."target_project_keys" from (select (old).*) p where p.number = t.number and lower(p.repo) = lower(t.repo);
end if;
end if;
return null;
end
$$;
revoke all on function public.delivery_pull_requests_row_security_propagate() from public;
create or replace function public.events_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan as $$
declare t public.events; k record; recorded_writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_6_exists boolean := false;
source_fact_49_present boolean := false; source_fact_49_project text; source_fact_49_owner text; source_fact_49_parties text[];
source_1_present boolean := false;
source_fact_5_exists boolean := false;
source_fact_48_present boolean := false; source_fact_48_project text; source_fact_48_owner text; source_fact_48_parties text[];
source_2_present boolean := false;
source_fact_7_exists boolean := false;
source_fact_50_present boolean := false; source_fact_50_project text; source_fact_50_owner text; source_fact_50_parties text[];
source_3_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_1_exists boolean := false;
source_fact_14_exists boolean := false;
source_fact_15_required boolean := false; source_fact_15_parties text[] := '{}'::text[];
source_4_present boolean := false;
source_fact_9_exists boolean := false;
source_fact_52_present boolean := false; source_fact_52_project text; source_fact_52_owner text; source_fact_52_parties text[];
source_5_present boolean := false;
source_fact_8_exists boolean := false;
source_fact_51_present boolean := false; source_fact_51_project text; source_fact_51_owner text; source_fact_51_parties text[];
source_6_present boolean := false;
source_fact_2_exists boolean := false;
source_fact_38_values text[] := '{}'::text[];
source_fact_45_present boolean := false; source_fact_45_project text; source_fact_45_owner text; source_fact_45_parties text[];
source_7_present boolean := false;
source_fact_18_values text[] := '{}'::text[];
source_fact_28_required boolean := false; source_fact_28_parties text[] := '{}'::text[];
source_8_present boolean := false;
source_fact_3_exists boolean := false;
source_fact_19_values text[] := '{}'::text[];
source_fact_29_required boolean := false; source_fact_29_parties text[] := '{}'::text[];
source_fact_30_required boolean := false; source_fact_30_parties text[] := '{}'::text[];
source_fact_39_values text[] := '{}'::text[];
source_fact_46_present boolean := false; source_fact_46_project text; source_fact_46_owner text; source_fact_46_parties text[];
source_9_present boolean := false;
source_fact_10_exists boolean := false;
source_fact_16_values text[] := '{}'::text[];
source_fact_24_required boolean := false; source_fact_24_parties text[] := '{}'::text[];
source_fact_25_required boolean := false; source_fact_25_parties text[] := '{}'::text[];
source_fact_41_values text[] := '{}'::text[];
source_10_present boolean := false;
source_fact_4_exists boolean := false;
source_fact_17_values text[] := '{}'::text[];
source_fact_26_required boolean := false; source_fact_26_parties text[] := '{}'::text[];
source_fact_27_required boolean := false; source_fact_27_parties text[] := '{}'::text[];
source_fact_40_values text[] := '{}'::text[];
source_fact_47_present boolean := false; source_fact_47_project text; source_fact_47_owner text; source_fact_47_parties text[];
source_11_present boolean := false;
source_fact_13_exists boolean := false;
source_fact_22_values text[] := '{}'::text[];
source_fact_23_values text[] := '{}'::text[];
source_fact_35_required boolean := false; source_fact_35_parties text[] := '{}'::text[];
source_fact_36_required boolean := false; source_fact_36_parties text[] := '{}'::text[];
source_fact_37_required boolean := false; source_fact_37_parties text[] := '{}'::text[];
source_fact_44_values text[] := '{}'::text[];
source_12_present boolean := false;
source_fact_11_exists boolean := false;
source_fact_20_values text[] := '{}'::text[];
source_fact_31_required boolean := false; source_fact_31_parties text[] := '{}'::text[];
source_fact_32_required boolean := false; source_fact_32_parties text[] := '{}'::text[];
source_fact_42_values text[] := '{}'::text[];
source_13_present boolean := false;
source_fact_12_exists boolean := false;
source_fact_21_values text[] := '{}'::text[];
source_fact_33_required boolean := false; source_fact_33_parties text[] := '{}'::text[];
source_fact_34_required boolean := false; source_fact_34_parties text[] := '{}'::text[];
source_fact_43_values text[] := '{}'::text[];

begin
if tg_op = 'UPDATE' then replacing := (new.actor is distinct from old.actor or new.payload is distinct from old.payload or new.type is distinct from old.type or new.issue_key is distinct from old.issue_key or new.artifact_id is distinct from old.artifact_id or new.project_key is distinct from old.project_key or new.writer_person is distinct from old.writer_person or new.writer_project is distinct from old.writer_project or new.writer_recorded is distinct from old.writer_recorded); copy_replacing := false; was_unfilled := (old.subject_project is null and old.owner is null) or old.target_project_keys is null; end if;
t := new;
if (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type)) and (t.type = 'user_agent_state.updated' and (t.payload ->> 'session_id') is not null) then
  perform 1 from public.agent_sessions named where named.id = (t.payload ->> 'session_id') for key share;
  if not found then
    perform pg_advisory_xact_lock_shared(1397052243, hashtext((t.payload ->> 'session_id')));
  end if;
end if;
t := new;
t := new;
if tg_op = 'INSERT' or replacing then
  if nullif(current_setting('dispatch.viewer_open', true), '') is not null then
    new.writer_project := public.dispatch_viewer_project();
    new.writer_person := public.dispatch_viewer_person();
    new.writer_recorded := true;
  else
    new.writer_project := (t.actor)->>'project';
    new.writer_person := case when (t.actor)->>'kind' = 'user' then (t.actor)->>'id' end;
    new.writer_recorded := false;
  end if;
end if;
t := new;
select * into recorded_writer from public.dispatch_writer_keys((t.actor)::jsonb, t.writer_project, t.writer_person, coalesce(t.writer_recorded, false), (case t.actor ->> 'kind' when 'session' then 'session:' || (t.actor ->> 'id') when 'user' then 'person:' || (t.actor ->> 'id') else 'deployment' end)::text, (null::text)::text);
if tg_op = 'INSERT' or replacing or new.writer_project_known is null then
  new.writer_project := recorded_writer.writer_project;
  new.writer_project_known := recorded_writer.writer_project_known;
  new.recipient_project := recorded_writer.recipient_project;
end if;
t := new;
if tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or new.copied_reader_people is null then
if true then
  with source_rows as materialized (select p.key from public.projects p where (p.key = t.project_key) order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.key is null), coalesce(source_home_49.present, false), source_home_49.project, source_home_49.owner, source_home_49.parties into source_0_present, source_fact_6_exists, source_fact_49_present, source_fact_49_project, source_fact_49_owner, source_fact_49_parties from (values (0)) one left join lateral (select true as present, (p.key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_49 on true;
end if;
end if;
if tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or new.copied_reader_people is null then
if (t.type in ('child.added', 'child.status', 'child.removed')) then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.payload ->> 'child_key') order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_48.present, false), source_home_48.project, source_home_48.owner, source_home_48.parties into source_1_present, source_fact_5_exists, source_fact_48_present, source_fact_48_project, source_fact_48_owner, source_fact_48_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_48 on true;
end if;
end if;
if tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or new.copied_reader_people is null then
if true then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.issue_key) order by p.key) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null), coalesce(source_home_50.present, false), source_home_50.project, source_home_50.owner, source_home_50.parties into source_2_present, source_fact_7_exists, source_fact_50_present, source_fact_50_project, source_fact_50_owner, source_fact_50_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_50 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type)) then
if (t.type = 'user_agent_state.updated') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) then
    perform 1 from public.agent_sessions p where (p.id = (t.payload ->> 'session_id')) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key from public.agent_sessions p where (p.id = (t.payload ->> 'session_id')) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.project_key)::text from source_rows p), exists (select from source_rows p where p.project_key is null and p.owner is null), exists (select from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.project_key is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_3_present, source_fact_0_values, source_fact_1_exists, source_fact_14_exists, source_fact_15_required, source_fact_15_parties;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or new.copied_reader_people is null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or new.copied_reader_people is null) then
if (t.type = 'references.published') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or new.copied_reader_people is null then
    perform 1 from public.artifact_versions p where (p.artifact_id::text = t.payload ->> 'artifact_id') and (p.number::text = t.payload ->> 'version') order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key from public.artifact_versions p where (p.artifact_id::text = t.payload ->> 'artifact_id') and (p.number::text = t.payload ->> 'version') order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null and p.owner is null), coalesce(source_home_52.present, false), source_home_52.project, source_home_52.owner, source_home_52.parties into source_4_present, source_fact_9_exists, source_fact_52_present, source_fact_52_project, source_fact_52_owner, source_fact_52_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_52 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or new.copied_reader_people is null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or new.copied_reader_people is null) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or new.copied_reader_people is null then
    perform 1 from public.artifacts p where (p.id = t.artifact_id) and (p.session_id is null) and (p.project_key is not null) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id = t.artifact_id) and (p.session_id is null) and (p.project_key is not null) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.subject_project is null and p.owner is null), coalesce(source_home_51.present, false), source_home_51.project, source_home_51.owner, source_home_51.parties into source_5_present, source_fact_8_exists, source_fact_51_present, source_fact_51_project, source_fact_51_owner, source_fact_51_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_51 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or new.copied_reader_people is null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or new.copied_reader_people is null) then
if (t.type like 'ask.%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or new.copied_reader_people is null then
    perform 1 from public.asks p where (p.id::text = coalesce(t.payload ->> 'ask_id', t.payload ->> 'id')) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person from public.asks p where (p.id::text = coalesce(t.payload ->> 'ask_id', t.payload ->> 'id')) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where p.project_key is null and p.owner is null), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null), coalesce(source_home_45.present, false), source_home_45.project, source_home_45.owner, source_home_45.parties into source_6_present, source_fact_2_exists, source_fact_38_values, source_fact_45_present, source_fact_45_project, source_fact_45_owner, source_fact_45_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_45 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or new.copied_reader_people is null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or new.copied_reader_people is null) then
if (t.type = 'ask.edited') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or new.copied_reader_people is null then
    perform 1 from public.asks p where (p.id::text = t.payload ->> 'id') order by p.id for key share;
  end if;
  with source_rows as materialized (select p.previous_parties, p.previous_project_key from public.asks p where (p.id::text = t.payload ->> 'id') order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.previous_project_key)::text from source_rows p), exists (select from (select p.previous_parties as parties from source_rows p where p.previous_project_key is null and p.previous_parties is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.previous_parties as parties from source_rows p where p.previous_project_key is null and p.previous_parties is not null) source) candidates
		where not exists (select from (select p.previous_parties as parties from source_rows p where p.previous_project_key is null and p.previous_parties is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) into source_7_present, source_fact_18_values, source_fact_28_required, source_fact_28_parties;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or new.copied_reader_people is null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or new.copied_reader_people is null) then
if (t.type like 'comment.%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or new.copied_reader_people is null then
    perform 1 from public.comments p where (p.id::text = coalesce(t.payload ->> 'comment_id', t.payload ->> 'id')) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person, p.target_owner_required, p.target_parties, p.target_project_keys from public.comments p where (p.id::text = coalesce(t.payload ->> 'comment_id', t.payload ->> 'id')) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null), coalesce(source_home_46.present, false), source_home_46.project, source_home_46.owner, source_home_46.parties into source_8_present, source_fact_3_exists, source_fact_19_values, source_fact_29_required, source_fact_29_parties, source_fact_30_required, source_fact_30_parties, source_fact_39_values, source_fact_46_present, source_fact_46_project, source_fact_46_owner, source_fact_46_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_46 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or new.copied_reader_people is null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or new.copied_reader_people is null) then
if (t.type like 'comment.%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or new.copied_reader_people is null then
    perform 1 from public.comments p where (p.id::text = t.payload ->> 'id') order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.project_key, p.reader_person, p.target_owner_required, p.target_parties, p.target_project_keys from public.comments p where (p.id::text = t.payload ->> 'id') order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_9_present, source_fact_10_exists, source_fact_16_values, source_fact_24_required, source_fact_24_parties, source_fact_25_required, source_fact_25_parties, source_fact_41_values;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or new.copied_reader_people is null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or new.copied_reader_people is null) then
if (t.type like 'message.%') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or new.copied_reader_people is null then
    perform 1 from public.messages p where (p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id')) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person, p.target_owner_required, p.target_parties, p.target_project_keys from public.messages p where (p.id::text = coalesce(t.payload ->> 'message_id', t.payload ->> 'id')) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null), coalesce(source_home_47.present, false), source_home_47.project, source_home_47.owner, source_home_47.parties into source_10_present, source_fact_4_exists, source_fact_17_values, source_fact_26_required, source_fact_26_parties, source_fact_27_required, source_fact_27_parties, source_fact_40_values, source_fact_47_present, source_fact_47_project, source_fact_47_owner, source_fact_47_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_47 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or new.copied_reader_people is null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or new.copied_reader_people is null) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or new.copied_reader_people is null then
    perform 1 from public.events p where (p.id = case when t.type = 'role.undelivered' and t.payload ->> 'event_id' ~ '^[0-9]{1,18}$' then (t.payload ->> 'event_id')::bigint end) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.reader_person, p.subject_project, p.target_owner_required, p.target_parties, p.target_project_keys from public.events p where (p.id = case when t.type = 'role.undelivered' and t.payload ->> 'event_id' ~ '^[0-9]{1,18}$' then (t.payload ->> 'event_id')::bigint end) order by p.id) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.subject_project is null and p.owner is null) or p.target_project_keys is null), array(select (p.subject_project)::text from source_rows p), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required), array(select person from (select distinct unnest(parties) as person from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) source) candidates
		where not exists (select from (select p.parties as parties from source_rows p where p.subject_project is null and p.owner is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_11_present, source_fact_13_exists, source_fact_22_values, source_fact_23_values, source_fact_35_required, source_fact_35_parties, source_fact_36_required, source_fact_36_parties, source_fact_37_required, source_fact_37_parties, source_fact_44_values;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing) and (t.type = 'role.undelivered') and not source_11_present then
  raise exception 'the named parent of events is missing' using errcode = 'foreign_key_violation';
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or new.copied_reader_people is null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or new.copied_reader_people is null) then
if (t.type = 'message.delivery') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or new.copied_reader_people is null then
    perform 1 from public.message_deliveries p where (p.message_id::text = t.payload ->> 'message_id') and (p.attempt::text = t.payload ->> 'attempt') order by p.message_id, p.attempt for key share;
  end if;
  with source_rows as materialized (select p.owner, p.project_key, p.reader_person, p.target_owner_required, p.target_parties, p.target_project_keys from public.message_deliveries p where (p.message_id::text = t.payload ->> 'message_id') and (p.attempt::text = t.payload ->> 'attempt') order by p.message_id, p.attempt) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_12_present, source_fact_11_exists, source_fact_20_values, source_fact_31_required, source_fact_31_parties, source_fact_32_required, source_fact_32_parties, source_fact_42_values;
end if;
end if;
if (tg_op = 'INSERT' or replacing or copy_replacing or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or array_position(new.copied_project_keys, null) is not null or new.copied_reader_people is null) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or new.copied_reader_people is null) then
if (t.type = 'comment.delivery') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.payload is distinct from old.payload or new.type is distinct from old.type) or was_unfilled or new.copied_project_keys is null or new.copied_owner_required is null or new.copied_reader_people is null then
    perform 1 from public.comment_deliveries p where (p.comment_id::text = t.payload ->> 'comment_id') and (p.attempt::text = t.payload ->> 'attempt') and (p.target = t.payload ->> 'target') order by p.comment_id, p.target, p.attempt for key share;
  end if;
  with source_rows as materialized (select p.owner, p.project_key, p.reader_person, p.target_owner_required, p.target_parties, p.target_project_keys from public.comment_deliveries p where (p.comment_id::text = t.payload ->> 'comment_id') and (p.attempt::text = t.payload ->> 'attempt') and (p.target = t.payload ->> 'target') order by p.comment_id, p.target, p.attempt) select (select count(*) <> 0 from source_rows), exists (select from source_rows p where (p.project_key is null and p.owner is null) or p.target_project_keys is null), array(select (unnest(p.target_project_keys))::text from source_rows p), exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required), array(select person from (select distinct unnest(parties) as person from (select p.target_parties as parties from source_rows p where p.target_owner_required) source) candidates
		where not exists (select from (select p.target_parties as parties from source_rows p where p.target_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person), exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required), array(select person from (select distinct unnest(parties) as person from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) source) candidates
		where not exists (select from (select array['person:' || p.reader_person] as parties from source_rows p where p.reader_person is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null) into source_13_present, source_fact_12_exists, source_fact_21_values, source_fact_33_required, source_fact_33_parties, source_fact_34_required, source_fact_34_parties, source_fact_43_values;
end if;
end if;
if tg_op = 'INSERT' or new.copied_reader_people is null or was_unfilled or copy_replacing then
  new.copied_reader_people := array(select distinct person from (select unnest(new.copied_reader_people) as person union all select unnest(source_fact_38_values) as person union all select unnest(source_fact_39_values) as person union all select unnest(source_fact_40_values) as person union all select unnest(source_fact_40_values) as person union all select unnest(source_fact_41_values) as person union all select unnest(source_fact_40_values) as person union all select unnest(source_fact_39_values) as person union all select unnest(source_fact_40_values) as person union all select unnest(source_fact_42_values) as person union all select unnest(source_fact_43_values) as person union all select unnest(source_fact_44_values) as person union all select unnest(source_fact_44_values) as person) readers where person is not null order by person);
end if;
t := new;
if tg_op = 'INSERT' or new.copied_project_keys is null or was_unfilled or (copy_replacing) then
  new.copied_project_keys := array(select distinct project from (select unnest(new.copied_project_keys) as project union all select unnest(source_fact_16_values) as project union all select unnest(source_fact_17_values) as project union all select unnest(source_fact_18_values) as project union all select unnest(source_fact_19_values) as project union all select unnest(source_fact_17_values) as project union all select unnest(source_fact_20_values) as project union all select unnest(source_fact_21_values) as project union all select unnest(source_fact_22_values) as project union all select unnest(source_fact_23_values) as project) copied where project is not null and project <> '' order by project);
  if not (not source_fact_2_exists and not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists and not source_fact_6_exists and not source_fact_7_exists and not source_fact_8_exists and not source_fact_9_exists and not source_fact_4_exists and not source_fact_10_exists and not source_fact_4_exists and not source_fact_3_exists and not source_fact_4_exists and not source_fact_11_exists and not source_fact_12_exists and not source_fact_13_exists and not source_fact_13_exists) then new.copied_project_keys := array_append(new.copied_project_keys, null::text); end if;
end if;
if tg_op = 'INSERT' or new.copied_owner_required is null or was_unfilled or (copy_replacing) then
  new.copied_parties := array(select person from (select distinct unnest(parties) as person from (select source_fact_24_parties as parties where source_fact_24_required union all select source_fact_25_parties as parties where source_fact_25_required union all select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_36_parties as parties where source_fact_36_required union all select new.copied_parties as parties where new.copied_owner_required) source) candidates
		where not exists (select from (select source_fact_24_parties as parties where source_fact_24_required union all select source_fact_25_parties as parties where source_fact_25_required union all select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_36_parties as parties where source_fact_36_required union all select new.copied_parties as parties where new.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person);
  new.copied_owner_required := exists (select from (select source_fact_24_parties as parties where source_fact_24_required union all select source_fact_25_parties as parties where source_fact_25_required union all select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_36_parties as parties where source_fact_36_required union all select new.copied_parties as parties where new.copied_owner_required) copied);
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_subject_project, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_2_exists and not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists and not source_fact_6_exists and not source_fact_7_exists and not source_fact_8_exists and not source_fact_9_exists and not source_fact_4_exists and not source_fact_10_exists and not source_fact_4_exists and not source_fact_3_exists and not source_fact_4_exists and not source_fact_11_exists and not source_fact_12_exists and not source_fact_13_exists and not source_fact_13_exists)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project union all select project from (select unnest(source_fact_16_values) as project union all select unnest(source_fact_17_values) as project union all select unnest(source_fact_18_values) as project union all select unnest(source_fact_19_values) as project union all select unnest(source_fact_17_values) as project union all select unnest(source_fact_20_values) as project union all select unnest(source_fact_21_values) as project union all select unnest(source_fact_22_values) as project union all select unnest(source_fact_23_values) as project) source where t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select '{}'::text[] as parties where (t.type = 'user_agent_state.updated' and (t.payload ->> 'session_id') is not null) and not source_fact_14_exists union all select source_fact_15_parties as parties where source_fact_15_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_24_parties as parties where source_fact_24_required union all select source_fact_25_parties as parties where source_fact_25_required union all select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_36_parties as parties where source_fact_36_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select '{}'::text[] as parties where (t.type = 'user_agent_state.updated' and (t.payload ->> 'session_id') is not null) and not source_fact_14_exists union all select source_fact_15_parties as parties where source_fact_15_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_24_parties as parties where source_fact_24_required union all select source_fact_25_parties as parties where source_fact_25_required union all select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_36_parties as parties where source_fact_36_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) source) candidates
		where not exists (select from (select '{}'::text[] as parties where (t.type = 'user_agent_state.updated' and (t.payload ->> 'session_id') is not null) and not source_fact_14_exists union all select source_fact_15_parties as parties where source_fact_15_required union all select t.copied_parties as parties where t.copied_owner_required union all select parties from (select source_fact_24_parties as parties where source_fact_24_required union all select source_fact_25_parties as parties where source_fact_25_required union all select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_28_parties as parties where source_fact_28_required union all select source_fact_29_parties as parties where source_fact_29_required union all select source_fact_30_parties as parties where source_fact_30_required union all select source_fact_26_parties as parties where source_fact_26_required union all select source_fact_27_parties as parties where source_fact_27_required union all select source_fact_31_parties as parties where source_fact_31_required union all select source_fact_32_parties as parties where source_fact_32_required union all select source_fact_33_parties as parties where source_fact_33_required union all select source_fact_34_parties as parties where source_fact_34_required union all select source_fact_35_parties as parties where source_fact_35_required union all select source_fact_36_parties as parties where source_fact_36_required union all select source_fact_37_parties as parties where source_fact_37_required union all select source_fact_36_parties as parties where source_fact_36_required) source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select null::text as person where false union all select unnest(t.copied_reader_people) as person union all select person from (select unnest(source_fact_38_values) as person union all select unnest(source_fact_39_values) as person union all select unnest(source_fact_40_values) as person union all select unnest(source_fact_40_values) as person union all select unnest(source_fact_41_values) as person union all select unnest(source_fact_40_values) as person union all select unnest(source_fact_39_values) as person union all select unnest(source_fact_40_values) as person union all select unnest(source_fact_42_values) as person union all select unnest(source_fact_43_values) as person union all select unnest(source_fact_44_values) as person union all select unnest(source_fact_44_values) as person) source where t.copied_reader_people is null or array_position(t.copied_project_keys, null) is not null) readers) as key_reader_person, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_45_project)::text as project, (source_fact_45_owner)::text as owner, (source_fact_45_parties)::text[] as parties, (case when source_fact_45_project is null and source_fact_45_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_45_project is null and source_fact_45_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_45_present union all select 1 as place, (source_fact_46_project)::text as project, (source_fact_46_owner)::text as owner, (source_fact_46_parties)::text[] as parties, (case when source_fact_46_project is null and source_fact_46_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_46_project is null and source_fact_46_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_46_present union all select 2 as place, (source_fact_47_project)::text as project, (source_fact_47_owner)::text as owner, (source_fact_47_parties)::text[] as parties, (case when source_fact_47_project is null and source_fact_47_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_47_project is null and source_fact_47_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_47_present union all select 3 as place, (source_fact_48_project)::text as project, (source_fact_48_owner)::text as owner, (source_fact_48_parties)::text[] as parties, (case when source_fact_48_project is null and source_fact_48_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_48_project is null and source_fact_48_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_48_present union all select 4 as place, (source_fact_49_project)::text as project, (source_fact_49_owner)::text as owner, (source_fact_49_parties)::text[] as parties, (case when source_fact_49_project is null and source_fact_49_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_49_project is null and source_fact_49_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_49_present union all select 5 as place, (source_fact_50_project)::text as project, (source_fact_50_owner)::text as owner, (source_fact_50_parties)::text[] as parties, (case when source_fact_50_project is null and source_fact_50_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_50_project is null and source_fact_50_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_50_present union all select 6 as place, (source_fact_51_project)::text as project, (source_fact_51_owner)::text as owner, (source_fact_51_parties)::text[] as parties, (case when source_fact_51_project is null and source_fact_51_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_51_project is null and source_fact_51_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_51_present union all select 7 as place, (source_fact_52_project)::text as project, (source_fact_52_owner)::text as owner, (source_fact_52_parties)::text[] as parties, (case when source_fact_52_project is null and source_fact_52_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_52_project is null and source_fact_52_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_52_present union all select 8 as place, (source_fact_47_project)::text as project, (source_fact_47_owner)::text as owner, (source_fact_47_parties)::text[] as parties, (case when source_fact_47_project is null and source_fact_47_owner is null then null::boolean else false end)::boolean as writer_decides, (case when source_fact_47_project is null and source_fact_47_owner is null then 'unknown' else 'parent' end)::text as writer_origin where source_fact_47_present union all select 9 as place, (writer.project_key)::text as project, (writer.owner)::text as owner, (writer.parties)::text[] as parties, (true)::boolean as writer_decides, (writer.writer_origin)::text as writer_origin from (select recorded_writer.project_key as project_key, recorded_writer.owner as owner, recorded_writer.parties as parties, recorded_writer.writer_origin as writer_origin) writer union all select 10 as place, (null::text)::text as project, (case t.actor ->> 'kind' when 'session' then 'session:' || (t.actor ->> 'id') when 'user' then 'person:' || (t.actor ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.actor ->> 'kind' when 'session' then 'session:' || (t.actor ->> 'id') when 'user' then 'person:' || (t.actor ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
t.subject_project := old.subject_project;
t.owner := old.owner;
t.parties := old.parties;
t.writer_decides := old.writer_decides;
t.writer_origin := old.writer_origin;
select * into k from (select home.project as key_subject_project, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, case when not (not source_fact_1_exists) or ((t.copied_project_keys is null or array_position(t.copied_project_keys, null) is not null) and not (not source_fact_2_exists and not source_fact_3_exists and not source_fact_4_exists and not source_fact_5_exists and not source_fact_6_exists and not source_fact_7_exists and not source_fact_8_exists and not source_fact_9_exists and not source_fact_4_exists and not source_fact_10_exists and not source_fact_4_exists and not source_fact_3_exists and not source_fact_4_exists and not source_fact_11_exists and not source_fact_12_exists and not source_fact_13_exists and not source_fact_13_exists)) then null::text[] else array(select distinct targets.project from (select unnest(source_fact_0_values) as project union all select unnest(t.copied_project_keys) as project) targets where targets.project is not null and targets.project <> '' order by targets.project) end as key_target_project_keys, exists(select from (select '{}'::text[] as parties where (t.type = 'user_agent_state.updated' and (t.payload ->> 'session_id') is not null) and not source_fact_14_exists union all select source_fact_15_parties as parties where source_fact_15_required union all select t.copied_parties as parties where t.copied_owner_required) required) as key_target_owner_required, array(select person from (select distinct unnest(parties) as person from (select '{}'::text[] as parties where (t.type = 'user_agent_state.updated' and (t.payload ->> 'session_id') is not null) and not source_fact_14_exists union all select source_fact_15_parties as parties where source_fact_15_required union all select t.copied_parties as parties where t.copied_owner_required) source) candidates
		where not exists (select from (select '{}'::text[] as parties where (t.type = 'user_agent_state.updated' and (t.payload ->> 'session_id') is not null) and not source_fact_14_exists union all select source_fact_15_parties as parties where source_fact_15_required union all select t.copied_parties as parties where t.copied_owner_required) required where not coalesce(candidates.person = any(required.parties), false)) order by person) as key_target_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select null::text as person where false union all select unnest(t.copied_reader_people) as person) readers) as key_reader_person, home.writer_decides as key_writer_decides, home.writer_origin as key_writer_origin from (values (0)) one left join lateral (
		select * from (select 0 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 1 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 2 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 3 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 4 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 5 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 6 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 7 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 8 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 9 as place, (t.subject_project)::text as project, (t.owner)::text as owner, (t.parties)::text[] as parties, (t.writer_decides)::boolean as writer_decides, (t.writer_origin)::text as writer_origin  union all select 10 as place, (null::text)::text as project, (case t.actor ->> 'kind' when 'session' then 'session:' || (t.actor ->> 'id') when 'user' then 'person:' || (t.actor ->> 'id') else 'deployment' end)::text as owner, (array(select distinct person from unnest(array[(case t.actor ->> 'kind' when 'session' then 'session:' || (t.actor ->> 'id') when 'user' then 'person:' || (t.actor ->> 'id') else 'deployment' end)::text]) person where person like 'person:%'))::text[] as parties, (false)::boolean as writer_decides, ('owner')::text as writer_origin ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.subject_project := k.key_subject_project;
new.owner := k.key_owner;
new.parties := k.key_parties;
new.target_project_keys := k.key_target_project_keys;
new.target_owner_required := k.key_target_owner_required;
new.target_parties := k.key_target_parties;
new.reader_person := k.key_reader_person;
new.writer_decides := k.key_writer_decides;
new.writer_origin := k.key_writer_origin;
return new;
end
$$;
revoke all on function public.events_row_security_stamp() from public;
