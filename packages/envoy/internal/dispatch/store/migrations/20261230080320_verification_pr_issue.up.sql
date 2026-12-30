-- 20261230080320_verification_pr_issue.up.sql: the issue that owns a pull request, for every reader
-- of Dispatch verification.
--
-- The stored head row's issue comes first. A pull request whose row names no issue belongs to the
-- least issue key that links it from another repository (check_states_link_holders). The answer is
-- null where neither exists. The repository is compared in lower case.
create or replace function verification_pr_issue(p_repo text, p_number integer) returns text
  language sql stable
  as $$
  select coalesce(
    (select h.issue_key from pull_request_heads h
     where lower(h.repo) = lower(p_repo) and h.number = p_number and h.issue_key is not null
     order by h.issue_key limit 1),
    (select min(holder) from check_states_link_holders(array[lower(p_repo)], p_number) holder))
$$;
