-- 20261217195940_check_states_sha256_remark.up.sql
--
-- Marks owed, once, every issue that holds an open pull request, attributed (its
-- pull_request_heads row's issue_key) or linked (a link of the issue names it, in any letter case of
-- its repository's name, check_states_repo_spellings), whose head or one of whose former heads is a
-- SHA-256 repository's commit, 64 digits. A release before 20261217175329 refused every such head,
-- and one between that and this drops a settle's marks for good where Postgres refuses a row
-- (api's checkStateRefusal), so such an issue may hold no mark while its states were never
-- stored, and the results this release first admits at its commits were never placed. The
-- settler's next pass computes each of them with this release's rules.
--
-- It reads pull_request_heads, pull_request_former_heads and issue_external_links (ACCESS SHARE),
-- which no write waits behind, and writes only check_states_owed through check_states_owe; the
-- notification each mark sends is delivered at this migration's commit.
with sha256_pulls as (
  select h.repo, h.number, h.issue_key
  from pull_request_heads h
  where h.state = 'open'
    and (length(h.head_sha) = 64
         or exists (select 1 from pull_request_former_heads f
                    where f.repo = h.repo and f.number = h.number and length(f.head_sha) = 64))
)
select check_states_owe(owed.issue_key)
from (
  select p.issue_key from sha256_pulls p where p.issue_key is not null
  union
  select l.issue_key
  from (
    select issue_key, regexp_match(url, '^https://github\.com/([A-Za-z0-9][A-Za-z0-9_-]{0,38})/([A-Za-z0-9._-]+)/pull/([1-9][0-9]{0,8})$') as part
    from issue_external_links
  ) l
  join sha256_pulls p
    on lower(p.repo) = any(check_states_repo_spellings(lower(l.part[1] || '/' || l.part[2])))
   and p.number = l.part[3]::integer
  where l.part is not null and l.part[2] not in ('.', '..')
) owed
order by owed.issue_key;
