-- 20261231031500_access_losses.up.sql: one row for each loss of access that the secrets broker has not
-- said yes to yet. Package access writes it in the transaction that causes the loss, and package
-- lossnotes sends it and deletes it.
--
-- A row stands for one of three losses:
--   - person and project: the person no longer sees the project.
--   - person and limited: the person became a restricted member.
--   - project alone: the project turned private, for everybody.
-- recorded_at is the start of that transaction. The table holds only what is still to be sent, so it
-- has no index beside its key.
--
-- The table is new and no other table refers to it. A release before this one neither reads nor
-- writes it.
create table public.access_losses (
  id uuid primary key default gen_random_uuid(),
  person text not null default '',
  project text not null default '',
  limited boolean not null default false,
  recorded_at timestamptz not null default now(),
  check (person <> '' or project <> ''),
  check (not limited or (person <> '' and project = ''))
);

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (id, person, project, limited, recorded_at) on public.access_losses to dispatch_reader;
  end if;
end
$$;
