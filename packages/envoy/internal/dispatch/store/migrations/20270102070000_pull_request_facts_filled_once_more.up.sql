-- Copies once more, from the claims of the merge bot and the facts of the merge window, what the row of a pull request does
-- not have. An older build can write there before the row exists, and the triggers of 20270102050012 pass such a write on only
-- when the row comes. The next files then let every reader take the row, and drop the old places.
update public.pull_request_heads h
set verified_head_repository = case when f.cross_repository then '' else h.repo end,
    verified_repository_head_sha = f.head_sha, verified_repository_event_at = f.event_at,
    verified_repository_pull_repository_id = null, verified_repository_pull_request_id = null
from public.pull_request_window_facts f
where lower(h.repo) = lower(f.repo) and h.number = f.number
    and f.cross_repository is not null and h.verified_head_repository is null;
update public.pull_request_heads h
set closed_seen_head_sha = f.closed_head
from public.pull_request_window_facts f
where lower(h.repo) = lower(f.repo) and h.number = f.number
    and f.closed_head is not null and h.closed_seen_head_sha is null;
update public.pull_request_heads h
set named_issue_key = c.body_issue_key, named_issue_head_sha = c.head_sha, named_issue_event_at = c.updated_at
from public.merge_bot_pull_request_claims c
where c.repo = h.repo and c.number = h.number and h.named_issue_key is null;
