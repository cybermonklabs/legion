-- These columns are added after the read-role cutover in fresh migration order.
do $$
declare
  present record;
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  for present in
    select a.attrelid::regclass as relation,
           string_agg(quote_ident(a.attname), ', ' order by a.attnum) as columns
      from (values
      ('artifact_version_forms', '{task_run_starts}'::text[]),
      ('issue_folds', '{key, key_folded, project_key, title_folded}'::text[]),
      ('issues_never_appended', '{key}'::text[]),
      ('pull_request_heads', '{commit_keys, commit_keys_base, commit_keys_head,
        commit_keys_version, commit_trailer_keys, read_inputs_digest}'::text[])
      ) as readable (relation, columns)
      join pg_catalog.pg_attribute a on a.attrelid = to_regclass('public.' || readable.relation)
       and a.attname = any (readable.columns) and a.attnum > 0 and not a.attisdropped
     group by a.attrelid
  loop
    execute format('grant select (%s) on %s to dispatch_reader', present.columns, present.relation);
  end loop;
end
$$;
