-- 20261221052959_check_states_sha256_remark.up.sql
--
-- Marks owed, once, every issue the settler reads an open pull request for, through
-- check_states_owe_pull_request (20261206090012), where the pull request's head or one of its
-- former heads is a SHA-256 repository's commit, 64 digits: the function resolves the row that wins
-- among the pull request's letter-case spellings, marks nothing unless that row is open, and marks
-- its issue and every issue that links it (check_states_link_holders), as the settler reads them
-- (delivery's HeadsAttributedTo). A release before 20261217175329 refused every such head, and one
-- between that and this drops a settle's marks for good where Postgres refuses a row (api's
-- checkStateRefusal), so such an issue may hold no mark while its states were never stored, and the
-- results this release first admits at its commits were never placed. The settler's next pass
-- computes each of them with this release's rules.
--
-- A former head is matched in any letter case of the pull request's repository, as the settler
-- reads former heads. Each pull request is called once; an issue two of them mark holds two marks,
-- which one settle deletes together.
--
-- It reads pull_request_heads, pull_request_former_heads and issue_external_links (ACCESS SHARE),
-- which no write waits behind, and writes only check_states_owed through check_states_owe; the
-- notification each mark sends is delivered at this migration's commit.
select check_states_owe_pull_request(pull.repo, pull.number)
from (
  select distinct on (lower(h.repo), h.number) h.repo, h.number
  from pull_request_heads h
  where h.state = 'open'
    and (length(h.head_sha) = 64
         or exists (select 1 from pull_request_former_heads f
                    where lower(f.repo) = lower(h.repo) and f.number = h.number and length(f.head_sha) = 64))
  order by lower(h.repo), h.number, h.repo
) pull
order by lower(pull.repo), pull.number;
