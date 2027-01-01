-- A row of comments that a conversation with an agent holds stores its owner, the persons who read it and its second projects.
-- A constant default writes no stored row, and it is what the row of an issue or a document has, so none has to be filled again.
set local lock_timeout = '500ms';
alter table "public"."comments" add column "owner" text, add column "parties" text[], add column "target_project_keys" text[] default '{}', add column "target_owner_required" boolean default false, add column "target_parties" text[] default '{}', add column "copied_project_keys" text[] default '{}', add column "copied_owner_required" boolean default false, add column "copied_parties" text[] default '{}', add column "writer_project" text, add column "writer_person" text, add column "writer_recorded" boolean, add column "writer_decides" boolean, add column "writer_project_known" boolean, add column "writer_origin" text, add column "recipient_project" text, add column "recipient_person" text, add column "recipient_decided" text;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties", "writer_project", "writer_person", "writer_recorded", "writer_decides", "writer_project_known", "writer_origin", "recipient_project", "recipient_person", "recipient_decided") on "public"."comments" to dispatch_reader;
  end if;
end
$$;
