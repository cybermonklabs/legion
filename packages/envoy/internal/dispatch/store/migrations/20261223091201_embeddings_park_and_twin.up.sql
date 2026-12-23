-- 20261223091201_embeddings_park_and_twin.up.sql
--
-- Parks the pending message-side windows that stand and, in the same statement, gives each pending
-- message_block row of a moved post a comment_block twin with no vector (embedding, model,
-- embedded_hash and embedded_at null, its dead state copied). It comes right after the copy of
-- messages (20261223091200), so every twin's comment stands and its project_key is labelled from it
-- (embeddings_owner_project_key). The parking trigger (20261223091134) parks each pending row
-- written since it stands, and the windows' mirror twins a window written on either side of a moved
-- post; this statement takes the rows that stood before. A statement that copied a pending row's
-- stale vector would fire meaning_vectors_insert for each, a key and a graph insert per window. The
-- twin is due at the later of now and the message row's next_attempt_at, so a row a base scan
-- claimed with its embed call in flight is not claimed again before that claim lapses. A twin that
-- a build wrote already stands as it is. The statement runs under the mirroring guard, so it takes
-- no key per owner. The embedded rows are copied by the vector copy of this release
-- (docs.CopyMovedEmbeddings) after the migrations, not here, since each copied vector takes a key
-- and a graph insert of meaning_vectors.
--
-- The park takes the pending message-side rows' row locks, which the base's scan skips (`for update
-- skip locked`). Half a second, shorter than deadlock_timeout, makes a lock cycle with a base
-- transaction end as a lock timeout (55P03), not a deadlock; the runner rolls this migration back
-- and tries it again within its retry budget (internal/pgmigrate/doc.go). The release before this
-- one embeds a moved post through its comment twin once this migration stands; rolling it back
-- takes nothing back (its .down.sql), and the parked rows wait until a write of their text makes
-- them due again.
set local lock_timeout = '500ms';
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
