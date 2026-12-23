-- 20261223091205_comment_deliveries_copy.up.sql
--
-- The copy of message_deliveries to comment_deliveries: each attempt of a message becomes the
-- attempt of its comment to the message's own target, with the same number and every column of the
-- pair, claimed_at among them, so both builds read one claim series; a message's empty session_id
-- is the comment side's null. Each attempt it inserts is marked queues_unknown_session, as an
-- attempt the mirror carries is (20261223091008), since Dispatch queued every message for a session
-- the listener held no record of. An attempt of a comment to the message's target that the message
-- no longer holds is deleted; an attempt to another target, as one to a second mention of a
-- comment, is no row of the pair and stays. Each accepted attempt it carries gives its comment the
-- row of comment_acceptances (20261223091009), which the mirror can have written already.
--
-- It runs under the mirroring guard, reads its source rows `for share`, and writes an attempt that
-- stands only where it differs, as the copy of messages does (20261223091200, whose header says
-- why). The statements take ROW EXCLUSIVE on comment_deliveries and comment_acceptances and each
-- source row lock on message_deliveries. Half a second, shorter than deadlock_timeout, makes a lock
-- cycle with a base transaction end as a lock timeout (55P03), which the runner retries within its
-- budget (internal/pgmigrate/doc.go). The release before this one reads no attempt of a comment
-- with no issue and no document, and sends no attempt of a moved post's comment it reads as no
-- mention.
set local lock_timeout = '500ms';
select set_config('dispatch.mirroring', 'on', true);

insert into comment_deliveries as c (comment_id, target, attempt, delivery, session_id, envelope_id, state, error, reply_id,
                                     created_at, claimed_at, duplicate, requested_by, accepted_at, accepted_as, urgency,
                                     connected_only, withdrawn_at, command_outcome, command_outcome_at,
                                     queues_unknown_session)
select d.message_id, m.target, d.attempt, d.delivery, nullif(d.session_id, ''), d.envelope_id, d.state, d.error, d.reply_id,
       d.created_at, d.claimed_at, d.duplicate, d.requested_by, d.accepted_at, d.accepted_as, d.urgency,
       d.connected_only, d.withdrawn_at, d.command_outcome, d.command_outcome_at, true
from message_deliveries d
join messages m on m.id = d.message_id
where m.target is not null
for share of d
on conflict (comment_id, target, attempt) do update set
  delivery = excluded.delivery, session_id = excluded.session_id, envelope_id = excluded.envelope_id, state = excluded.state,
  error = excluded.error, reply_id = excluded.reply_id, created_at = excluded.created_at, claimed_at = excluded.claimed_at,
  duplicate = excluded.duplicate, requested_by = excluded.requested_by, accepted_at = excluded.accepted_at,
  accepted_as = excluded.accepted_as, urgency = excluded.urgency, connected_only = excluded.connected_only,
  withdrawn_at = excluded.withdrawn_at, command_outcome = excluded.command_outcome,
  command_outcome_at = excluded.command_outcome_at, queues_unknown_session = excluded.queues_unknown_session
where (c.delivery, c.session_id, c.envelope_id, c.state, c.error, c.reply_id, c.created_at, c.claimed_at, c.duplicate,
       c.requested_by, c.accepted_at, c.accepted_as, c.urgency, c.connected_only, c.withdrawn_at, c.command_outcome,
       c.command_outcome_at, c.queues_unknown_session)
      is distinct from
      (excluded.delivery, excluded.session_id, excluded.envelope_id, excluded.state, excluded.error, excluded.reply_id,
       excluded.created_at, excluded.claimed_at, excluded.duplicate, excluded.requested_by, excluded.accepted_at,
       excluded.accepted_as, excluded.urgency, excluded.connected_only, excluded.withdrawn_at, excluded.command_outcome,
       excluded.command_outcome_at, excluded.queues_unknown_session);

insert into comment_acceptances (comment_id)
select d.message_id
from message_deliveries d
join messages m on m.id = d.message_id
where m.target is not null and d.accepted_at is not null
on conflict (comment_id) do nothing;

delete from comment_deliveries c
using messages m
where m.id = c.comment_id and c.target = m.target
  and not exists (select from message_deliveries d where d.message_id = c.comment_id and d.attempt = c.attempt);
