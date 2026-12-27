-- Named operator grants follow the policies that protect their rows.
set local lock_timeout = '500ms';
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("subject_project", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties", "writer_project", "writer_person", "writer_recorded", "writer_decides", "writer_project_known", "writer_origin", "recipient_project") on "public"."events" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties", "writer_project", "writer_person", "writer_recorded", "writer_decides", "writer_project_known", "writer_origin", "recipient_project", "recipient_person", "recipient_decided") on "public"."messages" to dispatch_reader;
    grant select ("project_key", "target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."outbox_role_undelivered_notes" to dispatch_reader;
  end if;
end
$$;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (undelivered_role, undelivered_event_ids) on public.messages to dispatch_reader;
  end if;
end
$$;
insert into public.backlink_pending (kind, key) values ('everything', '');
