-- pull_request_heads.commit_list_read says whether the commit list a head row's credit can rest on
-- was cut: GitHub lists at most 250 commits of a pull request, and a comparison is read for its
-- first 500. It names the state the pull request was read in: open and merged for a whole list,
-- open_cut and merged_cut for a cut one, and merged_unread for a merged pull request whose list
-- GitHub refused for good. Null is that no read said, as for every row stored before this column
-- and every row the release before writes; the reconcile reads such a merged row once more where a
-- commit message credits it (ListStalePullRequestHeads). The head upsert writes it
-- (UpsertPullRequestHead), and the results read answers from it.
--
-- pull_request_heads.incomplete_read_id is the log_id of the request whose write left the row
-- incomplete, so a line that reports the row can name the line that says why. A complete write
-- clears it, and the release before leaves it as it is.
--
-- Neither column has a default, since the release before writes without them, and every stored row
-- holds null, so the check is added not valid and reads no stored row.
set local lock_timeout = '3s';
alter table public.pull_request_heads
    add column commit_list_read text,
    add column incomplete_read_id text,
    add constraint pull_request_heads_commit_list_read
        check (commit_list_read in ('open', 'open_cut', 'merged', 'merged_cut', 'merged_unread')) not valid;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (commit_list_read, incomplete_read_id) on public.pull_request_heads to dispatch_reader;
  end if;
end
$$;
