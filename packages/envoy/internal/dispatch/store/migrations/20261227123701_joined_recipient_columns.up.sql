-- A message records what its recipient gave it, so that a later write does not decide it again by what that writer sees.
-- The columns are nullable and have no default: an earlier build writes messages without them.
set local lock_timeout = '500ms';
lock table only "public"."messages" in access exclusive mode nowait;
alter table "public"."messages" add column if not exists "recipient_person" text, add column if not exists "recipient_decided" boolean;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("recipient_person", "recipient_decided") on "public"."messages" to dispatch_reader;
  end if;
end
$$;
