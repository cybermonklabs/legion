//go:build testhooks

package delivery

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ItemClaimSQL is the SQL of the tables, the functions and the triggers that keep the claims of each pull request.
func ItemClaimSQL() string {
	var b strings.Builder
	b.WriteString(`-- The issues that claim each pull request, and the commits it had. Both stay after its live head is deleted.
-- Triggers keep them, so that they hold for a server of the release before and for a write by hand too.
set local lock_timeout = '500ms';

create table public.pull_request_items (
    repo text not null,
    -- GitHub PullRequest.number is a signed 32-bit GraphQL Int.
    -- https://docs.github.com/en/graphql/reference/other#int
    -- squawk-ignore prefer-bigint-over-int
    number integer not null,
    item_claim_issue_keys text[] not null default '{}',
    -- A row that is inserted without its claims must not read as one that nothing claims.
    item_claims_unread boolean not null default true,
    item_own_claimed boolean not null default false,
    item_words_unread boolean not null default false,
    -- The keys that the words name and no issue has. An issue that is created later finds the pull request by them.
    unfound_issue_keys text[] not null default '{}',
    -- Each GitHub issue that the words cite, as owner/name/issues/7. A link that is made or removed later finds the pull request by them.
    cited_addresses text[] not null default '{}',
    -- What a row that went, or a read that was not whole, named and cited. The next whole read takes both back.
    own_issue_keys text[] not null default '{}',
    own_cited_issues text[] not null default '{}',
    own_claims_unread boolean not null default false,
    own_words_unread boolean,
    -- The last whole read of the words, and the commit of the head whose words changed since and are still to be read.
    own_inputs jsonb,
    own_words_owed_head text,
    -- The time of the write that left claims or words to be read, and null once all are read.
    first_unread_at timestamptz,
    -- Since when GitHub refuses that read. A read that only failed sets the time of its retry alone.
    item_claims_gone_since timestamptz,
    item_claims_retry_after timestamptz,
    primary key (repo, number)
);
alter table only public.pull_request_items enable row level security;
create policy dispatch_row_security on public.pull_request_items to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.pull_request_items using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on public.pull_request_items from dispatch_app;
-- The save of an issue or a link waits for these searches, so no pending list may grow before them.
create index pull_request_items_unfound_issue_keys on public.pull_request_items using gin (public.item_search_hashes(unfound_issue_keys))
    with (fastupdate = off) where unfound_issue_keys <> '{}';
create index pull_request_items_cited_addresses on public.pull_request_items using gin (public.item_search_hashes(cited_addresses))
    with (fastupdate = off) where cited_addresses <> '{}';
create index pull_request_items_search_keys on public.pull_request_items
    using gin (public.item_search_hashes(own_issue_keys || item_claim_issue_keys)) with (fastupdate = off);

create table public.pull_request_item_heads (
    repo text not null,
    -- GitHub PullRequest.number is a signed 32-bit GraphQL Int.
    -- https://docs.github.com/en/graphql/reference/other#int
    -- squawk-ignore prefer-bigint-over-int
    number integer not null,
    head_sha text not null,
    head_ref text not null default '',
    read_via text not null default '',
    primary key (repo, number, head_sha, head_ref, read_via)
);
create index pull_request_item_heads_repo_sha on public.pull_request_item_heads (repo, head_sha);
create index pull_request_item_heads_read_via_sha on public.pull_request_item_heads (read_via, head_sha) where read_via <> '';
create index pull_request_item_heads_repo_ref on public.pull_request_item_heads (repo, head_ref) where head_ref <> '';
create index pull_request_item_heads_read_via_ref on public.pull_request_item_heads (read_via, head_ref) where read_via <> '' and head_ref <> '';
alter table only public.pull_request_item_heads enable row level security;
create policy dispatch_row_security on public.pull_request_item_heads to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.pull_request_item_heads using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on public.pull_request_item_heads from dispatch_app;

` + itemClaimMarksSQL() + `

create or replace function public.pull_request_item_pick(
    text, text[], text[], text[], text[], text, text[], text[], text[]
) returns table (issue_key text, source text)
language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$
-- This tells only whether a row's own words chose its issue, and claims nothing. It compares the repository's name, so it
-- needs none of GitHub's ids. Where it finds nothing, the claims stay unread.
select picked.key, picked.source
from (
with recursive ` + attributionCandidatesOf(itemClaimPickColumns(), issueHoldByName{}) + `
) picked
where picked.held
order by picked.n, picked.key collate "C"
limit 1
$$;

create or replace function public.pull_request_item_named_keys(p_head_ref text, p_title text, out title_keys text[], out branch_keys text[])
language sql immutable parallel safe set search_path = pg_catalog as $$
-- The keys of issues that a pull request's title and the name of its branch write, each once and in their order.
select ` + namedKeysSQL(`coalesce(p_title, '') collate "C"`) + `,
    ` + namedKeysSQL(`translate(coalesce(p_head_ref, '') collate "C", 'abcdefghijklmnopqrstuvwxyzıſ', 'ABCDEFGHIJKLMNOPQRSTUVWXYZIS')`) + `
$$;

create or replace function public.pull_request_item_cited_keys(text, text[]) returns text[]
language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$
-- Every issue that links a cited GitHub issue counts: whatever repository its project uses, whether GitHub's id of that
-- repository is known or not, and for a pull request from a fork. A citation can only hide a pull request, so a condition
-- that attribution needs to choose one issue would open it here.
select coalesce(array_agg(distinct l.issue_key order by l.issue_key), '{}'::text[])
from ` + linksOfItems("array(select "+store.GitHubItemNamed("cited.url")+" from unnest($2) cited(url))") + `
$$;

create or replace function public.pull_request_item_claims(p_repo text, p_number integer)
returns table (issue_keys text[], unread boolean, own_claimed boolean, words_unread boolean, unfound_issue_keys text[],
    cited_addresses text[])
language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$
` + pullRequestItemClaimsQuery(storedItemClaimSources("p_repo", "p_number")) + `
$$;

create or replace function public.settled_pull_request_item_claims(p_repo text, p_number integer)
returns table (issue_keys text[], unread boolean, own_claimed boolean, words_unread boolean, unfound_issue_keys text[],
    cited_addresses text[])
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    v_unstored text[];
    v_uncited text[];
    c record;
begin
    select * into c from public.pull_request_item_claims(p_repo, p_number);
    v_unstored := array(
        select unnest(c.unfound_issue_keys)
        except
        select unnest(i.unfound_issue_keys) from public.pull_request_items i where i.repo = p_repo and i.number = p_number
    );
    v_uncited := array(
        select unnest(c.cited_addresses)
        except
        select unnest(i.cited_addresses) from public.pull_request_items i where i.repo = p_repo and i.number = p_number
    );
    -- An issue or a link that is being stored finds the keys and the addresses that the item stores. It cannot find one that
    -- this transaction is about to store.
    if v_unstored <> '{}' or v_uncited <> '{}' then
        ` + store.SharedValueLocksSQL("issues", "v_unstored") + `
        ` + store.SharedValueLocksSQL("issue_external_links", "v_uncited") + `
        if exists (select from public.issues i where i.key = any(v_unstored))
                or ` + store.FoundSQL("select l.issue_key from "+linksOfItems("v_uncited")) + ` then
            select * into c from public.pull_request_item_claims(p_repo, p_number);
        end if;
    end if;
    return query select c.issue_keys, c.unread, c.own_claimed, c.words_unread, c.unfound_issue_keys, c.cited_addresses;
end $$;

-- A transaction that settles takes the locks of all its settlements before its first write. One by one, it would take a link
-- of the first before an issue of the second, and a new issue with a link takes its own two the other way round. A write of a
-- delivery would also wait for them with the lock of the change log. p_keys and p_addresses are what it is about to store.
create or replace function public.lock_unfound_item_sources(p_repos text[], p_numbers bigint[], p_keys text[], p_addresses text[]) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    v_unstored text[];
    v_uncited text[];
begin
    with pulls as materialized (
        select distinct regexp_replace(lower(given.repo), '\.git$', '') as repo, given.number::integer as number
        from unnest(p_repos, p_numbers) given(repo, number)
    ), marked as materialized (
        select m.repo, m.number, m.own_issue_keys
        from pulls join public.pull_request_item_claim_marks m on m.repo = pulls.repo and m.number = pulls.number
    ), claimed as materialized (
        -- An item without a mark stores what its claims name.
        select c.unfound_issue_keys, c.cited_addresses
        from pulls cross join lateral public.pull_request_item_claims(pulls.repo, pulls.number) c
        where not exists (select from public.pull_request_items i where i.repo = pulls.repo and i.number = pulls.number)
            or exists (select from marked m where m.repo = pulls.repo and m.number = pulls.number)
    ), held(key) as (
        -- The claims leave these out while the head that stands counts as read whole, and the write that comes can end that.
        select stored.key
        from (
            select marked.repo, marked.number, key from marked cross join lateral unnest(marked.own_issue_keys) key
            union all
            select i.repo, i.number, key
            from pulls join public.pull_request_items i on i.repo = pulls.repo and i.number = pulls.number
            cross join lateral unnest(i.own_issue_keys) key
            union all
            select pulls.repo, pulls.number, key
            from pulls join public.pull_request_heads h on regexp_replace(lower(h.repo), '\.git$', '') = pulls.repo and h.number = pulls.number
            cross join lateral unnest(coalesce(h.commit_keys, '{}'::text[]) || coalesce(h.commit_trailer_keys, '{}'::text[])) key
            union all
            select pulls.repo, pulls.number, key
            from pulls join public.delivery_pull_requests d on regexp_replace(lower(d.repo), '\.git$', '') = pulls.repo and d.number = pulls.number
            cross join lateral public.pull_request_item_named_keys('', d.title) ak
            cross join lateral unnest(coalesce(ak.title_keys, '{}'::text[])
                    || ` + itemClaimDeliveryKeys + `) key
        ) stored
        where not exists (select from public.pull_request_items i
            where i.repo = stored.repo and i.number = stored.number and stored.key = any(i.unfound_issue_keys))
    ), named(key) as (
        select unnest(claimed.unfound_issue_keys) from claimed
        union
        select held.key from held where not exists (select from public.issues i where i.key = held.key)
    ), cited(address) as (
        select unnest(claimed.cited_addresses) from claimed
        union
        select unnest(p_addresses)
    )
    -- A write can take a key away with one word and bring it back with the next, so the item that stores it does not spare the lock.
    select array(select given.key from unnest(p_keys) given(key) where not exists (select from public.issues i where i.key = given.key)
            union
            select named.key from named where exists (select from pulls where not exists (select from public.pull_request_items i
            where i.repo = pulls.repo and i.number = pulls.number and named.key = any(i.unfound_issue_keys)))),
        array(select cited.address from cited where exists (select from pulls where not exists (select from public.pull_request_items i
            where i.repo = pulls.repo and i.number = pulls.number and cited.address = any(i.cited_addresses))))
    into v_unstored, v_uncited;
    ` + store.SharedValueLocksSQL("issues", "v_unstored") + `
    ` + store.SharedValueLocksSQL("issue_external_links", "v_uncited") + `
end $$;

create or replace function public.refresh_pull_request_item_claims(p_repo text, p_number integer) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    v_repo text := lower(p_repo);
    v_keys text[];
    v_unread boolean;
    v_own_claimed boolean;
    v_words_unread boolean;
    v_unfound text[];
    v_cited text[];
begin
    if v_repo is null or v_repo = '' or p_number is null or p_number < 1 then
        return;
    end if;
    select c.issue_keys, c.unread, c.own_claimed, c.words_unread, c.unfound_issue_keys, c.cited_addresses
    into v_keys, v_unread, v_own_claimed, v_words_unread, v_unfound, v_cited
    from public.settled_pull_request_item_claims(v_repo, p_number) c;

    update public.pull_request_heads h
    set item_claim_issue_keys = v_keys, item_claims_unread = v_unread,
        item_own_claimed = v_own_claimed, item_words_unread = v_words_unread
    where regexp_replace(lower(h.repo), '\.git$', '') = v_repo and h.number = p_number
        and (h.item_claim_issue_keys is distinct from v_keys or h.item_claims_unread is distinct from v_unread
            or h.item_own_claimed is distinct from v_own_claimed or h.item_words_unread is distinct from v_words_unread);

    update public.pull_request_items i
    set unfound_issue_keys = v_unfound, cited_addresses = v_cited
    where i.repo = v_repo and i.number = p_number
        and (i.unfound_issue_keys is distinct from v_unfound or i.cited_addresses is distinct from v_cited);

    update public.pull_request_items i
    set item_claim_issue_keys = v_keys, item_claims_unread = v_unread,
        item_own_claimed = v_own_claimed, item_words_unread = v_words_unread
    where i.repo = v_repo and i.number = p_number
        and (i.item_claim_issue_keys is distinct from v_keys or i.item_claims_unread is distinct from v_unread
            or i.item_own_claimed is distinct from v_own_claimed or i.item_words_unread is distinct from v_words_unread);

    update public.delivery_pull_requests d
    set item_claim_issue_keys = v_keys, item_claims_unread = v_unread,
        item_own_claimed = v_own_claimed, item_words_unread = v_words_unread
    where regexp_replace(lower(d.repo), '\.git$', '') = v_repo and d.number = p_number
        and (d.item_claim_issue_keys is distinct from v_keys or d.item_claims_unread is distinct from v_unread
            or d.item_own_claimed is distinct from v_own_claimed or d.item_words_unread is distinct from v_words_unread);
end $$;

create or replace function public.fill_pull_request_item_claims(p_repo text, p_number integer) returns void
language sql security definer set search_path = pg_catalog, public, pg_temp as $$
-- The words of a stored head have been unread since its last event, however late the fill reaches it.
select public.settle_pull_request_item_claim_marks(regexp_replace(lower(p_repo), '\.git$', ''), p_number, jsonb_build_array(jsonb_build_object('head_sha', '',
    'first_unread_at', coalesce((select min(h.event_at) from public.pull_request_heads h
        where regexp_replace(lower(h.repo), '\.git$', '') = regexp_replace(lower(p_repo), '\.git$', '') and h.number = p_number), now()))))
$$;

` + itemClaimMarksTriggersSQL() + `

` + itemClaimMarksTriggerDDL() + `

revoke all on function
    public.pull_request_item_pick(text, text[], text[], text[], text[], text, text[], text[], text[]),
    public.pull_request_item_cited_keys(text, text[]),
    public.pull_request_item_named_keys(text, text),
    public.pull_request_item_claims(text, integer),
    public.settled_pull_request_item_claims(text, integer),
    public.lock_unfound_item_sources(text[], bigint[], text[], text[]),
    public.refresh_pull_request_item_claims(text, integer),
    public.fill_pull_request_item_claims(text, integer),
    public.pull_request_heads_item_claims(),
    public.pull_request_items_item_heads(),
    public.pull_request_items_first_unread_at(),
    public.pull_request_former_heads_item_heads(),
    public.delivery_pull_requests_item_claims(),
    public.issue_external_links_item_claims(),
    public.workflow_task_pull_requests_item_claims(),
    public.refresh_issue_pull_request_item_claims(text[]),
    public.issues_item_claims(),
    public.projects_item_claims()
from public, dispatch_app, dispatch_row_limited;
`)
	b.WriteString(pullRequestItemAdmissionSQL())
	return b.String()
}

// namedKeysSQL renders the keys of issues that words write, each once and in their order.
func namedKeysSQL(words string) string {
	return `(select coalesce(array_agg(t.key order by t.n), '{}'::text[])
        from (select r.m[1] as key, min(r.n) as n
            from regexp_matches(` + words + `,
                '(?<![A-Za-z0-9_])([A-Z][A-Z0-9]{1,9}-[1-9][0-9]*)(?![A-Za-z0-9_])', 'g') with ordinality r(m, n)
            where octet_length(r.m[1]) <= 1024 group by r.m[1]) t)`
}

type issueHoldByName struct{}

func (issueHoldByName) held(repo, _ string) string { return attributionNamed(repo) }

func (issueHoldByName) projectHeld(_, _ string) string { return "false" }

func (issueHoldByName) candidateHeld(repo, _, _ string) string { return attributionNamed(repo) }

func (issueHoldByName) bindings(attributionColumns) string { return "" }

func itemClaimPickColumns() attributionColumns {
	columns := attributionOneColumns
	columns.Number, columns.HeldRepositoryID, columns.CheckRepo = "0", "0", columns.Repo
	return columns
}

// linksOfItems renders the FROM item and the condition of the links to any of items, a text[] of names as store.GitHubItemNamed
// gives them. An address spells a repository with a .git or as it is, unless its name itself ends in one.
func linksOfItems(items string) string {
	item := store.GitHubItemOfLink("l.url")
	return `public.issue_external_links l
    where ` + item + ` is not null and ` + item + ` = any(array(
        select spelled.item
        from unnest(` + items + `) named(item)
        cross join lateral unnest(array[
            case when named.item !~ '\.git/(?:issues|pull)/[0-9]+$' then named.item end,
            regexp_replace(named.item, '(/(?:issues|pull)/[0-9]+)$', '.git\1')]) spelled(item)))`
}
