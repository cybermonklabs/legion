-- 20261221230533_check_states_verification_approval_remark.up.sql
--
-- An open pull request may still carry check states computed from Verification words that no
-- longer count. Mark the issues of each open pull request, attributed or linked, so the settler
-- reads the effective Verification version even if the issue, document and head do not change.
-- check_states_owe_pull_request checks the winning repository spelling before marking its issues.
--
-- This reads pull_request_heads and issue_external_links (ACCESS SHARE) and writes only the owed
-- marks. PostgreSQL delivers the notification at commit.
select check_states_owe_pull_request(pull.repo, pull.number)
from (
  select distinct on (lower(h.repo), h.number) h.repo, h.number
  from pull_request_heads h
  where h.state = 'open'
  order by lower(h.repo), h.number, h.repo
) pull
order by lower(pull.repo), pull.number;
