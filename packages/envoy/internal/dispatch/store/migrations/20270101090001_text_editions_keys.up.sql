-- 20270101090001_text_editions_keys.up.sql: a row of text_editions takes the project of its comment or its question.
-- Each of the two has one function that passes its keys on, and this replaces both by ones that also pass them to
-- text_editions. It locks no table that stood before.
create or replace function public.asks_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[]; passed bigint;
begin
if tg_op = 'INSERT' then
if tg_op = 'INSERT' then
  perform 1 from public.search_text_versions t, (select (new).*) p where t.kind = 'ask' and p.id::text = t.id order by t.kind, t.id, t.event_seq for update of t;
end if;
update public.search_text_versions t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'ask' and p.id::text = t.id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_search_text_versions', (coalesce(nullif(current_setting('dispatch.keys_passed_search_text_versions', true), ''), '0')::bigint + passed)::text, true);
end if;
if tg_op = 'INSERT' then
  perform 1 from public.embeddings t, (select (new).*) p where split_part(t.id, '#', 1) = 'ask/' || p.id::text and t.kind = 'ask_part' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) order by t.kind, t.id for update of t;
end if;
update public.embeddings t set "subject_project" = t."subject_project" from (select (new).*) p where split_part(t.id, '#', 1) = 'ask/' || p.id::text and t.kind = 'ask_part' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_embeddings', (coalesce(nullif(current_setting('dispatch.keys_passed_embeddings', true), ''), '0')::bigint + passed)::text, true);
end if;
update public.embedding_window_states t set "project_key" = t."project_key" from (select (new).*) p where t.owner_key = 'ask/' || p.id::text and t.kind = 'ask_part' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_embedding_window_states', (coalesce(nullif(current_setting('dispatch.keys_passed_embedding_window_states', true), ''), '0')::bigint + passed)::text, true);
end if;
else
  if not (new.project_key is distinct from old.project_key or new.id is distinct from old.id) then return null; end if;
  if old.project_key is null and new.project_key is not null then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
    if not (started && array['definitions', 'going_request_sources', 'search_text_versions', 'embeddings', 'answer_agreements', 'ask_block_state', 'ask_block_texts', 'ask_blocks', 'ask_followers', 'ask_rewrites', 'embedding_window_states', 'going_events', 'item_person_mentions', 'push_waits', 'search_items', 'text_editions', 'user_ask_snooze', 'user_threads', 'write_suggestions']) then return null; end if;
  end if;
  perform 1 from public.asks held where held.ctid = new.ctid for update;
if (started is null or 'going_request_sources' = any(started)) then
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) then
  perform 1 from (select t.* from public.going_request_sources t, (select (new).*) p where t.kind = 'ask' and p.id::text = t.item_id) t, public.going_requests p where p.id = t.request_id order by p.id for no key update of p;
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_request_sources' = any(started)) then
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) then
  perform 1 from (select t.* from public.going_request_sources t, (select (old).*) p where t.kind = 'ask' and p.id::text = t.item_id) t, public.going_requests p where p.id = t.request_id order by p.id for no key update of p;
end if;
end if;
if (started is null or 'definitions' = any(started)) then
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) then
  perform 1 from public.definitions t, (select (new).*) p where p.id = t.ask_id order by t.id for update of t;
end if;
update public.definitions t set "subject_project" = t."subject_project" from (select (new).*) p where p.id = t.ask_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_definitions', (coalesce(nullif(current_setting('dispatch.keys_passed_definitions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'definitions' = any(started)) then
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) then
  perform 1 from public.definitions t, (select (old).*) p where p.id = t.ask_id order by t.id for update of t;
end if;
update public.definitions t set "subject_project" = t."subject_project" from (select (old).*) p where p.id = t.ask_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_definitions', (coalesce(nullif(current_setting('dispatch.keys_passed_definitions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'going_request_sources' = any(started)) then
update public.going_request_sources t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'ask' and p.id::text = t.item_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_going_request_sources', (coalesce(nullif(current_setting('dispatch.keys_passed_going_request_sources', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_request_sources' = any(started)) then
update public.going_request_sources t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'ask' and p.id::text = t.item_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_going_request_sources', (coalesce(nullif(current_setting('dispatch.keys_passed_going_request_sources', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'search_text_versions' = any(started)) then
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) then
  perform 1 from public.search_text_versions t, (select (new).*) p where t.kind = 'ask' and p.id::text = t.id order by t.kind, t.id, t.event_seq for update of t;
end if;
update public.search_text_versions t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'ask' and p.id::text = t.id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_search_text_versions', (coalesce(nullif(current_setting('dispatch.keys_passed_search_text_versions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'search_text_versions' = any(started)) then
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) then
  perform 1 from public.search_text_versions t, (select (old).*) p where t.kind = 'ask' and p.id::text = t.id order by t.kind, t.id, t.event_seq for update of t;
end if;
update public.search_text_versions t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'ask' and p.id::text = t.id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_search_text_versions', (coalesce(nullif(current_setting('dispatch.keys_passed_search_text_versions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'embeddings' = any(started)) then
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) then
  perform 1 from public.embeddings t, (select (new).*) p where split_part(t.id, '#', 1) = 'ask/' || p.id::text and t.kind = 'ask_part' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) order by t.kind, t.id for update of t;
end if;
update public.embeddings t set "subject_project" = t."subject_project" from (select (new).*) p where split_part(t.id, '#', 1) = 'ask/' || p.id::text and t.kind = 'ask_part' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_embeddings', (coalesce(nullif(current_setting('dispatch.keys_passed_embeddings', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'embeddings' = any(started)) then
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) then
  perform 1 from public.embeddings t, (select (old).*) p where split_part(t.id, '#', 1) = 'ask/' || p.id::text and t.kind = 'ask_part' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) order by t.kind, t.id for update of t;
end if;
update public.embeddings t set "subject_project" = t."subject_project" from (select (old).*) p where split_part(t.id, '#', 1) = 'ask/' || p.id::text and t.kind = 'ask_part' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_embeddings', (coalesce(nullif(current_setting('dispatch.keys_passed_embeddings', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'answer_agreements' = any(started)) then
update public.answer_agreements t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_answer_agreements', (coalesce(nullif(current_setting('dispatch.keys_passed_answer_agreements', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'answer_agreements' = any(started)) then
update public.answer_agreements t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_answer_agreements', (coalesce(nullif(current_setting('dispatch.keys_passed_answer_agreements', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'ask_block_state' = any(started)) then
update public.ask_block_state t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_ask_block_state', (coalesce(nullif(current_setting('dispatch.keys_passed_ask_block_state', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'ask_block_state' = any(started)) then
update public.ask_block_state t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_ask_block_state', (coalesce(nullif(current_setting('dispatch.keys_passed_ask_block_state', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'ask_block_texts' = any(started)) then
update public.ask_block_texts t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_ask_block_texts', (coalesce(nullif(current_setting('dispatch.keys_passed_ask_block_texts', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'ask_block_texts' = any(started)) then
update public.ask_block_texts t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_ask_block_texts', (coalesce(nullif(current_setting('dispatch.keys_passed_ask_block_texts', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'ask_blocks' = any(started)) then
update public.ask_blocks t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_ask_blocks', (coalesce(nullif(current_setting('dispatch.keys_passed_ask_blocks', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'ask_blocks' = any(started)) then
update public.ask_blocks t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_ask_blocks', (coalesce(nullif(current_setting('dispatch.keys_passed_ask_blocks', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'ask_followers' = any(started)) then
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) then
  perform 1 from public.ask_followers t, (select (new).*) p where p.id = t.ask_id order by t.ask_id, t.session_id for update of t;
end if;
update public.ask_followers t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_ask_followers', (coalesce(nullif(current_setting('dispatch.keys_passed_ask_followers', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'ask_followers' = any(started)) then
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) then
  perform 1 from public.ask_followers t, (select (old).*) p where p.id = t.ask_id order by t.ask_id, t.session_id for update of t;
end if;
update public.ask_followers t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_ask_followers', (coalesce(nullif(current_setting('dispatch.keys_passed_ask_followers', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'ask_rewrites' = any(started)) then
update public.ask_rewrites t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_ask_rewrites', (coalesce(nullif(current_setting('dispatch.keys_passed_ask_rewrites', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'ask_rewrites' = any(started)) then
update public.ask_rewrites t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_ask_rewrites', (coalesce(nullif(current_setting('dispatch.keys_passed_ask_rewrites', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'embedding_window_states' = any(started)) then
update public.embedding_window_states t set "project_key" = t."project_key" from (select (new).*) p where t.owner_key = 'ask/' || p.id::text and t.kind = 'ask_part' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_embedding_window_states', (coalesce(nullif(current_setting('dispatch.keys_passed_embedding_window_states', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'embedding_window_states' = any(started)) then
update public.embedding_window_states t set "project_key" = t."project_key" from (select (old).*) p where t.owner_key = 'ask/' || p.id::text and t.kind = 'ask_part' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_embedding_window_states', (coalesce(nullif(current_setting('dispatch.keys_passed_embedding_window_states', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'going_events' = any(started)) then
update public.going_events t set "project_key" = t."project_key" from (select (new).*) p where t.name = 'item' and (t.data ->> 'kind') = 'ask' and p.id::text = (t.data ->> 'id');
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_going_events', (coalesce(nullif(current_setting('dispatch.keys_passed_going_events', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_events' = any(started)) then
update public.going_events t set "project_key" = t."project_key" from (select (old).*) p where t.name = 'item' and (t.data ->> 'kind') = 'ask' and p.id::text = (t.data ->> 'id');
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_going_events', (coalesce(nullif(current_setting('dispatch.keys_passed_going_events', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'item_person_mentions' = any(started)) then
update public.item_person_mentions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_item_person_mentions', (coalesce(nullif(current_setting('dispatch.keys_passed_item_person_mentions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'item_person_mentions' = any(started)) then
update public.item_person_mentions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_item_person_mentions', (coalesce(nullif(current_setting('dispatch.keys_passed_item_person_mentions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'push_waits' = any(started)) then
update public.push_waits t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_push_waits', (coalesce(nullif(current_setting('dispatch.keys_passed_push_waits', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'push_waits' = any(started)) then
update public.push_waits t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_push_waits', (coalesce(nullif(current_setting('dispatch.keys_passed_push_waits', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'search_items' = any(started)) then
update public.search_items t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'ask' and p.id::text = t.id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_search_items', (coalesce(nullif(current_setting('dispatch.keys_passed_search_items', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'search_items' = any(started)) then
update public.search_items t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'ask' and p.id::text = t.id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_search_items', (coalesce(nullif(current_setting('dispatch.keys_passed_search_items', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'text_editions' = any(started)) then
update public.text_editions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_text_editions', (coalesce(nullif(current_setting('dispatch.keys_passed_text_editions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'text_editions' = any(started)) then
update public.text_editions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_text_editions', (coalesce(nullif(current_setting('dispatch.keys_passed_text_editions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'user_ask_snooze' = any(started)) then
update public.user_ask_snooze t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_user_ask_snooze', (coalesce(nullif(current_setting('dispatch.keys_passed_user_ask_snooze', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'user_ask_snooze' = any(started)) then
update public.user_ask_snooze t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_user_ask_snooze', (coalesce(nullif(current_setting('dispatch.keys_passed_user_ask_snooze', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'user_threads' = any(started)) then
update public.user_threads t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'ask' and p.id = t.thread_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_user_threads', (coalesce(nullif(current_setting('dispatch.keys_passed_user_threads', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'user_threads' = any(started)) then
update public.user_threads t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'ask' and p.id = t.thread_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_user_threads', (coalesce(nullif(current_setting('dispatch.keys_passed_user_threads', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where (p.id = t.source_ask_id) or (t.suggested_kind = 'ask' and p.id::text = t.suggested_id) or (split_part(t.suggested_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.suggested_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.suggested_id collate "C" >= 'ask/' || p.id::text and t.suggested_id collate "C" < 'ask/' || p.id::text || '0' and t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'ask/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_write_suggestions', (coalesce(nullif(current_setting('dispatch.keys_passed_write_suggestions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (old).*) p where (p.id = t.source_ask_id) or (t.suggested_kind = 'ask' and p.id::text = t.suggested_id) or (split_part(t.suggested_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.suggested_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.suggested_id collate "C" >= 'ask/' || p.id::text and t.suggested_id collate "C" < 'ask/' || p.id::text || '0' and t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'ask/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_write_suggestions', (coalesce(nullif(current_setting('dispatch.keys_passed_write_suggestions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
end if;
return null;
end
$$;
revoke all on function public.asks_row_security_propagate() from public;
create or replace function public.comments_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan as $$
declare started text[]; passed bigint;
begin
if tg_op = 'INSERT' then
if tg_op = 'INSERT' then
  perform 1 from (select t.* from public.going_request_posts t, (select (new).*) p where p.id = t.comment_id) t, public.going_requests p where p.id = t.request_id order by p.id for no key update of p;
end if;
update public.going_request_posts t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_going_request_posts', (coalesce(nullif(current_setting('dispatch.keys_passed_going_request_posts', true), ''), '0')::bigint + passed)::text, true);
end if;
if tg_op = 'INSERT' then
  perform 1 from public.search_text_versions t, (select (new).*) p where t.kind = 'comment' and p.id::text = t.id order by t.kind, t.id, t.event_seq for update of t;
end if;
update public.search_text_versions t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'comment' and p.id::text = t.id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_search_text_versions', (coalesce(nullif(current_setting('dispatch.keys_passed_search_text_versions', true), ''), '0')::bigint + passed)::text, true);
end if;
if tg_op = 'INSERT' then
  perform 1 from public.embeddings t, (select (new).*) p where split_part(t.id, '#', 1) = 'comment/' || p.id::text and t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) order by t.kind, t.id for update of t;
end if;
update public.embeddings t set "subject_project" = t."subject_project" from (select (new).*) p where split_part(t.id, '#', 1) = 'comment/' || p.id::text and t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_embeddings', (coalesce(nullif(current_setting('dispatch.keys_passed_embeddings', true), ''), '0')::bigint + passed)::text, true);
end if;
update public.comment_fallback_copies t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_comment_fallback_copies', (coalesce(nullif(current_setting('dispatch.keys_passed_comment_fallback_copies', true), ''), '0')::bigint + passed)::text, true);
end if;
update public.embedding_window_states t set "project_key" = t."project_key" from (select (new).*) p where t.owner_key = 'comment/' || p.id::text and t.kind = 'comment_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_embedding_window_states', (coalesce(nullif(current_setting('dispatch.keys_passed_embedding_window_states', true), ''), '0')::bigint + passed)::text, true);
end if;
update public.kept_delivery_expiries t set "project_key" = t."project_key" from (select (new).*) p where t.post_kind = 'comment' and p.id = t.post_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_kept_delivery_expiries', (coalesce(nullif(current_setting('dispatch.keys_passed_kept_delivery_expiries', true), ''), '0')::bigint + passed)::text, true);
end if;
else
  if not (new.project_key is distinct from old.project_key or new.id is distinct from old.id) then return null; end if;
  if old.project_key is null and new.project_key is not null then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
    if not (started && array['going_request_sources', 'going_request_posts', 'search_text_versions', 'embeddings', 'comment_block_state', 'comment_block_texts', 'comment_blocks', 'comment_fallback_copies', 'comment_mentions', 'comment_thread_follows', 'embedding_window_states', 'going_events', 'item_person_mentions', 'kept_delivery_expiries', 'search_items', 'text_editions', 'user_threads', 'write_suggestions']) then return null; end if;
  end if;
  perform 1 from public.comments held where held.ctid = new.ctid for update;
if (started is null or 'going_request_sources' = any(started)) then
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) then
  perform 1 from (select t.* from public.going_request_sources t, (select (new).*) p where t.kind = 'comment' and p.id::text = t.item_id) t, public.going_requests p where p.id = t.request_id order by p.id for no key update of p;
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_request_sources' = any(started)) then
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) then
  perform 1 from (select t.* from public.going_request_sources t, (select (old).*) p where t.kind = 'comment' and p.id::text = t.item_id) t, public.going_requests p where p.id = t.request_id order by p.id for no key update of p;
end if;
end if;
if (started is null or 'going_request_posts' = any(started)) then
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) then
  perform 1 from (select t.* from public.going_request_posts t, (select (new).*) p where p.id = t.comment_id) t, public.going_requests p where p.id = t.request_id order by p.id for no key update of p;
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_request_posts' = any(started)) then
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) then
  perform 1 from (select t.* from public.going_request_posts t, (select (old).*) p where p.id = t.comment_id) t, public.going_requests p where p.id = t.request_id order by p.id for no key update of p;
end if;
end if;
if (started is null or 'going_request_sources' = any(started)) then
update public.going_request_sources t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'comment' and p.id::text = t.item_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_going_request_sources', (coalesce(nullif(current_setting('dispatch.keys_passed_going_request_sources', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_request_sources' = any(started)) then
update public.going_request_sources t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'comment' and p.id::text = t.item_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_going_request_sources', (coalesce(nullif(current_setting('dispatch.keys_passed_going_request_sources', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'going_request_posts' = any(started)) then
update public.going_request_posts t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_going_request_posts', (coalesce(nullif(current_setting('dispatch.keys_passed_going_request_posts', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_request_posts' = any(started)) then
update public.going_request_posts t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_going_request_posts', (coalesce(nullif(current_setting('dispatch.keys_passed_going_request_posts', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'search_text_versions' = any(started)) then
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) then
  perform 1 from public.search_text_versions t, (select (new).*) p where t.kind = 'comment' and p.id::text = t.id order by t.kind, t.id, t.event_seq for update of t;
end if;
update public.search_text_versions t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'comment' and p.id::text = t.id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_search_text_versions', (coalesce(nullif(current_setting('dispatch.keys_passed_search_text_versions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'search_text_versions' = any(started)) then
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) then
  perform 1 from public.search_text_versions t, (select (old).*) p where t.kind = 'comment' and p.id::text = t.id order by t.kind, t.id, t.event_seq for update of t;
end if;
update public.search_text_versions t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'comment' and p.id::text = t.id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_search_text_versions', (coalesce(nullif(current_setting('dispatch.keys_passed_search_text_versions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'embeddings' = any(started)) then
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) then
  perform 1 from public.embeddings t, (select (new).*) p where split_part(t.id, '#', 1) = 'comment/' || p.id::text and t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) order by t.kind, t.id for update of t;
end if;
update public.embeddings t set "subject_project" = t."subject_project" from (select (new).*) p where split_part(t.id, '#', 1) = 'comment/' || p.id::text and t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_embeddings', (coalesce(nullif(current_setting('dispatch.keys_passed_embeddings', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'embeddings' = any(started)) then
if (new.project_key is distinct from old.project_key or new.id is distinct from old.id) then
  perform 1 from public.embeddings t, (select (old).*) p where split_part(t.id, '#', 1) = 'comment/' || p.id::text and t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) order by t.kind, t.id for update of t;
end if;
update public.embeddings t set "subject_project" = t."subject_project" from (select (old).*) p where split_part(t.id, '#', 1) = 'comment/' || p.id::text and t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_embeddings', (coalesce(nullif(current_setting('dispatch.keys_passed_embeddings', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'comment_block_state' = any(started)) then
update public.comment_block_state t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_comment_block_state', (coalesce(nullif(current_setting('dispatch.keys_passed_comment_block_state', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_block_state' = any(started)) then
update public.comment_block_state t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_comment_block_state', (coalesce(nullif(current_setting('dispatch.keys_passed_comment_block_state', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'comment_block_texts' = any(started)) then
update public.comment_block_texts t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_comment_block_texts', (coalesce(nullif(current_setting('dispatch.keys_passed_comment_block_texts', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_block_texts' = any(started)) then
update public.comment_block_texts t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_comment_block_texts', (coalesce(nullif(current_setting('dispatch.keys_passed_comment_block_texts', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'comment_blocks' = any(started)) then
update public.comment_blocks t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_comment_blocks', (coalesce(nullif(current_setting('dispatch.keys_passed_comment_blocks', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_blocks' = any(started)) then
update public.comment_blocks t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_comment_blocks', (coalesce(nullif(current_setting('dispatch.keys_passed_comment_blocks', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'comment_fallback_copies' = any(started)) then
update public.comment_fallback_copies t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_comment_fallback_copies', (coalesce(nullif(current_setting('dispatch.keys_passed_comment_fallback_copies', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_fallback_copies' = any(started)) then
update public.comment_fallback_copies t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_comment_fallback_copies', (coalesce(nullif(current_setting('dispatch.keys_passed_comment_fallback_copies', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'comment_mentions' = any(started)) then
update public.comment_mentions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_comment_mentions', (coalesce(nullif(current_setting('dispatch.keys_passed_comment_mentions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_mentions' = any(started)) then
update public.comment_mentions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_comment_mentions', (coalesce(nullif(current_setting('dispatch.keys_passed_comment_mentions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'comment_thread_follows' = any(started)) then
update public.comment_thread_follows t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_comment_thread_follows', (coalesce(nullif(current_setting('dispatch.keys_passed_comment_thread_follows', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_thread_follows' = any(started)) then
update public.comment_thread_follows t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_comment_thread_follows', (coalesce(nullif(current_setting('dispatch.keys_passed_comment_thread_follows', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'embedding_window_states' = any(started)) then
update public.embedding_window_states t set "project_key" = t."project_key" from (select (new).*) p where t.owner_key = 'comment/' || p.id::text and t.kind = 'comment_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_embedding_window_states', (coalesce(nullif(current_setting('dispatch.keys_passed_embedding_window_states', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'embedding_window_states' = any(started)) then
update public.embedding_window_states t set "project_key" = t."project_key" from (select (old).*) p where t.owner_key = 'comment/' || p.id::text and t.kind = 'comment_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_embedding_window_states', (coalesce(nullif(current_setting('dispatch.keys_passed_embedding_window_states', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'going_events' = any(started)) then
update public.going_events t set "project_key" = t."project_key" from (select (new).*) p where t.name = 'item' and (t.data ->> 'kind') = 'comment' and p.id::text = (t.data ->> 'id');
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_going_events', (coalesce(nullif(current_setting('dispatch.keys_passed_going_events', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_events' = any(started)) then
update public.going_events t set "project_key" = t."project_key" from (select (old).*) p where t.name = 'item' and (t.data ->> 'kind') = 'comment' and p.id::text = (t.data ->> 'id');
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_going_events', (coalesce(nullif(current_setting('dispatch.keys_passed_going_events', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'item_person_mentions' = any(started)) then
update public.item_person_mentions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_item_person_mentions', (coalesce(nullif(current_setting('dispatch.keys_passed_item_person_mentions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'item_person_mentions' = any(started)) then
update public.item_person_mentions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_item_person_mentions', (coalesce(nullif(current_setting('dispatch.keys_passed_item_person_mentions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'kept_delivery_expiries' = any(started)) then
update public.kept_delivery_expiries t set "project_key" = t."project_key" from (select (new).*) p where t.post_kind = 'comment' and p.id = t.post_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_kept_delivery_expiries', (coalesce(nullif(current_setting('dispatch.keys_passed_kept_delivery_expiries', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'kept_delivery_expiries' = any(started)) then
update public.kept_delivery_expiries t set "project_key" = t."project_key" from (select (old).*) p where t.post_kind = 'comment' and p.id = t.post_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_kept_delivery_expiries', (coalesce(nullif(current_setting('dispatch.keys_passed_kept_delivery_expiries', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'search_items' = any(started)) then
update public.search_items t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'comment' and p.id::text = t.id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_search_items', (coalesce(nullif(current_setting('dispatch.keys_passed_search_items', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'search_items' = any(started)) then
update public.search_items t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'comment' and p.id::text = t.id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_search_items', (coalesce(nullif(current_setting('dispatch.keys_passed_search_items', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'text_editions' = any(started)) then
update public.text_editions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_text_editions', (coalesce(nullif(current_setting('dispatch.keys_passed_text_editions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'text_editions' = any(started)) then
update public.text_editions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_text_editions', (coalesce(nullif(current_setting('dispatch.keys_passed_text_editions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'user_threads' = any(started)) then
update public.user_threads t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'comment' and p.id = t.thread_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_user_threads', (coalesce(nullif(current_setting('dispatch.keys_passed_user_threads', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'user_threads' = any(started)) then
update public.user_threads t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'comment' and p.id = t.thread_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_user_threads', (coalesce(nullif(current_setting('dispatch.keys_passed_user_threads', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where (t.suggested_kind = 'comment' and p.id::text = t.suggested_id) or (split_part(t.suggested_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.suggested_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.suggested_id collate "C" >= 'comment/' || p.id::text and t.suggested_id collate "C" < 'comment/' || p.id::text || '0' and t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'comment/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_write_suggestions', (coalesce(nullif(current_setting('dispatch.keys_passed_write_suggestions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (old).*) p where (t.suggested_kind = 'comment' and p.id::text = t.suggested_id) or (split_part(t.suggested_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.suggested_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.suggested_id collate "C" >= 'comment/' || p.id::text and t.suggested_id collate "C" < 'comment/' || p.id::text || '0' and t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'comment/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_write_suggestions', (coalesce(nullif(current_setting('dispatch.keys_passed_write_suggestions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
end if;
return null;
end
$$;
revoke all on function public.comments_row_security_propagate() from public;
create or replace function public.text_editions_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.text_editions%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_1_present boolean := false; source_fact_1_project text; source_fact_1_owner text; source_fact_1_parties text[];
source_1_present boolean := false;
source_fact_0_present boolean := false; source_fact_0_project text; source_fact_0_owner text; source_fact_0_parties text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null; end if;
t := new;
t := new;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.ask_id is distinct from old.ask_id)) then
if (t.ask_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.ask_id is distinct from old.ask_id) then
    perform 1 from public.asks p where (p.id = t.ask_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.asks p where (p.id = t.ask_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_1.present, false), source_home_1.project, source_home_1.owner, source_home_1.parties into source_0_present, source_fact_1_present, source_fact_1_project, source_fact_1_owner, source_fact_1_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_1 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.comment_id is distinct from old.comment_id)) then
if (t.comment_id) is not null then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.comment_id is distinct from old.comment_id) then
    perform 1 from public.comments p where (p.id = t.comment_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.project_key from public.comments p where (p.id = t.comment_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_1_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
end if;
end if;
select * into k from (select home.project as key_project_key from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present union all select 1 as place, (source_fact_1_project)::text as project, (source_fact_1_owner)::text as owner, (source_fact_1_parties)::text[] as parties where source_fact_1_present union all select 2 as place, ('!')::text as project, (null::text)::text as owner, (null::text[])::text[] as parties where (t.comment_id is not null) and not source_1_present or (t.ask_id is not null) and not source_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
return new;
end
$$;
revoke all on function public.text_editions_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update of "ask_id", "comment_id", "project_key" on public.text_editions for each row execute function public.text_editions_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.text_editions for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.text_editions_row_security_stamp();
