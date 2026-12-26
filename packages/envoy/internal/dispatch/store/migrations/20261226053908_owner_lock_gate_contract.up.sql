-- Remove the retired owner-lock gate's compatibility objects after the store's transaction drain.
-- Ship after the release containing 20261221082654_owner_lock_gate_retired.
-- A rollback to that release needs no SQL; preserve the protocol-0 refusal floor 91be99d7ce57.
drop function public.owner_lock_fleet(double precision, double precision);
drop function public.owner_lock_fleet_read(double precision, double precision);
-- squawk-ignore ban-drop-table
drop table public.owner_lock_legacy_mark;
