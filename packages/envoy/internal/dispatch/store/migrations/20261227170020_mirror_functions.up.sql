-- 20261227170020_mirror_functions.up.sql
--
-- The functions the mirror triggers of this release run, and the queue of the block texts a carried
-- index owes. A moved post is a post on both sides: a message of the release before this one and
-- the comment of the same id (comments.moved), or a reply this release writes in such a post's
-- thread. While a build that reads messages and a build that reads comments serve one database,
-- each write of a moved post on either side reaches the other side in the writer's transaction, by
-- the pairs storetest.MovedPairs names. The triggers that call these functions come in the
-- migrations after this one, one table to a migration, each committed before the copy, which comes
-- after them all; every function is made here, before any trigger, so a write a trigger mirrors in
-- the window between two of those migrations never calls a function that does not exist yet.
--
-- The arm. Every function that writes the comment side from the message side reads the gate
-- (mirror_armed) before it writes a twin and before any return for an owner that has no comment.
-- The gate reads mirror_carry_armed plainly: armed, the function carries, and takes no advisory
-- lock and no locking read. Unarmed, it takes the arm's key, the advisory lock
-- (x'41524d44'::int, 0) ('ARMD'),
-- shared, and reads the row again in a statement of its own: armed by then, it carries; still
-- unarmed, it writes no twin, and its writer's transaction holds the shared key until it ends. This
-- migration leaves the row unarmed, and the arm (20261227170109), after every mirror trigger
-- migration and just before the copy, takes the key alone under its lock_timeout and then arms
-- the row: it commits only after every transaction that wrote while unarmed, a shared request
-- made while it waits queues behind it, and the copy's snapshot holds every write the mirror
-- skipped. A trigger of a message-side table carries a message the copy has not reached whole and
-- so makes its twin, and fifteen of them carry their own table's comment-side rows too, so no
-- order of the one-table migrations could put every comment-side direction before the first twin;
-- with the arm, a write of a twin's comment side finds every trigger standing. Until the arm no
-- comment is marked moved, so the comment-side functions find nothing to carry either. Every base
-- write that fires a message-side trigger runs at READ COMMITTED, so the second read sees the
-- arm's commit; a repeatable-read snapshot taken before the arm would read it unarmed and skip the
-- carry.
--
-- The echo guard. A trigger function returns at once while the transaction-local setting
-- dispatch.mirroring is 'on'; otherwise it saves the setting (mirror_enter), sets it 'on', applies
-- the write to the other side and sets back the value it saved (mirror_leave). Pair functions
-- nest, through a carry or a trigger a mirrored write fires, and an inner clear would unguard the
-- outer function's later writes, so a function never clears the setting. A write the mirror makes
-- fires no further mirror, also in a pair of rows of one table, and later statements of the
-- transaction owe as usual. The copy runs under the same setting.
--
-- One echo. Each function writes the other side by the pair's key and only where a mapped column
-- differs, an update whose `where` compares the columns `is distinct from`, and an insert where
-- the twin is missing, so a mirrored write that changes nothing writes nothing and fires no other
-- trigger. Each function rereads its source by key rather than using the trigger's record.
-- Attempt history survives mention changes and soft deletion; an absent source never deletes its twin.
--
-- Carrying whole. A base write to a message the copy has not reached, and a mirrored row that
-- names a post the copy has not reached (in_reply_to, a delivery's reply, a history row), carries
-- that message whole first (mirror_carry_message: the row, its attempts and every side record of
-- every pair), so no comment-side foreign key fails and the post's twin is whole; a message the
-- transaction itself inserted (created_at, now()'s default, is the transaction's start) can have no
-- side record written before it, so its carry reads no table that holds no index on the message.
-- The carry gives each of the message's attempts its address, so a base update of an attempt of a
-- message the copy has not reached passes the attempt's check with none.
-- A comment that answers or replies in a moved thread is itself marked moved at its insert
-- (comments_moved_mark), and the trigger of the first of its rows to fire carries it whole to the
-- message side (mirror_carry_comment), whatever order its triggers fire in. A comment that starts a
-- new conversation is unmarked, and no function writes a message side for it.
--
-- A role's current holder or another target's earlier delivery cannot establish the original
-- thread owner; only the head target's fixed original range or independent witness can do so.
--
-- The block columns the comment side alone has take the values the comment side's own index
-- gives. A carried index's first change of a block or of the body's sum in a transaction bumps
-- comment_block_state.revision once and records it in dispatch.carried_revisions, a JSON map of
-- post id to revision, which the later block rows and the state row of that transaction read
-- (mirror_carried_revision); a write that changes only the owed marks bumps none. A new, changed
-- or restored block takes that revision as its changed_revision and an unchanged one keeps its
-- own; next_block is at least one past the highest block number the post holds; a block carried to
-- the message side takes made_at = coalesce(made_at, changed_at). Since SQL cannot split a body as
-- itemblocks.Split does, each revision a carried index makes of a post not deleted queues a row of
-- comment_block_texts_owed: the body's sum at the revision and the blocks it changed or removed
-- (block_id, and text_sha256, null for a removed one), which release 1's texts arm drains into
-- comment_block_texts. A base delete clears the recorded texts as refs.TombstoneItem does and
-- deletes the queued revisions, so no revision is left to record the deleted text at.
-- dispatch.carried_inserted lists the comments whose message side this transaction inserted: a
-- mention written in that transaction, and on a reply that has its comment.created event, decides
-- the reply's message target again, while a post carried from a message keeps the target its
-- message holds.
--
-- A post's embedding windows (embeddings and embedding_window_states) are no pair: each side's are
-- written from that side's own blocks by the window arm of whichever build lists it, so
-- windows_owed_at is no carried mark. A side owes its windows from its first carry and from each
-- carried index of a changed body, while the post stands on an issue; a settle of either side's
-- windows settles nothing of the other's. The statement that carries a delete deletes the other
-- side's windows of the post and their stamp, so no window of either side holds a deleted text.
--
-- A post with no issue has its block mentions and its own references on the comment side alone, as
-- its reference queues are: the base's index of a message with no issue records none, and would
-- delete any it found.
--
-- These functions, and every other function this release's migrations create or replace, name
-- each table, function and type of schema public with its schema, and each catalog function with
-- pg_catalog: a trigger runs under its writer's search_path, which a data-only restore sets empty
-- (pg_dump's set_config), and resolves no other name there. coalesce, nullif, greatest,
-- substring(… from …) and position(… in …) are SQL forms, not functions, and take no schema.
--
-- Attempt identity is independent of delivery data: target-local comment numbers keep a unique
-- post-wide alias, and message attempts keep an independent full-address witness. Frozen import
-- metadata reserves both original numbering domains before any new address is chosen.
-- Nullable delivery columns and constant comment defaults rewrite no row; NOT VALID checks scan
-- no historical row. Their ALTER TABLE statements take ACCESS EXCLUSIVE on comments and both
-- delivery tables. The metadata trigger and the block-text queue's foreign key also take SHARE
-- ROW EXCLUSIVE on comments. Half-second waits bound these catalog changes behind serving reads.
-- PATT uses (x'50415454'::int, hashtext(post::text)); these functions verify the caller's key and
-- transaction-local entry state, never acquire it. Reservation/source evidence is a JSON object
-- keyed by full post UUID, with target, post_attempt and comment_attempt members in each value.
-- The existing arm activates validation. Delivery validators are installed before attachment by
-- their trigger migrations. Rollback removes the additive storage after its index rollbacks.
set local lock_timeout = '500ms';

alter table public.comments
  add column attempt_import_target text,
  add column attempt_import_through integer not null default 0;
alter table public.comment_deliveries add column post_attempt integer;
alter table public.message_deliveries
  add column comment_target text,
  add column comment_attempt integer;

alter table public.comments add constraint comments_attempt_import_through_check
  check (attempt_import_through >= 0) not valid;
alter table public.comment_deliveries add constraint comment_deliveries_post_attempt_check
  check (post_attempt > 0) not valid;
alter table public.message_deliveries add constraint message_deliveries_comment_attempt_check
  check (comment_attempt > 0) not valid;
alter table public.message_deliveries add constraint message_deliveries_comment_pair_check
  check ((comment_target is null) = (comment_attempt is null)) not valid;

create function public.validate_attempt_import_metadata() returns trigger language plpgsql as $$
begin
  if (new.attempt_import_target, new.attempt_import_through)
     is distinct from (old.attempt_import_target, old.attempt_import_through) then
    raise exception 'attempt import metadata is immutable' using errcode = '23514';
  end if;
  return new;
end;
$$;

create trigger comments_attempt_import_metadata before update on public.comments
  for each row execute function public.validate_attempt_import_metadata();

create table comment_block_texts_owed (
  comment_id uuid not null references comments (id) on delete cascade,
  revision integer not null,
  body_sha256 text not null,
  blocks jsonb not null,
  primary key (comment_id, revision)
);

create table mirror_carry_armed (
  id boolean primary key default true check (id),
  armed boolean not null
);
insert into mirror_carry_armed (armed) values (false);

create function public.require_post_attempt_lock(p_post uuid) returns void language plpgsql as $$
declare
  v_posts jsonb := coalesce(nullif(pg_catalog.current_setting('dispatch.post_attempt_posts', true), ''), '[]')::jsonb;
begin
  if pg_catalog.jsonb_typeof(v_posts) is distinct from 'array' then
    raise exception 'post attempt entry requires a JSON array of canonical UUID strings' using errcode = '55000';
  end if;
  if not coalesce((select a.armed from public.mirror_carry_armed a), false)
     or pg_catalog.current_setting('dispatch.post_attempt_active', true) is distinct from 'on'
     or not (v_posts @> pg_catalog.jsonb_build_array(p_post::text))
     or exists (
       select from pg_catalog.jsonb_array_elements(v_posts) as posts(value)
       where pg_catalog.jsonb_typeof(posts.value) <> 'string'
          or (posts.value #>> '{}') !~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
     )
     or not exists (
       select from pg_catalog.pg_locks l
       where l.pid = pg_catalog.pg_backend_pid() and l.locktype = 'advisory'
         and l.database = (select d.oid from pg_catalog.pg_database d where d.datname = pg_catalog.current_database())
         and l.classid = x'50415454'::int::oid
         and l.objid = (pg_catalog.hashtext(p_post::text)::bigint & 4294967295)::oid
         and l.objsubid = 2 and l.mode = 'ExclusiveLock' and l.granted
     ) then
    raise exception 'post attempt allocation requires active entry and the caller''s PATT key for %', p_post
      using errcode = '55000';
  end if;
end;
$$;

create function public.reserve_post_attempt(p_post uuid, p_target text)
returns table(post_attempt integer, comment_attempt integer) language plpgsql as $$
declare
  v_original text;
  v_through integer;
  v_k integer;
  v_n integer;
  v_map jsonb := coalesce(nullif(pg_catalog.current_setting('dispatch.post_attempt_reservations', true), ''), '{}')::jsonb;
  v_pair jsonb := v_map->p_post::text;
begin
  perform public.require_post_attempt_lock(p_post);
  if p_target is null then
    raise exception 'a post attempt requires a literal target' using errcode = '23514';
  end if;
  select c.attempt_import_target, c.attempt_import_through into v_original, v_through
    from public.comments c where c.id = p_post;
  if not found then
    raise exception 'post % has no comment', p_post using errcode = 'P0002';
  end if;
  if v_pair is not null and not exists (
    select from public.comment_deliveries d where d.comment_id = p_post
      and d.target = v_pair->>'target' and d.attempt = (v_pair->>'comment_attempt')::integer
      and d.post_attempt = (v_pair->>'post_attempt')::integer
  ) then
    raise exception 'post % has an uninserted attempt reservation', p_post using errcode = '55000';
  end if;
  select greatest(v_through::bigint, coalesce(pg_catalog.max(d.post_attempt), 0)::bigint) + 1 into v_k
    from public.comment_deliveries d where d.comment_id = p_post;
  select greatest(case when p_target = v_original then v_through::bigint else 0 end,
                  coalesce(pg_catalog.max(d.attempt), 0)::bigint) + 1 into v_n
    from public.comment_deliveries d where d.comment_id = p_post and d.target = p_target;
  perform pg_catalog.set_config('dispatch.post_attempt_reservations',
    (v_map || pg_catalog.jsonb_build_object(p_post::text,
      pg_catalog.jsonb_build_object('target', p_target, 'post_attempt', v_k, 'comment_attempt', v_n)))::text, true);
  return query select v_k, v_n;
end;
$$;

create function public.assign_comment_attempt_alias(p_post uuid, p_target text, p_comment_attempt integer)
returns integer language plpgsql as $$
declare
  v_original text;
  v_through integer;
  v_k integer;
  v_map jsonb := coalesce(nullif(pg_catalog.current_setting('dispatch.post_attempt_reservations', true), ''), '{}')::jsonb;
  v_pair jsonb := v_map->p_post::text;
begin
  perform public.require_post_attempt_lock(p_post);
  select d.post_attempt into v_k from public.comment_deliveries d
    where d.comment_id = p_post and d.target = p_target and d.attempt = p_comment_attempt;
  if not found then
    raise exception 'comment address (%,%,%) is absent', p_post, p_target, p_comment_attempt using errcode = 'P0002';
  end if;
  if v_k is not null then
    return v_k;
  end if;
  select c.attempt_import_target, c.attempt_import_through into v_original, v_through
    from public.comments c where c.id = p_post;
  if p_target = v_original and p_comment_attempt <= v_through then
    raise exception 'an original attempt requires its fixed import pair' using errcode = '23514';
  end if;
  if v_pair is not null and not exists (
    select from public.comment_deliveries d where d.comment_id = p_post
      and d.target = v_pair->>'target' and d.attempt = (v_pair->>'comment_attempt')::integer
      and d.post_attempt = (v_pair->>'post_attempt')::integer
  ) then
    raise exception 'post % has an uninserted attempt reservation', p_post using errcode = '55000';
  end if;
  select greatest(v_through::bigint, coalesce(pg_catalog.max(d.post_attempt), 0)::bigint) + 1 into v_k
    from public.comment_deliveries d where d.comment_id = p_post;
  perform pg_catalog.set_config('dispatch.post_attempt_reservations',
    (v_map || pg_catalog.jsonb_build_object(p_post::text,
      pg_catalog.jsonb_build_object('target', p_target, 'post_attempt', v_k, 'comment_attempt', p_comment_attempt)))::text, true);
  update public.comment_deliveries d set post_attempt = v_k
    where d.comment_id = p_post and d.target = p_target and d.attempt = p_comment_attempt;
  perform pg_catalog.set_config('dispatch.post_attempt_reservations',
    (coalesce(nullif(pg_catalog.current_setting('dispatch.post_attempt_reservations', true), ''), '{}')::jsonb - p_post::text)::text, true);
  return v_k;
end;
$$;

create function public.validate_comment_attempt_pair() returns trigger language plpgsql as $$
declare
  v_original text;
  v_through integer;
  v_map jsonb;
  v_pair jsonb;
  v_source jsonb;
begin
  if not coalesce((select a.armed from public.mirror_carry_armed a), false) then
    return new;
  end if;
  if tg_op = 'UPDATE' then
    if (new.comment_id, new.target, new.attempt) is distinct from (old.comment_id, old.target, old.attempt)
       or (old.post_attempt is not null and new.post_attempt is distinct from old.post_attempt) then
      raise exception 'an assigned comment attempt address is immutable' using errcode = '23514';
    end if;
    if old.post_attempt is not null then
      return new;
    end if;
  end if;
  select c.attempt_import_target, c.attempt_import_through into v_original, v_through
    from public.comments c where c.id = new.comment_id;
  if not found then
    raise exception 'post % has no comment', new.comment_id using errcode = 'P0002';
  end if;
  if tg_op = 'UPDATE' and new.target = v_original and new.attempt > 0 and new.attempt <= v_through then
    if new.post_attempt is not null and new.post_attempt <> new.attempt then
      raise exception 'an original comment attempt keeps k=n' using errcode = '23514';
    end if;
    new.post_attempt := new.attempt;
    return new;
  end if;
  if tg_op = 'UPDATE' and new.post_attempt is null then
    return new;
  end if;
  v_map := coalesce(nullif(pg_catalog.current_setting('dispatch.post_attempt_reservations', true), ''), '{}')::jsonb;
  v_pair := v_map->new.comment_id::text;
  v_source := coalesce(nullif(pg_catalog.current_setting('dispatch.post_attempt_sources', true), ''), '{}')::jsonb->new.comment_id::text;
  if new.post_attempt is not null and v_source = pg_catalog.jsonb_build_object(
    'target', new.target, 'post_attempt', new.post_attempt, 'comment_attempt', new.attempt) then
    if v_pair = v_source then
      perform pg_catalog.set_config('dispatch.post_attempt_reservations', (v_map - new.comment_id::text)::text, true);
    end if;
    return new;
  end if;
  if new.target = v_original and new.attempt <= v_through then
    raise exception 'an original insertion requires its verified source pair' using errcode = '23514';
  end if;
  if v_pair is null or (v_pair->>'target', (v_pair->>'comment_attempt')::integer)
      is distinct from (new.target, new.attempt)
     or (new.post_attempt is not null and new.post_attempt <> (v_pair->>'post_attempt')::integer) then
    raise exception 'a comment insertion requires its exact reserved pair' using errcode = '23514';
  end if;
  perform public.require_post_attempt_lock(new.comment_id);
  new.post_attempt := (v_pair->>'post_attempt')::integer;
  perform pg_catalog.set_config('dispatch.post_attempt_reservations', (v_map - new.comment_id::text)::text, true);
  return new;
end;
$$;

create function public.validate_message_attempt_pair() returns trigger language plpgsql as $$
declare
  v_original text;
  v_through integer;
  v_pair jsonb;
begin
  if not coalesce((select a.armed from public.mirror_carry_armed a), false) then
    return new;
  end if;
  if tg_op = 'UPDATE' then
    if (new.message_id, new.attempt) is distinct from (old.message_id, old.attempt)
       or (old.comment_target is not null and
           (new.comment_target, new.comment_attempt) is distinct from (old.comment_target, old.comment_attempt)) then
      raise exception 'a message attempt address and witness are immutable' using errcode = '23514';
    end if;
    if old.comment_target is not null then
      return new;
    end if;
  end if;
  select c.attempt_import_target, c.attempt_import_through into v_original, v_through
    from public.comments c where c.id = new.message_id;
  if not found then
    if tg_op = 'UPDATE' and new.comment_target is null and new.comment_attempt is null then
      return new;
    end if;
    raise exception 'post % has no comment', new.message_id using errcode = 'P0002';
  end if;
  if tg_op = 'UPDATE' and v_original is not null and new.attempt > 0 and new.attempt <= v_through then
    if (new.comment_target is not null or new.comment_attempt is not null)
       and (new.comment_target, new.comment_attempt) is distinct from (v_original, new.attempt) then
      raise exception 'an original message attempt keeps its frozen target and k=n' using errcode = '23514';
    end if;
    new.comment_target := v_original;
    new.comment_attempt := new.attempt;
    return new;
  end if;
  if new.comment_target is null or new.comment_attempt is null then
    raise exception 'a message attempt requires its full comment witness' using errcode = '23514';
  end if;
  if exists (
    select from public.comment_deliveries d where d.comment_id = new.message_id and d.post_attempt = new.attempt
      and d.target = new.comment_target and d.attempt = new.comment_attempt
  ) then
    return new;
  end if;
  v_pair := coalesce(nullif(pg_catalog.current_setting('dispatch.post_attempt_reservations', true), ''), '{}')::jsonb->new.message_id::text;
  if v_pair is distinct from pg_catalog.jsonb_build_object(
      'target', new.comment_target, 'post_attempt', new.attempt, 'comment_attempt', new.comment_attempt) then
    raise exception 'a message attempt requires its exact reservation or assigned comment source' using errcode = '23514';
  end if;
  perform public.require_post_attempt_lock(new.message_id);
  return new;
end;
$$;

create function public.import_post_attempt(p_post uuid, p_legacy_attempt integer)
returns table(target text, comment_attempt integer) language plpgsql as $$
declare
  v_original text;
  v_through integer;
  v_alias integer;
  v_sources jsonb;
  v_saved text;
  d public.message_deliveries%rowtype;
begin
  if not coalesce((select a.armed from public.mirror_carry_armed a), false) then
    raise exception 'original import requires active capability' using errcode = '55000';
  end if;
  select c.attempt_import_target, c.attempt_import_through into v_original, v_through
    from public.comments c where c.id = p_post;
  if not found or v_original is null or p_legacy_attempt is null
     or p_legacy_attempt <= 0 or p_legacy_attempt > v_through then
    raise exception 'attempt is outside the frozen original range' using errcode = '23514';
  end if;
  select m.* into d from public.message_deliveries m
    where m.message_id = p_post and m.attempt = p_legacy_attempt for update;
  if not found then
    raise exception 'original message address (%,%) is absent', p_post, p_legacy_attempt using errcode = 'P0002';
  end if;
  if (d.comment_target is not null or d.comment_attempt is not null)
     and (d.comment_target, d.comment_attempt) is distinct from (v_original, p_legacy_attempt) then
    raise exception 'the original message witness conflicts with its frozen pair' using errcode = '23514';
  end if;
  select c.post_attempt into v_alias from public.comment_deliveries c
    where c.comment_id = p_post and c.target = v_original and c.attempt = p_legacy_attempt;
  if (v_alias is not null and v_alias <> p_legacy_attempt) or exists (
    select from public.comment_deliveries c where c.comment_id = p_post and c.post_attempt = p_legacy_attempt
      and (c.target, c.attempt) is distinct from (v_original, p_legacy_attempt)
  ) then
    raise exception 'the original comment alias conflicts with its frozen pair' using errcode = '23514';
  end if;
  if pg_catalog.current_setting('dispatch.mirroring', true) is distinct from 'on' then
    v_saved := public.mirror_enter();
  end if;
  perform public.mirror_carry_message(d.reply_id);
  v_sources := coalesce(nullif(pg_catalog.current_setting('dispatch.post_attempt_sources', true), ''), '{}')::jsonb;
  perform pg_catalog.set_config('dispatch.post_attempt_sources',
    (v_sources || pg_catalog.jsonb_build_object(p_post::text,
      pg_catalog.jsonb_build_object('target', v_original, 'post_attempt', p_legacy_attempt, 'comment_attempt', p_legacy_attempt)))::text, true);
  insert into public.comment_deliveries as existing (
    comment_id, target, attempt, post_attempt, delivery, session_id, envelope_id, state, error, reply_id,
    created_at, claimed_at, duplicate, requested_by, accepted_at, accepted_as, urgency, connected_only,
    withdrawn_at, command_outcome, command_outcome_at, queues_unknown_session)
  values (
    p_post, v_original, p_legacy_attempt, p_legacy_attempt, d.delivery, nullif(d.session_id, ''), d.envelope_id,
    d.state, d.error, d.reply_id, d.created_at, d.claimed_at, d.duplicate, d.requested_by, d.accepted_at,
    d.accepted_as, d.urgency, d.connected_only, d.withdrawn_at, d.command_outcome, d.command_outcome_at, true)
  on conflict on constraint comment_deliveries_pkey do update set post_attempt = excluded.post_attempt
    where existing.post_attempt is null;
  perform pg_catalog.set_config('dispatch.post_attempt_sources', v_sources::text, true);
  if not exists (
    select from public.comment_deliveries c where c.comment_id = p_post and c.target = v_original
      and c.attempt = p_legacy_attempt and c.post_attempt = p_legacy_attempt
  ) then
    raise exception 'the original comment alias conflicts with its frozen pair' using errcode = '23514';
  end if;
  update public.message_deliveries m set comment_target = v_original, comment_attempt = p_legacy_attempt
    where m.message_id = p_post and m.attempt = p_legacy_attempt and m.comment_target is null;
  if v_saved is not null then
    perform public.mirror_leave(v_saved);
  end if;
  return query select v_original, p_legacy_attempt;
end;
$$;

-- Volatile, so its second read takes a snapshot of its own, after the key.
create function mirror_armed() returns boolean language plpgsql as $$
begin
  if (select armed from public.mirror_carry_armed) then
    return true;
  end if;
  perform pg_catalog.pg_advisory_xact_lock_shared(x'41524d44'::int, 0);
  return (select armed from public.mirror_carry_armed);
end;
$$;

create function mirror_enter() returns text language plpgsql as $$
declare
  v_saved text := coalesce(pg_catalog.current_setting('dispatch.mirroring', true), '');
begin
  perform pg_catalog.set_config('dispatch.mirroring', 'on', true);
  return v_saved;
end;
$$;

create function mirror_leave(p_saved text) returns void language plpgsql as $$
begin
  perform pg_catalog.set_config('dispatch.mirroring', p_saved, true);
end;
$$;

create function mirror_thread_head(p_message uuid) returns uuid language plpgsql stable as $$
declare
  v_root uuid := p_message;
  v_parent uuid;
  v_depth integer := 0;
begin
  select in_reply_to into v_parent from public.messages where id = v_root;
  while v_parent is not null and v_depth < 64 loop
    v_root := v_parent;
    select in_reply_to into v_parent from public.messages where id = v_root;
    v_depth := v_depth + 1;
  end loop;
  return v_root;
end;
$$;

create function mirror_message_owner(p_head uuid) returns text language sql stable as $$
  select case
    when h.issue_key is not null then null
    when coalesce(c.attempt_import_target, h.target) like 'session:%'
      then substring(coalesce(c.attempt_import_target, h.target) from 9)
    when coalesce(c.attempt_import_target, h.target) like 'role:%' then (
      select d.session_id from public.message_deliveries d
      where d.message_id = h.id and d.session_id <> ''
        and (d.comment_target = coalesce(c.attempt_import_target, h.target)
          or (d.comment_target is null and d.comment_attempt is null
            and (c.id is null or (c.attempt_import_target is not null and d.attempt <= c.attempt_import_through))))
      order by d.attempt limit 1)
  end
  from public.messages h left join public.comments c on c.id = h.id where h.id = p_head
$$;

create function mirror_message_carried_role(p_head uuid) returns text language sql stable as $$
  select case when h.issue_key is null and h.target not like 'session:%' then h.target end
  from public.messages h where h.id = p_head
$$;

create function mirror_comment_target(p_comment uuid) returns text language sql stable as $$
  select case
    when c.issue_key is null then coalesce('session:' || c.direct_session_id, c.carried_role)
    else (select case
            when pg_catalog.count(*) filter (where n.added_at is null) = 1 then pg_catalog.min(n.target) filter (where n.added_at is null)
            when pg_catalog.count(*) = 1 then pg_catalog.min(n.target)
          end from public.comment_mentions n
          where n.comment_id = c.id and (n.target like 'session:%' or n.target like 'role:%'))
  end
  from public.comments c where c.id = p_comment
$$;

create function mirror_carried_inserted(p_comment uuid) returns boolean language sql stable as $$
  select coalesce(nullif(pg_catalog.current_setting('dispatch.carried_inserted', true), ''), '[]')::jsonb ? p_comment::text
$$;

create function mirror_move_owner(p_head uuid, p_owner text) returns void language plpgsql as $$
begin
  with moved as (
    update public.comments set direct_session_id = p_owner
    where (id = p_head or reply_to = p_head)
      and direct_session_id is null and carried_role is not null and issue_key is null
    returning id
  )
  insert into public.comment_owner_moves (comment_id, moved_at)
  select id, pg_catalog.now() from moved
  on conflict (comment_id) do update set moved_at = excluded.moved_at;
end;
$$;

create function mirror_carried_revision(p_comment uuid, p_bump boolean) returns integer language plpgsql as $$
declare
  v_map jsonb := coalesce(nullif(pg_catalog.current_setting('dispatch.carried_revisions', true), ''), '{}')::jsonb;
  v_revision integer := (v_map->>p_comment::text)::integer;
  v_body text;
begin
  if v_revision is not null or not p_bump then
    return v_revision;
  end if;
  select coalesce((select revision from public.comment_block_state where comment_id = p_comment), 0) + 1 into v_revision;
  perform pg_catalog.set_config('dispatch.carried_revisions', (v_map || pg_catalog.jsonb_build_object(p_comment::text, v_revision))::text, true);
  select body into v_body from public.comments where id = p_comment and deleted_at is null;
  if found then
    insert into public.comment_block_texts_owed (comment_id, revision, body_sha256, blocks)
    values (p_comment, v_revision, pg_catalog.encode(pg_catalog.sha256(pg_catalog.convert_to(v_body, 'UTF8')), 'hex'), '[]')
    on conflict (comment_id, revision) do nothing;
  end if;
  return v_revision;
end;
$$;

create function mirror_note_block_text(p_comment uuid, p_revision integer, p_block text, p_text_sha256 text) returns void language plpgsql as $$
begin
  update public.comment_block_texts_owed o
  set blocks = (select coalesce(pg_catalog.jsonb_agg(e order by ord), '[]') from pg_catalog.jsonb_array_elements(o.blocks) with ordinality as x(e, ord)
                where e->>'block_id' <> p_block)
               || pg_catalog.jsonb_build_array(pg_catalog.jsonb_build_object('block_id', p_block, 'text_sha256', p_text_sha256))
  where o.comment_id = p_comment and o.revision = p_revision
    and not o.blocks @> pg_catalog.jsonb_build_array(pg_catalog.jsonb_build_object('block_id', p_block, 'text_sha256', p_text_sha256));
end;
$$;

create function mirror_note_revision_body(p_comment uuid, p_revision integer, p_body_sha256 text) returns void language plpgsql as $$
begin
  update public.comment_block_texts_owed set body_sha256 = p_body_sha256
  where comment_id = p_comment and revision = p_revision and body_sha256 is distinct from p_body_sha256;
end;
$$;

create function mirror_carry_message(p_message uuid) returns void language plpgsql as $$
declare
  v_created timestamptz;
  r record;
begin
  if p_message is null or not public.mirror_armed() or exists (select from public.comments where id = p_message) then
    return;
  end if;
  select created_at into v_created from public.messages where id = p_message;
  if not found then
    return;
  end if;
  perform public.mirror_message_to_comment(p_message);
  for r in select attempt from public.message_deliveries where message_id = p_message order by attempt loop
    perform public.mirror_message_delivery_to_comment(p_message, r.attempt);
  end loop;
  perform public.mirror_message_block_state_to_comment(p_message);
  for r in select block_id from public.message_blocks where message_id = p_message order by block_id loop
    perform public.mirror_message_block_to_comment(p_message, r.block_id);
  end loop;
  for r in select block_id, to_kind, to_id, kind from public.message_block_refs where message_id = p_message loop
    perform public.mirror_message_block_ref_to_comment(p_message, r.block_id, r.to_kind, r.to_id, r.kind);
  end loop;
  for r in select edited_at, edited_by from public.post_body_history where message_id = p_message loop
    perform public.mirror_message_history_to_comment(p_message, r.edited_at, r.edited_by);
  end loop;
  for r in select login from public.user_agent_thread_dismissed where message_id = p_message loop
    perform public.mirror_message_dismissal_to_comment(p_message, r.login);
  end loop;
  perform public.mirror_message_send_key_to_comment(p_message);
  for r in select to_kind, to_id from public.refs where from_kind = 'message' and from_id = p_message::text loop
    perform public.mirror_message_ref_to_comment(p_message, r.to_kind, r.to_id);
  end loop;
  perform public.mirror_owed('block_grammar_owed', 'message', p_message);
  perform public.mirror_owed('refs_decisions_forms_owed', 'message', p_message);
  perform public.mirror_owed('refs_decisions_forms_seed_owed', 'message', p_message);
  perform public.mirror_owed('refs_forms_owed', 'message', p_message);
  perform public.mirror_owed('refs_grammar_owed', 'message', p_message);
  perform public.mirror_owed('refs_result_forms_owed', 'message', p_message);
  perform public.mirror_owed('refs_store_forms_owed', 'message', p_message);
  if v_created = pg_catalog.now() then
    return;
  end if;
  for r in select request_id from public.going_request_posts where message_id = p_message loop
    perform public.mirror_going_post(r.request_id, p_message, 'message');
  end loop;
  for r in select ask_id from public.ask_rewrites where question_message = p_message loop
    perform public.mirror_ask_rewrite(r.ask_id, 'message');
  end loop;
  for r in select event_id, role from public.outbox_role_undelivered_notes where message_id = p_message loop
    perform public.mirror_role_note(r.event_id, r.role, 'message');
  end loop;
  for r in select envelope_id, role from public.kept_delivery_expiries where post_kind = 'message' and post_id = p_message loop
    perform public.mirror_kept_expiry(r.envelope_id, r.role, 'message', p_message);
  end loop;
  for r in select login, idempotency_key from public.request_keys where recovery->>'message_id' = p_message::text loop
    perform public.mirror_request_key(r.login, r.idempotency_key);
  end loop;
  for r in select login, issue_key from public.user_issue_state where dismissed ? ('pinned_items:message:' || p_message) loop
    perform public.mirror_issue_pins(r.login, r.issue_key, '[]'::jsonb, pg_catalog.jsonb_build_array('pinned_items:message:' || p_message));
  end loop;
  for r in select text_key, answers from public.word_questions where answers = 'message:' || p_message loop
    perform public.mirror_word_question(r.text_key, r.answers);
  end loop;
end;
$$;

create function mirror_carry_comment(p_comment uuid) returns void language plpgsql as $$
declare
  r record;
begin
  if p_comment is null or exists (select from public.messages where id = p_comment)
     or not exists (select from public.comments where id = p_comment and moved) then
    return;
  end if;
  perform public.mirror_comment_to_message(p_comment);
  for r in select target, attempt from public.comment_deliveries where comment_id = p_comment
           order by post_attempt nulls last, target, attempt loop
    perform public.mirror_comment_delivery_to_message(p_comment, r.target, r.attempt);
  end loop;
  for r in select block_id from public.comment_blocks where comment_id = p_comment loop
    perform public.mirror_comment_block_to_message(p_comment, r.block_id);
  end loop;
  perform public.mirror_comment_block_state_to_message(p_comment);
  for r in select block_id, to_kind, to_id, kind from public.comment_block_refs where comment_id = p_comment loop
    perform public.mirror_comment_block_ref_to_message(p_comment, r.block_id, r.to_kind, r.to_id, r.kind);
  end loop;
  for r in select edited_at, edited_by from public.post_body_history where comment_id = p_comment loop
    perform public.mirror_comment_history_to_message(p_comment, r.edited_at, r.edited_by);
  end loop;
  for r in select login from public.user_agent_comment_thread_dismissed where comment_id = p_comment loop
    perform public.mirror_comment_dismissal_to_message(p_comment, r.login);
  end loop;
  perform public.mirror_comment_send_key_to_message(p_comment);
  for r in select to_kind, to_id from public.refs where from_kind = 'comment' and from_id = p_comment::text loop
    perform public.mirror_comment_ref_to_message(p_comment, r.to_kind, r.to_id);
  end loop;
  perform public.mirror_owed('block_grammar_owed', 'comment', p_comment);
  perform public.mirror_owed('refs_decisions_forms_owed', 'comment', p_comment);
  perform public.mirror_owed('refs_decisions_forms_seed_owed', 'comment', p_comment);
  perform public.mirror_owed('refs_forms_owed', 'comment', p_comment);
  perform public.mirror_owed('refs_grammar_owed', 'comment', p_comment);
  perform public.mirror_owed('refs_result_forms_owed', 'comment', p_comment);
  perform public.mirror_owed('refs_store_forms_owed', 'comment', p_comment);
end;
$$;

create function mirror_message_to_comment(p_message uuid) returns void language plpgsql as $$
declare
  m public.messages%rowtype;
  c public.comments%rowtype;
  v_head uuid;
  v_owner text;
  v_role text;
  v_answers uuid;
  v_session text;
begin
  if not public.mirror_armed() then
    return;
  end if;
  select * into m from public.messages where id = p_message;
  if not found then
    delete from public.comment_mentions where comment_id = p_message;
    delete from public.comments where id = p_message and moved;
    return;
  end if;
  perform public.mirror_carry_message(m.in_reply_to);
  v_head := public.mirror_thread_head(p_message);
  v_owner := public.mirror_message_owner(v_head);
  v_role := public.mirror_message_carried_role(v_head);
  m.replies_to_block := pg_catalog.regexp_replace(m.replies_to_block, '^message/', 'comment/');
  select * into c from public.comments where id = p_message;
  if not found then
    insert into public.comments (id, issue_key, author, body, created_at, answers, reply_to, direct_session_id, carried_role,
                                 broadcast_id, broadcast_position, replies_to_block, edited_at, deleted_at, deleted_by,
                                 replies_to_quote, replies_to_occurrence, moved, send_key_form, attempt_import_target,
                                 attempt_import_through)
    select m.id, m.issue_key, m.author, m.body, m.created_at, m.in_reply_to, nullif(v_head, m.id), v_owner, v_role,
           m.broadcast_id, m.broadcast_position, m.replies_to_block, m.edited_at, m.deleted_at, m.deleted_by,
           m.replies_to_quote, m.replies_to_occurrence, true, 'message', original.target,
           coalesce((select pg_catalog.max(d.attempt) from public.message_deliveries d where d.message_id = original.id), 0)
    from public.messages original where original.id = m.id
    on conflict (id) do nothing;
    select * into c from public.comments where id = p_message;
  end if;
  if c.direct_session_id is null and v_owner is not null and v_role is not null then
    perform public.mirror_move_owner(v_head, v_owner);
    c.direct_session_id := v_owner;
  end if;
  v_answers := case when c.answers is null and m.in_reply_to is not distinct from c.reply_to then null else m.in_reply_to end;
  v_session := case when m.issue_key is null then coalesce(c.direct_session_id, v_owner) end;
  update public.comments set
    issue_key = m.issue_key, author = m.author, body = m.body, created_at = m.created_at, answers = v_answers,
    reply_to = nullif(v_head, m.id), direct_session_id = v_session, carried_role = v_role,
    broadcast_id = m.broadcast_id, broadcast_position = m.broadcast_position, replies_to_block = m.replies_to_block,
    edited_at = m.edited_at, deleted_at = m.deleted_at, deleted_by = m.deleted_by,
    replies_to_quote = m.replies_to_quote, replies_to_occurrence = m.replies_to_occurrence
  where id = p_message
    and (issue_key, author, body, created_at, answers, reply_to, direct_session_id, carried_role, broadcast_id,
         broadcast_position, replies_to_block, edited_at, deleted_at, deleted_by, replies_to_quote, replies_to_occurrence)
    is distinct from
        (m.issue_key, m.author, m.body, m.created_at, v_answers, nullif(v_head, m.id), v_session,
         v_role, m.broadcast_id, m.broadcast_position, m.replies_to_block, m.edited_at, m.deleted_at, m.deleted_by,
         m.replies_to_quote, m.replies_to_occurrence);
  if c.issue_key is not null and m.issue_key is null then
    delete from public.search_items where kind = 'comment' and id = p_message::text;
  end if;
  if m.deleted_at is not null then
    update public.comment_block_texts set text = null where comment_id = p_message and text is not null;
    delete from public.comment_block_texts_owed where comment_id = p_message;
  end if;
  if m.deleted_at is not null or (c.issue_key is not null and m.issue_key is null) then
    delete from public.embeddings
    where kind = 'comment_block' and pg_catalog.split_part(id, '#', 1) = 'comment/' || p_message::text;
    delete from public.embedding_window_states where kind = 'comment_block' and owner_key = 'comment/' || p_message::text;
  end if;
  perform public.mirror_message_mention(p_message);
end;
$$;

create function mirror_comment_to_message(p_comment uuid) returns void language plpgsql as $$
declare
  c public.comments%rowtype;
  v_parent uuid;
begin
  select * into c from public.comments where id = p_comment;
  if not found then
    delete from public.messages where id = p_comment;
    return;
  end if;
  if not c.moved then
    return;
  end if;
  v_parent := coalesce(c.answers, c.reply_to);
  c.replies_to_block := pg_catalog.regexp_replace(c.replies_to_block, '^comment/', 'message/');
  perform public.mirror_carry_comment(v_parent);
  update public.messages set
    issue_key = c.issue_key, author = c.author, body = c.body, created_at = c.created_at, in_reply_to = v_parent,
    broadcast_id = c.broadcast_id, broadcast_position = c.broadcast_position, replies_to_block = c.replies_to_block,
    edited_at = c.edited_at, deleted_at = c.deleted_at, deleted_by = c.deleted_by,
    replies_to_quote = c.replies_to_quote, replies_to_occurrence = c.replies_to_occurrence
  where id = p_comment
    and (issue_key, author, body, created_at, in_reply_to, broadcast_id, broadcast_position, replies_to_block,
         edited_at, deleted_at, deleted_by, replies_to_quote, replies_to_occurrence)
    is distinct from
        (c.issue_key, c.author, c.body, c.created_at, v_parent, c.broadcast_id, c.broadcast_position, c.replies_to_block,
         c.edited_at, c.deleted_at, c.deleted_by, c.replies_to_quote, c.replies_to_occurrence);
  if not found and not exists (select from public.messages where id = p_comment) then
    insert into public.messages (id, issue_key, author, body, created_at, in_reply_to, target, broadcast_id, broadcast_position,
                                 replies_to_block, edited_at, deleted_at, deleted_by, replies_to_quote, replies_to_occurrence)
    values (c.id, c.issue_key, c.author, c.body, c.created_at, v_parent, public.mirror_comment_target(c.id), c.broadcast_id,
            c.broadcast_position, c.replies_to_block, c.edited_at, c.deleted_at, c.deleted_by, c.replies_to_quote,
            c.replies_to_occurrence);
    perform pg_catalog.set_config('dispatch.carried_inserted',
      (coalesce(nullif(pg_catalog.current_setting('dispatch.carried_inserted', true), ''), '[]')::jsonb || pg_catalog.to_jsonb(p_comment::text))::text, true);
  end if;
  if c.deleted_at is not null then
    delete from public.embeddings
    where kind = 'message_block' and pg_catalog.split_part(id, '#', 1) = 'message/' || p_comment::text;
    delete from public.embedding_window_states where kind = 'message_block' and owner_key = 'message/' || p_comment::text;
  end if;
end;
$$;

create function mirror_message_mention(p_message uuid) returns void language plpgsql as $$
declare
  v_target text;
  v_delivery text;
begin
  select m.target, (
    select d.delivery from public.message_deliveries d
    where d.message_id = m.id
      and (d.comment_target = m.target
        or (d.comment_target is null and d.comment_attempt is null
          and c.attempt_import_target = m.target and d.attempt <= c.attempt_import_through))
    order by d.attempt limit 1)
  into v_target, v_delivery
  from public.messages m join public.comments c on c.id = m.id where m.id = p_message;
  if v_target is null or v_delivery is null then
    return;
  end if;
  insert into public.comment_mentions (comment_id, target, delivery, resolved_session_id)
  values (p_message, v_target, v_delivery, case when v_target like 'session:%' then substring(v_target from 9) end)
  on conflict (comment_id, target) do update
    set delivery = excluded.delivery,
        resolved_session_id = coalesce(excluded.resolved_session_id, comment_mentions.resolved_session_id)
    where (comment_mentions.delivery, comment_mentions.resolved_session_id)
          is distinct from (excluded.delivery, coalesce(excluded.resolved_session_id, comment_mentions.resolved_session_id));
end;
$$;

create function mirror_comment_mentions_to_message(p_comment uuid) returns void language plpgsql as $$
declare
  c public.comments%rowtype;
  v_target text;
begin
  select * into c from public.comments where id = p_comment;
  if not found or not c.moved or c.issue_key is null then
    return;
  end if;
  if not public.mirror_carried_inserted(p_comment)
     and not exists (select from public.events e where (e.payload->>'id') = p_comment::text and e.type = 'comment.created') then
    return;
  end if;
  perform public.mirror_carry_comment(p_comment);
  v_target := public.mirror_comment_target(p_comment);
  update public.messages set target = v_target where id = p_comment and target is distinct from v_target;
end;
$$;

create function mirror_message_delivery_to_comment(p_message uuid, p_attempt integer) returns void language plpgsql as $$
declare
  d public.message_deliveries%rowtype;
  m public.messages%rowtype;
  v_head uuid;
  v_owner text;
  v_sources text;
begin
  if not public.mirror_armed() then
    return;
  end if;
  select * into d from public.message_deliveries where message_id = p_message and attempt = p_attempt;
  if not found then
    return;
  end if;
  perform public.mirror_carry_message(p_message);
  select * into d from public.message_deliveries where message_id = p_message and attempt = p_attempt;
  if not found then
    return;
  end if;
  if d.comment_target is null or d.comment_attempt is null then
    perform public.import_post_attempt(p_message, p_attempt);
    select * into d from public.message_deliveries where message_id = p_message and attempt = p_attempt;
    if not found then
      return;
    end if;
  end if;
  if exists (
    select from public.comment_deliveries c where c.comment_id = p_message
      and ((c.target = d.comment_target and c.attempt = d.comment_attempt
            and c.post_attempt is not null and c.post_attempt <> d.attempt)
        or (c.post_attempt = d.attempt and (c.target, c.attempt) is distinct from (d.comment_target, d.comment_attempt)))
  ) then
    raise exception 'message witness conflicts with its comment alias' using errcode = '23514';
  end if;
  perform public.mirror_carry_message(d.reply_id);
  v_sources := coalesce(pg_catalog.current_setting('dispatch.post_attempt_sources', true), '');
  perform pg_catalog.set_config('dispatch.post_attempt_sources',
    (coalesce(nullif(v_sources, ''), '{}')::jsonb || pg_catalog.jsonb_build_object(p_message::text,
      pg_catalog.jsonb_build_object('target', d.comment_target, 'post_attempt', d.attempt,
        'comment_attempt', d.comment_attempt)))::text, true);
  insert into public.comment_deliveries as c (
    comment_id, target, attempt, post_attempt, delivery, session_id, envelope_id, state, error, reply_id,
    created_at, claimed_at, duplicate, requested_by, accepted_at, accepted_as, urgency, connected_only,
    withdrawn_at, command_outcome, command_outcome_at, queues_unknown_session)
  values (
    p_message, d.comment_target, d.comment_attempt, d.attempt, d.delivery, nullif(d.session_id, ''), d.envelope_id,
    d.state, d.error, d.reply_id, d.created_at, d.claimed_at, d.duplicate, d.requested_by, d.accepted_at,
    d.accepted_as, d.urgency, d.connected_only, d.withdrawn_at, d.command_outcome, d.command_outcome_at, true)
  on conflict (comment_id, target, attempt) do update set
    post_attempt = excluded.post_attempt, delivery = excluded.delivery, session_id = excluded.session_id,
    envelope_id = excluded.envelope_id, state = excluded.state, error = excluded.error, reply_id = excluded.reply_id,
    created_at = excluded.created_at, claimed_at = excluded.claimed_at, duplicate = excluded.duplicate,
    requested_by = excluded.requested_by, accepted_at = excluded.accepted_at, accepted_as = excluded.accepted_as,
    urgency = excluded.urgency, connected_only = excluded.connected_only, withdrawn_at = excluded.withdrawn_at,
    command_outcome = excluded.command_outcome, command_outcome_at = excluded.command_outcome_at
  where (c.post_attempt, c.delivery, c.session_id, c.envelope_id, c.state, c.error, c.reply_id, c.created_at,
         c.claimed_at, c.duplicate, c.requested_by, c.accepted_at, c.accepted_as, c.urgency, c.connected_only,
         c.withdrawn_at, c.command_outcome, c.command_outcome_at)
    is distinct from
        (excluded.post_attempt, excluded.delivery, excluded.session_id, excluded.envelope_id, excluded.state,
         excluded.error, excluded.reply_id, excluded.created_at, excluded.claimed_at, excluded.duplicate,
         excluded.requested_by, excluded.accepted_at, excluded.accepted_as, excluded.urgency, excluded.connected_only,
         excluded.withdrawn_at, excluded.command_outcome, excluded.command_outcome_at);
  perform pg_catalog.set_config('dispatch.post_attempt_sources', v_sources, true);
  if d.accepted_at is not null then
    insert into public.comment_acceptances (comment_id) values (p_message) on conflict (comment_id) do nothing;
  end if;
  perform public.mirror_message_mention(p_message);
  select * into m from public.messages where id = p_message;
  if m.issue_key is null
     and coalesce((select c.attempt_import_target from public.comments c where c.id = p_message), m.target) like 'role:%'
     and d.session_id <> '' then
    v_head := public.mirror_thread_head(p_message);
    v_owner := public.mirror_message_owner(v_head);
    if v_owner is not null then
      perform public.mirror_move_owner(v_head, v_owner);
    end if;
  end if;
end;
$$;

create function mirror_comment_delivery_to_message(p_comment uuid, p_target text, p_attempt integer) returns void language plpgsql as $$
declare
  c public.comments%rowtype;
  d public.comment_deliveries%rowtype;
  v_reply uuid;
begin
  select * into c from public.comments where id = p_comment;
  if not found or not c.moved then
    return;
  end if;
  select * into d from public.comment_deliveries where comment_id = p_comment and target = p_target and attempt = p_attempt;
  if not found then
    return;
  end if;
  if d.post_attempt is null then
    if c.attempt_import_target is distinct from d.target or d.attempt <= 0 or d.attempt > c.attempt_import_through then
      raise exception 'a moved attempt requires its assigned legacy alias' using errcode = '23514';
    end if;
    perform public.import_post_attempt(p_comment, p_attempt);
    select * into d from public.comment_deliveries where comment_id = p_comment and target = p_target and attempt = p_attempt;
  end if;
  perform public.mirror_carry_comment(p_comment);
  if exists (
    select from public.message_deliveries m where m.message_id = p_comment and m.attempt = d.post_attempt
      and m.comment_target is not null
      and (m.comment_target, m.comment_attempt) is distinct from (d.target, d.attempt)
  ) then
    raise exception 'comment alias conflicts with its message witness' using errcode = '23514';
  end if;
  perform public.mirror_carry_comment(d.reply_id);
  if exists (select from public.messages where id = d.reply_id) then
    v_reply := d.reply_id;
  end if;
  insert into public.message_deliveries as m (
    message_id, attempt, comment_target, comment_attempt, delivery, session_id, envelope_id, state, error, reply_id,
    created_at, claimed_at, duplicate, requested_by, accepted_at, accepted_as, urgency, connected_only,
    withdrawn_at, command_outcome, command_outcome_at)
  values (
    p_comment, d.post_attempt, d.target, d.attempt, d.delivery, coalesce(d.session_id, ''), d.envelope_id, d.state,
    d.error, v_reply, d.created_at, d.claimed_at, d.duplicate, d.requested_by, d.accepted_at, d.accepted_as,
    d.urgency, d.connected_only, d.withdrawn_at, d.command_outcome, d.command_outcome_at)
  on conflict (message_id, attempt) do update set
    comment_target = excluded.comment_target, comment_attempt = excluded.comment_attempt,
    delivery = excluded.delivery, session_id = excluded.session_id, envelope_id = excluded.envelope_id,
    state = excluded.state, error = excluded.error, reply_id = excluded.reply_id, created_at = excluded.created_at,
    claimed_at = excluded.claimed_at, duplicate = excluded.duplicate, requested_by = excluded.requested_by,
    accepted_at = excluded.accepted_at, accepted_as = excluded.accepted_as, urgency = excluded.urgency,
    connected_only = excluded.connected_only, withdrawn_at = excluded.withdrawn_at,
    command_outcome = excluded.command_outcome, command_outcome_at = excluded.command_outcome_at
  where (m.comment_target, m.comment_attempt, m.delivery, m.session_id, m.envelope_id, m.state, m.error, m.reply_id,
         m.created_at, m.claimed_at, m.duplicate, m.requested_by, m.accepted_at, m.accepted_as, m.urgency,
         m.connected_only, m.withdrawn_at, m.command_outcome, m.command_outcome_at)
    is distinct from
        (excluded.comment_target, excluded.comment_attempt, excluded.delivery, excluded.session_id, excluded.envelope_id,
         excluded.state, excluded.error, excluded.reply_id, excluded.created_at, excluded.claimed_at, excluded.duplicate,
         excluded.requested_by, excluded.accepted_at, excluded.accepted_as, excluded.urgency, excluded.connected_only,
         excluded.withdrawn_at, excluded.command_outcome, excluded.command_outcome_at);
end;
$$;

create function mirror_message_block_to_comment(p_message uuid, p_block text) returns void language plpgsql as $$
declare
  b public.message_blocks%rowtype;
  cb public.comment_blocks%rowtype;
  v_text boolean;
  v_revision integer;
  v_number integer;
begin
  if not public.mirror_armed() then
    return;
  end if;
  perform public.mirror_carry_message(p_message);
  select * into b from public.message_blocks where message_id = p_message and block_id = p_block;
  if not found then
    delete from public.comment_blocks where comment_id = p_message and block_id = p_block;
    return;
  end if;
  select * into cb from public.comment_blocks where comment_id = p_message and block_id = p_block;
  if found and (cb.node_id, cb.position, cb.type, cb.text_sha256, cb.excerpt, cb.created_at, cb.made_at, cb.changed_at, cb.removed_at)
     is not distinct from
     (pg_catalog.regexp_replace(b.node_id, '^message/', 'comment/'), b.position, b.type, b.text_sha256, b.excerpt, b.created_at, b.made_at,
      b.changed_at, b.removed_at) then
    return;
  end if;
  v_text := cb.comment_id is null or cb.text_sha256 is distinct from b.text_sha256
            or (cb.removed_at is null) is distinct from (b.removed_at is null);
  v_revision := public.mirror_carried_revision(p_message, v_text or cb.position is distinct from b.position or cb.type is distinct from b.type);
  if cb.comment_id is null then
    insert into public.comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, created_at, made_at,
                                       changed_revision, changed_at, removed_at)
    values (p_message, p_block, pg_catalog.regexp_replace(b.node_id, '^message/', 'comment/'), b.position, b.type, b.text_sha256,
            b.excerpt, b.created_at, b.made_at, v_revision, b.changed_at, b.removed_at)
    on conflict (comment_id, block_id) do nothing;
  else
    update public.comment_blocks set
      node_id = pg_catalog.regexp_replace(b.node_id, '^message/', 'comment/'), position = b.position, type = b.type,
      text_sha256 = b.text_sha256, excerpt = b.excerpt, created_at = b.created_at, made_at = b.made_at,
      changed_at = b.changed_at, removed_at = b.removed_at,
      changed_revision = case when v_text and b.removed_at is null then v_revision else changed_revision end
    where comment_id = p_message and block_id = p_block;
  end if;
  if v_text then
    perform public.mirror_note_block_text(p_message, v_revision, p_block, case when b.removed_at is null then b.text_sha256 end);
  end if;
  v_number := coalesce(substring(p_block from '^b([0-9]+)$')::integer, 0);
  update public.comment_block_state set revision = greatest(revision, coalesce(v_revision, 0)), next_block = greatest(next_block, v_number + 1)
  where comment_id = p_message and (revision < coalesce(v_revision, 0) or next_block < v_number + 1);
  if not found and not exists (select from public.comment_block_state where comment_id = p_message) then
    insert into public.comment_block_state (comment_id, revision, next_block) values (p_message, coalesce(v_revision, 0), v_number + 1)
    on conflict (comment_id) do nothing;
  end if;
end;
$$;

create function mirror_comment_block_to_message(p_comment uuid, p_block text) returns void language plpgsql as $$
declare
  b public.comment_blocks%rowtype;
  v_moved boolean;
begin
  select moved into v_moved from public.comments where id = p_comment;
  if v_moved is false then
    return;
  end if;
  perform public.mirror_carry_comment(p_comment);
  select * into b from public.comment_blocks where comment_id = p_comment and block_id = p_block;
  if not found then
    delete from public.message_blocks where message_id = p_comment and block_id = p_block;
    return;
  end if;
  update public.message_blocks set
    node_id = pg_catalog.regexp_replace(b.node_id, '^comment/', 'message/'), position = b.position, type = b.type,
    text_sha256 = b.text_sha256, excerpt = b.excerpt, created_at = b.created_at, made_at = coalesce(b.made_at, b.changed_at),
    changed_at = b.changed_at, removed_at = b.removed_at
  where message_id = p_comment and block_id = p_block
    and (node_id, position, type, text_sha256, excerpt, created_at, made_at, changed_at, removed_at)
    is distinct from
        (pg_catalog.regexp_replace(b.node_id, '^comment/', 'message/'), b.position, b.type, b.text_sha256, b.excerpt, b.created_at,
         coalesce(b.made_at, b.changed_at), b.changed_at, b.removed_at);
  if not found then
    insert into public.message_blocks (message_id, block_id, node_id, position, type, text_sha256, excerpt, created_at, made_at,
                                       changed_at, removed_at)
    values (p_comment, p_block, pg_catalog.regexp_replace(b.node_id, '^comment/', 'message/'), b.position, b.type, b.text_sha256,
            b.excerpt, b.created_at, coalesce(b.made_at, b.changed_at), b.changed_at, b.removed_at)
    on conflict (message_id, block_id) do nothing;
  end if;
end;
$$;

create function mirror_message_block_state_to_comment(p_message uuid) returns void language plpgsql as $$
declare
  s public.message_block_state%rowtype;
  cs public.comment_block_state%rowtype;
  v_revision integer;
  v_next integer;
  v_windowed boolean;
begin
  if not public.mirror_armed() then
    return;
  end if;
  perform public.mirror_carry_message(p_message);
  select * into s from public.message_block_state where message_id = p_message;
  if not found then
    delete from public.comment_block_state where comment_id = p_message;
    return;
  end if;
  select * into cs from public.comment_block_state where comment_id = p_message;
  v_revision := public.mirror_carried_revision(p_message,
    s.body_sha256 is not null and (cs.comment_id is null or cs.body_sha256 is distinct from s.body_sha256 or cs.revision = 0));
  select greatest(coalesce(cs.next_block, 1), coalesce(pg_catalog.max(substring(block_id from '^b([0-9]+)$')::integer), 0) + 1)
  into v_next from public.comment_blocks where comment_id = p_message;
  select deleted_at is null and issue_key is not null into v_windowed from public.comments where id = p_message;
  update public.comment_block_state set
    revision = coalesce(v_revision, revision), body_sha256 = s.body_sha256, owed_at = s.owed_at,
    windows_owed_at = case
      when not v_windowed then null
      when v_revision is not null then coalesce(windows_owed_at, pg_catalog.now())
      else windows_owed_at
    end,
    next_block = greatest(next_block, v_next)
  where comment_id = p_message
    and ((revision, body_sha256, owed_at, next_block)
         is distinct from (coalesce(v_revision, revision), s.body_sha256, s.owed_at, greatest(next_block, v_next))
         or (not v_windowed and windows_owed_at is not null)
         or (v_windowed and v_revision is not null and windows_owed_at is null));
  if not found and not exists (select from public.comment_block_state where comment_id = p_message) then
    insert into public.comment_block_state (comment_id, revision, body_sha256, owed_at, windows_owed_at, next_block)
    values (p_message, coalesce(v_revision, 0), s.body_sha256, s.owed_at,
            case when v_windowed then pg_catalog.now() end, v_next)
    on conflict (comment_id) do nothing;
  end if;
  if v_revision is not null and s.body_sha256 is not null then
    perform public.mirror_note_revision_body(p_message, v_revision, s.body_sha256);
  end if;
end;
$$;

create function mirror_comment_block_state_to_message(p_comment uuid) returns void language plpgsql as $$
declare
  s public.comment_block_state%rowtype;
  v_moved boolean;
  v_windowed boolean;
begin
  select moved, deleted_at is null and issue_key is not null into v_moved, v_windowed from public.comments where id = p_comment;
  if v_moved is false then
    return;
  end if;
  perform public.mirror_carry_comment(p_comment);
  select * into s from public.comment_block_state where comment_id = p_comment;
  if not found then
    delete from public.message_block_state where message_id = p_comment;
    return;
  end if;
  update public.message_block_state set
    body_sha256 = s.body_sha256, owed_at = s.owed_at,
    windows_owed_at = case
      when not v_windowed then null
      when body_sha256 is distinct from s.body_sha256 then coalesce(windows_owed_at, pg_catalog.now())
      else windows_owed_at
    end
  where message_id = p_comment
    and ((body_sha256, owed_at) is distinct from (s.body_sha256, s.owed_at)
         or (not v_windowed and windows_owed_at is not null));
  if not found then
    insert into public.message_block_state (message_id, body_sha256, owed_at, windows_owed_at)
    values (p_comment, s.body_sha256, s.owed_at, case when v_windowed then pg_catalog.now() end)
    on conflict (message_id) do nothing;
  end if;
end;
$$;

create function mirror_message_block_ref_to_comment(p_message uuid, p_block text, p_to_kind text, p_to_id text, p_kind text)
returns void language plpgsql as $$
declare
  r public.message_block_refs%rowtype;
begin
  -- The base's index of a message with no issue records no reference (refs/item_blocks.go), and
  -- would delete one it found, so a post with no issue has its references on the comment side
  -- alone, as its reference queues are.
  if not public.mirror_armed() or not exists (select from public.messages where id = p_message and issue_key is not null) then
    return;
  end if;
  perform public.mirror_carry_message(p_message);
  select * into r from public.message_block_refs
  where message_id = p_message and block_id = p_block and to_kind = p_to_kind and to_id = p_to_id and kind = p_kind;
  if not found then
    delete from public.comment_block_refs
    where comment_id = p_message and block_id = p_block and to_kind = p_to_kind and to_id = p_to_id and kind = p_kind;
    return;
  end if;
  update public.comment_block_refs set
    from_node = pg_catalog.regexp_replace(r.from_node, '^message/', 'comment/'), created_at = r.created_at, source_seq = r.source_seq
  where comment_id = p_message and block_id = p_block and to_kind = p_to_kind and to_id = p_to_id and kind = p_kind
    and (from_node, created_at, source_seq)
    is distinct from (pg_catalog.regexp_replace(r.from_node, '^message/', 'comment/'), r.created_at, r.source_seq);
  if not found then
    insert into public.comment_block_refs (comment_id, block_id, from_node, to_kind, to_id, kind, created_at, source_seq)
    values (p_message, p_block, pg_catalog.regexp_replace(r.from_node, '^message/', 'comment/'), p_to_kind, p_to_id, p_kind,
            r.created_at, r.source_seq)
    on conflict (comment_id, block_id, to_kind, to_id, kind) do nothing;
  end if;
end;
$$;

create function mirror_comment_block_ref_to_message(p_comment uuid, p_block text, p_to_kind text, p_to_id text, p_kind text)
returns void language plpgsql as $$
declare
  r public.comment_block_refs%rowtype;
  v_moved boolean;
begin
  select moved into v_moved from public.comments where id = p_comment;
  if v_moved is false or exists (select from public.comments where id = p_comment and issue_key is null) then
    return;
  end if;
  perform public.mirror_carry_comment(p_comment);
  select * into r from public.comment_block_refs
  where comment_id = p_comment and block_id = p_block and to_kind = p_to_kind and to_id = p_to_id and kind = p_kind;
  if not found then
    delete from public.message_block_refs
    where message_id = p_comment and block_id = p_block and to_kind = p_to_kind and to_id = p_to_id and kind = p_kind;
    return;
  end if;
  update public.message_block_refs set
    from_node = pg_catalog.regexp_replace(r.from_node, '^comment/', 'message/'), created_at = r.created_at, source_seq = r.source_seq
  where message_id = p_comment and block_id = p_block and to_kind = p_to_kind and to_id = p_to_id and kind = p_kind
    and (from_node, created_at, source_seq)
    is distinct from (pg_catalog.regexp_replace(r.from_node, '^comment/', 'message/'), r.created_at, r.source_seq);
  if not found then
    insert into public.message_block_refs (message_id, block_id, from_node, to_kind, to_id, kind, created_at, source_seq)
    values (p_comment, p_block, pg_catalog.regexp_replace(r.from_node, '^comment/', 'message/'), p_to_kind, p_to_id, p_kind,
            r.created_at, r.source_seq)
    on conflict (message_id, block_id, to_kind, to_id, kind) do nothing;
  end if;
end;
$$;

create function mirror_message_history_to_comment(p_message uuid, p_edited_at timestamptz, p_edited_by jsonb)
returns void language plpgsql as $$
declare
  v_body text;
begin
  if not public.mirror_armed() then
    return;
  end if;
  perform public.mirror_carry_message(p_message);
  select body into v_body from public.post_body_history
  where message_id = p_message and edited_at = p_edited_at and edited_by = p_edited_by order by id limit 1;
  if not found then
    delete from public.post_body_history where comment_id = p_message and edited_at = p_edited_at and edited_by = p_edited_by;
    return;
  end if;
  update public.post_body_history set body = v_body
  where comment_id = p_message and edited_at = p_edited_at and edited_by = p_edited_by and body is distinct from v_body;
  if not found and not exists (select from public.post_body_history
                               where comment_id = p_message and edited_at = p_edited_at and edited_by = p_edited_by) then
    insert into public.post_body_history (comment_id, body, edited_by, edited_at) values (p_message, v_body, p_edited_by, p_edited_at);
  end if;
end;
$$;

create function mirror_comment_history_to_message(p_comment uuid, p_edited_at timestamptz, p_edited_by jsonb)
returns void language plpgsql as $$
declare
  v_body text;
  v_moved boolean;
begin
  select moved into v_moved from public.comments where id = p_comment;
  if v_moved is false then
    return;
  end if;
  perform public.mirror_carry_comment(p_comment);
  select body into v_body from public.post_body_history
  where comment_id = p_comment and edited_at = p_edited_at and edited_by = p_edited_by order by id limit 1;
  if not found then
    delete from public.post_body_history where message_id = p_comment and edited_at = p_edited_at and edited_by = p_edited_by;
    return;
  end if;
  update public.post_body_history set body = v_body
  where message_id = p_comment and edited_at = p_edited_at and edited_by = p_edited_by and body is distinct from v_body;
  if not found and not exists (select from public.post_body_history
                               where message_id = p_comment and edited_at = p_edited_at and edited_by = p_edited_by) then
    insert into public.post_body_history (message_id, body, edited_by, edited_at) values (p_comment, v_body, p_edited_by, p_edited_at);
  end if;
end;
$$;

create function mirror_going_post(p_request uuid, p_post uuid, p_from text) returns void language plpgsql as $$
begin
  if p_from = 'message' and not public.mirror_armed() then
    return;
  end if;
  if p_from = 'message' then
    perform public.mirror_carry_message(p_post);
    if exists (select from public.going_request_posts where request_id = p_request and message_id = p_post) then
      insert into public.going_request_posts (request_id, comment_id)
      select p_request, p_post
      where not exists (select from public.going_request_posts where request_id = p_request and comment_id = p_post);
    else
      delete from public.going_request_posts where request_id = p_request and comment_id = p_post;
    end if;
  elsif not exists (select from public.comments where id = p_post and not moved) then
    perform public.mirror_carry_comment(p_post);
    if exists (select from public.going_request_posts where request_id = p_request and comment_id = p_post) then
      insert into public.going_request_posts (request_id, message_id)
      select p_request, p_post
      where exists (select from public.messages where id = p_post)
        and not exists (select from public.going_request_posts where request_id = p_request and message_id = p_post);
    else
      delete from public.going_request_posts where request_id = p_request and message_id = p_post;
    end if;
  end if;
end;
$$;

create function mirror_message_dismissal_to_comment(p_message uuid, p_login text) returns void language plpgsql as $$
declare
  v_at timestamptz;
begin
  if not public.mirror_armed() then
    return;
  end if;
  perform public.mirror_carry_message(p_message);
  select dismissed_at into v_at from public.user_agent_thread_dismissed where message_id = p_message and login = p_login;
  if not found then
    delete from public.user_agent_comment_thread_dismissed where comment_id = p_message and login = p_login;
    return;
  end if;
  insert into public.user_agent_comment_thread_dismissed (comment_id, login, dismissed_at) values (p_message, p_login, v_at)
  on conflict (comment_id, login) do update set dismissed_at = excluded.dismissed_at
    where user_agent_comment_thread_dismissed.dismissed_at is distinct from excluded.dismissed_at;
end;
$$;

create function mirror_comment_dismissal_to_message(p_comment uuid, p_login text) returns void language plpgsql as $$
declare
  v_at timestamptz;
begin
  if exists (select from public.comments where id = p_comment and not moved) then
    return;
  end if;
  perform public.mirror_carry_comment(p_comment);
  select dismissed_at into v_at from public.user_agent_comment_thread_dismissed where comment_id = p_comment and login = p_login;
  if not found then
    delete from public.user_agent_thread_dismissed where message_id = p_comment and login = p_login;
    return;
  end if;
  if exists (select from public.messages where id = p_comment) then
    insert into public.user_agent_thread_dismissed (message_id, login, dismissed_at) values (p_comment, p_login, v_at)
    on conflict (message_id, login) do update set dismissed_at = excluded.dismissed_at
      where user_agent_thread_dismissed.dismissed_at is distinct from excluded.dismissed_at;
  end if;
end;
$$;

create function mirror_message_send_key_to_comment(p_message uuid) returns void language plpgsql as $$
declare
  v_key text;
begin
  if not public.mirror_armed() then
    return;
  end if;
  perform public.mirror_carry_message(p_message);
  select send_request_key into v_key from public.message_send_request_keys where message_id = p_message;
  if not found then
    delete from public.comment_send_request_keys where comment_id = p_message;
    return;
  end if;
  -- message_send_request_keys holds no foreign key to messages, so a key can name a message that
  -- is not stored, whose comment the twin's foreign key would refuse.
  if not exists (select from public.comments where id = p_message) then
    return;
  end if;
  insert into public.comment_send_request_keys (comment_id, send_request_key) values (p_message, v_key)
  on conflict (comment_id) do update set send_request_key = excluded.send_request_key
    where comment_send_request_keys.send_request_key is distinct from excluded.send_request_key;
end;
$$;

create function mirror_comment_send_key_to_message(p_comment uuid) returns void language plpgsql as $$
declare
  v_key text;
begin
  if exists (select from public.comments where id = p_comment and not moved) then
    return;
  end if;
  perform public.mirror_carry_comment(p_comment);
  select send_request_key into v_key from public.comment_send_request_keys where comment_id = p_comment;
  if not found then
    delete from public.message_send_request_keys where message_id = p_comment;
    return;
  end if;
  if exists (select from public.messages where id = p_comment) then
    insert into public.message_send_request_keys (message_id, send_request_key) values (p_comment, v_key)
    on conflict (message_id) do update set send_request_key = excluded.send_request_key
      where message_send_request_keys.send_request_key is distinct from excluded.send_request_key;
  end if;
end;
$$;

create function mirror_ask_rewrite(p_ask uuid, p_from text) returns void language plpgsql as $$
declare
  a public.ask_rewrites%rowtype;
begin
  if p_from = 'message' and not public.mirror_armed() then
    return;
  end if;
  select * into a from public.ask_rewrites where ask_id = p_ask;
  if not found then
    return;
  end if;
  if p_from = 'message' then
    perform public.mirror_carry_message(a.question_message);
    update public.ask_rewrites set question_comment = question_message
    where ask_id = p_ask and question_comment is distinct from question_message;
  elsif a.question_comment is not null and exists (select from public.comments where id = a.question_comment and moved) then
    perform public.mirror_carry_comment(a.question_comment);
    update public.ask_rewrites set question_message = question_comment
    where ask_id = p_ask and question_message is distinct from question_comment;
  end if;
end;
$$;

create function mirror_role_note(p_event bigint, p_role text, p_from text) returns void language plpgsql as $$
declare
  n public.outbox_role_undelivered_notes%rowtype;
begin
  if p_from = 'message' and not public.mirror_armed() then
    return;
  end if;
  select * into n from public.outbox_role_undelivered_notes where event_id = p_event and role = p_role;
  if not found then
    return;
  end if;
  if p_from = 'message' then
    perform public.mirror_carry_message(n.message_id);
    update public.outbox_role_undelivered_notes set comment_id = message_id
    where event_id = p_event and role = p_role and comment_id is distinct from message_id;
  elsif n.comment_id is not null and exists (select from public.comments where id = n.comment_id and moved) then
    perform public.mirror_carry_comment(n.comment_id);
    update public.outbox_role_undelivered_notes set message_id = comment_id
    where event_id = p_event and role = p_role and message_id is distinct from comment_id;
  end if;
end;
$$;

create function mirror_kept_expiry(p_envelope text, p_role text, p_kind text, p_post uuid) returns void language plpgsql as $$
declare
  v_twin text := case p_kind when 'message' then 'comment' else 'message' end;
begin
  if p_kind = 'message' and not public.mirror_armed() then
    return;
  end if;
  if p_kind = 'message' then
    perform public.mirror_carry_message(p_post);
    if not exists (select from public.comments where id = p_post) then
      return;
    end if;
  elsif exists (select from public.comments where id = p_post and not moved) then
    return;
  else
    perform public.mirror_carry_comment(p_post);
    if not exists (select from public.messages where id = p_post) then
      return;
    end if;
  end if;
  insert into public.kept_delivery_expiries (envelope_id, role, post_kind, post_id, forward_unconfirmed, recorded_at)
  select envelope_id, role, v_twin, post_id, forward_unconfirmed, recorded_at from public.kept_delivery_expiries
  where envelope_id = p_envelope and role = p_role and post_kind = p_kind and post_id = p_post
  on conflict (envelope_id, role, post_kind, post_id) do update
    set forward_unconfirmed = excluded.forward_unconfirmed, recorded_at = excluded.recorded_at
    where (kept_delivery_expiries.forward_unconfirmed, kept_delivery_expiries.recorded_at)
          is distinct from (excluded.forward_unconfirmed, excluded.recorded_at);
end;
$$;

create function mirror_request_key(p_login text, p_key text) returns void language plpgsql as $$
declare
  v_recovery jsonb;
begin
  if not public.mirror_armed() then
    return;
  end if;
  select recovery into v_recovery from public.request_keys where login = p_login and idempotency_key = p_key;
  if not coalesce(v_recovery ? 'message_id', false)
     or (v_recovery->>'comment_id') is not distinct from (v_recovery->>'message_id') then
    return;
  end if;
  if (v_recovery->>'message_id') ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then
    perform public.mirror_carry_message((v_recovery->>'message_id')::uuid);
  end if;
  update public.request_keys set recovery = recovery || pg_catalog.jsonb_build_object('comment_id', recovery->'message_id')
  where login = p_login and idempotency_key = p_key;
end;
$$;

create function mirror_message_ref_to_comment(p_message uuid, p_to_kind text, p_to_id text) returns void language plpgsql as $$
declare
  r public.refs%rowtype;
begin
  if not public.mirror_armed() or not exists (select from public.messages where id = p_message and issue_key is not null) then
    return;
  end if;
  perform public.mirror_carry_message(p_message);
  select * into r from public.refs where from_kind = 'message' and from_id = p_message::text and to_kind = p_to_kind and to_id = p_to_id;
  if not found then
    delete from public.refs where from_kind = 'comment' and from_id = p_message::text and to_kind = p_to_kind and to_id = p_to_id;
    return;
  end if;
  update public.refs set kind = r.kind, created_at = r.created_at, source_seq = r.source_seq, excerpt_block_id = r.excerpt_block_id,
                         excerpt_text = r.excerpt_text, excerpt_version = r.excerpt_version
  where from_kind = 'comment' and from_id = p_message::text and to_kind = p_to_kind and to_id = p_to_id
    and (kind, created_at, source_seq, excerpt_block_id, excerpt_text, excerpt_version)
    is distinct from (r.kind, r.created_at, r.source_seq, r.excerpt_block_id, r.excerpt_text, r.excerpt_version);
  if not found then
    insert into public.refs (from_kind, from_id, to_kind, to_id, kind, created_at, source_seq, excerpt_block_id, excerpt_text, excerpt_version)
    values ('comment', p_message::text, p_to_kind, p_to_id, r.kind, r.created_at, r.source_seq, r.excerpt_block_id,
            r.excerpt_text, r.excerpt_version)
    on conflict (from_kind, from_id, to_kind, to_id) do nothing;
  end if;
end;
$$;

create function mirror_comment_ref_to_message(p_comment uuid, p_to_kind text, p_to_id text) returns void language plpgsql as $$
declare
  r public.refs%rowtype;
begin
  if exists (select from public.comments where id = p_comment and (not moved or issue_key is null)) then
    return;
  end if;
  perform public.mirror_carry_comment(p_comment);
  select * into r from public.refs where from_kind = 'comment' and from_id = p_comment::text and to_kind = p_to_kind and to_id = p_to_id;
  if not found then
    delete from public.refs where from_kind = 'message' and from_id = p_comment::text and to_kind = p_to_kind and to_id = p_to_id;
    return;
  end if;
  if not exists (select from public.messages where id = p_comment) then
    return;
  end if;
  update public.refs set kind = r.kind, created_at = r.created_at, source_seq = r.source_seq, excerpt_block_id = r.excerpt_block_id,
                         excerpt_text = r.excerpt_text, excerpt_version = r.excerpt_version
  where from_kind = 'message' and from_id = p_comment::text and to_kind = p_to_kind and to_id = p_to_id
    and (kind, created_at, source_seq, excerpt_block_id, excerpt_text, excerpt_version)
    is distinct from (r.kind, r.created_at, r.source_seq, r.excerpt_block_id, r.excerpt_text, r.excerpt_version);
  if not found then
    insert into public.refs (from_kind, from_id, to_kind, to_id, kind, created_at, source_seq, excerpt_block_id, excerpt_text, excerpt_version)
    values ('message', p_comment::text, p_to_kind, p_to_id, r.kind, r.created_at, r.source_seq, r.excerpt_block_id,
            r.excerpt_text, r.excerpt_version)
    on conflict (from_kind, from_id, to_kind, to_id) do nothing;
  end if;
end;
$$;

create function mirror_issue_pins(p_login text, p_issue text, p_old jsonb, p_new jsonb) returns void language plpgsql as $$
declare
  v_pins jsonb;
  v_add jsonb := '[]';
  v_drop text[] := '{}';
  e text;
  v_id text;
begin
  for e in select pg_catalog.jsonb_array_elements_text(p_new) except select pg_catalog.jsonb_array_elements_text(p_old) loop
    if e like 'pinned_items:message:%' and public.mirror_armed() then
      v_id := substring(e from 22);
      if v_id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then
        perform public.mirror_carry_message(v_id::uuid);
      end if;
      v_add := v_add || pg_catalog.to_jsonb('pinned_items:comment:' || v_id);
    elsif e like 'pinned_items:comment:%' then
      v_id := substring(e from 22);
      if v_id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
         and exists (select from public.comments where id = v_id::uuid and moved) then
        perform public.mirror_carry_comment(v_id::uuid);
        v_add := v_add || pg_catalog.to_jsonb('pinned_items:message:' || v_id);
      end if;
    end if;
  end loop;
  for e in select pg_catalog.jsonb_array_elements_text(p_old) except select pg_catalog.jsonb_array_elements_text(p_new) loop
    if e like 'pinned_items:message:%' then
      v_drop := v_drop || ('pinned_items:comment:' || substring(e from 22));
    elsif e like 'pinned_items:comment:%' then
      v_id := substring(e from 22);
      if v_id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
         and exists (select from public.comments where id = v_id::uuid and moved) then
        v_drop := v_drop || ('pinned_items:message:' || v_id);
      end if;
    end if;
  end loop;
  select dismissed into v_pins from public.user_issue_state where login = p_login and issue_key = p_issue;
  if not found then
    return;
  end if;
  v_pins := (select coalesce(pg_catalog.jsonb_agg(x.e order by x.ord), '[]') from pg_catalog.jsonb_array_elements(v_pins) with ordinality as x(e, ord)
             where not (x.e #>> '{}') = any (v_drop))
            || (select coalesce(pg_catalog.jsonb_agg(a.e order by a.ord), '[]') from pg_catalog.jsonb_array_elements(v_add) with ordinality as a(e, ord)
                where not v_pins @> pg_catalog.jsonb_build_array(a.e));
  update public.user_issue_state set dismissed = v_pins
  where login = p_login and issue_key = p_issue and dismissed is distinct from v_pins;
end;
$$;

create function mirror_word_question(p_text_key text, p_answers text) returns void language plpgsql as $$
declare
  q public.word_questions%rowtype;
  v_kind text := pg_catalog.split_part(p_answers, ':', 1);
  v_post text := substring(p_answers from position(':' in p_answers) + 1);
  v_twin_answers text;
  v_twin_key text;
begin
  if v_kind not in ('message', 'comment')
     or v_post !~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
     or (v_kind = 'message' and not public.mirror_armed()) then
    return;
  end if;
  if v_kind = 'message' then
    v_twin_answers := 'comment:' || v_post;
    v_twin_key := case when p_text_key like '%:message' then pg_catalog.left(p_text_key, -8) else p_text_key || ':comment' end;
  else
    if exists (select from public.comments where id = v_post::uuid and not moved) then
      return;
    end if;
    v_twin_answers := 'message:' || v_post;
    v_twin_key := case when p_text_key like '%:comment' then pg_catalog.left(p_text_key, -8) else p_text_key || ':message' end;
  end if;
  select * into q from public.word_questions where text_key = p_text_key and answers = p_answers;
  if not found then
    delete from public.word_questions where text_key = v_twin_key and answers = v_twin_answers;
    return;
  end if;
  if v_kind = 'message' then
    perform public.mirror_carry_message(v_post::uuid);
  else
    perform public.mirror_carry_comment(v_post::uuid);
  end if;
  update public.word_questions set
    source = q.source, event_id = q.event_id, person = q.person, project = q.project, written_at = q.written_at, day = q.day,
    kind = q.kind, answers = v_twin_answers, verdict = q.verdict, words = q.words, model = q.model, state = q.state,
    attempts = q.attempts, next_attempt_at = q.next_attempt_at, last_error = q.last_error, created_at = q.created_at
  where text_key = v_twin_key
    and (source, event_id, person, project, written_at, day, kind, answers, verdict, words, model, state, attempts,
         next_attempt_at, last_error, created_at)
    is distinct from
        (q.source, q.event_id, q.person, q.project, q.written_at, q.day, q.kind, v_twin_answers, q.verdict, q.words, q.model,
         q.state, q.attempts, q.next_attempt_at, q.last_error, q.created_at);
  if not found then
    insert into public.word_questions (source, text_key, event_id, person, project, written_at, day, kind, answers, verdict, words,
                                       model, state, attempts, next_attempt_at, last_error, created_at)
    values (q.source, v_twin_key, q.event_id, q.person, q.project, q.written_at, q.day, q.kind, v_twin_answers, q.verdict,
            q.words, q.model, q.state, q.attempts, q.next_attempt_at, q.last_error, q.created_at)
    on conflict (text_key) do nothing;
  end if;
end;
$$;

-- Each queue has statements of its own rather than one statement whose table a value names: the
-- migrations' event-id guard (TestNoMigrationDrawsAnEventIDOutsideTheInsertDefault) refuses SQL it
-- cannot read.
create function mirror_owed(p_queue text, p_kind text, p_id uuid) returns void language plpgsql as $$
declare
  v_twin text := case p_kind when 'message' then 'comment' else 'message' end;
  v_enqueued timestamptz;
begin
  if p_kind = 'message' then
    if not public.mirror_armed() or not exists (select from public.messages where id = p_id and issue_key is not null) then
      return;
    end if;
    perform public.mirror_carry_message(p_id);
  else
    if exists (select from public.comments where id = p_id and (not moved or issue_key is null)) then
      return;
    end if;
    perform public.mirror_carry_comment(p_id);
  end if;
  if p_queue = 'block_grammar_owed' then
    select enqueued_at into v_enqueued from public.block_grammar_owed where kind = p_kind and id = p_id;
    if v_enqueued is null then
      delete from public.block_grammar_owed where kind = v_twin and id = p_id;
    elsif p_kind = 'message' or exists (select from public.messages where id = p_id) then
      insert into public.block_grammar_owed as o (kind, id, enqueued_at) values (v_twin, p_id, v_enqueued)
      on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at
      where o.enqueued_at is distinct from excluded.enqueued_at;
    end if;
  elsif p_queue = 'refs_decisions_forms_owed' then
    select enqueued_at into v_enqueued from public.refs_decisions_forms_owed where kind = p_kind and id = p_id;
    if v_enqueued is null then
      delete from public.refs_decisions_forms_owed where kind = v_twin and id = p_id;
    elsif p_kind = 'message' or exists (select from public.messages where id = p_id) then
      insert into public.refs_decisions_forms_owed as o (kind, id, enqueued_at) values (v_twin, p_id, v_enqueued)
      on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at
      where o.enqueued_at is distinct from excluded.enqueued_at;
    end if;
  elsif p_queue = 'refs_decisions_forms_seed_owed' then
    select enqueued_at into v_enqueued from public.refs_decisions_forms_seed_owed where kind = p_kind and id = p_id;
    if v_enqueued is null then
      delete from public.refs_decisions_forms_seed_owed where kind = v_twin and id = p_id;
    elsif p_kind = 'message' or exists (select from public.messages where id = p_id) then
      insert into public.refs_decisions_forms_seed_owed as o (kind, id, enqueued_at) values (v_twin, p_id, v_enqueued)
      on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at
      where o.enqueued_at is distinct from excluded.enqueued_at;
    end if;
  elsif p_queue = 'refs_forms_owed' then
    select enqueued_at into v_enqueued from public.refs_forms_owed where kind = p_kind and id = p_id;
    if v_enqueued is null then
      delete from public.refs_forms_owed where kind = v_twin and id = p_id;
    elsif p_kind = 'message' or exists (select from public.messages where id = p_id) then
      insert into public.refs_forms_owed as o (kind, id, enqueued_at) values (v_twin, p_id, v_enqueued)
      on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at
      where o.enqueued_at is distinct from excluded.enqueued_at;
    end if;
  elsif p_queue = 'refs_grammar_owed' then
    select enqueued_at into v_enqueued from public.refs_grammar_owed where kind = p_kind and id = p_id;
    if v_enqueued is null then
      delete from public.refs_grammar_owed where kind = v_twin and id = p_id;
    elsif p_kind = 'message' or exists (select from public.messages where id = p_id) then
      insert into public.refs_grammar_owed as o (kind, id, enqueued_at) values (v_twin, p_id, v_enqueued)
      on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at
      where o.enqueued_at is distinct from excluded.enqueued_at;
    end if;
  elsif p_queue = 'refs_result_forms_owed' then
    select enqueued_at into v_enqueued from public.refs_result_forms_owed where kind = p_kind and id = p_id;
    if v_enqueued is null then
      delete from public.refs_result_forms_owed where kind = v_twin and id = p_id;
    elsif p_kind = 'message' or exists (select from public.messages where id = p_id) then
      insert into public.refs_result_forms_owed as o (kind, id, enqueued_at) values (v_twin, p_id, v_enqueued)
      on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at
      where o.enqueued_at is distinct from excluded.enqueued_at;
    end if;
  elsif p_queue = 'refs_store_forms_owed' then
    select enqueued_at into v_enqueued from public.refs_store_forms_owed where kind = p_kind and id = p_id;
    if v_enqueued is null then
      delete from public.refs_store_forms_owed where kind = v_twin and id = p_id;
    elsif p_kind = 'message' or exists (select from public.messages where id = p_id) then
      insert into public.refs_store_forms_owed as o (kind, id, enqueued_at) values (v_twin, p_id, v_enqueued)
      on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at
      where o.enqueued_at is distinct from excluded.enqueued_at;
    end if;
  else
    raise exception 'mirror_owed: % is no owed-record queue of a pair', p_queue;
  end if;
end;
$$;

create function mirror_owed_queue() returns trigger language plpgsql as $$
declare
  v_saved text;
begin
  if pg_catalog.current_setting('dispatch.mirroring', true) = 'on' then
    return null;
  end if;
  v_saved := public.mirror_enter();
  if tg_op = 'DELETE' then
    if old.kind in ('message', 'comment') then
      perform public.mirror_owed(tg_table_name, old.kind, old.id);
    end if;
  else
    if new.kind in ('message', 'comment') then
      perform public.mirror_owed(tg_table_name, new.kind, new.id);
    end if;
    if tg_op = 'UPDATE' and (old.kind, old.id) is distinct from (new.kind, new.id) and old.kind in ('message', 'comment') then
      perform public.mirror_owed(tg_table_name, old.kind, old.id);
    end if;
  end if;
  perform public.mirror_leave(v_saved);
  return null;
end;
$$;

insert into public.backlink_pending (kind, key) values ('everything', '');
