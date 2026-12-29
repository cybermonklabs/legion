-- An issue's link or a merge batch can name a pull request that Dispatch does not store. Until its words are read, nobody
-- knows whose it is. So each such name leaves a mark with an empty commit, from which settle_pull_request_item_claim_marks
-- makes an item that counts as unread, and the worker job "unread pull request words" reads it. No list reads the items.
-- A link to /issues/<number> can be a pull request too, and is left out: the item would never be read as one.
-- Creating a trigger blocks the writers of its table until this transaction ends, which is milliseconds. So the names that
-- are stored already leave their marks in the next migration, after these triggers are there, and none is missed.
-- Both fire on an insert alone: no server changes the address of a link or the members of a batch, and an update of a row's
-- keys must not search here.
-- An image rollback leaves the triggers in place: the release before settles such marks in the same way.
set local lock_timeout = '3s';

create function public.mark_unknown_pull_requests(p_repos text[], p_numbers integer[]) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
-- The items are few at first, and a plan from then would read all of them for as long as a session keeps it.
set plan_cache_mode = force_custom_plan as $$
declare
    v_writes jsonb;
begin
    select jsonb_agg(jsonb_build_object('repo', n.repo, 'number', n.number, 'head_sha', '') order by n.repo, n.number) into v_writes
    from (select distinct regexp_replace(lower(p.repo), '\.git$', '') as repo, p.number from unnest(p_repos, p_numbers) p(repo, number)) n
    where not exists (select from public.pull_request_items i where i.repo = n.repo and i.number = n.number)
        and not exists (select from public.pull_request_heads h where h.number = n.number and regexp_replace(lower(h.repo), '\.git$', '') = n.repo);
    if v_writes is not null then
        perform public.maintain_pull_request_item_claims(v_writes);
    end if;
end $$;

-- These two have no search_path of their own, or PostgreSQL would call them once for each row. They name nothing outside pg_catalog.
create function public.linked_pull_request(p_url text) returns table (repo text, number integer)
language sql immutable parallel safe as $$
select part[1] || '/' || part[2], part[3]::integer
from regexp_match(lower(p_url), '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+)/([^/?#]+)/pull/([1-9][0-9]*)(?:[/?#\s].*)?$') part
where length(part[3]) <= 9
$$;

create function public.staged_pull_requests(p_members jsonb) returns setof integer
language sql immutable parallel safe as $$
select named.number::integer
from jsonb_array_elements(p_members) member(value)
cross join lateral (values (member.value->>'number'), (member.value->>'lower')) named(number)
where named.number ~ '^[1-9][0-9]{0,8}$'
$$;

create function public.issue_external_links_unknown_pulls() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    perform public.mark_unknown_pull_requests(array_agg(p.repo), array_agg(p.number))
    from new_rows l cross join lateral public.linked_pull_request(l.url) p;
    return null;
end $$;

create function public.merge_bot_stagings_unknown_pulls() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    perform public.mark_unknown_pull_requests(array_agg(s.repo), array_agg(p.number))
    from new_rows s cross join lateral public.staged_pull_requests(s.members) p(number);
    return null;
end $$;

create trigger issue_external_links_unknown_pulls after insert on public.issue_external_links
    referencing new table as new_rows for each statement execute function public.issue_external_links_unknown_pulls();
create trigger merge_bot_stagings_unknown_pulls after insert on public.merge_bot_stagings
    referencing new table as new_rows for each statement execute function public.merge_bot_stagings_unknown_pulls();

revoke all on function
    public.mark_unknown_pull_requests(text[], integer[]),
    public.linked_pull_request(text),
    public.staged_pull_requests(jsonb),
    public.issue_external_links_unknown_pulls(),
    public.merge_bot_stagings_unknown_pulls()
from public, dispatch_app, dispatch_row_limited;
