-- Run it after 20270101120238_event_delivery_caused_by.down.sql, whose view reads the column, and once no build that
-- writes the column serves: such a build's append of an event fails without it.
set local lock_timeout = '3s';
alter table public.events drop column "caused_by";

delete from public.schema_migrations where version = 20270101082900;
