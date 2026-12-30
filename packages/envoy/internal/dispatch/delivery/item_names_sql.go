package delivery

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	repositoryNamesLock = "github_repository_observations"

	observedNames = `(values (lower(o.repository)), (lower(o.previous_repository)), (lower(o.queried_repository))) named(name)`

	everyNameOfRepository = `select distinct regexp_replace(named.name, '\.git$', '')
        from public.github_repository_observations o
        cross join lateral ` + observedNames + `
        where o.repository_id = p_repository_id and named.name <> ''`

	latestObservation = `order by o.last_observed_at desc, o.repository_id desc limit 1`
)

func observedAs(name string) string {
	return `array[lower(o.repository), lower(o.previous_repository), lower(o.queried_repository)] @> array[` + name + `]`
}

func itemAddressLocks(addresses string) string {
	return store.SharedValueLocksSQL("issue_external_links", "array(select min(f.form) from public.github_item_address_forms("+addresses+") f group by f.url)")
}

// ItemNamesSQL is the SQL of the stage that counts a repository under every name that GitHub gave it.
func ItemNamesSQL() string {
	return `create function public.github_repository_id(p_name text) returns bigint
language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$
-- A name can be used again after a rename, so it is the repository's that GitHub last gave it to.
select o.repository_id from public.github_repository_observations o
where p_name <> '' and ` + observedAs("p_name") + `
` + latestObservation + `
$$;

create function public.pull_request_repository_names(p_repo text) returns table (name text, present boolean)
language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$
-- The name that is asked for, and each other name of the same repository, with whether it is the present one. A repository
-- that GitHub never answered for has one name.
select p_repo, true
union all
select regexp_replace(other.name, '\.git$', ''),
    coalesce(other.name = (select lower(last.repository) from (` + store.RepositoryNameNowSQL("asked.id") + `) last), true)
from (select public.github_repository_id(p_repo) as id offset 0) asked
cross join lateral (
    select distinct named.name
    from public.github_repository_observations o cross join lateral ` + observedNames + `
    where o.repository_id = asked.id and named.name not in ('', p_repo)
) other
where public.github_repository_id(other.name) = asked.id
$$;

create function public.github_item_address_repository(p_url text) returns text
language sql immutable strict parallel safe as $$
select regexp_replace((regexp_match(lower(p_url), '` + refs.GitHubItemAddressPattern + `'))[2], '\.git$', '')
$$;

create function public.github_item_address_forms(p_urls text[]) returns table (url text, form text)
language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$
-- Each address in lower case, with itself and with the same address under each other name of its repository. The first form of
-- an address stands for all of them.
with given as materialized (
    select distinct lower(address) as url, regexp_match(lower(address), '` + refs.GitHubItemAddressPattern + `') as part from unnest(p_urls) address
), named as materialized (
    -- Few cited repositories were ever observed, and this count costs much less than a call for each. With exists, the planner
    -- hopes for an early match and reads every observation.
    select asked.repo, names.name
    from (
        select cited.repo from (select distinct regexp_replace(part[2], '\.git$', '') as repo from given where part is not null) cited
        where (select count(*) from public.github_repository_observations o where ` + observedAs("cited.repo") + `) > 0
        offset 0
    ) asked
    cross join lateral public.pull_request_repository_names(asked.repo) names
)
select g.url, g.url from given g
union
select g.url, g.part[1] || n.name || g.part[3] from given g join named n on n.repo = regexp_replace(g.part[2], '\.git$', '')
$$;

create function public.lock_external_link_addresses(p_urls text[]) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp set lock_timeout = '` + fmt.Sprint(store.SaveLockWait.Milliseconds()) + `ms' as $$
-- A pull request that first cites an address holds a lock on it until it commits. A write that makes or removes links takes
-- the locks of all of them here before it changes one, in the order in which a pull request takes them.
declare
    v_repos text[] := array(select public.github_item_address_repository(url) from unnest(p_urls) url);
    v_address text;
begin
    ` + store.SharedValueLocksSQL(repositoryNamesLock, "v_repos") + `
    for v_address in select distinct min(f.form) from public.github_item_address_forms(p_urls) f group by f.url order by 1 loop
        perform set_config('lock_timeout', greatest(1, ` + fmt.Sprint(store.SaveLockWait.Milliseconds()) + ` - 1000 * extract(epoch from clock_timestamp() - statement_timestamp()))::integer::text, true);
        perform pg_advisory_xact_lock(` + fmt.Sprint(store.ValueLockNamespace) + `, ` + store.ValueLockKey("issue_external_links", "v_address") + `);
    end loop;
end $$;

create table public.pull_request_item_renames (
    id bigint generated always as identity primary key,
    repository_id bigint not null,
    created_at timestamptz not null default now()
);
create index pull_request_item_renames_repository_id on public.pull_request_item_renames (repository_id);
alter table only public.pull_request_item_renames enable row level security;
create policy dispatch_row_security on public.pull_request_item_renames to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.pull_request_item_renames using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke all on public.pull_request_item_renames from public, dispatch_app, dispatch_row_limited;

create function public.github_repository_observations_item_names() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
-- Two observations of one repository that cross do not see each other, so each leaves a row, and the worker compares the names
-- once both are stored.
begin
    if tg_op = 'INSERT' then
        ` + repositoryMovesSQL("new_rows", "") + `
    else
        ` + repositoryMovesSQL("(select * from new_rows union all select * from old_rows)", `
                    union all
                    select o.repository_id, o.last_observed_at from old_rows o where `+observedAs("touched.name")) + `
    end if;
    if found then
        perform pg_notify('` + store.ItemClaimMarksChannel + `', '');
    end if;
    return null;
end $$;

create function public.pull_request_item_renamed(p_repo text, p_number integer) returns boolean
language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$
-- Each name asks the index of the observations. The planner cannot tell how many addresses an item cites, and would read every
-- observation for each of them.
select exists (
    select from (
        select p_repo as name
        union
        select public.github_item_address_repository(cited.url)
        from public.pull_request_items i cross join lateral unnest(i.cited_addresses) cited(url)
        where i.repo = p_repo and i.number = p_number
        offset 0
    ) held
    cross join lateral (select o.repository_id from public.github_repository_observations o where ` + observedAs("held.name") + ` offset 0) known
    where held.name <> '' and exists (select from public.pull_request_item_renames r where r.repository_id = known.repository_id)
)
$$;

create function public.pass_pull_request_item_rename(p_repository_id bigint) returns bigint[]
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
-- A save that read the names before the rename holds a lock on the name that it read until it commits. With a lock on every
-- name, no such save is left. This waits for none of them, so it can hold one while it asks for the next.
declare
    v_ids bigint[] := array(select r.id from public.pull_request_item_renames r where r.repository_id = p_repository_id);
    v_name text;
begin
    for v_name in ` + everyNameOfRepository + ` order by 1 loop
        if not pg_try_advisory_xact_lock(` + fmt.Sprint(store.ValueLockNamespace) + `, ` + store.ValueLockKey(repositoryNamesLock, "v_name") + `) then
            return null;
        end if;
    end loop;
    return v_ids;
end $$;

create function public.mark_pull_request_item_rename(p_repository_id bigint, p_ids bigint[]) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_custom_plan as $$
declare
    v_names text[] := array(` + everyNameOfRepository + `);
    v_urls text[];
begin
    if cardinality(v_names) > 1 then
        v_urls := array(
            select address.part[1] || named.name || address.part[3]
            from public.issue_external_links l
            cross join lateral (select regexp_match(lower(l.url), '` + refs.GitHubItemAddressPattern + `') as part) address
            cross join unnest(v_names) named(name)
            where ` + store.GitHubRepositoryOfLink("l.url") + ` = any(v_names || array(select spelled || '.git' from unnest(v_names) spelled))
                and address.part is not null
        );
        insert into public.pull_request_item_claim_marks (repo, number)
        select i.repo, i.number from public.pull_request_items i where i.repo = any(v_names)
        union
        select regexp_replace(lower(h.repo), '\.git$', ''), h.number from public.pull_request_heads h
        where regexp_replace(lower(h.repo), '\.git$', '') = any(v_names)
        union
        select regexp_replace(lower(d.repo), '\.git$', ''), d.number from public.delivery_pull_requests d
        where regexp_replace(lower(d.repo), '\.git$', '') = any(v_names)
        union
        select i.repo, i.number from public.pull_request_items i
        where i.cited_addresses <> '{}' and public.item_search_hashes(i.cited_addresses) && public.item_search_hashes(v_urls);
    end if;
    delete from public.pull_request_item_renames r where r.id = any(p_ids);
end $$;

create function public.pull_request_items_own_keys() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    -- Only a whole read of the present words ends what an earlier row left unread, and it takes the place of that row's keys.
    new.own_issue_keys := '{}';
    return new;
end $$;

revoke all on function
    public.github_repository_id(text),
    public.pull_request_repository_names(text),
    public.github_item_address_repository(text),
    public.github_item_address_forms(text[]),
    public.lock_external_link_addresses(text[]),
    public.github_repository_observations_item_names(),
    public.pull_request_item_renamed(text, integer),
    public.pass_pull_request_item_rename(bigint),
    public.mark_pull_request_item_rename(bigint, bigint[]),
    public.pull_request_items_own_keys()
from public, dispatch_app, dispatch_row_limited;
grant execute on function public.lock_external_link_addresses(text[]) to dispatch_app;

create trigger github_repository_observations_item_names_insert after insert on public.github_repository_observations
    referencing new table as new_rows for each statement execute function public.github_repository_observations_item_names();
create trigger github_repository_observations_item_names_update after update on public.github_repository_observations
    referencing old table as old_rows new table as new_rows for each statement execute function public.github_repository_observations_item_names();
create trigger pull_request_items_own_keys before update of own_claims_unread, own_words_unread on public.pull_request_items
    for each row when (old.own_claims_unread and not new.own_claims_unread or old.own_words_unread and not new.own_words_unread)
    execute function public.pull_request_items_own_keys();

insert into public.pull_request_item_renames (repository_id)
select o.repository_id
from public.github_repository_observations o cross join lateral ` + observedNames + `
where named.name <> ''
group by o.repository_id having count(distinct named.name) > 1;
`
}

// repositoryMovesSQL leaves a row for each repository that a changed name was of or is of now. earlier adds what the
// changed rows said before.
func repositoryMovesSQL(changed, earlier string) string {
	return `insert into public.pull_request_item_renames (repository_id)
        select distinct moved.id
        from (select distinct named.name from ` + changed + ` o cross join lateral ` + observedNames + ` where named.name <> '') touched
        cross join lateral (
            select public.github_repository_id(touched.name) as now, (
                select o.repository_id from (
                    select o.repository_id, o.last_observed_at from public.github_repository_observations o
                    where ` + observedAs("touched.name") + `
                        and not exists (select from new_rows n where n.source = o.source and n.source_key = o.source_key)` + earlier + `
                ) o ` + latestObservation + `
            ) as before
        ) held
        cross join lateral (values (held.now), (held.before)) moved(id)
        where held.now is distinct from held.before and moved.id is not null;`
}

func externalLinkLockTriggerSQL() string {
	return `create or replace function public.issue_external_links_value_lock() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    if not exists (select from public.issue_external_links held where held.url = new.url) then
        perform public.lock_external_link_addresses(array[new.url]);
    end if;
    return new;
end $$;
revoke all on function public.issue_external_links_value_lock() from public, dispatch_app, dispatch_row_limited;
create trigger issue_external_links_value_lock before insert on public.issue_external_links for each row execute function public.issue_external_links_value_lock();
`
}

// ItemNamesDownSQL drops what ItemNamesSQL makes.
func ItemNamesDownSQL() string {
	return `drop trigger if exists pull_request_items_own_keys on public.pull_request_items;
drop trigger if exists github_repository_observations_item_names_update on public.github_repository_observations;
drop trigger if exists github_repository_observations_item_names_insert on public.github_repository_observations;
drop function if exists public.pull_request_items_own_keys();
drop function if exists public.mark_pull_request_item_rename(bigint, bigint[]);
drop function if exists public.pass_pull_request_item_rename(bigint);
drop function if exists public.pull_request_item_renamed(text, integer);
drop function if exists public.github_repository_observations_item_names();
drop table if exists public.pull_request_item_renames;
drop function if exists public.lock_external_link_addresses(text[]);
drop function if exists public.github_item_address_forms(text[]);
drop function if exists public.github_item_address_repository(text);
drop function if exists public.pull_request_repository_names(text);
drop function if exists public.github_repository_id(text);
`
}
