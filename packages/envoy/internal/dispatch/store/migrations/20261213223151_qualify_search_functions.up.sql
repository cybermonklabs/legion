-- pg_dump loads data with an empty search_path. Search and delivery writes must resolve their
-- functions and tables there, including the queues and participant or question-revision rows.
-- Qualifying names preserves function results and inlining without changing a caller's settings.
-- No stored text changes, so existing vectors, indexes and embedding-source records stay valid.
create or replace function public.search_text(body text) returns text
language sql immutable parallel safe strict as $$
  select pg_catalog.regexp_replace(body, '((?:[A-Za-z0-9.-]+_){16})', '\1 ', 'g')
$$;

create or replace function public.ask_search_suffix(options jsonb, answer jsonb) returns text
language sql immutable parallel safe as $$
  select coalesce((
    select pg_catalog.string_agg(pg_catalog.concat_ws(' ', option->>'label', option->>'description'), ' ')
    from pg_catalog.jsonb_array_elements(
      case when pg_catalog.jsonb_typeof(options) = 'array' then options else '[]'::jsonb end
    ) as option
  ), '') || ' ' || coalesce(answer->>'text', '') || ' ' || coalesce((
    select pg_catalog.string_agg(selected, ' ')
    from pg_catalog.jsonb_array_elements_text(
      case when pg_catalog.jsonb_typeof(answer->'selected') = 'array' then answer->'selected' else '[]'::jsonb end
    ) as selected
  ), '')
$$;

create or replace function public.issue_embedding_spec(p_issue_key text) returns text
language sql stable as $$
  select v.markdown
  from public.artifacts a join public.artifact_versions v on v.artifact_id = a.id
  where a.issue_key = p_issue_key and a.is_primary
  order by v.number desc
  limit 1
$$;

create or replace function public.delivery_change_log_pending(p_kind text, p_run_kind text, p_repo text, p_ref text, p_old timestamptz, p_new timestamptz)
returns bigint language plpgsql as $$
declare
  pending_id bigint;
begin
  insert into public.delivery_changes_pending (kind, run_kind, repo, ref, t_old, t_new)
    values (p_kind, p_run_kind, p_repo, p_ref, p_old, p_new)
    returning id into pending_id;
  perform pg_catalog.pg_notify('delivery_changes', '');
  return pending_id;
end $$;

create or replace function public.comments_search() returns trigger language plpgsql as $$
begin
  new.search := public.search_vector('', public.search_text(new.body));
  return new;
end $$;

create or replace function public.asks_search() returns trigger language plpgsql as $$
begin
  new.search := public.search_vector('', public.search_text(new.question || ' ' || public.ask_search_suffix(new.options, new.answer)));
  return new;
end $$;

create or replace function public.messages_search() returns trigger language plpgsql as $$
begin
  new.search := public.search_vector('', public.search_text(new.body));
  return new;
end $$;

create or replace function public.title_lexemes(title text) returns text[]
language sql immutable as $$
  select pg_catalog.tsvector_to_array(public.search_vector('', public.search_text(title)))
$$;

create or replace function public.search_document_text(markdown text) returns text
language sql immutable parallel safe strict as $$
  select public.search_text(pg_catalog.regexp_replace(markdown, '(?s):::ask\{.*?:::', '', 'g'))
$$;

create or replace function public.issue_search_vector(p_key text, p_title text, p_spec text) returns tsvector
language plpgsql immutable as $$
declare
  head tsvector := pg_catalog.setweight(public.search_vector(public.search_text(p_key), public.search_text(p_title)), 'A');
  body text := public.search_document_text(coalesce(p_spec, ''));
  kept integer := pg_catalog.length(body);
  part text := body;
begin
  loop
    begin
      return head || pg_catalog.setweight(pg_catalog.to_tsvector('english', part), 'C');
    exception when program_limit_exceeded then
      if kept = 0 then
        raise;
      end if;
      kept := kept / 2;
      part := pg_catalog.regexp_replace(pg_catalog.left(body, kept + 1), '\S*$', '');
    end;
  end loop;
end $$;

create or replace function public.issues_search() returns trigger language plpgsql as $$
begin
  new.search := public.issue_search_vector(new.key, new.title, public.issue_embedding_spec(new.key));
  new.title_lexemes := public.title_lexemes(new.title);
  return new;
end $$;

create or replace function public.artifact_versions_search() returns trigger language plpgsql as $$
begin
  new.search := public.search_vector('', public.search_document_text(new.markdown));
  return new;
end $$;

create or replace function public.embeddings_enqueue_issue() returns trigger language plpgsql as $$
begin
  perform public.embeddings_enqueue('issue', new.key, public.issue_embedding_text(new.title, public.issue_embedding_spec(new.key)));
  return new;
end;
$$;

create or replace function public.embeddings_enqueue_issue_spec() returns trigger language plpgsql as $$
declare
  v_key text;
  v_title text;
begin
  select i.key, i.title into v_key, v_title
  from public.artifacts a join public.issues i on i.key = a.issue_key
  where a.id = new.artifact_id and a.is_primary
  for no key update of i;
  if found and not exists (
    select 1 from public.artifact_versions v
    where v.artifact_id = new.artifact_id and v.number > new.number
  ) then
    perform public.embeddings_enqueue('issue', v_key, public.issue_embedding_text(v_title, public.issue_embedding_spec(v_key)));
  end if;
  return new;
end;
$$;

create or replace function public.artifact_versions_issues_search() returns trigger language plpgsql as $$
declare
  v_key text;
begin
  select i.key into v_key
  from public.artifacts a join public.issues i on i.key = a.issue_key
  where a.id = new.artifact_id and a.is_primary;
  if found and not exists (
    select 1 from public.artifact_versions v
    where v.artifact_id = new.artifact_id and v.number > new.number and v.markdown is not null
  ) then
    update public.issues set search = public.issue_search_vector(key, title, public.issue_embedding_spec(key))
     where key = v_key;
  end if;
  return null;
end $$;

create or replace function public.issue_facts_changed() returns trigger language plpgsql as $$
declare
  ignored constant text[] := array['updated_at'];
begin
  if tg_op = 'INSERT' then
    perform public.delivery_change_log_pending('issue_facts', null, new.project_key, new.issue_key, null, new.closed_at);
  elsif tg_op = 'DELETE' then
    perform public.delivery_change_log_pending('issue_facts', null, old.project_key, old.issue_key, old.closed_at, null);
  elsif (pg_catalog.to_jsonb(old) - ignored) is distinct from (pg_catalog.to_jsonb(new) - ignored) then
    perform public.delivery_change_log_pending('issue_facts', null, new.project_key, new.issue_key, old.closed_at, new.closed_at);
    if old.repo is distinct from new.repo then
      perform public.delivery_change_log_pending('issue_filings', null, filing.project_key, filing.issue_key, filing.filed_at, filing.filed_at)
      from public.issue_filings filing where filing.issue_key = new.issue_key;
    end if;
  end if;
  return null;
end $$;

create or replace function public.issue_filings_changed() returns trigger language plpgsql as $$
begin
  if tg_op = 'INSERT' then
    perform public.delivery_change_log_pending('issue_filings', null, new.project_key, new.issue_key, null, new.filed_at);
  elsif tg_op = 'DELETE' then
    perform public.delivery_change_log_pending('issue_filings', null, old.project_key, old.issue_key, old.filed_at, null);
  elsif pg_catalog.to_jsonb(old) is distinct from pg_catalog.to_jsonb(new) then
    if old.project_key = new.project_key then
      perform public.delivery_change_log_pending('issue_filings', null, new.project_key, new.issue_key, old.filed_at, new.filed_at);
    else
      perform public.delivery_change_log_pending('issue_filings', null, old.project_key, old.issue_key, old.filed_at, null);
      perform public.delivery_change_log_pending('issue_filings', null, new.project_key, new.issue_key, null, new.filed_at);
    end if;
  end if;
  return null;
end $$;

create or replace function public.embeddings_owner_project_key(p_kind text, p_id text) returns text
language plpgsql stable as $$
declare
  v_owner text := pg_catalog.split_part(p_id, '#', 1);
  v_uuid uuid;
begin
  if p_kind = 'issue' then
    return (select i.project_key from public.issues i where i.key = p_id);
  end if;
  if p_kind = 'document_block' then
    v_uuid := case when v_owner ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
                   then v_owner::uuid end;
    return (select a.project_key from public.artifacts a where a.id = v_uuid);
  end if;
  v_uuid := case when pg_catalog.split_part(v_owner, '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
                 then pg_catalog.split_part(v_owner, '/', 2)::uuid end;
  if p_kind = 'comment_block' then
    return (select coalesce(i.project_key, a.project_key)
              from public.comments c
              left join public.issues i on i.key = c.issue_key
              left join public.artifacts a on a.id = c.artifact_id
             where c.id = v_uuid);
  elsif p_kind = 'message_block' then
    return (select i.project_key from public.messages m join public.issues i on i.key = m.issue_key where m.id = v_uuid);
  elsif p_kind = 'ask_part' then
    return (select coalesce(i.project_key, a.project_key)
              from public.asks k
              left join public.issues i on i.key = k.issue_key
              left join public.artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
             where k.id = v_uuid);
  end if;
  return null;
end;
$$;

create or replace function public.embeddings_enqueue(p_kind text, p_id text, p_text text) returns void
language plpgsql as $$
declare
  v_hash text := pg_catalog.encode(pg_catalog.sha256(pg_catalog.convert_to(p_text, 'UTF8')), 'hex');
begin
  insert into public.embeddings (kind, id, text_snapshot, content_hash, project_key)
  values (p_kind, p_id, p_text, v_hash, public.embeddings_owner_project_key(p_kind, p_id))
  on conflict (kind, id) do update
    set text_snapshot = excluded.text_snapshot,
        content_hash = excluded.content_hash,
        project_key = excluded.project_key,
        attempt_count = 0,
        confirmed_failures = 0,
        next_attempt_at = pg_catalog.now(),
        dead = false,
        dead_model = null,
        pending_since = pg_catalog.now()
    where public.embeddings.content_hash is distinct from excluded.content_hash;
  if found then
    perform pg_catalog.pg_notify('dispatch_embeddings', '');
  end if;
end;
$$;

create or replace function public.item_blocks_owe() returns trigger language plpgsql as $$
begin
  if tg_argv[0] = 'comment' then
    insert into public.comment_block_state (comment_id, owed_at, windows_owed_at) values (new.id, pg_catalog.now(), pg_catalog.now())
    on conflict (comment_id) do update set owed_at = excluded.owed_at, windows_owed_at = excluded.windows_owed_at;
  elsif tg_argv[0] = 'message' then
    insert into public.message_block_state (message_id, owed_at, windows_owed_at) values (new.id, pg_catalog.now(), pg_catalog.now())
    on conflict (message_id) do update set owed_at = excluded.owed_at, windows_owed_at = excluded.windows_owed_at;
  elsif tg_argv[0] = 'ask' then
    insert into public.ask_block_state (ask_id, owed_at, windows_owed_at) values (new.id, pg_catalog.now(), pg_catalog.now())
    on conflict (ask_id) do update set owed_at = excluded.owed_at, windows_owed_at = excluded.windows_owed_at;
  else
    raise exception 'item_blocks_owe: unknown item kind %', tg_argv[0];
  end if;
  return null;
end;
$$;

create or replace function public.refs_forms_owe() returns trigger language plpgsql as $$
begin
  insert into public.refs_forms_owed (kind, id, enqueued_at) values (tg_argv[0], new.id, pg_catalog.now())
  on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at;
  return null;
end;
$$;

create or replace function public.refs_grammar_owe() returns trigger language plpgsql as $$
begin
  insert into public.refs_grammar_owed (kind, id, enqueued_at) values (tg_argv[0], new.id, pg_catalog.now())
  on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at;
  return null;
end;
$$;

create or replace function public.asks_search_term_queue() returns trigger language plpgsql as $$
declare
  previous tsvector;
begin
  if tg_op <> 'INSERT' then previous := coalesce(old.search, ''::tsvector); end if;
  if tg_op = 'DELETE' then
    insert into public.search_term_queue (kind, item_id, issue_key, artifact_id, old_search)
    values ('ask', old.id, old.issue_key, coalesce(old.artifact_id, old.block_artifact_id), previous);
  else
    insert into public.search_term_queue (kind, item_id, issue_key, artifact_id, old_search)
    values ('ask', new.id, new.issue_key, coalesce(new.artifact_id, new.block_artifact_id), previous);
  end if;
  return null;
end $$;

create or replace function public.comments_search_term_queue() returns trigger language plpgsql as $$
declare
  previous tsvector;
begin
  if tg_op <> 'INSERT' then previous := coalesce(old.search, ''::tsvector); end if;
  if tg_op = 'DELETE' then
    insert into public.search_term_queue (kind, item_id, issue_key, artifact_id, old_search)
    values ('comment', old.id, old.issue_key, old.artifact_id, previous);
  else
    insert into public.search_term_queue (kind, item_id, issue_key, artifact_id, old_search)
    values ('comment', new.id, new.issue_key, new.artifact_id, previous);
  end if;
  return null;
end $$;

create or replace function public.issues_search_term_queue() returns trigger language plpgsql as $$
declare
  previous tsvector;
begin
  if tg_op <> 'INSERT' then previous := coalesce(old.search, ''::tsvector); end if;
  if tg_op = 'DELETE' then
    insert into public.search_term_queue (kind, issue_key, old_search) values ('issue', old.key, previous);
  else
    insert into public.search_term_queue (kind, issue_key, old_search) values ('issue', new.key, previous);
  end if;
  return null;
end $$;

create or replace function public.search_items_queue_by_id() returns trigger language plpgsql as $$
begin
  if tg_op = 'DELETE' then
    insert into public.search_items_queue (kind, item_id) values (tg_argv[0], old.id::text);
  else
    insert into public.search_items_queue (kind, item_id) values (tg_argv[0], new.id::text);
  end if;
  return null;
end $$;

create or replace function public.issues_search_items_queue() returns trigger language plpgsql as $$
begin
  if tg_op = 'DELETE' then
    insert into public.search_items_queue (kind, item_id) values ('issue', old.key);
  else
    insert into public.search_items_queue (kind, item_id) values ('issue', new.key);
  end if;
  return null;
end $$;

create or replace function public.user_threads_ask() returns trigger language plpgsql as $$
begin
  if tg_op = 'INSERT' and new.author->>'kind' = 'user' then
    perform public.user_threads_record(
      new.id, 'ask', 'user', new.author->>'id', new.created_at, null, false,
      new.issue_key, new.artifact_id
    );
  end if;
  if new.answer->>'user' is not null and (tg_op = 'INSERT' or new.answer is distinct from old.answer) then
    perform public.user_threads_record(
      new.id, 'ask', 'user', new.answer->>'user', (new.answer->>'at')::timestamptz, new.id, true,
      new.issue_key, new.artifact_id
    );
  end if;
  return null;
end;
$$;

create or replace function public.user_threads_record(
  p_thread uuid, p_kind text, p_author_kind text, p_author_id text, p_at timestamptz,
  p_write uuid, p_reply boolean, p_issue text, p_artifact uuid
) returns void language plpgsql as $$
declare
  v_writer text := case when p_author_kind = 'user' then public.user_threads_login(p_author_id) end;
  v_project text;
begin
  if p_issue is not null then
    select project_key into v_project from public.issues where key = p_issue;
  elsif p_artifact is not null then
    select project_key into v_project from public.artifacts where id = p_artifact;
  end if;
  if v_project is null then
    return;
  end if;
  if p_reply then
    update public.user_threads
    set replied_at = greatest(replied_at, p_at),
        last_reply_id = case when replied_at is null or p_at >= replied_at then p_write else last_reply_id end,
        dismissed_at = null,
        version = version + 1
    where thread_id = p_thread and login is distinct from v_writer;
  end if;
  if v_writer is not null then
    insert into public.user_threads (login, thread_id, kind, project_key, issue_key, artifact_id, read_through)
    values (v_writer, p_thread, p_kind, v_project, p_issue,
            case when p_issue is null then p_artifact end, p_at)
    on conflict (login, thread_id) do update
      set read_through = greatest(public.user_threads.read_through, excluded.read_through);
  end if;
end;
$$;

create or replace function public.asks_question_revisions() returns trigger language plpgsql as $$
declare
  old_anchored uuid;
  new_anchored uuid;
begin
  if tg_op <> 'INSERT' then
    old_anchored := case when pg_catalog.pg_input_is_valid(old.anchor ->> 'artifact_id', 'uuid') then (old.anchor ->> 'artifact_id')::uuid end;
    perform public.question_document_bump(old.block_artifact_id);
    perform public.question_document_bump(old_anchored);
    perform public.question_document_bump(old.artifact_id);
  end if;
  if tg_op <> 'DELETE' then
    new_anchored := case when pg_catalog.pg_input_is_valid(new.anchor ->> 'artifact_id', 'uuid') then (new.anchor ->> 'artifact_id')::uuid end;
    perform public.question_document_bump(new.block_artifact_id);
    perform public.question_document_bump(new_anchored);
    perform public.question_document_bump(new.artifact_id);
  end if;
  if tg_op = 'DELETE' then
    perform public.question_owner_bump(old.issue_key, old.artifact_id);
  elsif tg_op = 'UPDATE' and (old.block_artifact_id is distinct from new.block_artifact_id
      or (old.anchor ->> 'artifact_id') is distinct from (new.anchor ->> 'artifact_id')
      or old.artifact_id is distinct from new.artifact_id
      or old.issue_key is distinct from new.issue_key) then
    if old.block_artifact_id is null and old_anchored is null and old.artifact_id is null then
      perform public.question_owner_bump(old.issue_key, null);
    end if;
    if new.block_artifact_id is null and new_anchored is null and new.artifact_id is null then
      perform public.question_owner_bump(new.issue_key, null);
    end if;
  end if;
  return null;
end $$;

create or replace function public.question_document_bump(bump_artifact_id uuid) returns void language plpgsql
  set enable_seqscan = off set enable_bitmapscan = off as $$
begin
  if bump_artifact_id is null then
    return;
  end if;
  -- bump:probe
  perform 1 from public.question_document_revisions r where r.artifact_id = $1 and r.xid = pg_catalog.pg_current_xact_id();
  -- end:probe
  if found then
    return;
  end if;
  -- bump:fold
  with candidates as (
    select r.ctid as tid from public.question_document_revisions r where r.artifact_id = $1 order by r.xid limit 16
  ), locked as materialized (
    select r.ctid as tid from public.question_document_revisions r
    where r.ctid = any (array(select c.tid from candidates c))
    for update skip locked
  ), folded as (
    delete from public.question_document_revisions r where r.ctid = any (array(select l.tid from locked l)) returning r.weight
  )
  insert into public.question_document_revisions (artifact_id, weight)
  select $1, 1 + coalesce(pg_catalog.sum(f.weight), 0) from folded f;
  -- end:fold
end $$;

create or replace function public.question_owner_bump(bump_issue_key text, bump_artifact_id uuid) returns void language plpgsql
  set enable_seqscan = off set enable_bitmapscan = off as $$
begin
  if bump_issue_key is not null then
    -- bump:issue-probe
    perform 1 from public.question_owner_revisions r where r.issue_key = $1 and r.xid = pg_catalog.pg_current_xact_id();
    -- end:issue-probe
    if found then
      return;
    end if;
    -- bump:issue-fold
    with candidates as (
      select r.ctid as tid from public.question_owner_revisions r where r.issue_key = $1 order by r.xid limit 16
    ), locked as materialized (
      select r.ctid as tid from public.question_owner_revisions r
      where r.ctid = any (array(select c.tid from candidates c))
      for update skip locked
    ), folded as (
      delete from public.question_owner_revisions r where r.ctid = any (array(select l.tid from locked l)) returning r.weight
    )
    insert into public.question_owner_revisions (issue_key, weight)
    select $1, 1 + coalesce(pg_catalog.sum(f.weight), 0) from folded f;
    -- end:issue-fold
  elsif bump_artifact_id is not null then
    -- bump:artifact-probe
    perform 1 from public.question_owner_revisions r where r.artifact_id = $2 and r.xid = pg_catalog.pg_current_xact_id();
    -- end:artifact-probe
    if found then
      return;
    end if;
    -- bump:artifact-fold
    with candidates as (
      select r.ctid as tid from public.question_owner_revisions r where r.artifact_id = $2 order by r.xid limit 16
    ), locked as materialized (
      select r.ctid as tid from public.question_owner_revisions r
      where r.ctid = any (array(select c.tid from candidates c))
      for update skip locked
    ), folded as (
      delete from public.question_owner_revisions r where r.ctid = any (array(select l.tid from locked l)) returning r.weight
    )
    insert into public.question_owner_revisions (artifact_id, weight)
    select $2, 1 + coalesce(pg_catalog.sum(f.weight), 0) from folded f;
    -- end:artifact-fold
  end if;
end $$;
