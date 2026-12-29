-- The links and merge batches that were stored before 20261229043000's triggers leave the mark that a new one leaves.
-- It reads both tables once and locks no row of them. The worker job "pull request claim marks" settles the marks one by one.
-- It changes nothing that an image rollback would have to undo.
select public.mark_unknown_pull_requests(array_agg(named.repo), array_agg(named.number))
from (
    select p.repo, p.number from public.issue_external_links l cross join lateral public.linked_pull_request(l.url) p
    union
    select s.repo, p.number from public.merge_bot_stagings s cross join lateral public.staged_pull_requests(s.members) p(number)
) named;
