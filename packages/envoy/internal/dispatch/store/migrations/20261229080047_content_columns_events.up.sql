-- A row of events stores its project, its owner, the people it is meant for, who may read the items that it names or
-- whose words it copies, who wrote it and under which project and whom it was sent to. The columns have no default: an
-- earlier build writes without them.
set local lock_timeout = '3s';
alter table "public"."events" add column "subject_project" text, add column "owner" text, add column "parties" text[], add column "target_project_keys" text[], add column "target_owner_required" boolean, add column "target_parties" text[], add column "copied_project_keys" text[], add column "copied_owner_required" boolean, add column "copied_parties" text[], add column "writer_project" text, add column "writer_person" text, add column "writer_recorded" boolean, add column "writer_decides" boolean, add column "writer_project_known" boolean, add column "writer_origin" text, add column "recipient_project" text;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("subject_project", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties", "writer_project", "writer_person", "writer_recorded", "writer_decides", "writer_project_known", "writer_origin", "recipient_project") on "public"."events" to dispatch_reader;
  end if;
end
$$;
