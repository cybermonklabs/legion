-- 20270102040003_event_recipients_publication_number.up.sql
--
-- The publication ids of the copies of an event that one role was sent. Envoy keeps the answer to an id
-- for 72 hours, so a copy that goes again after a refusal, or after its hour ended, needs a new one.
--
-- publication_number is the number of the newest id that the outbox took for the event and the role
-- (envoybus.KeptAttemptMsgID). Null counts as 1, whose id is the event's own dedupe key.
-- publication_number_from is when that number may go out first, or null for at once: the outbox gives one
-- event at most one new id a minute for each role.
-- payload_left_out is true once Envoy refused the whole copy as too large. Every later copy leaves the
-- payload out, since two copies under one id must be the same.
-- reached_holder is true once a copy went to the session that held the role. An earlier copy, whose answer
-- was lost, can still be kept and then expire, and its notice must not have the event kept again.
--
-- Expand only: nullable columns, and constant defaults that rewrite no row. The release before this one
-- neither reads nor writes them, so rolling back past this migration is an image rollback alone. That
-- release numbers a copy that it keeps again by its keeps, so such a copy can repeat a number that a
-- refusal took, and Envoy then drops it as a repeat.
alter table event_recipients
    add column publication_number bigint,
    add column publication_number_from timestamptz,
    add column payload_left_out boolean not null default false,
    add column reached_holder boolean not null default false;

grant select (publication_number, publication_number_from, payload_left_out, reached_holder) on event_recipients to dispatch_reader;
