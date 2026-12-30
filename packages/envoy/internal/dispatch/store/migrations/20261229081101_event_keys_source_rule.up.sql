-- Each function searches events as the owner and holds the policy of events in its own text. This is the policy that also
-- reads the rule of the repository that an event is about, so a request gets no event here that the table withholds.
create or replace function public.dispatch_ask_event_keys(ask_ids text[]) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan
as $$
  select t.id
    from public.events t
   where t.type in ('ask.opened', 'ask.answered', 'ask.resolved', 'ask.edited')
     and t.payload->>'id' = any(ask_ids)
     and (not (select public.dispatch_request_role()) or ((("t"."subject_project" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ((("t"."target_project_keys" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open())))) and case when "t"."type" in ('merge_window.stack_lending_changed', 'deploy.written', 'deploy.recorded', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') then case when "t"."source_rule_required" is false then cardinality("t"."target_project_keys") > 0 or ((select public.dispatch_viewer_open())) else ((select public.dispatch_viewer_open())) and not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_closed_repositories()))::text[]) and ("t"."words_unread" is false or not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_hidden_named_repositories()))::text[])) end else true end))
$$;
revoke all on function public.dispatch_ask_event_keys(text[]) from public;
grant execute on function public.dispatch_ask_event_keys(text[]) to dispatch_app;
create or replace function public.dispatch_ask_state_event_keys(ask_ids text[]) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan
as $$
  select t.id
    from public.events t
   where t.type in ('ask.opened', 'ask.answered', 'ask.edited', 'ask.resolved', 'ask.handed_back', 'ask.asked_of', 'ask.anchor_refreshed')
     and t.created_at > '-infinity'
     and t.payload->>'id' = any(ask_ids)
     and (not (select public.dispatch_request_role()) or ((("t"."subject_project" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ((("t"."target_project_keys" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open())))) and case when "t"."type" in ('merge_window.stack_lending_changed', 'deploy.written', 'deploy.recorded', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') then case when "t"."source_rule_required" is false then cardinality("t"."target_project_keys") > 0 or ((select public.dispatch_viewer_open())) else ((select public.dispatch_viewer_open())) and not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_closed_repositories()))::text[]) and ("t"."words_unread" is false or not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_hidden_named_repositories()))::text[])) end else true end))
$$;
revoke all on function public.dispatch_ask_state_event_keys(text[]) from public;
grant execute on function public.dispatch_ask_state_event_keys(text[]) to dispatch_app;
create or replace function public.dispatch_ask_follower_event_keys(ask_ids text[]) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan
as $$
  select t.id
    from public.events t
   where t.type in ('ask.follower_added', 'ask.follower_removed')
     and t.payload->>'ask_id' = any(ask_ids)
     and (not (select public.dispatch_request_role()) or ((("t"."subject_project" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ((("t"."target_project_keys" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open())))) and case when "t"."type" in ('merge_window.stack_lending_changed', 'deploy.written', 'deploy.recorded', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') then case when "t"."source_rule_required" is false then cardinality("t"."target_project_keys") > 0 or ((select public.dispatch_viewer_open())) else ((select public.dispatch_viewer_open())) and not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_closed_repositories()))::text[]) and ("t"."words_unread" is false or not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_hidden_named_repositories()))::text[])) end else true end))
$$;
revoke all on function public.dispatch_ask_follower_event_keys(text[]) from public;
grant execute on function public.dispatch_ask_follower_event_keys(text[]) to dispatch_app;
create or replace function public.dispatch_approval_document_event_keys(document_ids text[]) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan
as $$
  select t.id
    from public.events t
   where t.type in ('ask.opened', 'ask.answered', 'ask.edited', 'ask.resolved', 'ask.handed_back', 'ask.asked_of', 'ask.anchor_refreshed')
     and t.payload ? 'approval'
     and (jsonb_path_query_array(t.payload, '$.approval.documents[*].artifact_id') ||
          jsonb_path_query_array(t.payload, '$.approval.artifact_id')) ?| document_ids
     and (not (select public.dispatch_request_role()) or ((("t"."subject_project" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ((("t"."target_project_keys" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open())))) and case when "t"."type" in ('merge_window.stack_lending_changed', 'deploy.written', 'deploy.recorded', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') then case when "t"."source_rule_required" is false then cardinality("t"."target_project_keys") > 0 or ((select public.dispatch_viewer_open())) else ((select public.dispatch_viewer_open())) and not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_closed_repositories()))::text[]) and ("t"."words_unread" is false or not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_hidden_named_repositories()))::text[])) end else true end))
$$;
revoke all on function public.dispatch_approval_document_event_keys(text[]) from public;
grant execute on function public.dispatch_approval_document_event_keys(text[]) to dispatch_app;
create or replace function public.dispatch_comment_created_event_keys(comment_ids text[]) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan
as $$
  select t.id
    from public.events t
   where t.type = 'comment.created'
     and t.payload->>'id' = any(comment_ids)
     and (not (select public.dispatch_request_role()) or ((("t"."subject_project" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ((("t"."target_project_keys" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open())))) and case when "t"."type" in ('merge_window.stack_lending_changed', 'deploy.written', 'deploy.recorded', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') then case when "t"."source_rule_required" is false then cardinality("t"."target_project_keys") > 0 or ((select public.dispatch_viewer_open())) else ((select public.dispatch_viewer_open())) and not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_closed_repositories()))::text[]) and ("t"."words_unread" is false or not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_hidden_named_repositories()))::text[])) end else true end))
$$;
revoke all on function public.dispatch_comment_created_event_keys(text[]) from public;
grant execute on function public.dispatch_comment_created_event_keys(text[]) to dispatch_app;
create or replace function public.dispatch_comment_state_event_keys(comment_ids text[]) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan
as $$
  select t.id
    from public.events t
   where t.type in ('comment.created', 'comment.answered', 'comment.edited', 'comment.deleted', 'comment.resolved', 'comment.reopened', 'comment.anchor_refreshed', 'suggestion.accepted', 'suggestion.rejected')
     and t.payload->>'id' = any(comment_ids)
     and (not (select public.dispatch_request_role()) or ((("t"."subject_project" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ((("t"."target_project_keys" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open())))) and case when "t"."type" in ('merge_window.stack_lending_changed', 'deploy.written', 'deploy.recorded', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') then case when "t"."source_rule_required" is false then cardinality("t"."target_project_keys") > 0 or ((select public.dispatch_viewer_open())) else ((select public.dispatch_viewer_open())) and not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_closed_repositories()))::text[]) and ("t"."words_unread" is false or not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_hidden_named_repositories()))::text[])) end else true end))
$$;
revoke all on function public.dispatch_comment_state_event_keys(text[]) from public;
grant execute on function public.dispatch_comment_state_event_keys(text[]) to dispatch_app;
create or replace function public.dispatch_comment_receipt_event_keys(comment_ids text[]) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan
as $$
  select t.id
    from public.events t
   where t.type = 'comment.delivery'
     and t.payload->>'comment_id' = any(comment_ids)
     and (not (select public.dispatch_request_role()) or ((("t"."subject_project" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ((("t"."target_project_keys" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open())))) and case when "t"."type" in ('merge_window.stack_lending_changed', 'deploy.written', 'deploy.recorded', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') then case when "t"."source_rule_required" is false then cardinality("t"."target_project_keys") > 0 or ((select public.dispatch_viewer_open())) else ((select public.dispatch_viewer_open())) and not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_closed_repositories()))::text[]) and ("t"."words_unread" is false or not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_hidden_named_repositories()))::text[])) end else true end))
$$;
revoke all on function public.dispatch_comment_receipt_event_keys(text[]) from public;
grant execute on function public.dispatch_comment_receipt_event_keys(text[]) to dispatch_app;
create or replace function public.dispatch_message_state_event_keys(message_ids text[]) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan
as $$
  select t.id
    from public.events t
   where t.type in ('message.created', 'message.answered', 'message.edited', 'message.deleted')
     and t.payload->>'id' = any(message_ids)
     and (not (select public.dispatch_request_role()) or ((("t"."subject_project" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ((("t"."target_project_keys" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open())))) and case when "t"."type" in ('merge_window.stack_lending_changed', 'deploy.written', 'deploy.recorded', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') then case when "t"."source_rule_required" is false then cardinality("t"."target_project_keys") > 0 or ((select public.dispatch_viewer_open())) else ((select public.dispatch_viewer_open())) and not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_closed_repositories()))::text[]) and ("t"."words_unread" is false or not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_hidden_named_repositories()))::text[])) end else true end))
$$;
revoke all on function public.dispatch_message_state_event_keys(text[]) from public;
grant execute on function public.dispatch_message_state_event_keys(text[]) to dispatch_app;
create or replace function public.dispatch_message_copy_event_keys(message_ids text[]) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan
as $$
  select t.id
    from public.events t
   where t.type like 'message.%'
     and coalesce(t.payload->>'message_id', t.payload->>'id') = any(message_ids)
     and (not (select public.dispatch_request_role()) or ((("t"."subject_project" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ((("t"."target_project_keys" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open())))) and case when "t"."type" in ('merge_window.stack_lending_changed', 'deploy.written', 'deploy.recorded', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') then case when "t"."source_rule_required" is false then cardinality("t"."target_project_keys") > 0 or ((select public.dispatch_viewer_open())) else ((select public.dispatch_viewer_open())) and not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_closed_repositories()))::text[]) and ("t"."words_unread" is false or not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_hidden_named_repositories()))::text[])) end else true end))
$$;
revoke all on function public.dispatch_message_copy_event_keys(text[]) from public;
grant execute on function public.dispatch_message_copy_event_keys(text[]) to dispatch_app;
create or replace function public.dispatch_artifact_version_event_keys(artifact_ids text[], version_numbers text[]) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan
as $$
  select found.id
    from (select distinct k.artifact, k.number from unnest(artifact_ids, version_numbers) k(artifact, number)) k
    cross join lateral (
      select t.id
        from public.events t
       where t.type = 'artifact.version'
         and t.payload->>'artifact_id' = k.artifact and t.payload->'version'->>'number' = k.number
         and (not (select public.dispatch_request_role()) or ((("t"."subject_project" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ((("t"."target_project_keys" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open())))) and case when "t"."type" in ('merge_window.stack_lending_changed', 'deploy.written', 'deploy.recorded', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') then case when "t"."source_rule_required" is false then cardinality("t"."target_project_keys") > 0 or ((select public.dispatch_viewer_open())) else ((select public.dispatch_viewer_open())) and not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_closed_repositories()))::text[]) and ("t"."words_unread" is false or not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_hidden_named_repositories()))::text[])) end else true end))
       offset 0
    ) found
$$;
revoke all on function public.dispatch_artifact_version_event_keys(text[], text[]) from public;
grant execute on function public.dispatch_artifact_version_event_keys(text[], text[]) to dispatch_app;
create or replace function public.dispatch_artifact_renamed_event_keys(artifact_ids text[]) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan
as $$
  select t.id
    from public.events t
   where t.type = 'artifact.renamed'
     and t.payload->'artifact'->>'id' = any(artifact_ids)
     and (not (select public.dispatch_request_role()) or ((("t"."subject_project" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ((("t"."target_project_keys" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open())))) and case when "t"."type" in ('merge_window.stack_lending_changed', 'deploy.written', 'deploy.recorded', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') then case when "t"."source_rule_required" is false then cardinality("t"."target_project_keys") > 0 or ((select public.dispatch_viewer_open())) else ((select public.dispatch_viewer_open())) and not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_closed_repositories()))::text[]) and ("t"."words_unread" is false or not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_hidden_named_repositories()))::text[])) end else true end))
$$;
revoke all on function public.dispatch_artifact_renamed_event_keys(text[]) from public;
grant execute on function public.dispatch_artifact_renamed_event_keys(text[]) to dispatch_app;
create or replace function public.dispatch_artifact_deleted_event_keys(artifact_ids text[]) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan
as $$
  select t.id
    from public.events t
   where t.type in ('artifact.removed', 'artifact.restored')
     and t.payload->'artifact'->>'id' = any(artifact_ids)
     and (not (select public.dispatch_request_role()) or ((("t"."subject_project" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ((("t"."target_project_keys" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open())))) and case when "t"."type" in ('merge_window.stack_lending_changed', 'deploy.written', 'deploy.recorded', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') then case when "t"."source_rule_required" is false then cardinality("t"."target_project_keys") > 0 or ((select public.dispatch_viewer_open())) else ((select public.dispatch_viewer_open())) and not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_closed_repositories()))::text[]) and ("t"."words_unread" is false or not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_hidden_named_repositories()))::text[])) end else true end))
$$;
revoke all on function public.dispatch_artifact_deleted_event_keys(text[]) from public;
grant execute on function public.dispatch_artifact_deleted_event_keys(text[]) to dispatch_app;
create or replace function public.dispatch_issue_parent_event_keys(parent_keys text[], through timestamptz) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan
as $$
  select t.id
    from public.events t
   where t.type in ('issue.created', 'issue.updated', 'issue.closed')
     and t.payload->>'parent' is not null
     and t.payload->>'parent' = any(parent_keys)
     and t.created_at <= through
     and (not (select public.dispatch_request_role()) or ((("t"."subject_project" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ((("t"."target_project_keys" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open())))) and case when "t"."type" in ('merge_window.stack_lending_changed', 'deploy.written', 'deploy.recorded', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') then case when "t"."source_rule_required" is false then cardinality("t"."target_project_keys") > 0 or ((select public.dispatch_viewer_open())) else ((select public.dispatch_viewer_open())) and not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_closed_repositories()))::text[]) and ("t"."words_unread" is false or not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_hidden_named_repositories()))::text[])) end else true end))
$$;
revoke all on function public.dispatch_issue_parent_event_keys(text[], timestamptz) from public;
grant execute on function public.dispatch_issue_parent_event_keys(text[], timestamptz) to dispatch_app;
create or replace function public.dispatch_issue_blocker_event_keys(blocker_key text, through timestamptz) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select t.id
    from public.events t
   where t.type in ('issue.created', 'issue.updated', 'issue.closed')
     and t.payload->'blocked_by' @> jsonb_build_array(blocker_key)
     and t.created_at <= through
     and (not (select public.dispatch_request_role()) or ((("t"."subject_project" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ((("t"."target_project_keys" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open())))) and case when "t"."type" in ('merge_window.stack_lending_changed', 'deploy.written', 'deploy.recorded', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') then case when "t"."source_rule_required" is false then cardinality("t"."target_project_keys") > 0 or ((select public.dispatch_viewer_open())) else ((select public.dispatch_viewer_open())) and not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_closed_repositories()))::text[]) and ("t"."words_unread" is false or not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_hidden_named_repositories()))::text[])) end else true end))
$$;
revoke all on function public.dispatch_issue_blocker_event_keys(text, timestamptz) from public;
grant execute on function public.dispatch_issue_blocker_event_keys(text, timestamptz) to dispatch_app;
create or replace function public.dispatch_session_last_event_keys(session_ids text[]) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan
as $$
  select newest.id
    from (select distinct s.id from unnest(session_ids) s(id)) s
    cross join lateral (
      select t.id
        from public.events t
       where t.actor->>'kind' = 'session' and t.actor->>'id' = s.id
         and (not (select public.dispatch_request_role()) or ((("t"."subject_project" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ((("t"."target_project_keys" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open())))) and case when "t"."type" in ('merge_window.stack_lending_changed', 'deploy.written', 'deploy.recorded', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') then case when "t"."source_rule_required" is false then cardinality("t"."target_project_keys") > 0 or ((select public.dispatch_viewer_open())) else ((select public.dispatch_viewer_open())) and not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_closed_repositories()))::text[]) and ("t"."words_unread" is false or not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_hidden_named_repositories()))::text[])) end else true end))
         and (not (select public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))
       or t.actor->>'kind' is distinct from 'session'
       or s.id = (select public.dispatch_viewer_session())
       or (array_remove(array[t.actor->>'project', substring(s.id from '^legion-daemon:(.*)$'), substring((t.actor->'act'->>'session') from '^legion-daemon:(.*)$')], null) <@ ((select public.dispatch_viewer_projects()))::text[] or not exists (select from public.projects named where named.key = any(array[t.actor->>'project', substring(s.id from '^legion-daemon:(.*)$'), substring((t.actor->'act'->>'session') from '^legion-daemon:(.*)$')])
           and named.key <> all(((select public.dispatch_viewer_projects()))::text[]) offset 0))
      and (exists (select from public.agent_sessions named where named.id = any(array[s.id, (t.actor->'act'->>'session')])
           and named.project_key is not null and named.project_key <> all(((select public.dispatch_viewer_projects()))::text[]) offset 0)) is not true
      and ((select public.dispatch_viewer_open()) or array[t.actor->>'project', substring(s.id from '^legion-daemon:(.*)$'), substring((t.actor->'act'->>'session') from '^legion-daemon:(.*)$')] && ((select public.dispatch_viewer_projects()))::text[]
           or exists (select from public.agent_sessions placed where placed.id = any(array[s.id, (t.actor->'act'->>'session')])
             and placed.project_key = any(((select public.dispatch_viewer_projects()))::text[]) offset 0)
           or lower(btrim(t.actor->>'owner', E' \t\n\x0b\f\r')) = (select public.dispatch_viewer_person())))
       order by t.created_at desc
       limit 1
    ) newest
$$;
revoke all on function public.dispatch_session_last_event_keys(text[]) from public;
grant execute on function public.dispatch_session_last_event_keys(text[]) to dispatch_app;
create or replace function public.dispatch_session_failed_delivery_event_keys(session_id text, since timestamptz, through timestamptz) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select t.id
    from public.events t
   where t.actor->>'kind' = 'session' and t.type = 'message.delivery' and t.payload->>'state' = 'failed'
     and t.actor->>'id' = session_id
     and t.created_at >= since and t.created_at <= through
     and (not (select public.dispatch_request_role()) or ((("t"."subject_project" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ((("t"."target_project_keys" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open())))) and case when "t"."type" in ('merge_window.stack_lending_changed', 'deploy.written', 'deploy.recorded', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') then case when "t"."source_rule_required" is false then cardinality("t"."target_project_keys") > 0 or ((select public.dispatch_viewer_open())) else ((select public.dispatch_viewer_open())) and not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_closed_repositories()))::text[]) and ("t"."words_unread" is false or not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_hidden_named_repositories()))::text[])) end else true end))
$$;
revoke all on function public.dispatch_session_failed_delivery_event_keys(text, timestamptz, timestamptz) from public;
grant execute on function public.dispatch_session_failed_delivery_event_keys(text, timestamptz, timestamptz) to dispatch_app;
create or replace function public.dispatch_session_write_event_keys(written_on text, session_id text, after_id bigint, most integer) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select t.id
    from public.events t
   where t.actor->>'kind' = 'session' and t.type in ('message.created', 'comment.created', 'ask.opened') and t.issue_key is not null
     and t.issue_key = written_on
     and t.actor->>'id' = session_id
     and (not (select public.dispatch_request_role()) or (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))
       or t.actor->>'kind' is distinct from 'session'
       or session_id = (select public.dispatch_viewer_session())
       or (array_remove(array[t.actor->>'project', substring(session_id from '^legion-daemon:(.*)$'), substring((t.actor->'act'->>'session') from '^legion-daemon:(.*)$')], null) <@ ((select public.dispatch_viewer_projects()))::text[] or not exists (select from public.projects named where named.key = any(array[t.actor->>'project', substring(session_id from '^legion-daemon:(.*)$'), substring((t.actor->'act'->>'session') from '^legion-daemon:(.*)$')])
           and named.key <> all(((select public.dispatch_viewer_projects()))::text[]) offset 0))
      and (exists (select from public.agent_sessions named where named.id = any(array[session_id, (t.actor->'act'->>'session')])
           and named.project_key is not null and named.project_key <> all(((select public.dispatch_viewer_projects()))::text[]) offset 0)) is not true
      and ((select public.dispatch_viewer_open()) or array[t.actor->>'project', substring(session_id from '^legion-daemon:(.*)$'), substring((t.actor->'act'->>'session') from '^legion-daemon:(.*)$')] && ((select public.dispatch_viewer_projects()))::text[]
           or exists (select from public.agent_sessions placed where placed.id = any(array[session_id, (t.actor->'act'->>'session')])
             and placed.project_key = any(((select public.dispatch_viewer_projects()))::text[]) offset 0)
           or lower(btrim(t.actor->>'owner', E' \t\n\x0b\f\r')) = (select public.dispatch_viewer_person())))
     and t.id > after_id
     and (t.type <> 'comment.created' or not coalesce(split_part(t.payload->>'body', E'\n', 1) ~ any(array['^Accepted for the merge train: [A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+#[0-9]+ at [0-9a-fA-F]{40}$']), false))
     and (not (select public.dispatch_request_role()) or ((("t"."subject_project" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ((("t"."target_project_keys" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open())))) and case when "t"."type" in ('merge_window.stack_lending_changed', 'deploy.written', 'deploy.recorded', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') then case when "t"."source_rule_required" is false then cardinality("t"."target_project_keys") > 0 or ((select public.dispatch_viewer_open())) else ((select public.dispatch_viewer_open())) and not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_closed_repositories()))::text[]) and ("t"."words_unread" is false or not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_hidden_named_repositories()))::text[])) end else true end))
   order by t.id desc
   limit most
$$;
revoke all on function public.dispatch_session_write_event_keys(text, text, bigint, integer) from public;
grant execute on function public.dispatch_session_write_event_keys(text, text, bigint, integer) to dispatch_app;
create or replace function public.dispatch_person_words_event_keys(topic text, since timestamptz, through timestamptz) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select t.id
    from public.events t
   where t.actor->>'kind' = 'user' and t.type in ('ask.answered', 'comment.created', 'message.created', 'message.answered', 'ask.resolved')
     and t.published_destinations @> array[topic]
     and t.created_at >= since and t.created_at <= through
     and (not (select public.dispatch_request_role()) or ((("t"."subject_project" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ((("t"."target_project_keys" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open())))) and case when "t"."type" in ('merge_window.stack_lending_changed', 'deploy.written', 'deploy.recorded', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') then case when "t"."source_rule_required" is false then cardinality("t"."target_project_keys") > 0 or ((select public.dispatch_viewer_open())) else ((select public.dispatch_viewer_open())) and not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_closed_repositories()))::text[]) and ("t"."words_unread" is false or not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_hidden_named_repositories()))::text[])) end else true end))
$$;
revoke all on function public.dispatch_person_words_event_keys(text, timestamptz, timestamptz) from public;
grant execute on function public.dispatch_person_words_event_keys(text, timestamptz, timestamptz) to dispatch_app;
create or replace function public.dispatch_person_words_form_event_keys(forms text[], since timestamptz, through timestamptz) returns table (id bigint)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan
as $$
  select found.id
    from (
      select t.id, t.created_at
        from public.events t
       where t.actor->>'kind' = 'user' and t.type in ('ask.answered', 'comment.created', 'message.created', 'message.answered', 'ask.resolved')
         and t.published_destinations && forms
         and (not (select public.dispatch_request_role()) or ((("t"."subject_project" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."subject_project" = any(((select public.dispatch_viewer_projects()))::text[]) or ("t"."subject_project" is null and (((select public.dispatch_viewer_open())) or ("t"."owner" is not null and "t"."parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ((("t"."target_project_keys" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("t"."target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "t"."target_owner_required" or ((select public.dispatch_viewer_open())) or "t"."target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("t"."target_owner_required" is null and ((select public.dispatch_viewer_open())))) and case when "t"."type" in ('merge_window.stack_lending_changed', 'deploy.written', 'deploy.recorded', 'issue.deployed', 'issue.pull_request_attribution_changed', 'issue.pull_request_closed') then case when "t"."source_rule_required" is false then cardinality("t"."target_project_keys") > 0 or ((select public.dispatch_viewer_open())) else ((select public.dispatch_viewer_open())) and not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_closed_repositories()))::text[]) and ("t"."words_unread" is false or not lower("t"."payload" ->> 'repo') = any(((select public.dispatch_viewer_hidden_named_repositories()))::text[])) end else true end))
       offset 0
    ) found
   where found.created_at >= since and found.created_at <= through
$$;
revoke all on function public.dispatch_person_words_form_event_keys(text[], timestamptz, timestamptz) from public;
grant execute on function public.dispatch_person_words_form_event_keys(text[], timestamptz, timestamptz) to dispatch_app;
