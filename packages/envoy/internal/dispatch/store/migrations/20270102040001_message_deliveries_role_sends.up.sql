-- 20270102040001_message_deliveries_role_sends.up.sql
--
-- What message_deliveries records of an attempt whose message goes to a role.
--
-- holder_epoch is what 20270102040000_role_epochs says of the same column of comment_deliveries.
-- session_id is not null here, so an attempt that names no session holds an empty one.
--
-- role_send_ended is true where Envoy refused the attempt or ended it for good. Envoy then repeats that
-- answer for 72 hours to every send under the same id, so the next Retry needs an id of its own.
--
-- publication_number is the number of that id: the number of the first attempt after the newest end in
-- the attempt's mode. It is null, and the id is the message's own key, where no attempt before it ended.
-- The Retry fixes it as it opens the attempt, so that every try of the attempt has one id.
--
-- payload_left_out is true where Envoy refused the whole message as too large, so that the attempt's small
-- copy went out under the number after publication_number. The next Retry passes over that number too.
--
-- Expand only: nullable columns with no default, which rewrite no row. The release before this one
-- neither reads nor writes them, so rolling back past this migration is an image rollback alone.
alter table message_deliveries
    add column holder_epoch bigint,
    add column role_send_ended boolean,
    add column publication_number bigint,
    add column payload_left_out boolean;

grant select (holder_epoch, role_send_ended, publication_number, payload_left_out) on message_deliveries to dispatch_reader;
