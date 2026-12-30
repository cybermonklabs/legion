-- 20261230080320_verification_pr_issue.up.sql: the issue that owns a pull request, for every reader
-- of Dispatch verification.
--
-- The pull request's stored head row comes first: of its rows under the case spellings of the
-- repository, the one whose repository sorts first, as delivery.HeadWinsItsSpellings picks it, so
-- every reader of the pull request reads the same row. Where that row names no issue, the least
-- issue key that links the pull request from another repository owns it
-- (check_states_link_holders). The answer is null where neither names one.
create or replace function verification_pr_issue(p_repo text, p_number integer) returns text
  language sql stable
  as $$
  select coalesce(
    (select h.issue_key from pull_request_heads h
     where lower(h.repo) = lower(p_repo) and h.number = p_number
     order by h.repo limit 1),
    (select min(holder) from check_states_link_holders(array[lower(p_repo)], p_number) holder))
$$;
