\set ON_ERROR_STOP on
\set QUIET on
\o /dev/null
\if :{?messages} \else \set messages 57490 \endif
\if :{?comments} \else \set comments 300000 \endif
\if :{?events} \else \set events 6000000 \endif
\if :{?unpublished} \else \set unpublished 200 \endif
\if :{?nodes_without_people} \else \set nodes_without_people 100 \endif
\if :{?words_in_a_post} \else \set words_in_a_post 60 \endif
\if :{?copies_for_each_later_edit} \else \set copies_for_each_later_edit 20 \endif

set session_replication_role = replica;
set statement_timeout = 0;
set transaction_timeout = 0;
set lock_timeout = 0;
set synchronous_commit = off;
set maintenance_work_mem = '512MB';

select set_config('size.filler', repeat(' lantern', :words_in_a_post), false) is null as unset \gset
select count(*) as saved_messages, ceil(:messages::numeric / count(*))::int - 1 as message_copies from public.messages \gset
select ceil((:comments - :messages)::numeric / :saved_messages)::int as comment_copies \gset

create temp table sources (place int generated always as identity, name text primary key, of_comments boolean not null);
insert into sources (name, of_comments) values
  ('asks', false), ('broadcasts', false), ('going_requests', false), ('messages', false), ('message_deliveries', false), ('message_blocks', false),
  ('message_block_state', false), ('message_block_refs', false), ('message_send_request_keys', false), ('user_agent_thread_dismissed', false),
  ('comments', true), ('comment_deliveries', true), ('comment_mentions', true), ('comment_blocks', true), ('comment_block_state', true),
  ('comment_block_refs', true), ('comment_send_request_keys', true), ('user_agent_comment_thread_dismissed', true), ('comment_acceptances', true),
  ('post_body_history', true), ('item_person_mentions', true), ('going_request_posts', false), ('ask_rewrites', false), ('user_threads', false),
  ('delivery_intents', false), ('refs', false), ('embedding_window_states', false), ('embeddings', false), ('events', false);

create temp table always_firing as
  select tgrelid::regclass as of_table, tgname as name from pg_trigger
  where tgenabled = 'A' and (tgrelid::regclass::text in (select name from sources) or tgrelid in ('public.graph_nodes'::regclass, 'public.comment_block_texts'::regclass));
select format('alter table %s disable trigger %I', of_table, name) from always_firing \gexec

create temp table saved_rows (source text not null, held text not null);
select format($copy$insert into saved_rows select %1$L, to_jsonb(saved)::text from public.%1$I saved
  where %1$L in ('asks', 'broadcasts', 'going_requests') or exists (select from public.messages post where position(post.id::text in to_jsonb(saved)::text) > 0)$copy$, name)
from sources order by place \gexec

create function pg_temp.copy_rows(copied text, first integer, last integer, of_comments boolean) returns void language plpgsql as $$
declare
  columns text;
  kept text := case when not of_comments then 'true' when copied in ('post_body_history', 'item_person_mentions') then $kept$source.held::jsonb ->> 'comment_id' is not null and source.held::jsonb ->> 'message_id' is null$kept$ else 'true' end;
begin
  select string_agg(quote_ident(attname), ', ' order by attnum) into columns
  from pg_attribute left join pg_attrdef on adrelid = attrelid and adnum = attnum
  where attrelid = ('public.' || copied)::regclass and attnum > 0 and not attisdropped and attgenerated = '' and attidentity = ''
    and coalesce(pg_get_expr(adbin, adrelid), '') not like 'nextval%';
  execute format($copy$
    insert into public.%1$I (%2$s)
    select %2$s
    from (select held, row_number() over () as place from saved_rows where source = %1$L) source
    cross join generate_series($1, $2) copy
    cross join lateral (select regexp_replace(source.held, '([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{6})[0-9a-f]{6}',
      '\1' || lpad(to_hex(copy), 6, '0'), 'g')::jsonb as held) own
    cross join lateral jsonb_populate_record(null::public.%1$I, own.held
      || case when own.held ->> 'body' <> '' then jsonb_build_object('body', own.held ->> 'body' || current_setting('size.filler')) else '{}' end
      || case %1$L when 'comments' then jsonb_build_object('node_kind', 'comment', 'node_address', own.held ->> 'id', 'moved', not $3)
        when 'events' then jsonb_build_object('seq', 10000000 + copy * 1000 + source.place) else '{}' end) made
    where %3$s
    order by copy, source.place$copy$, copied, columns, kept) using first, last, of_comments;
end $$;

select format('select pg_temp.copy_rows(%L, 1, %s, false)', name, :message_copies) from sources order by place \gexec
select format('select pg_temp.copy_rows(%L, %s, %s, true)', name, :message_copies + 1, :message_copies + :comment_copies) from sources where of_comments order by place \gexec

insert into public.message_blocks (message_id, block_id, node_id, position, type, text_sha256, excerpt, created_at, made_at, changed_at, project_key, owner, parties)
select id, 'b1', 'message/' || id || '#b1', 0, 'paragraph', encode(sha256(convert_to(body, 'UTF8')), 'hex'), left(body, 80), created_at, created_at, created_at, project_key, owner, parties
from public.messages where body <> '' and deleted_at is null and not exists (select from public.message_blocks own where own.message_id = messages.id);
insert into public.comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, created_at, made_at, changed_revision, changed_at, project_key, owner, parties)
select id, 'b1', 'comment/' || id || '#b1', 0, 'paragraph', encode(sha256(convert_to(body, 'UTF8')), 'hex'), left(body, 80), created_at, created_at, 1, created_at, project_key, owner, parties
from public.comments where body <> '' and deleted_at is null and not exists (select from public.comment_blocks own where own.comment_id = comments.id);
insert into public.comment_block_texts (comment_id, block_id, revision, text, project_key, owner, parties)
select comments.id, block_id, 1, comments.body, comments.project_key, comments.owner, comments.parties
from public.comment_blocks join public.comments on comments.id = comment_id
where comment_blocks.position = 0 and text_sha256 = encode(sha256(convert_to(comments.body, 'UTF8')), 'hex');

update public.messages set replies_to_block = 'message/' || in_reply_to || '#b1' where in_reply_to is not null and issue_key is not null;
update public.comments set replies_to_block = 'comment/' || answers || '#b1' where answers is not null and issue_key is not null;

create temp table edited_later as
  select id, body, author from public.comments where id in (select in_reply_to from public.messages where replies_to_block is not null)
    and ('x' || right(id::text, 6))::bit(24)::int % :copies_for_each_later_edit = 0;
insert into public.post_body_history (comment_id, body, edited_by, edited_at, project_key, owner, parties)
select id, post.body, post.author, now(), comments.project_key, comments.owner, comments.parties from edited_later post join public.comments using (id);
update public.comments set body = comments.body || ' Later.', edited_at = now() from edited_later post where post.id = comments.id;
insert into public.comment_block_texts (comment_id, block_id, revision, text, project_key, owner, parties)
select comment_id, block_id, 2, text || ' Later.', project_key, owner, parties from public.comment_block_texts where comment_id in (select id from edited_later);
update public.comment_blocks set text_sha256 = encode(sha256(convert_to(comments.body, 'UTF8')), 'hex'), changed_revision = 2
from edited_later join public.comments using (id) where comment_id = comments.id;

insert into public.graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key, parties)
select 'comment', id, 'comment', 'project', 'live', created_at, author, 1, project_key,
  case when direct_session_id is null or row_number() over (partition by direct_session_id is null order by created_at, id) <= :nodes_without_people then parties
    else coalesce(parties, array['person:alice', 'session:' || direct_session_id]) end
from public.comments where node_kind = 'comment';

create temp table repeated_events as
  select *, row_number() over (order by id) as place, count(*) over () as among from public.events where type = 'issue.updated';
select string_agg(quote_ident(attname), ', ' order by attnum) as event_columns,
  string_agg(case attname when 'seq' then '(20000000 + (copy - 1) * held.among + held.place)::int' when 'created_at' then 'held.created_at - copy * interval ''1 minute''' else 'held.' || quote_ident(attname) end, ', ' order by attnum) as event_values
from pg_attribute where attrelid = 'public.events'::regclass and attnum > 0 and not attisdropped and attname <> 'id' and attgenerated = '' \gset
select format('insert into public.events (%s) select %s from repeated_events held
  cross join generate_series(%s, %s) copy', :'event_columns', :'event_values', first, least(first + 999, wanted.copies))
from (select ceil((:events - count(*))::numeric / greatest(count(*) filter (where type = 'issue.updated'), 1))::int as copies from public.events) wanted
cross join lateral generate_series(1, wanted.copies, 1000) first \gexec
insert into public.event_delivery_state (id, published_at)
select id, created_at from public.events where id not in (select id from public.event_delivery_state);
update public.event_delivery_state set published_at = null where id in (select id from public.events where type like 'message.%' order by id desc limit :unpublished);

select format('alter table %s enable always trigger %I', of_table, name) from always_firing \gexec
set session_replication_role = origin;
vacuum (analyze) public.messages, public.message_deliveries, public.message_blocks, public.comments, public.comment_deliveries, public.comment_mentions, public.comment_blocks,
  public.comment_block_texts, public.post_body_history, public.graph_nodes, public.events, public.event_delivery_state;

\o
select format('select %1$L as name, count(*) from public.%1$I', name) from (select name, place from sources union all values ('comment_block_texts', 100), ('graph_nodes', 101)) counted order by place \gexec
select pg_size_pretty(pg_database_size(current_database())) as size;
