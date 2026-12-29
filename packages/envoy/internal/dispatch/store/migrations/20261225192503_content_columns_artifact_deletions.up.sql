-- A row of artifact_deletions stores its project, its owner and the people it is meant for. The columns have no
-- default: an earlier build writes without them.
set local lock_timeout = '3s';
alter table "public"."artifact_deletions" add column if not exists "subject_project" text, add column if not exists "owner" text, add column if not exists "parties" text[];

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("subject_project", "owner", "parties") on "public"."artifact_deletions" to dispatch_reader;
  end if;
end
$$;
