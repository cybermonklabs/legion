-- Class D: a form stores part of its document's text and names the owning version.
alter table public.artifact_version_forms enable row level security;
create policy viewer on public.artifact_version_forms for all to dispatch_app
	using (public.dispatch_rule_d(version_id)) with check (public.dispatch_rule_d(version_id));
create policy other_roles on public.artifact_version_forms for all to public
	using (not public.dispatch_request_role()) with check (not public.dispatch_request_role());
create policy limited_reader on public.artifact_version_forms as restrictive for select to dispatch_row_limited
	using (public.dispatch_limited_rule_d(version_id));
