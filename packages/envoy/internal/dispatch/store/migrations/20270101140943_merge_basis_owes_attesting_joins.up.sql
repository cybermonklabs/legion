-- 20270101140943_merge_basis_owes_attesting_joins.up.sql
--
-- A move of a repository's protected base owes the check states of each issue with an open pull request on
-- that base and a stored task input (check_states_owe_merge_basis). Before this file it owed only an issue with
-- a non-attesting input, so a join whose stored inputs all attest got no mark when main moved: without the
-- merge bot, no settler read its pull request at the new base, and its merger waited. The settler's own read
-- (settleJoinedTaskMergesOnce) and the mark at a plan change (syncSelectedPlan) take any stored input too.
--
-- The function keeps its signature, its owner's rights and its search_path, which `create or replace`
-- takes back unless the text names them again (internal/dispatch/store/README.md, "A trigger function
-- that keeps something for everybody runs as its owner"). The release before this one reads and writes
-- nothing that the function changes, so it serves beside this one while the release rolls.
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
      and exists (select from workflow_task_attempt_inputs i where i.issue_key = h.issue_key)
  ) owed;
  return null;
end $$;
