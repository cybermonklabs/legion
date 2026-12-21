-- The native removal step's turn-on record: one row at most, written once the step turns on, after
-- which every follow removal of the stack takes the native path, whatever DISPATCH_NATIVE_REMOVAL_STEP
-- says. It holds when the step turned on, the commit of the release that wrote it and the value of
-- the setting that release saw, which can only be on.
--
-- No write of Dispatch's changes or removes the row: native_removal_latch_kept refuses an update
-- and a delete of it, and native_removal_latch_not_truncated a truncate of the table, which no row
-- trigger sees. A person turns the step off by hand, under the deployment's rule for deleting data
-- (docs/site/src/content/docs/dispatch/running-dispatch.md, "Turning the native removal step off"):
-- in one transaction, drop native_removal_latch_kept, delete the row and create the trigger again
-- as below, so the table is never left without it.
--
-- The release before this one reads and writes nothing of the table, so it rolls beside this one,
-- and a rollback of the image needs no down migration. None ships: dropping the table would
-- remove the record, which only that person's hand edit may do.
--
-- Locks: every lock it takes is on the table it creates, which no transaction of the release
-- before reads or writes, so it waits for no other session.
create table native_removal_latch (
    id boolean primary key default true check (id),
    turned_on_at timestamptz not null default now(),
    build_commit text not null,
    setting_seen text not null check (setting_seen = 'on')
);

create function native_removal_latch_kept() returns trigger
language plpgsql as $$
begin
  raise exception using
    errcode = 'check_violation',
    message = format('%s refuses this %s: the native removal step''s turn-on record keeps the step on, and only a person''s approved hand edit removes it', tg_table_name, tg_op);
end $$;

create trigger native_removal_latch_kept
  before update or delete on native_removal_latch
  for each row execute function native_removal_latch_kept();

create trigger native_removal_latch_not_truncated
  before truncate on native_removal_latch
  for each statement execute function native_removal_latch_kept();
