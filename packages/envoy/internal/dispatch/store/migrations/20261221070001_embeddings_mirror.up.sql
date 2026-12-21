-- 20261221070001_embeddings_mirror.up.sql
--
-- The windows of moved posts on both sides: the mirror of embeddings, the trigger that parks a
-- pending message-side row, and the trigger that takes a moved owner's key before its window is
-- written. They come in one migration, right after the copy of messages (20261221070000), so every
-- twin's project_key can be labelled from its comment (embeddings_owner_project_key) and no write
-- falls between the mirror and the parking. A moved post's windows are its message_block rows,
-- message/<id>#<suffix>, and the comment_block rows of its comment, comment/<id>#<suffix>, which
-- embeddings.moved marks (20261221045322).
--
--   embeddings_mirror          each insert, update and delete of such a window reaches its twin in
--                              the writer's transaction, pending rows included, by the pair's
--                              columns: the text, content_hash, covers, the vector, model,
--                              embedded_hash, embedded_at, the dead state and created_at, and the
--                              project_key the twin's own owner gives. The claim and the failure
--                              counters (next_attempt_at, attempt_count, confirmed_failures,
--                              pending_since) are not carried, since a carried park would leave the
--                              comment row parked too. An update that changes none of the pair's
--                              columns writes nothing; one whose twin is missing inserts the whole
--                              twin with its claim at the defaults, so a pending twin can be
--                              claimed. It runs as the other pair functions do (mirror_enter,
--                              20261221060000), so the twin's write fires no mirror back.
--   embeddings_park_message    a BEFORE row trigger that gives every message_block row and every
--                              whole-text message row left pending (embedded_hash distinct from
--                              content_hash) next_attempt_at '9999-12-31 00:00:00+00', on each
--                              insert and update, also under the mirroring guard: no scan of either
--                              build is due on it, so only a window's comment_block twin is ever
--                              claimed, and a message's whole text, retired with no twin
--                              (20261102233628), is embedded by neither. It is a fixed time, not
--                              infinity, which pgx refuses where the scan reads min(next_attempt_at)
--                              into a time (embedqueue/queue.go). Where an update renews the claim
--                              of a message row the base claimed before this migration
--                              (extendClaim, embedqueue/claim.go), it parks the row again and moves
--                              its twin's next_attempt_at to the later of the twin's and the renewed
--                              time, so neither build claims the twin while the base's embed call is
--                              in flight.
--   embeddings_owner_key,      BEFORE row triggers on each write of a moved owner's window, on
--   embeddings_owner_key_delete either side, outside the mirroring guard: each takes the owner's
--                              message-side meaning_vectors key shared (the key meaning_vectors_sync
--                              takes, 20261212052520) before the row is written, so a writer waits
--                              for the vector copy's batch that holds the key exclusively, and the
--                              batch never meets a row a writer holds while the writer waits for the
--                              key. On an insert, or an update that changes content_hash, where the
--                              twin's embedded_hash equals the new content_hash with a vector, it
--                              copies the twin's vector, embedded_hash, model, embedded_at and dead
--                              state onto the new row, so a window rewritten over a text the other
--                              side embedded embeds nothing again; an update that keeps
--                              content_hash, as the drop of another embedder's vectors does, copies
--                              nothing back. Under the guard it does nothing: a mirrored write's
--                              writer holds the key already, and the copy and the vector copy would
--                              otherwise take one key per moved owner in one transaction.
--
-- The migration then parks the pending message-side rows that stand and, in the same statement,
-- gives each pending message_block row of a moved post a comment_block twin with no vector
-- (embedding, model, embedded_hash and embedded_at null, its dead state copied): a statement that
-- copied a pending row's stale vector would fire meaning_vectors_insert for each, a key and a graph
-- insert per window. The twin is due at the later of now and the message row's next_attempt_at, so
-- a row a base scan claimed with its embed call in flight is not claimed again before that claim
-- lapses. A twin that a build wrote already stands as it is. The statement runs under the mirroring
-- guard, so it takes no key per owner. The embedded rows are copied by the vector copy of this
-- release (docs.CopyMovedEmbeddings) after the migrations, not here, since each copied vector takes
-- a key and a graph insert of meaning_vectors.
--
-- `create function` takes no lock on any table, and each `create trigger` takes SHARE ROW
-- EXCLUSIVE on embeddings, which holds its writes, not its reads, until commit. The park takes the
-- pending message-side rows' row locks, which the base's scan skips (`for update skip locked`).
-- Half a second, shorter than deadlock_timeout, makes a lock cycle with a base transaction end as a
-- lock timeout (55P03), not a deadlock; the runner rolls this migration back and tries it again
-- within its retry budget (internal/pgmigrate/doc.go). The release before this one embeds a moved
-- post through its comment twin once this migration stands; rolling back past it is its .down.sql,
-- after which the parked rows wait until a write of their text makes them due again.
set local lock_timeout = '500ms';

create function mirror_window_owner(p_key text) returns uuid language sql immutable as $$
  select case
    when split_part(p_key, '#', 1) ~ '^(message|comment)/[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
      then split_part(split_part(p_key, '#', 1), '/', 2)::uuid
  end
$$;

create function mirror_window_twin(p_key text, p_side text) returns text language sql immutable as $$
  select regexp_replace(p_key, '^(message|comment)/', p_side || '/')
$$;

create function embeddings_mirror() returns trigger language plpgsql as $$
declare
  v_saved text;
  r embeddings%rowtype;
  v_owner uuid;
  v_kind text;
  v_side text;
begin
  if current_setting('dispatch.mirroring', true) = 'on' then
    return null;
  end if;
  if tg_op = 'DELETE' then
    r := old;
  else
    r := new;
  end if;
  if r.kind = 'message_block' then
    v_kind := 'comment_block';
    v_side := 'comment';
  elsif r.kind = 'comment_block' and r.moved then
    v_kind := 'message_block';
    v_side := 'message';
  else
    return null;
  end if;
  if tg_op = 'UPDATE'
     and (old.text_snapshot, old.content_hash, old.covers, old.embedding, old.model, old.embedded_hash, old.embedded_at,
          old.dead, old.dead_model, old.created_at)
         is not distinct from
         (new.text_snapshot, new.content_hash, new.covers, new.embedding, new.model, new.embedded_hash, new.embedded_at,
          new.dead, new.dead_model, new.created_at) then
    return null;
  end if;
  v_owner := mirror_window_owner(r.id);
  if v_owner is null
     or not exists (select from comments where id = v_owner and moved)
     or not exists (select from messages where id = v_owner) then
    return null;
  end if;
  v_saved := mirror_enter();
  if tg_op = 'DELETE' then
    delete from embeddings where kind = v_kind and id = mirror_window_twin(r.id, v_side);
  else
    insert into embeddings as e (kind, id, text_snapshot, content_hash, covers, embedding, model, embedded_hash, embedded_at,
                                 dead, dead_model, created_at)
    values (v_kind, mirror_window_twin(r.id, v_side), r.text_snapshot, r.content_hash,
            (select array_agg(mirror_window_twin(c.e, v_side) order by c.o) from unnest(r.covers) with ordinality as c(e, o)),
            r.embedding, r.model, r.embedded_hash, r.embedded_at, r.dead, r.dead_model, r.created_at)
    on conflict (kind, id) do update set
      text_snapshot = excluded.text_snapshot, content_hash = excluded.content_hash, covers = excluded.covers,
      embedding = excluded.embedding, model = excluded.model, embedded_hash = excluded.embedded_hash,
      embedded_at = excluded.embedded_at, dead = excluded.dead, dead_model = excluded.dead_model,
      created_at = excluded.created_at, project_key = excluded.project_key
    where (e.text_snapshot, e.content_hash, e.covers, e.embedding, e.model, e.embedded_hash, e.embedded_at, e.dead,
           e.dead_model, e.created_at, e.project_key)
          is distinct from
          (excluded.text_snapshot, excluded.content_hash, excluded.covers, excluded.embedding, excluded.model,
           excluded.embedded_hash, excluded.embedded_at, excluded.dead, excluded.dead_model, excluded.created_at,
           excluded.project_key);
  end if;
  perform mirror_leave(v_saved);
  return null;
end;
$$;

create function embeddings_park_message() returns trigger language plpgsql as $$
declare
  v_saved text;
begin
  if new.embedded_hash is not distinct from new.content_hash then
    return new;
  end if;
  if tg_op = 'UPDATE' and new.kind = 'message_block'
     and new.next_attempt_at is distinct from old.next_attempt_at
     and new.next_attempt_at <> '9999-12-31 00:00:00+00' then
    v_saved := mirror_enter();
    update embeddings set next_attempt_at = new.next_attempt_at
    where kind = 'comment_block' and id = mirror_window_twin(new.id, 'comment') and next_attempt_at < new.next_attempt_at;
    perform mirror_leave(v_saved);
  end if;
  new.next_attempt_at := '9999-12-31 00:00:00+00';
  return new;
end;
$$;

create function embeddings_owner_key() returns trigger language plpgsql as $$
declare
  r embeddings%rowtype;
  t embeddings%rowtype;
  v_owner uuid;
begin
  if tg_op = 'DELETE' then
    r := old;
  else
    r := new;
  end if;
  if current_setting('dispatch.mirroring', true) = 'on' or (r.kind = 'comment_block' and not r.moved) then
    return r;
  end if;
  v_owner := mirror_window_owner(r.id);
  if v_owner is null then
    return r;
  end if;
  perform pg_advisory_xact_lock_shared(hashtextextended('meaning_vectors:message_block/message/' || v_owner::text, 0));
  if tg_op = 'INSERT' or (tg_op = 'UPDATE' and new.content_hash is distinct from old.content_hash) then
    select * into t from embeddings
    where kind = case r.kind when 'message_block' then 'comment_block' else 'message_block' end
      and id = mirror_window_twin(r.id, case r.kind when 'message_block' then 'comment' else 'message' end);
    if found and t.embedding is not null and t.embedded_hash = new.content_hash then
      new.embedding := t.embedding;
      new.embedded_hash := t.embedded_hash;
      new.model := t.model;
      new.embedded_at := t.embedded_at;
      new.dead := t.dead;
      new.dead_model := t.dead_model;
    end if;
    return new;
  end if;
  return r;
end;
$$;

create trigger embeddings_mirror after insert or update or delete on embeddings
  for each row execute function embeddings_mirror();

create trigger embeddings_park_message before insert or update on embeddings
  for each row when (new.kind in ('message_block', 'message'))
  execute function embeddings_park_message();

create trigger embeddings_owner_key before insert or update on embeddings
  for each row when (new.kind in ('message_block', 'comment_block'))
  execute function embeddings_owner_key();

create trigger embeddings_owner_key_delete before delete on embeddings
  for each row when (old.kind in ('message_block', 'comment_block'))
  execute function embeddings_owner_key();

select set_config('dispatch.mirroring', 'on', true);

with pending as (
  select e.kind, e.id, e.text_snapshot, e.content_hash, e.covers, e.dead, e.dead_model, e.created_at, e.next_attempt_at
  from embeddings e
  where e.kind in ('message_block', 'message') and e.embedded_hash is distinct from e.content_hash
  for update of e
),
parked as (
  update embeddings e set next_attempt_at = '9999-12-31 00:00:00+00'
  from pending p
  where e.kind = p.kind and e.id = p.id
)
insert into embeddings (kind, id, text_snapshot, content_hash, covers, dead, dead_model, created_at, next_attempt_at)
select 'comment_block', mirror_window_twin(p.id, 'comment'), p.text_snapshot, p.content_hash,
       (select array_agg(mirror_window_twin(c.e, 'comment') order by c.o) from unnest(p.covers) with ordinality as c(e, o)),
       p.dead, p.dead_model, p.created_at, greatest(now(), p.next_attempt_at)
from pending p
join comments k on k.id = mirror_window_owner(p.id) and k.moved
where p.kind = 'message_block'
on conflict (kind, id) do nothing;
