-- The functions that copy the facts of a pull request to its row and keep the row and the old places equal. They stand in a
-- file of their own because a function locks no table. 20270102050012 installs their triggers and drops the copy.
--
-- Brings three facts that the merge window and the claims hold into the row of each pull request (the record). Of several answers on the repository
-- of the branch for the present commit and event, one with GitHub's ids of this pull request decides before one without them.
-- Among the others the order is the row, the claims, the window. 20270102050012 then lets a fork that the window confirmed
-- decide over each of them.
-- A row with no answer at all takes one of an earlier commit, with that commit, and it decides nothing.
-- A name that nobody stored is '', and it never gets ids: '' with ids says that GitHub knows no repository any more.
-- p_part is one of ten parts, 8 and 9 for the open pull requests, and null is every pull request. The copy of a part runs
-- beside other writes. So it leaves out each row that one of them holds or has changed, and it waits for none of them.
create function public.copy_pull_request_facts(p_part integer) returns void
    language sql
    as $$
    with read as (
        select h.repo, h.number, h.xmin as version, c as claim, f as facts,
            case when present.own and identified.own then null
                when present.claim and identified.claim then 'claim'
                when present.confirmed and identified.confirmed then 'confirmed'
                when present.own then null
                when present.claim then 'claim'
                when present.confirmed then 'confirmed'
                when present.seen then 'seen'
                when h.verified_head_repository is not null then null
                when c.head_in_repo is not null then 'claim'
                when f.verified_cross_repository is not null then 'confirmed'
                when f.cross_repository is not null then 'seen' end as source,
            case when f.number is null then h.closed_seen_head_sha else f.closed_head end as closed_seen,
            case when c.number is null then h.named_issue_key else c.body_issue_key end as issue,
            case when c.number is null then h.named_issue_head_sha else c.head_sha end as issue_head,
            case when c.number is null then h.named_issue_event_at else c.updated_at end as issue_event,
            (h.closed_seen_head_sha, h.named_issue_key, h.named_issue_head_sha, h.named_issue_event_at) as stored
        from public.pull_request_heads h
        left join public.merge_bot_pull_request_claims c on c.repo = h.repo and c.number = h.number
        left join public.pull_request_window_facts f on lower(f.repo) = lower(h.repo) and f.number = h.number
        cross join lateral (select
            h.verified_head_repository is not null and (h.verified_repository_head_sha, h.verified_repository_event_at) is not distinct from (h.head_sha, h.event_at) as own,
            c.head_in_repo is not null and (c.head_sha, c.updated_at) is not distinct from (h.head_sha, h.event_at) as claim,
            f.verified_cross_repository is not null and (f.verified_repository_head_sha, f.verified_repository_event_at) is not distinct from (h.head_sha, h.event_at) as confirmed,
            f.cross_repository is not null and (f.head_sha, f.event_at) is not distinct from (h.head_sha, h.event_at) as seen) present
        cross join lateral (select
            (h.verified_repository_pull_repository_id, h.verified_repository_pull_request_id) = (h.pull_repository_id, h.pull_request_id) as own,
            (c.verified_pull_repository_id, c.verified_pull_request_id) = (h.pull_repository_id, h.pull_request_id) as claim,
            (f.verified_pull_repository_id, f.verified_pull_request_id) = (h.pull_repository_id, h.pull_request_id) as confirmed) identified
        where (c.number is not null or f.number is not null)
            and (p_part is null or p_part = case when h.state = 'open' then 8 + h.number % 2 else h.number % 8 end)
    ), said as (
        select r.repo, r.number, r.version, r.source, r.closed_seen, r.issue, r.issue_head, r.issue_event,
            case r.source when 'claim' then not (r.claim).head_in_repo when 'confirmed' then (r.facts).verified_cross_repository
                when 'seen' then (r.facts).cross_repository end as from_fork,
            case r.source when 'claim' then (r.claim).head_sha when 'confirmed' then (r.facts).verified_repository_head_sha
                when 'seen' then (r.facts).head_sha end as head_sha,
            case r.source when 'claim' then (r.claim).updated_at when 'confirmed' then (r.facts).verified_repository_event_at
                when 'seen' then (r.facts).event_at end as event_at,
            case r.source when 'claim' then (r.claim).verified_pull_repository_id when 'confirmed' then (r.facts).verified_pull_repository_id end as repository_id,
            case r.source when 'claim' then (r.claim).verified_pull_request_id when 'confirmed' then (r.facts).verified_pull_request_id end as pull_id
        from read r
        where r.source is not null or r.stored is distinct from (r.closed_seen, r.issue, r.issue_head, r.issue_event)
    ), held as (
        select said.*, case
            when said.source is null or (lower(h.verified_head_repository) <> lower(h.repo)) = said.from_fork then h.verified_head_repository
            when said.from_fork then '' else h.repo end as head_repository
        from public.pull_request_heads h
        join said on said.repo = h.repo and said.number = h.number and said.version = h.xmin
        for no key update of h skip locked
    )
    update public.pull_request_heads h
    set verified_head_repository = held.head_repository,
        verified_repository_head_sha = case when held.source is null then h.verified_repository_head_sha else held.head_sha end,
        verified_repository_event_at = case when held.source is null then h.verified_repository_event_at else held.event_at end,
        verified_repository_pull_repository_id = case when held.source is null then h.verified_repository_pull_repository_id
            when held.head_repository <> '' then held.repository_id end,
        verified_repository_pull_request_id = case when held.source is null then h.verified_repository_pull_request_id
            when held.head_repository <> '' then held.pull_id end,
        closed_seen_head_sha = held.closed_seen, named_issue_key = held.issue, named_issue_head_sha = held.issue_head,
        named_issue_event_at = held.issue_event
    from held
    where h.repo = held.repo and h.number = held.number
$$;

-- Every write of both builds that can change the repository or the sight of the facts starts with an insert of their row. So
-- the insert locks the head row, as the writer of the head row does before it writes the facts. Where there is no head row,
-- it takes the named lock of the head, which each writer takes before it makes the row, and looks for the row again. It
-- leaves the named lock out where the row exists, because a write of check results keeps that lock while it sends them.
-- The read of GitHub's merge queue inserts the facts of several pull requests, without their repository or sight, and
-- another write locks several of them in another order. So that read takes neither. A write of the head row does not see such
-- an insert until it commits, so the insert gets the sight alone, and the next write of the facts brings the repository.
create function public.pull_request_window_facts_from_head() returns trigger
    language plpgsql security definer
    set search_path to pg_catalog, public, pg_temp
    as $$
declare
    from_fork boolean;
    closed_seen text;
begin
    if tg_op = 'INSERT' and not new.queued then
        perform from public.pull_request_heads h where lower(h.repo) = lower(new.repo) and h.number = new.number for no key update;
        if not found then
            perform pg_advisory_xact_lock(hashtextextended('pull-request-link-read:' || lower(new.repo) || '#' || new.number, 0));
            perform from public.pull_request_heads h where lower(h.repo) = lower(new.repo) and h.number = new.number for no key update;
        end if;
    end if;
    select lower(h.verified_head_repository) <> lower(h.repo), h.closed_seen_head_sha into from_fork, closed_seen
    from public.pull_request_heads h
    where lower(h.repo) = lower(new.repo) and h.number = new.number;
    if not found then
        return new;
    end if;
    if tg_op = 'INSERT' then
        if not new.queued then
            new.cross_repository := coalesce(new.cross_repository, from_fork);
        end if;
        new.closed_head := coalesce(new.closed_head, closed_seen);
        return new;
    end if;
    if new.cross_repository is not distinct from old.cross_repository then
        new.cross_repository := coalesce(from_fork, new.cross_repository);
    end if;
    if new.closed_head is not distinct from old.closed_head then
        new.closed_head := closed_seen;
    end if;
    return new;
end
$$;

create function public.pull_request_window_facts_to_head() returns trigger
    language plpgsql security definer
    set search_path to pg_catalog, public, pg_temp
    as $$
declare
    confirmed boolean := coalesce(new.verified_cross_repository is not null
        and new.verified_repository_head_sha = new.head_sha
        and new.verified_repository_event_at is not distinct from new.event_at, false);
    from_fork boolean := case when confirmed then new.verified_cross_repository else new.cross_repository end;
begin
    if new.closed_head is distinct from old.closed_head then
        update public.pull_request_heads h set closed_seen_head_sha = new.closed_head
        where lower(h.repo) = lower(new.repo) and h.number = new.number
            and h.closed_seen_head_sha is distinct from new.closed_head;
    end if;
    update public.pull_request_heads h
    set verified_head_repository = case
            when (lower(h.verified_head_repository) <> lower(h.repo)) = from_fork then h.verified_head_repository
            when from_fork then '' else h.repo end,
        verified_repository_head_sha = new.head_sha,
        verified_repository_event_at = new.event_at,
        (verified_repository_pull_repository_id, verified_repository_pull_request_id) = (
            select new.verified_pull_repository_id, new.verified_pull_request_id
            where confirmed and not (from_fork and lower(h.verified_head_repository) in ('', lower(h.repo))))
    where from_fork is not null and lower(h.repo) = lower(new.repo) and h.number = new.number
        and (h.verified_head_repository is null
            or new.head_sha = h.head_sha and new.event_at is not distinct from h.event_at
                and (h.verified_repository_head_sha is distinct from h.head_sha
                    or h.verified_repository_event_at is distinct from h.event_at
                    or confirmed and h.verified_repository_pull_request_id is null
                        and not (from_fork and lower(h.verified_head_repository) in ('', lower(h.repo)))
                    or confirmed and from_fork and lower(h.verified_head_repository) = lower(h.repo)
                        and (new.verified_pull_repository_id, new.verified_pull_request_id) = (h.pull_repository_id, h.pull_request_id)));
    return null;
end
$$;

create function public.pull_request_heads_to_window_facts() returns trigger
    language plpgsql security definer
    set search_path to pg_catalog, public, pg_temp
    as $$
begin
    update public.pull_request_window_facts f
    set cross_repository = lower(new.verified_head_repository) <> lower(new.repo)
    where f.repo = lower(new.repo) and f.number = new.number
        and f.cross_repository is distinct from (lower(new.verified_head_repository) <> lower(new.repo));
    return null;
end
$$;

-- The older build can write a sight before the record has the pull request.
create function public.pull_request_heads_take_window_sight() returns trigger
    language plpgsql security definer
    set search_path to pg_catalog, public, pg_temp
    as $$
begin
    update public.pull_request_heads h set closed_seen_head_sha = f.closed_head
    from (select k.closed_head from public.pull_request_window_facts k
        where k.repo = lower(new.repo) and k.number = new.number for no key update) f
    where f.closed_head is not null and h.repo = new.repo and h.number = new.number and h.closed_seen_head_sha is null;
    return null;
end
$$;

create function public.pull_request_heads_to_claims() returns trigger
    language plpgsql security definer
    set search_path to pg_catalog, public, pg_temp
    as $$
declare
    own boolean := lower(new.verified_head_repository) = lower(new.repo);
    confirmed boolean := coalesce(new.verified_repository_head_sha = new.named_issue_head_sha
        and new.verified_repository_event_at is not distinct from new.named_issue_event_at, false);
begin
    insert into public.merge_bot_pull_request_claims as claim (repo, number, head_sha, updated_at, body_issue_key, head_in_repo,
        verified_pull_repository_id, verified_pull_request_id)
    select new.repo, new.number, new.named_issue_head_sha, new.named_issue_event_at, new.named_issue_key, coalesce(own, true),
        case when confirmed then new.verified_repository_pull_repository_id end,
        case when confirmed then new.verified_repository_pull_request_id end
    -- A claim cannot say that the repository is not known, so a new one waits until it is.
    where own is not null
        or exists (select from public.merge_bot_pull_request_claims c where c.repo = new.repo and c.number = new.number)
    on conflict (repo, number) do update
    set head_sha = excluded.head_sha, updated_at = excluded.updated_at, body_issue_key = excluded.body_issue_key,
        head_in_repo = coalesce(own, claim.head_in_repo),
        verified_pull_repository_id = excluded.verified_pull_repository_id,
        verified_pull_request_id = excluded.verified_pull_request_id
    where (claim.head_sha, claim.updated_at, claim.body_issue_key) is distinct from (excluded.head_sha, excluded.updated_at, excluded.body_issue_key)
        or claim.head_in_repo <> own;
    return null;
end
$$;

create function public.pull_request_claims_to_head() returns trigger
    language plpgsql security definer
    set search_path to pg_catalog, public, pg_temp
    as $$
begin
    if pg_trigger_depth() > 1 then
        return null;
    end if;
    update public.pull_request_heads h
    set named_issue_key = new.body_issue_key, named_issue_head_sha = new.head_sha, named_issue_event_at = new.updated_at,
        verified_head_repository = coalesce(h.verified_head_repository, case when new.head_in_repo then h.repo else '' end),
        verified_repository_head_sha = case when h.verified_head_repository is null then new.head_sha else h.verified_repository_head_sha end,
        verified_repository_event_at = case when h.verified_head_repository is null then new.updated_at else h.verified_repository_event_at end
    where h.repo = new.repo and h.number = new.number
        and ((h.named_issue_key, h.named_issue_head_sha, h.named_issue_event_at) is distinct from (new.body_issue_key, new.head_sha, new.updated_at)
            or h.verified_head_repository is null);
    return null;
end
$$;

revoke all on function public.pull_request_window_facts_from_head() from public;
revoke all on function public.pull_request_window_facts_to_head() from public;
revoke all on function public.pull_request_heads_to_window_facts() from public;
revoke all on function public.pull_request_heads_take_window_sight() from public;
revoke all on function public.pull_request_heads_to_claims() from public;
revoke all on function public.pull_request_claims_to_head() from public;
