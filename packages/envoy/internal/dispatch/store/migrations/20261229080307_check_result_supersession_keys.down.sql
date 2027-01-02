set local lock_timeout = '500ms';
create or replace function public.check_results_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[]; passed bigint;
begin
if tg_op = 'INSERT' then
else
  if not (new.project_key is distinct from old.project_key or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) then return null; end if;
  if (old.project_key is null and new.project_key is not null) or (old.target_project_keys is null and new.target_project_keys is not null and new.project_key is not distinct from old.project_key and new.id is not distinct from old.id) then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
    if not (started && array['check_result_retractions', 'write_suggestions']) then return null; end if;
  end if;
  perform 1 from public.check_results held where held.ctid = new.ctid for update;
if (started is null or 'check_result_retractions' = any(started)) then
update public.check_result_retractions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.result_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_check_result_retractions', (coalesce(nullif(current_setting('dispatch.keys_passed_check_result_retractions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'check_result_retractions' = any(started)) then
update public.check_result_retractions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.result_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_check_result_retractions', (coalesce(nullif(current_setting('dispatch.keys_passed_check_result_retractions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where t.suggested_kind = 'result' and p.id::text = t.suggested_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_write_suggestions', (coalesce(nullif(current_setting('dispatch.keys_passed_write_suggestions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (old).*) p where t.suggested_kind = 'result' and p.id::text = t.suggested_id;
get diagnostics passed = row_count;
if current_setting('dispatch.key_fill', true) <> '' then
  perform set_config('dispatch.keys_passed_write_suggestions', (coalesce(nullif(current_setting('dispatch.keys_passed_write_suggestions', true), ''), '0')::bigint + passed)::text, true);
end if;
end if;
end if;
return null;
end
$$;
revoke all on function public.check_results_row_security_propagate() from public;
drop trigger zz_row_security_stamp on public.check_result_supersessions;
drop trigger zz_row_security_stamp_unfilled on public.check_result_supersessions;
drop function public.check_result_supersessions_row_security_stamp();
alter table public.check_result_supersessions drop column project_key, drop column target_project_keys, drop column target_owner_required, drop column target_parties, drop column copied_project_keys, drop column copied_owner_required, drop column copied_parties;
