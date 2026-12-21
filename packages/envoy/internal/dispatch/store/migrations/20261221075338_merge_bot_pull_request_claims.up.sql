-- The merge bot keeps only the issue named by a pull request body's standalone
-- Dispatch line. An empty key means that a read found no line. No current row
-- means the bot has not read the claim. The head and event time fence a stale
-- read out after a push or edit. Exact external links still take precedence.
-- head_in_repo is whether the same read found the head branch in the pull
-- request's own repository: a fork's claim decides only the fork's own issue,
-- and its branch names no branch of the repository it targets.
--
-- This adds an empty table and index. It does not backfill or rewrite heads.
-- The foreign key briefly locks pull_request_heads while it is installed.
-- Older binaries neither read nor write this table; an image rollback can
-- leave it in place.
create table merge_bot_pull_request_claims (
    repo text not null,
    -- Pull-request numbers already use integer in pull_request_heads.number.
    -- squawk-ignore prefer-bigint-over-int
    number integer not null,
    head_sha text not null,
    updated_at timestamptz,
    body_issue_key text not null check (octet_length(body_issue_key) <= 21),
    head_in_repo boolean not null,
    primary key (repo, number),
    foreign key (repo, number) references pull_request_heads (repo, number) on delete cascade on update cascade
);

create index merge_bot_pull_request_claims_issue_repo on merge_bot_pull_request_claims (body_issue_key, lower(repo))
    where body_issue_key <> '';

create function merge_bot_linked_issue(p_url text) returns text language sql stable as $$
    select l.issue_key
    from issue_external_links l
    where lower(l.url) = lower(p_url)
    order by l.issue_key collate "C"
    limit 1
$$;

create function merge_bot_claimed_issue(p_head pull_request_heads, p_updated_at timestamptz default null)
returns text language sql stable as $$
    select coalesce(merge_bot_linked_issue((p_head).url), (
        select c.body_issue_key
        from merge_bot_pull_request_claims c
        where c.repo = (p_head).repo and c.number = (p_head).number and c.head_sha = (p_head).head_sha
            and c.updated_at is not distinct from (p_head).event_at
            and (p_updated_at is null or c.updated_at >= p_updated_at)
    ))
$$;

-- A link or body index proposes candidates. A stale claim or a link to another issue
-- can rule out a candidate when the caller reads merge_bot_claimed_issue at its head.
create function merge_bot_claim_candidates(p_issue text) returns table (repo text, number integer)
language sql stable as $$
    select lower(c.repo), c.number
    from merge_bot_pull_request_claims c
    where c.body_issue_key = p_issue and c.body_issue_key <> ''
    union
    select part[1] || '/' || part[2], case when pg_input_is_valid(part[3], 'integer') then part[3]::integer end
    from issue_external_links l
    cross join lateral regexp_match(lower(l.url), '^https://github[.]com/([^/]+)/([^/]+)/pull/([1-9][0-9]*)$') as parsed(part)
    where l.issue_key = p_issue
$$;

create function merge_window_issue_pulls(p_issue text, p_claim_repos text[]) returns table (repo text, number integer, head text)
language sql stable as $$
    select b.repo, b.number, b.head
    from merge_window_issue_pulls(p_issue) b
    where not lower(b.repo) = any(p_claim_repos)
    union all
    select w.repo, h.number, h.head_sha
    from merge_bot_claim_candidates(p_issue) c
    join merge_window_repositories w on lower(w.repo) = c.repo
    join pull_request_heads h on lower(h.repo) = c.repo and h.number = c.number
    where c.repo = any(p_claim_repos) and h.state = 'open' and h.checked_at is not null
        and merge_bot_claimed_issue(h) = p_issue
        and not exists (select from pull_request_link_reads l where l.repo = c.repo and l.number = h.number)
$$;

create function merge_window_journal_dispatch_changes(p_claim_repos text[]) returns void language sql as $$
    with taken as (
        delete from merge_window_dispatch_changes returning issue, repo, number, kind, source_id, changed_at
    ), config as (
        select array(select lower(unnest(p_claim_repos))) as repos
    )
    insert into merge_window_events (repo, number, head, kind, source, source_id, event_at)
    select distinct p.repo, p.number, p.head, t.kind, 'dispatch', t.source_id, t.changed_at
    from taken t cross join config c cross join lateral merge_window_issue_pulls(t.issue, c.repos) p
    where t.issue is not null
    union
    select w.repo, h.number, h.head_sha, t.kind, 'dispatch', t.source_id, t.changed_at
    from taken t
    join pull_request_heads h on lower(h.repo) = lower(t.repo) and h.number = t.number and h.state = 'open'
    join merge_window_repositories w on lower(w.repo) = lower(h.repo)
    where t.issue is null
    on conflict do nothing
$$;

create or replace function merge_window_journal_dispatch_changes() returns void language sql as $$
    select merge_window_journal_dispatch_changes('{}'::text[])
$$;
