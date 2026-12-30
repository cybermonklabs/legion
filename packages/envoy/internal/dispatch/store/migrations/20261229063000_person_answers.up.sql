-- 20261229063000_person_answers.up.sql: one narrow row for each answer and each reply of a person,
-- so that GET /api/v1/me/answers and GET /api/v2/me/answers count a person's list and find a page of
-- it without reading an event's payload.
--
-- A row stands for one item of that list:
--   - An answer: an ask.answered event whose actor is the person its answer names. An answer that is
--     restored writes a second event with the same ask and time. The list holds it once, by its
--     lowest event id, so the row keeps that id in whatever order the events are met.
--   - A reply: a comment of a person with an ask_id. A deleted reply keeps its row.
-- login is user_threads_login of the author's id. item tells the items of one person on one ask
-- apart: the reply's id, or the answer's own time as its event writes it (empty where it writes
-- none). issue_key is the issue that owns the ask, and document_issue_key the issue of the document
-- that owns it. A reader who may not see an issue is refused the first and not the second, so the
-- two stay apart. act_recorded is whether the write records an agent's act, and token_name the name
-- of the token that the act records.
--
-- A row holds no text and nothing that can change with no write of the item, the ask or the ask's
-- document: the root of an issue's tree and a reader's access are decided when the list is read.
--
-- person_answers_page holds the list's order. It includes what the filters test, so a count can read
-- the index alone where the table's pages are marked visible. It leaves out token_name, whose length
-- could make an entry too long and so refuse the answer's write. autovacuum runs after each 1,000
-- inserts, and not after a fifth of the table, because a count reads the table for each row of a page
-- that is not marked visible.
--
-- The triggers of 20261229063001 to 20261229063003 write the rows, a server of the release before
-- fires them too, and store.FillPersonAnswers writes the rows of what was stored before them. The
-- functions here are the only statements that make a row. They and the triggers' functions run as
-- their owner with a fixed search_path, so a writer's own rights and row security do not change what
-- is kept, and PUBLIC cannot call them.
--
-- Locks: the foreign key and the trigger take SHARE ROW EXCLUSIVE on asks, so a write of an ask waits
-- for this short transaction, under the runner's lock_timeout (pgmigrate.LockTimeout). The table is
-- new, so its indexes read no row. A release before this one neither reads nor names the table.
create table public.person_answers (
  ask_id uuid not null references public.asks(id) on delete cascade,
  login text not null,
  item text not null,
  at timestamptz not null,
  event_id bigint,
  reply_id uuid,
  issue_key text,
  document_issue_key text,
  project_key text,
  act_recorded boolean not null,
  token_name text,
  primary key (ask_id, login, item),
  constraint person_answers_one_source check ((event_id is null) <> (reply_id is null))
) with (autovacuum_vacuum_insert_scale_factor = 0, autovacuum_vacuum_insert_threshold = 1000);

create index person_answers_page on public.person_answers
  (login, at desc, event_id desc nulls last, reply_id desc nulls last)
  include (project_key, issue_key, document_issue_key, act_recorded);

create function public.person_answers_keep_events(p_event_ids bigint[]) returns bigint
  language sql security definer set search_path = pg_catalog, public, pg_temp as $$
  with written as (
    insert into public.person_answers as kept (ask_id, login, item, at, event_id, issue_key,
      document_issue_key, project_key, act_recorded, token_name)
    select distinct on (a.id, said.login, said.item)
           a.id, said.login, said.item, e.created_at, e.id, a.issue_key,
           ar.issue_key, coalesce(i.project_key, ar.project_key), said.act is not null, said.act->>'token_name'
    from public.events e
    cross join lateral (
      select public.user_threads_login(e.actor->>'id') as login,
             coalesce(e.payload->'answer'->>'at', '') as item,
             coalesce(nullif(e.actor->'act', 'null'::jsonb), nullif(e.payload->'answer'->'act', 'null'::jsonb)) as act
    ) said
    join public.asks a on a.id = case when pg_input_is_valid(e.payload->>'id', 'uuid') then (e.payload->>'id')::uuid end
    left join public.issues i on i.key = a.issue_key
    left join public.artifacts ar on ar.id = a.artifact_id
    where e.id = any(p_event_ids) and e.type = 'ask.answered' and e.actor->>'kind' = 'user'
      and e.actor->>'id' = e.payload->'answer'->>'user'
    order by a.id, said.login, said.item, e.id
    on conflict (ask_id, login, item) do update
      set at = excluded.at, event_id = excluded.event_id, act_recorded = excluded.act_recorded,
          token_name = excluded.token_name
      where excluded.event_id < kept.event_id
    returning 1
  )
  select count(*) from written
$$;

create function public.person_answers_keep_replies(p_reply_ids uuid[]) returns bigint
  language sql security definer set search_path = pg_catalog, public, pg_temp as $$
  with written as (
    insert into public.person_answers (ask_id, login, item, at, reply_id, issue_key,
      document_issue_key, project_key, act_recorded, token_name)
    select a.id, public.user_threads_login(c.author->>'id'), c.id::text, c.created_at, c.id, a.issue_key,
           ar.issue_key, coalesce(i.project_key, ar.project_key),
           coalesce(c.author->'act', 'null'::jsonb) <> 'null'::jsonb, c.author->'act'->>'token_name'
    from public.comments c
    join public.asks a on a.id = c.ask_id
    left join public.issues i on i.key = a.issue_key
    left join public.artifacts ar on ar.id = a.artifact_id
    where c.id = any(p_reply_ids) and c.author->>'kind' = 'user' and c.author->>'id' is not null
    order by a.id
    on conflict (ask_id, login, item) do nothing
    returning 1
  )
  select count(*) from written
$$;

create function public.person_answers_ask_moved() returns trigger
  language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  update public.person_answers kept
  set issue_key = new.issue_key,
      document_issue_key = (select ar.issue_key from public.artifacts ar where ar.id = new.artifact_id),
      project_key = coalesce(
        (select i.project_key from public.issues i where i.key = new.issue_key),
        (select ar.project_key from public.artifacts ar where ar.id = new.artifact_id))
  where kept.ask_id = new.id;
  return null;
end;
$$;

revoke execute on function public.person_answers_keep_events(bigint[]) from public;
revoke execute on function public.person_answers_keep_replies(uuid[]) from public;
revoke execute on function public.person_answers_ask_moved() from public;

create trigger person_answers_ask_moved
  after update of issue_key, artifact_id on public.asks
  for each row
  when (old.issue_key is distinct from new.issue_key or old.artifact_id is distinct from new.artifact_id)
  execute function public.person_answers_ask_moved();

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (ask_id, login, item, at, event_id, reply_id, issue_key, document_issue_key,
      project_key, act_recorded, token_name) on public.person_answers to dispatch_reader;
  end if;
end
$$;
