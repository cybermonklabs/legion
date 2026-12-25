-- Nullable additions rewrite no row and hold ACCESS EXCLUSIVE on message_deliveries only for
-- the catalog change. The not-valid check scans no rows. The earlier release reads neither
-- column nor the new table and continues to insert deliveries without held metadata.
alter table message_deliveries
  add column held_reason text,
  add column held_at timestamptz;
alter table message_deliveries add constraint message_delivery_held_reason_valid
  check (held_reason in ('record_unsaved', 'behind_undecided')) not valid;

create table session_holds (
  session_id text primary key,
  -- api.recordSessionHeld refuses a count past the integer range (fitsIntegerColumn).
  -- squawk-ignore prefer-bigint-over-int
  held_count integer not null check (held_count > 0),
  held_reason text not null check (held_reason in ('record_unsaved', 'behind_undecided'))
);
