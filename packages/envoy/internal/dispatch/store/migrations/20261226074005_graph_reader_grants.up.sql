-- Existing read-role logins retain named access to graph, priority and workflow protection columns.
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("project_key") on "public"."issue_resolved" to dispatch_reader;
    grant select ("project_key", "owner", "parties") on "public"."priority_nodes" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."priority_tuples" to dispatch_reader;
    grant select ("project_key", "owner", "parties", "writer_project", "writer_person", "writer_recorded", "writer_decides", "writer_project_known", "writer_origin", "recipient_project") on "public"."workflow_nodes" to dispatch_reader;
  end if;
end
$$;
