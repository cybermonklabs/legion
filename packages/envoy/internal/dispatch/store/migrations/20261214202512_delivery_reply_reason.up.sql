-- A nullable addition rewrites no row and holds ACCESS EXCLUSIVE on message_deliveries only for
-- the catalog change. The not-valid check scans no row. The earlier release neither reads nor
-- writes the column, and keeps settling every error reply failed.
alter table message_deliveries add column reply_reason text;
alter table message_deliveries add constraint message_delivery_reply_reason_valid
  check (reply_reason in ('transcript_unread')) not valid;
