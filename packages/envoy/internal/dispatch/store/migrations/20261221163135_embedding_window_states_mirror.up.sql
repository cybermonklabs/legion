-- 20261221163135_embedding_window_states_mirror.up.sql
--
-- The stamps of a moved post's windows on both sides: the message_block row of
-- embedding_window_states, owner message/<id>, and the comment_block row of its comment,
-- comment/<id>, as storetest.MovedPairs pairs them. It comes before the arm (20261221163136), as
-- every mirror does, so a stamp written on a twin's comment side finds its mirror standing from the
-- first twin on. The mirror of a message_block stamp reads the gate (mirror_armed, 20261221163100)
-- before it looks for the owner's comment, as every function that writes the comment side from the
-- message side does, so it writes no twin until the arm, and a writer that finds it unarmed holds
-- the arm's key shared until it ends.
--
--   embedding_window_states_mirror   each insert, update and delete of such a stamp reaches its twin
--                                    in the writer's transaction (block_state and written_at), as
--                                    the other pair functions do (mirror_enter, 20261221163100). A
--                                    window write stamps its owner in the statement that writes its
--                                    windows (refs.writeWindows), and its own delete of the windows
--                                    it drops sees only its own side; so the mirror then reads the
--                                    writer's side's windows of that owner, after the statement's
--                                    writes, and deletes the other side's windows of that owner
--                                    whose suffix the writer's set lacks. After each window write
--                                    both sides hold the same windows, also before the vector copy
--                                    of this release reaches the owner, so that copy brings back no
--                                    window a build removed.
--   embedding_window_states_owner_key,
--   embedding_window_states_owner_key_delete
--                                    BEFORE row triggers that take the moved owner's message-side
--                                    meaning_vectors key shared before a stamp is written outside
--                                    the mirroring guard, as embeddings_owner_key does for a window
--                                    (20261221163134).
--
-- `create function` takes no lock on any table, and each `create trigger` takes SHARE ROW
-- EXCLUSIVE on embedding_window_states, which holds its writes, not its reads, until commit, and
-- reads no row. Half a second, shorter than deadlock_timeout, makes this migration give up first
-- with 55P03, having applied nothing, and the runner tries it again within its retry budget
-- (internal/pgmigrate/doc.go). The release before this one stamps a moved post's windows as before;
-- rolling back past this migration is its .down.sql.
set local lock_timeout = '500ms';

create function embedding_window_states_mirror() returns trigger language plpgsql as $$
declare
  v_saved text;
  r public.embedding_window_states%rowtype;
  v_owner uuid;
  v_kind text;
  v_side text;
  v_twin text;
begin
  if pg_catalog.current_setting('dispatch.mirroring', true) = 'on' then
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
  elsif r.kind = 'comment_block' then
    v_kind := 'message_block';
    v_side := 'message';
  else
    return null;
  end if;
  if r.kind = 'message_block' and not public.mirror_armed() then
    return null;
  end if;
  v_owner := public.mirror_window_owner(r.owner_key);
  if v_owner is null
     or not exists (select from public.comments where id = v_owner and moved)
     or not exists (select from public.messages where id = v_owner) then
    return null;
  end if;
  v_twin := public.mirror_window_twin(r.owner_key, v_side);
  v_saved := public.mirror_enter();
  if tg_op = 'DELETE' then
    delete from public.embedding_window_states where kind = v_kind and owner_key = v_twin;
  else
    insert into public.embedding_window_states as w (kind, owner_key, block_state, written_at)
    values (v_kind, v_twin, r.block_state, r.written_at)
    on conflict (kind, owner_key) do update set block_state = excluded.block_state, written_at = excluded.written_at
    where (w.block_state, w.written_at) is distinct from (excluded.block_state, excluded.written_at);
    delete from public.embeddings t
    where t.kind = v_kind and pg_catalog.split_part(t.id, '#', 1) = v_twin
      and not exists (select from public.embeddings s
                      where s.kind = r.kind and s.id = r.owner_key || '#' || pg_catalog.split_part(t.id, '#', 2));
  end if;
  perform public.mirror_leave(v_saved);
  return null;
end;
$$;

create function embedding_window_states_owner_key() returns trigger language plpgsql as $$
declare
  r public.embedding_window_states%rowtype;
  v_owner uuid;
begin
  if tg_op = 'DELETE' then
    r := old;
  else
    r := new;
  end if;
  if pg_catalog.current_setting('dispatch.mirroring', true) = 'on' then
    return r;
  end if;
  v_owner := public.mirror_window_owner(r.owner_key);
  if v_owner is null
     or (r.kind = 'comment_block' and not exists (select from public.comments where id = v_owner and moved)) then
    return r;
  end if;
  perform pg_catalog.pg_advisory_xact_lock_shared(pg_catalog.hashtextextended('meaning_vectors:message_block/message/' || v_owner::text, 0));
  return r;
end;
$$;

create trigger embedding_window_states_mirror after insert or update or delete on embedding_window_states
  for each row execute function embedding_window_states_mirror();

create trigger embedding_window_states_owner_key before insert or update on embedding_window_states
  for each row when (new.kind in ('message_block', 'comment_block'))
  execute function embedding_window_states_owner_key();

create trigger embedding_window_states_owner_key_delete before delete on embedding_window_states
  for each row when (old.kind in ('message_block', 'comment_block'))
  execute function embedding_window_states_owner_key();
