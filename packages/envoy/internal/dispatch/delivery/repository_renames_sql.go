package delivery

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// renamedRepositoryNumber is the number of the mark that a rename leaves for the repository itself. No pull request has it.
const renamedRepositoryNumber = "0"

// replacedByRenames are the functions of ItemClaimSQL that RepositoryRenamesSQL makes anew, for every name of a repository.
var replacedByRenames = []string{
	"pull_request_item_cited_keys",
	"pull_request_item_claims",
	"settled_pull_request_item_claims",
	"settle_pull_request_item_claim_marks",
	"maintain_pull_request_item_claims",
	"fill_pull_request_item_claims",
	"pull_request_heads_item_claims",
	"issue_external_links_item_claims",
	"pull_request_item_current_claims",
	"pull_request_items_admission",
}

// functionOf is the statement of sql that makes the function name, and "" where none does.
func functionOf(sql, name string) string {
	for _, create := range []string{"create function public.", "create or replace function public."} {
		if at := strings.Index(sql, create+name+"("); at >= 0 {
			body := at + strings.Index(sql[at:], "$$") + len("$$")
			return sql[at : body+strings.Index(sql[body:], "$$;\n")+len("$$;\n")]
		}
	}
	return ""
}

// itemOfLink are the columns repo and number of the GitHub item that link l names.
var itemOfLink = `regexp_replace(` + store.GitHubRepositoryOfLink("l.url") + `, '\.git$', '') as repo,
            split_part(` + store.GitHubItemOfLink("l.url") + `, '/', 4) as number`

// repositoryOfLink is the repository that link l names, in the spelling of github_repository_names.
var repositoryOfLink = `regexp_replace(` + store.GitHubRepositoryOfLink("l.url") + `, '\.git$', '')`

// linksOfNames holds link l to an item under one of v_names, by the index of a link's repository.
var linksOfNames = store.GitHubItemOfLink("l.url") + ` is not null
            and ` + store.GitHubRepositoryOfLink("l.url") + ` = any(v_names || array(select name || '.git' from unnest(v_names) name))
            and length(split_part(` + store.GitHubItemOfLink("l.url") + `, '/', 4)) <= 9`

// formerTargetsOfNames is what the links under other names stood for of the repository of v_names, with the name of each link.
var formerTargetsOfNames = `select l.url, l.number, ` + repositoryOfLink + ` as repo
            from (
                select t.url, t.number from public.github_repository_names own
                join public.github_link_targets t on t.repository_id = own.repository_id
                where own.name = any(v_names) and not own.former and t.repository_id <> 0
                union
                select t.url, t.number from public.github_link_targets t where t.name = any(v_names) and t.name <> ''
            ) l
            where ` + repositoryOfLink + ` <> all(v_names)`

// RepositoryRenamesSQL judges each pull request under every name of its repository, from what an observation of GitHub says
// of the names.
//
// A name can go to another repository. What is known by then stays with both: the transaction that learns of it keeps what
// each link stood for, and what claimed each pull request (keep_moving_repository_name). A link keeps what it stands for
// when it is stored too, since the two transactions may not see each other.
//
// The transaction that learns of a rename settles each stored item to which it gives a claim that somebody may not see, and
// leaves one mark for the repository. The worker then leaves a later mark for each number that has to be
// judged under another name, tens of thousands in a large repository, and settles them behind every other mark. Until the
// last one the names count as named by a hidden project (hiddenOrRenamedRepositories), which closes each row without an item.
func RepositoryRenamesSQL() string {
	var b strings.Builder
	b.WriteString(`-- A pull request of a renamed repository is judged under every name that GitHub gave the repository.
-- An issue of a private project can link it under one name, and its rows can be stored under another.
-- It replaces functions, and adds one trigger to github_repository_observations, a table of about a hundred rows. The fill
-- writes one row for each name and one mark for each renamed repository, whose pull requests the server then works off.
-- A name that went to another repository closes nothing that it had closed: links, and the claims of pull requests, are kept
-- for the repository that had it before.
-- A server of the release before works on: every function keeps its arguments and its columns. So an image rollback leaves
-- them in place, and no down migration is needed.
set local lock_timeout = '500ms';

create function public.github_addresses_of(p_url text) returns setof text
language sql stable parallel safe rows 2 as $$
select lower(p_url)
union
select replace(lower(p_url), '/' || cited.repo || '/', '/' || every.name || '/')
from (select ` + store.GitHubRepositoryOfLink("p_url") + ` as repo) cited
cross join lateral public.repository_names_of(cited.repo) every(name)
where cited.repo is not null
$$;

-- Every address that a stored link stands for.
create function public.github_link_addresses_of(p_url text) returns setof text
language sql stable parallel safe rows 2 as $$
select address.url from public.github_addresses_of(p_url) address(url)
union
select replace(lower(p_url), '/' || ` + store.GitHubRepositoryOfLink("p_url") + ` || '/', '/' || stood.name || '/')
from (
    select t.name from public.github_link_targets t where t.url = p_url and t.name <> ''
    union
    select own.name from public.github_link_targets t
    join public.github_repository_names own on own.repository_id = t.repository_id and not own.former
    where t.url = p_url and t.repository_id <> 0
) stood
$$;

-- The issues whose links stood for an item before a name went to another repository.
create function public.github_former_link_keys(p_repo text, p_number integer) returns setof text
language sql stable parallel safe rows 1 as $$
select l.issue_key
from (
    select t.url from public.github_repository_names own
    join public.github_link_targets t on t.repository_id = own.repository_id
    where own.name = (select regexp_replace(lower(p_repo), '\.git$', '')) and not own.former and t.number = p_number and t.repository_id <> 0
    union
    select t.url from public.repository_names_of(p_repo) every(name)
    join public.github_link_targets t on t.name = every.name
    where t.number = p_number and t.name <> ''
) stood
join public.issue_external_links l on l.url = stood.url
$$;

create function public.github_item_link_keys(p_repo text, p_number integer) returns setof text
language sql stable parallel safe rows 2 as $$
select linked.issue_key
from public.repository_names_of(p_repo) every(name)
cross join lateral (` + refs.GitHubItemLinkIssueKeysSQL("every.name", "p_number") + `) linked
union
select former.issue_key from public.github_former_link_keys(p_repo, p_number) former(issue_key)
$$;

create function public.github_cited_link_keys(p_url text) returns setof text
language sql stable parallel safe rows 2 as $$
select l.issue_key
from public.github_addresses_of(p_url) address(url)
join public.issue_external_links l on lower(l.url) = address.url
union
select former.issue_key
from (select ` + store.GitHubRepositoryOfLink("p_url") + ` as repo, split_part(` + store.GitHubItemOfLink("p_url") + `, '/', 4) as number) cited
cross join lateral public.github_former_link_keys(cited.repo, case when length(cited.number) <= 9 then cited.number::integer end) former(issue_key)
where cited.number is not null
$$;

-- Keeps for each link what it stands for now beside its own address.
create function public.keep_github_link_targets(p_urls text[]) returns void
language sql security definer set search_path = pg_catalog, public, pg_temp as $$
insert into public.github_link_targets (url, number, repository_id, name)
select l.url, l.number::integer, target.repository_id, target.name
from (select l.url, ` + itemOfLink + `
    from unnest(p_urls) l(url)
    where ` + store.GitHubItemOfLink("l.url") + ` is not null) l
join public.github_repository_names own on own.name = l.repo and not own.former
cross join lateral (
    select own.repository_id, ''
    union all
    select 0, other.name from public.github_repository_names other
    where other.repository_id = own.repository_id and not other.former and other.name <> own.name
) target(repository_id, name)
where length(l.number) <= 9
on conflict do nothing
$$;

-- Runs before p_name goes to another repository. Afterwards the name no longer leads to the other names of the first one.
create function public.keep_moving_repository_name(p_name text) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    v_names text[] := array(select every.name from public.repository_names_of(p_name) every(name));
    v_id bigint := (select own.repository_id from public.github_repository_names own where own.name = p_name and not own.former);
begin
    insert into public.github_link_targets (url, number, repository_id, name)
    select stood.url, stood.number, target.repository_id, target.name
    from (
        select l.url, l.number::integer as number from (select l.url, ` + itemOfLink + `
            from public.issue_external_links l where ` + linksOfNames + `) l
        union
        select t.url, t.number from public.github_link_targets t where t.repository_id = v_id and t.repository_id <> 0
        union
        select t.url, t.number from public.github_link_targets t where t.name = any(v_names) and t.name <> ''
    ) stood
    cross join (values (v_id, ''), (0, p_name)) target(repository_id, name)
    order by 1, 3, 4
    on conflict do nothing;
    insert into public.pull_request_item_former_claims as held (repo, number, issue_keys, words_read)
    select i.repo, i.number, i.item_claim_issue_keys, not i.item_claims_unread and not i.item_words_unread
    from public.pull_request_items i
    where i.repo = p_name
    union all
    select i.repo, i.number, i.item_claim_issue_keys, not i.item_claims_unread and not i.item_words_unread
    from public.pull_request_items i
    where i.repo = any(v_names) and i.repo <> p_name and not exists (select from public.pull_request_heads h
            where regexp_replace(lower(h.repo), '\.git$', '') = i.repo and h.number = i.number)
        and not exists (select from public.delivery_pull_requests d
            where regexp_replace(lower(d.repo), '\.git$', '') = i.repo and d.number = i.number)
    order by 1, 2
    on conflict (repo, number) do update
        set issue_keys = array(select distinct k.key from unnest(held.issue_keys || excluded.issue_keys) k(key) order by k.key),
            words_read = excluded.words_read;
end $$;

`)
	claims := ItemClaimSQL()
	for _, name := range replacedByRenames {
		b.WriteString(strings.Replace(functionOf(claims, name), "create function", "create or replace function", 1) + "\n")
	}
	b.WriteString(store.ViewerHiddenNamedRepositoriesSQL() + `
-- Settles each stored item to which another name of its repository gives a claim that somebody may not see. A name can bring a
-- link, an item or the address of a cited issue. Every other claim comes with the marks that the worker settles.
create function public.settle_renamed_item_claims(p_name text) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    v_names text[] := array(select every.name from public.repository_names_of(p_name) every(name));
    v_hidden text[] := array(select p.key from public.projects p
        where p.visibility is distinct from 'public'
            or exists (select from public.people where member_kind = 'restricted')
            or (select asked.state from public.project_privacy_preparations asked
                where asked.project_key = p.key order by asked.revision desc limit 1) <> 'cancelled');
    v_repos text[];
    v_numbers bigint[];
    r record;
begin
    if v_hidden = '{}' then
        return;
    end if;
    with claims as (
        select i.number, k.key as issue_key
        from public.pull_request_items i cross join lateral unnest(i.item_claim_issue_keys) k(key)
        where i.repo = any(v_names) and ` + store.IssueProject("k.key") + ` = any(v_hidden)
        union
        select i.number, null from public.pull_request_items i where i.repo = any(v_names) and i.own_claims_unread
        union
        select l.number::integer, l.issue_key
        from (select l.issue_key, ` + itemOfLink + `
            from public.issue_external_links l
            where ` + store.IssueProject("l.issue_key") + ` = any(v_hidden) and ` + linksOfNames + `) l
        union
        select t.number, l.issue_key
        from (` + formerTargetsOfNames + `) t
        join public.issue_external_links l on l.url = t.url
        where ` + store.IssueProject("l.issue_key") + ` = any(v_hidden)
    ), lacking as (
        select i.repo, i.number
        from claims c join public.pull_request_items i on i.repo = any(v_names) and i.number = c.number
        where case when c.issue_key is null then not i.item_claims_unread else c.issue_key <> all(i.item_claim_issue_keys) end
        union
        select i.repo, i.number
        from public.issue_external_links l
        cross join lateral public.github_link_addresses_of(l.url) address(url)
        join public.pull_request_items i on i.cited_addresses <> '{}'
            and public.item_search_hashes(i.cited_addresses) && public.item_search_hashes(array[address.url])
        where ` + store.IssueProject("l.issue_key") + ` = any(v_hidden) and l.issue_key <> all(i.item_claim_issue_keys)
            and (i.repo = any(v_names) or ` + store.GitHubRepositoryOfLink("l.url") + ` = any(v_names))
    )
    select array_agg(repo), array_agg(number) into v_repos, v_numbers from lacking;
    -- Every lock of a pull request comes before the first lock of what its settlement reads.
    perform pg_advisory_xact_lock(named.key)
    from (select distinct ` + refs.PullRequestHeadLockKeyOf("item.repo") + ` as key
        from unnest(v_repos, v_numbers) item(repo, number) order by key offset 0) named;
    perform public.lock_unfound_item_sources(v_repos, v_numbers);
    for r in select item.repo, item.number from unnest(v_repos, v_numbers) item(repo, number)
        order by ` + refs.PullRequestHeadLockKeyOf("item.repo") + `
    loop
        perform public.settle_pull_request_item_claim_marks(r.repo, r.number::integer, '[{}]');
    end loop;
end $$;

-- Works off the mark of a renamed repository: first it leaves the marks of the pull requests, and one of its own behind
-- them; once that one is reached and none before it is left, every name is judged.
create function public.settle_repository_rename(p_name text) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    v_names text[];
    v_name text;
    v_ids bigint[];
    v_new boolean;
begin
    perform 1 from public.pull_request_item_claim_marks m where m.repo = p_name and m.number = ` + renamedRepositoryNumber + ` order by m.id for update;
    select array_agg(m.id), bool_or(not m.later) into v_ids, v_new
    from public.pull_request_item_claim_marks m where m.repo = p_name and m.number = ` + renamedRepositoryNumber + `;
    if v_ids is null then
        return;
    end if;
    v_names := array(select every.name from public.repository_names_of(p_name) every(name));
    if v_new then
        -- A write that read the names before the rename was known has judged by the old ones, and holds the lock of its
        -- repository until it ends. The rollback gives this lock back at once, so no later write waits for the rest.
        foreach v_name in array v_names loop
            begin
                perform pg_advisory_xact_lock(` + store.ValueLock("github_repository_names", "v_name") + `);
                raise sqlstate 'DN001';
            exception when sqlstate 'DN001' then
            end;
        end loop;
        perform public.settle_renamed_item_claims(p_name);
        -- A link that is made from now on finds these by the address that they store.
        insert into public.pull_request_item_claim_marks (repo, number)
        select i.repo, i.number from public.pull_request_items i
        where i.cited_addresses <> '{}' and i.repo <> all(v_names)
            and exists (select from unnest(i.cited_addresses) cited(url) where ` + store.GitHubRepositoryOfLink("cited.url") + ` = any(v_names));
        insert into public.pull_request_item_claim_marks (repo, number, later)
        select distinct h.repo, h.number, true from public.pull_request_item_heads h
        where h.read_via <> '' and h.read_via = any(v_names) and h.repo <> all(v_names);
        insert into public.pull_request_item_claim_marks (repo, number, later)
        select every.name, held.number, true
        from (
            select one.number, count(distinct one.repo) as names, bool_or(one.cites) as cites
            from (
                select i.repo, i.number, i.cited_addresses <> '{}' as cites from public.pull_request_items i where i.repo = any(v_names)
                union all
                select l.repo, l.number::integer, false
                from (select ` + itemOfLink + ` from public.issue_external_links l
                    where ` + linksOfNames + `) l
                union all
                select t.repo, t.number, false from (` + formerTargetsOfNames + `) t
            ) one
            group by one.number
        ) held
        cross join unnest(v_names) every(name)
        where held.names > 1 or held.cites
            or every.name = any(array(select moved.name from public.github_repository_names moved
                where moved.name = any(v_names) and moved.former))
            or exists (select from public.github_repository_names own
                join public.github_repository_names lost on lost.repository_id = own.repository_id and lost.former
                where own.name = every.name and not own.former)
            or not exists (select from public.pull_request_items i where i.repo = every.name and i.number = held.number)
        order by held.number, every.name;
    elsif not exists (select from public.pull_request_item_claim_marks m
            where m.repo = any(v_names) and m.id < (select max(own.id) from unnest(v_ids) own(id)) and m.id <> all(v_ids)) then
        delete from public.pull_request_item_claim_marks m where m.id = any(v_ids);
        return;
    end if;
    insert into public.pull_request_item_claim_marks (repo, number, later) values (p_name, ` + renamedRepositoryNumber + `, true);
    delete from public.pull_request_item_claim_marks m where m.id = any(v_ids);
end $$;

create function public.github_repository_observations_names() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    v_changed text[];
    v_ids bigint[];
    v_renamed text[];
    v_name text;
begin
    -- The last observation to commit need not be the newest. One at a time, each sees those before it.
    perform pg_advisory_xact_lock(` + store.ValueLock("github_repository_observations", "'names'") + `);
    select array_agg(known.name order by known.name), array_agg(known.repository_id order by known.name) into v_changed, v_ids
    from (` + store.RepositoryIdentitiesSQL + `) known
    where known.name in (lower(new.repository), lower(new.previous_repository), lower(new.queried_repository))
        and not exists (select from public.github_repository_names held
            where held.name = known.name and held.repository_id = known.repository_id and not held.former);
    if v_changed is null then
        return null;
    end if;
    for v_name in select held.name from public.github_repository_names held
        where held.name = any(v_changed) and not held.former order by held.name
    loop
        perform public.keep_moving_repository_name(v_name);
    end loop;
    update public.github_repository_names held set former = true where held.name = any(v_changed) and not held.former;
    insert into public.github_repository_names (name, repository_id)
    select changed.name, changed.repository_id from unnest(v_changed, v_ids) changed(name, repository_id) order by changed.name
    on conflict (name, repository_id) do update set former = false;
    select array_agg(one.name) into v_renamed from (
        select min(own.name) as name from public.github_repository_names own
        where own.name = any(v_changed) and not own.former
            and exists (select from public.github_repository_names other
                where other.name = own.name and other.former
                    or other.repository_id = own.repository_id and other.name <> own.name and not other.former)
        group by own.repository_id
    ) one;
    -- A repository that lost a name gets no claim by it. Its pull requests are still to record their commits under that name.
    insert into public.pull_request_item_claim_marks (repo, number)
    select name, ` + renamedRepositoryNumber + ` from unnest(v_renamed) name
    union
    select min(own.name), ` + renamedRepositoryNumber + `
    from public.github_repository_names lost
    join public.github_repository_names own on own.repository_id = lost.repository_id and not own.former
    where lost.name = any(v_changed) and lost.former
    group by own.repository_id
    having not (array_agg(own.name) && coalesce(v_renamed, '{}'));
    foreach v_name in array coalesce(v_renamed, '{}') loop
        perform public.settle_renamed_item_claims(v_name);
    end loop;
    return null;
end $$;

revoke all on function
    public.github_addresses_of(text),
    public.github_link_addresses_of(text),
    public.github_former_link_keys(text, integer),
    public.github_item_link_keys(text, integer),
    public.github_cited_link_keys(text),
    public.keep_github_link_targets(text[]),
    public.keep_moving_repository_name(text),
    public.settle_renamed_item_claims(text),
    public.settle_repository_rename(text),
    public.github_repository_observations_names()
from public, dispatch_app, dispatch_row_limited;

create trigger github_repository_observations_names after insert or update on public.github_repository_observations
    for each row execute function public.github_repository_observations_names();

insert into public.github_repository_names (name, repository_id, former)
select distinct named.name, o.repository_id, o.repository_id <> known.repository_id
from public.github_repository_observations o
cross join lateral (values (lower(o.repository)), (lower(o.previous_repository)), (lower(o.queried_repository))) named(name)
join (` + store.RepositoryIdentitiesSQL + `) known on known.name = named.name;
-- Nobody knows whether a link was stored before its name went to another repository. So each one stands for both.
insert into public.github_link_targets (url, number, repository_id, name)
select l.url, l.number::integer, l.repository_id, l.name
from (select l.url, ` + itemOfLink + `, case when own.former then own.repository_id else 0 end as repository_id, case when own.former then '' else moved.name end as name
    from public.github_repository_names moved
    join public.github_repository_names own on own.repository_id = moved.repository_id and (own.name = moved.name or not own.former)
    join public.issue_external_links l on ` + store.GitHubRepositoryOfLink("l.url") + ` in (own.name, own.name || '.git')
    where moved.former and ` + store.GitHubItemOfLink("l.url") + ` is not null) l
where length(l.number) <= 9
on conflict do nothing;
insert into public.pull_request_item_former_claims (repo, number, issue_keys, words_read)
select i.repo, i.number, i.item_claim_issue_keys, false from public.pull_request_items i
where i.repo in (select moved.name from public.github_repository_names moved where moved.former);
insert into public.pull_request_item_claim_marks (repo, number)
select min(own.name), ` + renamedRepositoryNumber + ` from public.github_repository_names own
where not own.former group by own.repository_id
having count(*) > 1 or bool_or(exists (select from public.github_repository_names moved
    where moved.former and (moved.name = own.name or moved.repository_id = own.repository_id)));
`)
	return b.String()
}
