-- 20261229120001_message_deliveries_role_sends.up.sql
--
-- What message_deliveries records of an attempt whose message goes to a role.
--
-- holder_epoch is what 20261229120000_role_epochs says of the same column of comment_deliveries.
-- session_id is not null here, so an attempt that names no session holds an empty one.
--
-- role_send_ended is true where Envoy refused the attempt or ended it for good. Envoy then repeats that
-- answer for 72 hours to every send under the same id, so the next Retry needs an id of its own.
--
-- publication_number is the number of that id: the number of the first attempt after the newest end in
-- the attempt's mode. It is null, and the id is the message's own key, where no attempt before it ended.
-- The Retry fixes it as it opens the attempt, so that every try of the attempt has one id.
--
-- Expand only: nullable columns with no default, which rewrite no row. The release before this one
-- neither reads nor writes them, so rolling back past this migration is an image rollback alone.
alter table message_deliveries
    add column holder_epoch bigint,
    add column role_send_ended boolean,
    add column publication_number integer;

grant select (holder_epoch, role_send_ended, publication_number) on message_deliveries to dispatch_reader;
