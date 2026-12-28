-- A row of artifact_versions stores its project, its owner, the people it is meant for, who wrote it and under which
-- project and whom it was sent to. The columns have no default: an earlier build writes without them.
set local lock_timeout = '3s';
alter table "public"."artifact_versions" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[], add column if not exists "writer_project" text, add column if not exists "writer_person" text, add column if not exists "writer_recorded" boolean, add column if not exists "writer_decides" boolean, add column if not exists "writer_project_known" boolean, add column if not exists "writer_origin" text, add column if not exists "recipient_project" text;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("project_key", "owner", "parties", "writer_project", "writer_person", "writer_recorded", "writer_decides", "writer_project_known", "writer_origin", "recipient_project") on "public"."artifact_versions" to dispatch_reader;
  end if;
end
$$;
