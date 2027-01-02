-- The first worker outbox release is stored once for every worker, so that no held or restarted
-- worker installs the controller delivery projection again after any worker's outbox has run. The
-- columns allow null, so an earlier build that never writes them serves over this schema.
set local lock_timeout = '500ms';
lock table "public"."controller_delivery_projection" in access exclusive mode nowait;
alter table "public"."controller_delivery_projection"
  add column "outbox_released_at" timestamptz,
  add column "outbox_released_worker" text,
  add column "outbox_released_session" text;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("outbox_released_at", "outbox_released_worker", "outbox_released_session")
      on "public"."controller_delivery_projection" to dispatch_reader;
  end if;
end
$$;
