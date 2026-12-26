-- Restore the gate's definition from 20261221220000 before removing its helper.
create or replace function merge_bot_claimed_heads(p_repo text, p_issue text, p_broad integer[], p_requested integer)
returns table (repo text, number integer, head_sha text, head_ref text, checked_at timestamptz,
    event_at timestamptz, in_repo boolean, issue_key text, unread boolean)
language sql stable as $$
    with candidates as materialized (
        select c.number from merge_bot_claim_candidates(p_issue) c where c.repo = lower(p_repo)
        union
        select unnest(p_broad)
    ), claims as materialized (
        select h.repo, h.number, h.head_sha, h.head_ref, h.checked_at, h.event_at, h.url,
            coalesce(c.head_in_repo, not f.cross_repository, true) as in_repo,
            merge_bot_claimed_issue(h) as issue_key,
            h.checked_at is null or exists (
                select from pull_request_link_reads l where l.repo = lower(h.repo) and l.number = h.number
            ) as unread
        from candidates n join pull_request_heads h on h.number = n.number and lower(h.repo) = lower(p_repo)
        left join merge_bot_pull_request_claims c on c.repo = h.repo and c.number = h.number
        left join pull_request_window_facts f on lower(f.repo) = lower(h.repo) and f.number = h.number
        where h.state = 'open'
    )
    select k.repo, k.number, k.head_sha, case when k.in_repo then k.head_ref else '' end, k.checked_at, k.event_at,
        k.in_repo, k.issue_key, k.unread
    from claims k
    where (k.issue_key = p_issue or k.unread or k.issue_key is null)
        and (k.in_repo or k.number = p_requested or merge_bot_linked_issue(k.url) is not null)
$$;

drop function pull_request_head_in_repo(text, integer);
