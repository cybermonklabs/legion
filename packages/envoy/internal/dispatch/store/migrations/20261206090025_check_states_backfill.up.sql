-- 20261206090025_check_states_backfill.up.sql
--
-- Marks owed every issue that holds an open pull request, attributed (its pull_request_heads row's
-- issue_key) or linked (a link of the issue names it, in any spelling of its repository the
-- rename pairs give, check_states_repo_spellings), once each, so the settler's first pass
-- publishes the check states that exist before anything else writes. It runs after every owe
-- trigger (20261206090017 to 20261206090024), so a write that lands while it runs, or after it, is
-- marked by its own trigger. A linked issue that resolves to the pull request's own repository is
-- marked too: such a mark settles nothing, and costs one settle of the issue.
--
-- It reads pull_request_heads and issue_external_links (ACCESS SHARE), which no write waits
-- behind, and writes only check_states_owed (20261206090012), through check_states_owe; the
-- notification each mark sends is delivered at this migration's commit. The census answers 0.
select check_states_owe(owed.issue_key)
from (
  select h.issue_key from pull_request_heads h
  where h.state = 'open' and h.issue_key is not null
  union
  select l.issue_key
  from (
    select issue_key, regexp_match(url, '^https://github\.com/([A-Za-z0-9][A-Za-z0-9_-]{0,38})/([A-Za-z0-9._-]+)/pull/([1-9][0-9]{0,8})$') as part
    from issue_external_links
  ) l
  join pull_request_heads h
    on lower(h.repo) = any(check_states_repo_spellings(lower(l.part[1] || '/' || l.part[2])))
   and h.number = l.part[3]::integer and h.state = 'open'
  where l.part is not null and l.part[2] not in ('.', '..')
) owed
order by owed.issue_key;
