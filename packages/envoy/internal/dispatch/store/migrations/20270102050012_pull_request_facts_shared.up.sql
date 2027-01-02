-- From this file on, the row of a pull request and the old places hold the same facts, whichever release writes: a trigger on
-- each of the three tables passes a change on. merge_bot_claimed_issue reads the row, and
-- check_scope_owe_branch_repository owes the checks of a pull request whose row learns that it comes from a fork.
--
-- The ten copies left out each row that another write held. This one copies what still differs under the locks, lets a fork
-- that the window confirmed decide, lets the row decide where an old place still says otherwise, and stops with the names of
-- the pull requests if anything differs after that.
--
-- A writer of a head row locks it with a read before it writes it, and only exclusive keeps that read out.
set local lock_timeout = '1s';
lock table public.pull_request_heads, public.pull_request_window_facts, public.merge_bot_pull_request_claims in exclusive mode nowait;

select public.copy_pull_request_facts(null);

-- GitHub's ids name the pull request here, because its row can stand under a former name of the repository.
update public.pull_request_heads h
set verified_head_repository = '', verified_repository_head_sha = h.head_sha, verified_repository_event_at = h.event_at,
    verified_repository_pull_repository_id = null, verified_repository_pull_request_id = null
from (select distinct number, verified_pull_repository_id, verified_pull_request_id, verified_repository_head_sha, verified_repository_event_at
    from public.pull_request_window_facts where verified_cross_repository) fork
where h.number = fork.number and h.pull_repository_id = fork.verified_pull_repository_id and h.pull_request_id = fork.verified_pull_request_id
    and h.head_sha = fork.verified_repository_head_sha and h.event_at = fork.verified_repository_event_at
    and not coalesce(lower(h.verified_head_repository) <> lower(h.repo)
        and (h.verified_repository_head_sha, h.verified_repository_event_at) = (h.head_sha, h.event_at), false);

-- No release calls this function: 20270102050002 to 20270102050012 alone do.
-- squawk-ignore ban-drop-function
drop function public.copy_pull_request_facts(integer);
alter table public.pull_request_heads validate constraint pull_request_heads_named_issue_key_check;

-- Where the copies differ, the record decides, and the old places get its answer.
-- A row of the window that does not know the repository of the branch learns it with its next write.
update public.pull_request_window_facts f
set cross_repository = lower(h.verified_head_repository) <> lower(h.repo),
    verified_cross_repository = case when f.verified_cross_repository is not null then lower(h.verified_head_repository) <> lower(h.repo) end
from public.pull_request_heads h
where lower(h.repo) = lower(f.repo) and h.number = f.number and h.verified_head_repository is not null
    and (f.cross_repository <> (lower(h.verified_head_repository) <> lower(h.repo))
        or f.verified_cross_repository <> (lower(h.verified_head_repository) <> lower(h.repo)));
update public.merge_bot_pull_request_claims c
set head_in_repo = lower(h.verified_head_repository) = lower(h.repo), verified_pull_repository_id = null, verified_pull_request_id = null
from public.pull_request_heads h
where h.repo = c.repo and h.number = c.number and c.head_in_repo <> (lower(h.verified_head_repository) = lower(h.repo));

do $$
declare
    apart text;
begin
    select string_agg(h.repo || '#' || h.number, ', ' order by h.repo, h.number) into apart
    from public.pull_request_heads h
    left join public.merge_bot_pull_request_claims c on c.repo = h.repo and c.number = h.number
    left join public.pull_request_window_facts f on lower(f.repo) = lower(h.repo) and f.number = h.number
    where (lower(h.verified_head_repository) <> lower(h.repo)) is distinct from coalesce(f.cross_repository, lower(h.verified_head_repository) <> lower(h.repo))
        or (lower(h.verified_head_repository) <> lower(h.repo)) is distinct from coalesce(f.verified_cross_repository, lower(h.verified_head_repository) <> lower(h.repo))
        or (lower(h.verified_head_repository) <> lower(h.repo)) is distinct from coalesce(not c.head_in_repo, lower(h.verified_head_repository) <> lower(h.repo))
        or f.number is not null and h.closed_seen_head_sha is distinct from f.closed_head
        or c.number is not null and (h.named_issue_key, h.named_issue_head_sha, h.named_issue_event_at) is distinct from (c.body_issue_key, c.head_sha, c.updated_at);
    if apart is not null then
        raise exception 'the record and the merge window disagree on the repository of the branch, on a pull request seen closed or on the issue that a text names: %', apart;
    end if;
end
$$;

create trigger pull_request_window_facts_from_head before insert or update of head_sha, updated_at, cross_repository, closed_head on public.pull_request_window_facts
    for each row execute function public.pull_request_window_facts_from_head();

create trigger pull_request_window_facts_to_head
    after update of cross_repository, verified_cross_repository, closed_head on public.pull_request_window_facts
    for each row execute function public.pull_request_window_facts_to_head();

create trigger pull_request_heads_to_window_facts_insert
    after insert on public.pull_request_heads
    for each row when (new.verified_head_repository is not null)
    execute function public.pull_request_heads_to_window_facts();
create trigger pull_request_heads_to_window_facts_update
    after update of verified_head_repository on public.pull_request_heads
    for each row when (new.verified_head_repository is not null and new.verified_head_repository is distinct from old.verified_head_repository)
    execute function public.pull_request_heads_to_window_facts();

create trigger pull_request_heads_take_window_sight after insert on public.pull_request_heads
    for each row execute function public.pull_request_heads_take_window_sight();

create trigger pull_request_heads_to_claims
    after update of named_issue_key, named_issue_head_sha, named_issue_event_at, verified_head_repository on public.pull_request_heads
    for each row when (new.named_issue_key is not null)
    execute function public.pull_request_heads_to_claims();

create trigger pull_request_claims_to_head
    after insert or update of head_sha, updated_at, body_issue_key, head_in_repo on public.merge_bot_pull_request_claims
    for each row execute function public.pull_request_claims_to_head();

create trigger check_scope_owe_branch_repository
    after update of event_at, verified_head_repository, verified_repository_head_sha, verified_repository_event_at
    on public.pull_request_heads
    for each row when (
        coalesce(new.verified_repository_head_sha = new.head_sha
            and new.verified_repository_event_at is not distinct from new.event_at
            and lower(new.verified_head_repository) not in (lower(new.repo), lower(coalesce(new.read_via, new.repo))), false)
        is distinct from
        coalesce(old.verified_repository_head_sha = old.head_sha
            and old.verified_repository_event_at is not distinct from old.event_at
            and lower(old.verified_head_repository) not in (lower(old.repo), lower(coalesce(old.read_via, old.repo))), false))
    execute function public.check_scope_owe_applicability();

create or replace function public.merge_bot_claimed_issue(p_head public.pull_request_heads, p_updated_at timestamp with time zone default null) returns text
    language sql stable
    as $$
    select coalesce(merge_bot_linked_issue((p_head).url), (
        select case when coalesce(not r.too_deep and lower(r.repo) = lower((p_head).repo), false) then (p_head).named_issue_key else '' end
        from check_states_issue_repo((p_head).named_issue_key) r
        where (p_head).named_issue_key is not null and (p_head).named_issue_head_sha = (p_head).head_sha
            and (p_head).named_issue_event_at is not distinct from (p_head).event_at
            and (p_updated_at is null or (p_head).named_issue_event_at >= p_updated_at)
    ))
$$;
