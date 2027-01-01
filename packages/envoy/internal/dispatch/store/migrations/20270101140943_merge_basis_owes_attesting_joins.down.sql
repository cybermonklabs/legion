create or replace function public.check_states_owe_merge_basis() returns trigger
    language plpgsql security definer
    set search_path to 'pg_catalog', 'public', 'pg_temp'
    as $$
declare
  prior_branch text;
begin
  if tg_op = 'UPDATE' then
    if new.base_sha = old.base_sha and new.default_branch = old.default_branch then
      return null;
    end if;
    prior_branch := old.default_branch;
  end if;
  perform check_states_owe(owed.issue_key)
  from (
    select distinct h.issue_key
    from pull_request_heads h
    where lower(h.repo) = new.repo and h.state = 'open' and h.attribution_complete
      and h.base_ref in (new.default_branch, prior_branch)
      and exists (select from workflow_task_attempt_inputs i where i.issue_key = h.issue_key and not i.attests)
  ) owed;
  return null;
end $$;
delete from schema_migrations where version = 20270101140943;
