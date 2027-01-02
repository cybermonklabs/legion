-- A row that this release's server wrote has null in the three columns, and set not null fails while there is one. So
-- stop that server first, and give each such row the words, created_at and ends_at that going_request_facts has for it.
--
-- set not null reads the whole table under ACCESS EXCLUSIVE. The table has the answers of about an hour. The wait for the
-- lock ends after 1.5 s: run the file again when it does.
set local lock_timeout = '1500ms';
alter table public.going_requests
  alter column words set not null,
  alter column created_at set default now(),
  alter column created_at set not null,
  alter column ends_at set not null;

delete from public.schema_migrations where version = 20270101150400;
