-- delivery_pull_requests.attribution_commit_list_cut says whether the commit list that
-- attribution_commit_keys come from was cut (githubapp.CommitList.Cut). The walk of the stored rows
-- gives it to a head row whose credit it moves (AttributePullRequests). Null is that no read said,
-- as for every row stored before this column and every row the release before writes; a move from
-- such a row leaves the head row's commit_list_read null, so the reconcile reads its list.
set local lock_timeout = '3s';
alter table public.delivery_pull_requests add column attribution_commit_list_cut boolean;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (attribution_commit_list_cut) on public.delivery_pull_requests to dispatch_reader;
  end if;
end
$$;
