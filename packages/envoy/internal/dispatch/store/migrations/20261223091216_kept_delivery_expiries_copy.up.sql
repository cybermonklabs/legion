-- 20261223091216_kept_delivery_expiries_copy.up.sql
--
-- The copy of each kept delivery's expiry within kept_delivery_expiries: each post_kind 'message' row
-- gives the 'comment' row of the same envelope, role and post, with forward_unconfirmed and
-- recorded_at, so release 1 forwards or expires the kept delivery of a moved post as the base would.
-- A comment row of a moved post whose message row is gone is deleted.
--
-- It runs under the mirroring guard, reads its source rows `for share`, and writes a row that
-- stands only where it differs, as the copy of messages does (20261223091200, whose header says
-- why). The statements take ROW EXCLUSIVE on kept_delivery_expiries and each source row lock. Half
-- a second, shorter than deadlock_timeout, makes a lock cycle with a base transaction end as a lock
-- timeout (55P03), which the runner retries within its budget (internal/pgmigrate/doc.go). The
-- release before this one expires a comment row as it expires any kept comment's.
set local lock_timeout = '500ms';
select set_config('dispatch.mirroring', 'on', true);

insert into kept_delivery_expiries as c (envelope_id, role, post_kind, post_id, forward_unconfirmed, recorded_at)
select k.envelope_id, k.role, 'comment', k.post_id, k.forward_unconfirmed, k.recorded_at
from kept_delivery_expiries k
where k.post_kind = 'message'
for share of k
on conflict (envelope_id, role, post_kind, post_id) do update
  set forward_unconfirmed = excluded.forward_unconfirmed, recorded_at = excluded.recorded_at
  where (c.forward_unconfirmed, c.recorded_at) is distinct from (excluded.forward_unconfirmed, excluded.recorded_at);

delete from kept_delivery_expiries c
using messages m
where c.post_kind = 'comment' and m.id = c.post_id
  and not exists (select from kept_delivery_expiries k
                  where k.post_kind = 'message' and k.envelope_id = c.envelope_id and k.role = c.role and k.post_id = c.post_id);
