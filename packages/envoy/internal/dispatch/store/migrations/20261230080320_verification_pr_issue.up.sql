-- 20261230080320_verification_pr_issue.up.sql: the issue that owns a pull request, for every reader
-- of Dispatch verification.
--
-- The pull request's stored head row comes first: a pull request has one row, whatever the case
-- spelling of its repository (pull_request_heads_one_row). Where that row names no issue, the least
-- issue key that links the pull request from another repository owns it
-- (check_states_link_holders), but only where the row was read in its own repository: a row read
-- through another repository (read_via) is no linked pull request of any issue, as the issue's
-- stored heads leave it out (delivery.HeadsAttributedTo). The answer is null where neither names one.
create or replace function verification_pr_issue(p_repo text, p_number integer) returns text
  language sql stable
  as $$
  with head as (
    select h.issue_key, h.read_via from pull_request_heads h
    where lower(h.repo) = lower(p_repo) and h.number = p_number)
  select coalesce(
    (select issue_key from head),
    (select min(holder) from check_states_link_holders(array[lower(p_repo)], p_number) holder
     where not exists (select 1 from head where read_via is not null)))
$$;
