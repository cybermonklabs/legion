-- These columns are added after the read-role cutover in fresh migration order.
do $$
declare
  present text[];
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader')
      and exists (select from pg_catalog.pg_attribute
                   where attrelid = to_regclass('public.artifact_version_forms')
                     and attname = 'task_run_starts' and attnum > 0 and not attisdropped) then
    grant select (task_run_starts) on public.artifact_version_forms to dispatch_reader;
  end if;
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    present := array(select attname::text from pg_catalog.pg_attribute
                      where attrelid = to_regclass('public.pull_request_heads')
                        and attnum > 0 and not attisdropped);
    if 'commit_keys_head' = any (present) then
      grant select (commit_keys_head) on public.pull_request_heads to dispatch_reader;
    end if;
    if 'commit_keys_base' = any (present) then
      grant select (commit_keys_base) on public.pull_request_heads to dispatch_reader;
    end if;
    if 'commit_keys' = any (present) then
      grant select (commit_keys) on public.pull_request_heads to dispatch_reader;
    end if;
    if 'commit_trailer_keys' = any (present) then
      grant select (commit_trailer_keys) on public.pull_request_heads to dispatch_reader;
    end if;
    if 'commit_keys_version' = any (present) then
      grant select (commit_keys_version) on public.pull_request_heads to dispatch_reader;
    end if;
    if 'read_inputs_digest' = any (present) then
      grant select (read_inputs_digest) on public.pull_request_heads to dispatch_reader;
    end if;
    if to_regclass('public.issue_folds') is not null then
      grant select (key, project_key, key_folded, title_folded) on public.issue_folds to dispatch_reader;
    end if;
    if to_regclass('public.issues_never_appended') is not null then
      grant select (key) on public.issues_never_appended to dispatch_reader;
    end if;
  end if;
end
$$;
