-- 20270102123009_kept_delivery_forwards_passes.up.sql: a comment and a message pass their keys on to their rows of
-- kept_delivery_forwards, which files that main holds leave out of their functions: 20270101125500_insert_pass out of
-- both, and 20270101140020_direct_post_stamps and 20270102002800_comment_act_tables out of the comment's. A row of the
-- table is written after its post, so an insert passes nothing on to it, and an update of the post passes the keys on.
-- This changes the text of two functions. It changes no trigger, and it locks no table.
create or replace function public.comments_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan as $$
declare started text[]; passed bigint;
begin
if tg_op = 'INSERT' then
update public.broadcasts p set "project_key" = p."project_key" from (select (new).*) t where p.id = t.broadcast_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_broadcasts', (coalesce(nullif(current_setting('dispatch.keys_passed_broadcasts', true), ''), '0')::bigint + passed)::text, true);
end if;
else
  if not (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then return null; end if;
  if (old.project_key is null and old.owner is null and (new.project_key is not null or new.owner is not null)) or (old.target_project_keys is null and new.target_project_keys is not null and new.project_key is not distinct from old.project_key and new.owner is not distinct from old.owner and new.parties is not distinct from old.parties and new.id is not distinct from old.id and new.broadcast_id is not distinct from old.broadcast_id) then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
    if not (started && array['comments', 'going_request_sources', 'going_request_posts', 'search_text_versions', 'broadcasts', 'embeddings', 'comment_acceptances', 'comment_block_state', 'comment_block_texts', 'comment_blocks', 'comment_fallback_copies', 'comment_mentions', 'comment_send_request_keys', 'comment_thread_follows', 'embedding_window_states', 'going_events', 'item_person_mentions', 'kept_delivery_expiries', 'kept_delivery_forwards', 'search_items', 'user_agent_comment_thread_dismissed', 'user_threads', 'write_suggestions']) then return null; end if;
  end if;
  perform 1 from public.comments held where held.ctid = new.ctid for update;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'going_request_sources' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from (select t.* from public.going_request_sources t, (select (new).*) p where t.kind = 'comment' and p.id::text = t.item_id) t, public.going_requests p where p.id = t.request_id order by p.id for no key update of p;
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_request_sources' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from (select t.* from public.going_request_sources t, (select (old).*) p where t.kind = 'comment' and p.id::text = t.item_id) t, public.going_requests p where p.id = t.request_id order by p.id for no key update of p;
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'going_request_posts' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from (select t.* from public.going_request_posts t, (select (new).*) p where p.id = t.comment_id) t, public.going_requests p where p.id = t.request_id order by p.id for no key update of p;
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_request_posts' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from (select t.* from public.going_request_posts t, (select (old).*) p where p.id = t.comment_id) t, public.going_requests p where p.id = t.request_id order by p.id for no key update of p;
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'comments' = any(started)) then
if current_setting('dispatch.key_fill', true) is distinct from 'comments' then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from public.comments p, (select (new).*) t where (p.direct_session_id is not null and p.project_key is null and (p.answers = t.id or p.answers is null and p.reply_to = t.id)) and not ((p.project_key is null and p.owner is null) or p.target_project_keys is null) order by p.created_at, p.id for update of p;
end if;
update public.comments p set "project_key" = p."project_key" from (select (new).*) t where (p.direct_session_id is not null and p.project_key is null and (p.answers = t.id or p.answers is null and p.reply_to = t.id)) and not ((p.project_key is null and p.owner is null) or p.target_project_keys is null);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_comments', (coalesce(nullif(current_setting('dispatch.keys_passed_comments', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'comments' = any(started)) then
if current_setting('dispatch.key_fill', true) is distinct from 'comments' then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from public.comments p, (select (old).*) t where (p.direct_session_id is not null and p.project_key is null and (p.answers = t.id or p.answers is null and p.reply_to = t.id)) and not ((p.project_key is null and p.owner is null) or p.target_project_keys is null) order by p.created_at, p.id for update of p;
end if;
update public.comments p set "project_key" = p."project_key" from (select (old).*) t where (p.direct_session_id is not null and p.project_key is null and (p.answers = t.id or p.answers is null and p.reply_to = t.id)) and not ((p.project_key is null and p.owner is null) or p.target_project_keys is null);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_comments', (coalesce(nullif(current_setting('dispatch.keys_passed_comments', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'going_request_sources' = any(started)) then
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
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'going_request_posts' = any(started)) then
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
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'search_text_versions' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from public.search_text_versions t, (select (new).*) p where t.kind = 'comment' and p.id::text = t.id order by t.kind, t.id, t.event_seq for update of t;
end if;
update public.search_text_versions t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'comment' and p.id::text = t.id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_search_text_versions', (coalesce(nullif(current_setting('dispatch.keys_passed_search_text_versions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'search_text_versions' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from public.search_text_versions t, (select (old).*) p where t.kind = 'comment' and p.id::text = t.id order by t.kind, t.id, t.event_seq for update of t;
end if;
update public.search_text_versions t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'comment' and p.id::text = t.id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_search_text_versions', (coalesce(nullif(current_setting('dispatch.keys_passed_search_text_versions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.broadcast_id is distinct from old.broadcast_id) and (started is null or 'broadcasts' = any(started)) then
update public.broadcasts p set "project_key" = p."project_key" from (select (new).*) t where p.id = t.broadcast_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_broadcasts', (coalesce(nullif(current_setting('dispatch.keys_passed_broadcasts', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.broadcast_id is distinct from old.broadcast_id) and (started is null or 'broadcasts' = any(started)) then
update public.broadcasts p set "project_key" = p."project_key" from (select (old).*) t where p.id = t.broadcast_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_broadcasts', (coalesce(nullif(current_setting('dispatch.keys_passed_broadcasts', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'embeddings' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from public.embeddings t, (select (new).*) p where split_part(t.id, '#', 1) = 'comment/' || p.id::text and t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) order by t.kind, t.id for update of t;
end if;
update public.embeddings t set "subject_project" = t."subject_project" from (select (new).*) p where split_part(t.id, '#', 1) = 'comment/' || p.id::text and t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_embeddings', (coalesce(nullif(current_setting('dispatch.keys_passed_embeddings', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'embeddings' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from public.embeddings t, (select (old).*) p where split_part(t.id, '#', 1) = 'comment/' || p.id::text and t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) order by t.kind, t.id for update of t;
end if;
update public.embeddings t set "subject_project" = t."subject_project" from (select (old).*) p where split_part(t.id, '#', 1) = 'comment/' || p.id::text and t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_embeddings', (coalesce(nullif(current_setting('dispatch.keys_passed_embeddings', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'comment_acceptances' = any(started)) then
update public.comment_acceptances t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_comment_acceptances', (coalesce(nullif(current_setting('dispatch.keys_passed_comment_acceptances', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_acceptances' = any(started)) then
update public.comment_acceptances t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_comment_acceptances', (coalesce(nullif(current_setting('dispatch.keys_passed_comment_acceptances', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'comment_block_state' = any(started)) then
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
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'comment_block_texts' = any(started)) then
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
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'comment_blocks' = any(started)) then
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
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'comment_fallback_copies' = any(started)) then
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
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'comment_mentions' = any(started)) then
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
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'comment_send_request_keys' = any(started)) then
update public.comment_send_request_keys t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_comment_send_request_keys', (coalesce(nullif(current_setting('dispatch.keys_passed_comment_send_request_keys', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_send_request_keys' = any(started)) then
update public.comment_send_request_keys t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_comment_send_request_keys', (coalesce(nullif(current_setting('dispatch.keys_passed_comment_send_request_keys', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'comment_thread_follows' = any(started)) then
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
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'embedding_window_states' = any(started)) then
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
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'going_events' = any(started)) then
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
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'item_person_mentions' = any(started)) then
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
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'kept_delivery_expiries' = any(started)) then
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
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'kept_delivery_forwards' = any(started)) then
update public.kept_delivery_forwards t set "project_key" = t."project_key" from (select (new).*) p where t.post_kind = 'comment' and p.id = t.post_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_kept_delivery_forwards', (coalesce(nullif(current_setting('dispatch.keys_passed_kept_delivery_forwards', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'kept_delivery_forwards' = any(started)) then
update public.kept_delivery_forwards t set "project_key" = t."project_key" from (select (old).*) p where t.post_kind = 'comment' and p.id = t.post_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_kept_delivery_forwards', (coalesce(nullif(current_setting('dispatch.keys_passed_kept_delivery_forwards', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'search_items' = any(started)) then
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
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'user_agent_comment_thread_dismissed' = any(started)) then
update public.user_agent_comment_thread_dismissed t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_user_agent_comment_thread_dismissed', (coalesce(nullif(current_setting('dispatch.keys_passed_user_agent_comment_thread_dismissed', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'user_agent_comment_thread_dismissed' = any(started)) then
update public.user_agent_comment_thread_dismissed t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_user_agent_comment_thread_dismissed', (coalesce(nullif(current_setting('dispatch.keys_passed_user_agent_comment_thread_dismissed', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'user_threads' = any(started)) then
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
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'write_suggestions' = any(started)) then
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
create or replace function public.messages_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[]; passed bigint;
begin
if tg_op = 'INSERT' then
update public.broadcasts p set "project_key" = p."project_key" from (select (new).*) t where p.id = t.broadcast_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_broadcasts', (coalesce(nullif(current_setting('dispatch.keys_passed_broadcasts', true), ''), '0')::bigint + passed)::text, true);
end if;
else
  if not (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then return null; end if;
  if (old.project_key is null and old.owner is null and (new.project_key is not null or new.owner is not null)) or (old.target_project_keys is null and new.target_project_keys is not null and new.project_key is not distinct from old.project_key and new.owner is not distinct from old.owner and new.parties is not distinct from old.parties and new.id is not distinct from old.id and new.broadcast_id is not distinct from old.broadcast_id) then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
    if not (started && array['messages', 'going_request_sources', 'going_request_posts', 'search_text_versions', 'broadcasts', 'embeddings', 'embedding_window_states', 'going_events', 'item_person_mentions', 'kept_delivery_expiries', 'kept_delivery_forwards', 'message_block_state', 'message_blocks', 'message_send_request_keys', 'search_items', 'user_agent_thread_dismissed', 'user_threads', 'write_suggestions']) then return null; end if;
  end if;
  perform 1 from public.messages held where held.ctid = new.ctid for update;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'going_request_sources' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from (select t.* from public.going_request_sources t, (select (new).*) p where t.kind = 'message' and p.id::text = t.item_id) t, public.going_requests p where p.id = t.request_id order by p.id for no key update of p;
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_request_sources' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from (select t.* from public.going_request_sources t, (select (old).*) p where t.kind = 'message' and p.id::text = t.item_id) t, public.going_requests p where p.id = t.request_id order by p.id for no key update of p;
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'going_request_posts' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from (select t.* from public.going_request_posts t, (select (new).*) p where p.id = t.message_id) t, public.going_requests p where p.id = t.request_id order by p.id for no key update of p;
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_request_posts' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from (select t.* from public.going_request_posts t, (select (old).*) p where p.id = t.message_id) t, public.going_requests p where p.id = t.request_id order by p.id for no key update of p;
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'messages' = any(started)) then
if current_setting('dispatch.key_fill', true) is distinct from 'messages' then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from public.messages p, (select (new).*) t where (p.in_reply_to = t.id and p.project_key is null) and not ((p.project_key is null and p.owner is null) or p.target_project_keys is null) order by p.created_at, p.id for update of p;
end if;
update public.messages p set "project_key" = p."project_key" from (select (new).*) t where (p.in_reply_to = t.id and p.project_key is null) and not ((p.project_key is null and p.owner is null) or p.target_project_keys is null);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_messages', (coalesce(nullif(current_setting('dispatch.keys_passed_messages', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'messages' = any(started)) then
if current_setting('dispatch.key_fill', true) is distinct from 'messages' then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from public.messages p, (select (old).*) t where (p.in_reply_to = t.id and p.project_key is null) and not ((p.project_key is null and p.owner is null) or p.target_project_keys is null) order by p.created_at, p.id for update of p;
end if;
update public.messages p set "project_key" = p."project_key" from (select (old).*) t where (p.in_reply_to = t.id and p.project_key is null) and not ((p.project_key is null and p.owner is null) or p.target_project_keys is null);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_messages', (coalesce(nullif(current_setting('dispatch.keys_passed_messages', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'going_request_sources' = any(started)) then
update public.going_request_sources t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'message' and p.id::text = t.item_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_going_request_sources', (coalesce(nullif(current_setting('dispatch.keys_passed_going_request_sources', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_request_sources' = any(started)) then
update public.going_request_sources t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'message' and p.id::text = t.item_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_going_request_sources', (coalesce(nullif(current_setting('dispatch.keys_passed_going_request_sources', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'going_request_posts' = any(started)) then
update public.going_request_posts t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.message_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_going_request_posts', (coalesce(nullif(current_setting('dispatch.keys_passed_going_request_posts', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_request_posts' = any(started)) then
update public.going_request_posts t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.message_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_going_request_posts', (coalesce(nullif(current_setting('dispatch.keys_passed_going_request_posts', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'search_text_versions' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from public.search_text_versions t, (select (new).*) p where t.kind = 'message' and p.id::text = t.id order by t.kind, t.id, t.event_seq for update of t;
end if;
update public.search_text_versions t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'message' and p.id::text = t.id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_search_text_versions', (coalesce(nullif(current_setting('dispatch.keys_passed_search_text_versions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'search_text_versions' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from public.search_text_versions t, (select (old).*) p where t.kind = 'message' and p.id::text = t.id order by t.kind, t.id, t.event_seq for update of t;
end if;
update public.search_text_versions t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'message' and p.id::text = t.id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_search_text_versions', (coalesce(nullif(current_setting('dispatch.keys_passed_search_text_versions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.broadcast_id is distinct from old.broadcast_id) and (started is null or 'broadcasts' = any(started)) then
update public.broadcasts p set "project_key" = p."project_key" from (select (new).*) t where p.id = t.broadcast_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_broadcasts', (coalesce(nullif(current_setting('dispatch.keys_passed_broadcasts', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.broadcast_id is distinct from old.broadcast_id) and (started is null or 'broadcasts' = any(started)) then
update public.broadcasts p set "project_key" = p."project_key" from (select (old).*) t where p.id = t.broadcast_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_broadcasts', (coalesce(nullif(current_setting('dispatch.keys_passed_broadcasts', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'embeddings' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from public.embeddings t, (select (new).*) p where split_part(t.id, '#', 1) = 'message/' || p.id::text and t.kind = 'message_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) order by t.kind, t.id for update of t;
end if;
update public.embeddings t set "subject_project" = t."subject_project" from (select (new).*) p where split_part(t.id, '#', 1) = 'message/' || p.id::text and t.kind = 'message_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_embeddings', (coalesce(nullif(current_setting('dispatch.keys_passed_embeddings', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'embeddings' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from public.embeddings t, (select (old).*) p where split_part(t.id, '#', 1) = 'message/' || p.id::text and t.kind = 'message_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) order by t.kind, t.id for update of t;
end if;
update public.embeddings t set "subject_project" = t."subject_project" from (select (old).*) p where split_part(t.id, '#', 1) = 'message/' || p.id::text and t.kind = 'message_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_embeddings', (coalesce(nullif(current_setting('dispatch.keys_passed_embeddings', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'embedding_window_states' = any(started)) then
update public.embedding_window_states t set "project_key" = t."project_key" from (select (new).*) p where t.owner_key = 'message/' || p.id::text and t.kind = 'message_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_embedding_window_states', (coalesce(nullif(current_setting('dispatch.keys_passed_embedding_window_states', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'embedding_window_states' = any(started)) then
update public.embedding_window_states t set "project_key" = t."project_key" from (select (old).*) p where t.owner_key = 'message/' || p.id::text and t.kind = 'message_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2);
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_embedding_window_states', (coalesce(nullif(current_setting('dispatch.keys_passed_embedding_window_states', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'going_events' = any(started)) then
update public.going_events t set "project_key" = t."project_key" from (select (new).*) p where t.name = 'item' and (t.data ->> 'kind') = 'message' and p.id::text = (t.data ->> 'id');
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_going_events', (coalesce(nullif(current_setting('dispatch.keys_passed_going_events', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_events' = any(started)) then
update public.going_events t set "project_key" = t."project_key" from (select (old).*) p where t.name = 'item' and (t.data ->> 'kind') = 'message' and p.id::text = (t.data ->> 'id');
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_going_events', (coalesce(nullif(current_setting('dispatch.keys_passed_going_events', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'item_person_mentions' = any(started)) then
update public.item_person_mentions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.message_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_item_person_mentions', (coalesce(nullif(current_setting('dispatch.keys_passed_item_person_mentions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'item_person_mentions' = any(started)) then
update public.item_person_mentions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.message_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_item_person_mentions', (coalesce(nullif(current_setting('dispatch.keys_passed_item_person_mentions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'kept_delivery_expiries' = any(started)) then
update public.kept_delivery_expiries t set "project_key" = t."project_key" from (select (new).*) p where t.post_kind in ('message', 'broadcast') and p.id = t.post_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_kept_delivery_expiries', (coalesce(nullif(current_setting('dispatch.keys_passed_kept_delivery_expiries', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'kept_delivery_expiries' = any(started)) then
update public.kept_delivery_expiries t set "project_key" = t."project_key" from (select (old).*) p where t.post_kind in ('message', 'broadcast') and p.id = t.post_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_kept_delivery_expiries', (coalesce(nullif(current_setting('dispatch.keys_passed_kept_delivery_expiries', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'kept_delivery_forwards' = any(started)) then
update public.kept_delivery_forwards t set "project_key" = t."project_key" from (select (new).*) p where t.post_kind in ('message', 'broadcast') and p.id = t.post_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_kept_delivery_forwards', (coalesce(nullif(current_setting('dispatch.keys_passed_kept_delivery_forwards', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'kept_delivery_forwards' = any(started)) then
update public.kept_delivery_forwards t set "project_key" = t."project_key" from (select (old).*) p where t.post_kind in ('message', 'broadcast') and p.id = t.post_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_kept_delivery_forwards', (coalesce(nullif(current_setting('dispatch.keys_passed_kept_delivery_forwards', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'message_block_state' = any(started)) then
update public.message_block_state t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.message_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_message_block_state', (coalesce(nullif(current_setting('dispatch.keys_passed_message_block_state', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'message_block_state' = any(started)) then
update public.message_block_state t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.message_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_message_block_state', (coalesce(nullif(current_setting('dispatch.keys_passed_message_block_state', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'message_blocks' = any(started)) then
update public.message_blocks t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.message_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_message_blocks', (coalesce(nullif(current_setting('dispatch.keys_passed_message_blocks', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'message_blocks' = any(started)) then
update public.message_blocks t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.message_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_message_blocks', (coalesce(nullif(current_setting('dispatch.keys_passed_message_blocks', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'message_send_request_keys' = any(started)) then
update public.message_send_request_keys t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.message_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_message_send_request_keys', (coalesce(nullif(current_setting('dispatch.keys_passed_message_send_request_keys', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'message_send_request_keys' = any(started)) then
update public.message_send_request_keys t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.message_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_message_send_request_keys', (coalesce(nullif(current_setting('dispatch.keys_passed_message_send_request_keys', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'search_items' = any(started)) then
update public.search_items t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'message' and p.id::text = t.id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_search_items', (coalesce(nullif(current_setting('dispatch.keys_passed_search_items', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'search_items' = any(started)) then
update public.search_items t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'message' and p.id::text = t.id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_search_items', (coalesce(nullif(current_setting('dispatch.keys_passed_search_items', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'user_agent_thread_dismissed' = any(started)) then
update public.user_agent_thread_dismissed t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.message_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_user_agent_thread_dismissed', (coalesce(nullif(current_setting('dispatch.keys_passed_user_agent_thread_dismissed', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'user_agent_thread_dismissed' = any(started)) then
update public.user_agent_thread_dismissed t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.message_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_user_agent_thread_dismissed', (coalesce(nullif(current_setting('dispatch.keys_passed_user_agent_thread_dismissed', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'user_threads' = any(started)) then
update public.user_threads t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'message' and p.id = t.thread_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_user_threads', (coalesce(nullif(current_setting('dispatch.keys_passed_user_threads', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'user_threads' = any(started)) then
update public.user_threads t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'message' and p.id = t.thread_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_user_threads', (coalesce(nullif(current_setting('dispatch.keys_passed_user_threads', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where (t.suggested_kind = 'message' and p.id::text = t.suggested_id) or (split_part(t.suggested_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.suggested_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.suggested_id collate "C" >= 'message/' || p.id::text and t.suggested_id collate "C" < 'message/' || p.id::text || '0' and t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'message/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_write_suggestions', (coalesce(nullif(current_setting('dispatch.keys_passed_write_suggestions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (old).*) p where (t.suggested_kind = 'message' and p.id::text = t.suggested_id) or (split_part(t.suggested_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.suggested_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.suggested_id collate "C" >= 'message/' || p.id::text and t.suggested_id collate "C" < 'message/' || p.id::text || '0' and t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'message/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2));
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_write_suggestions', (coalesce(nullif(current_setting('dispatch.keys_passed_write_suggestions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
end if;
return null;
end
$$;
revoke all on function public.messages_row_security_propagate() from public;
