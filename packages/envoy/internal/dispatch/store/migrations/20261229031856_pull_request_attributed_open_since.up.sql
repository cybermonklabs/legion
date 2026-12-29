-- Keep the recorded time of an exact, attributed open observation across upgrade.
-- facts_at is the facts-bearing read time, and checked_at can also be stamped by a failed read.
-- A kept attribution can reuse its check time, so require it to reach the current event and reopen.
-- This dates the wait from the retained observation, which may be later than the first such read.
-- When the row has exact head proof but lacks that time, leave it unread for bounded reconciliation.
alter table pull_request_heads add column attributed_open_since timestamptz;

with retained as (
    select repo, number,
        case when facts_at = checked_at and facts_at >= greatest(event_at, reopen_event_at)
            then facts_at end as observed_at
    from pull_request_heads
    where state = 'open' and issue_key is not null and attribution_complete
        and pull_repository_id > 0 and pull_request_id > 0
        and head_sha <> '' and event_at is not null
        and lower(verified_head_repository) = lower(repo)
        and verified_repository_head_sha = head_sha
        and verified_repository_event_at = event_at
        and checked_at is not null
)
update pull_request_heads h
set attributed_open_since = retained.observed_at,
    checked_at = retained.observed_at
from retained
where h.repo = retained.repo and h.number = retained.number;

create function pull_request_attributed_open_since() returns trigger language plpgsql as $$
begin
    if new.state <> 'open' or new.issue_key is null or not new.attribution_complete
        or coalesce(new.pull_repository_id, 0) <= 0 or coalesce(new.pull_request_id, 0) <= 0
        or new.head_sha = '' or new.event_at is null
        or lower(new.verified_head_repository) is distinct from lower(new.repo)
        or new.verified_repository_head_sha is distinct from new.head_sha
        or new.verified_repository_event_at is distinct from new.event_at then
        new.attributed_open_since := null;
    elsif tg_op = 'INSERT' then
        new.attributed_open_since := clock_timestamp();
    elsif old.attributed_open_since is null
        or (new.issue_key, new.head_sha, new.pull_repository_id, new.pull_request_id)
            is distinct from (old.issue_key, old.head_sha, old.pull_repository_id, old.pull_request_id)
        or (new.reopen_event_at = new.event_at and new.reopen_event_at is distinct from old.reopen_event_at) then
        new.attributed_open_since := clock_timestamp();
    end if;
    return new;
end;
$$;

create trigger pull_request_attributed_open_since before insert or update of
    repo, state, issue_key, attribution_complete, head_sha, event_at, pull_repository_id, pull_request_id,
    verified_head_repository, verified_repository_head_sha, verified_repository_event_at, reopen_event_at
    on pull_request_heads for each row execute function pull_request_attributed_open_since();
