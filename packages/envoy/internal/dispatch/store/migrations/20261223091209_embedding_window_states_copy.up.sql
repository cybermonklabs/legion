-- 20261223091209_embedding_window_states_copy.up.sql
--
-- The copy of each moved post's window stamp: the message_block row of embedding_window_states,
-- owner message/<id>, becomes the comment_block row of its comment, comment/<id>, with block_state
-- and written_at, so a tick after the migrations reads a moved post's windows as written at the
-- state its message's were. A stamp of a moved post's comment that the message side no longer
-- holds is deleted. The windows themselves are copied by the vector copy of this release, and the
-- pending ones were twinned by 20261223091201.
--
-- It runs under the mirroring guard, so the stamps' mirror and key triggers (20261223091135) do
-- nothing and the copy takes no key per moved owner; it reads its source rows `for share` and
-- writes a stamp that stands only where it differs, as the copy of messages does (20261223091200,
-- whose header says why). The statements take ROW EXCLUSIVE on embedding_window_states and each
-- source row lock. Half a second, shorter than deadlock_timeout, makes a lock cycle with a base
-- transaction end as a lock timeout (55P03), which the runner retries within its budget
-- (internal/pgmigrate/doc.go). The release before this one reads no stamp to decide what is owed.
set local lock_timeout = '500ms';
select set_config('dispatch.mirroring', 'on', true);

insert into embedding_window_states as c (kind, owner_key, block_state, written_at)
select 'comment_block', 'comment/' || m.id::text, w.block_state, w.written_at
from embedding_window_states w
join comments m on m.id::text = substring(w.owner_key from '^message/(.*)$') and m.moved
where w.kind = 'message_block'
for share of w
on conflict (kind, owner_key) do update set block_state = excluded.block_state, written_at = excluded.written_at
where (c.block_state, c.written_at) is distinct from (excluded.block_state, excluded.written_at);

delete from embedding_window_states c
using messages m
where c.kind = 'comment_block' and m.id::text = substring(c.owner_key from '^comment/(.*)$')
  and not exists (select from embedding_window_states w where w.kind = 'message_block' and w.owner_key = 'message/' || m.id::text);
