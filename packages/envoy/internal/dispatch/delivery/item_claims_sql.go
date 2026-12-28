package delivery

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ItemClaimSQL is the SQL of the claims in the stage that store.RowSecurityRepositoryItemMigrations renders.
// It composes directly from the canonical attribution candidate/citation builders and shared GitHub
// item-link matcher so database triggers, old-build writers, and raw writes apply the same claim
// ranking and repository resolution as Go attribution.
func ItemClaimSQL() string {
	// These functions run as the owner, whom no policy keeps from the links, and this stage comes before the one that
	// makes the key function of the links.
	picked := attributionOneColumns
	picked.Links = "issue_external_links"
	var b strings.Builder
	b.WriteString(`-- Pull request item-claim metadata and retained protection records.
-- Keeps known claim issue keys and unread uncertainty on pull_request_heads and
-- delivery_pull_requests so raw writes, link edits and older builds maintain complete item claims
-- atomically, while retaining authenticated PR-kind and current/former head protection across
-- close, reopen and raw head deletion without changing pull_request_former_heads semantics.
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
    own_issue_keys text[] not null default '{}',
    own_claims_unread boolean not null default false,
    own_words_unread boolean,
    -- The last whole read of the words, and the commit of a later head whose words are still to be read.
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
select picked.key, picked.source
from (
with recursive ` + attributionCandidatesOf(picked) + `
) picked
where picked.held
order by picked.n, picked.key collate "C"
limit 1
$$;

create or replace function public.pull_request_item_cited_keys(text, text[]) returns text[]
language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$
with recursive ` + attributionCitedHeld(attributionColumns{
		Repo: "$1::text", Number: "0", CitedIssues: "$2::text[]", Links: picked.Links,
	}) + `
select coalesce(array_agg(distinct k.key order by k.key), '{}'::text[])
from cited_held h
    cross join lateral unnest(h.keys) k(key)
$$;

create or replace function public.pull_request_item_claims(p_repo text, p_number integer)
returns table (issue_keys text[], unread boolean, own_claimed boolean, words_unread boolean, unfound_issue_keys text[],
    unlinked_addresses text[])
language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$
` + pullRequestItemClaimsQuery(storedItemClaimSources("p_repo", "p_number")) + `
$$;

create or replace function public.settled_pull_request_item_claims(p_repo text, p_number integer)
returns table (issue_keys text[], unread boolean, own_claimed boolean, words_unread boolean, unfound_issue_keys text[])
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    v_unstored text[];
    c record;
begin
    select * into c from public.pull_request_item_claims(p_repo, p_number);
    v_unstored := array(
        select unnest(c.unfound_issue_keys)
        except
        select unnest(i.unfound_issue_keys) from public.pull_request_items i where i.repo = p_repo and i.number = p_number
    );
    -- An issue that is being created finds a key that the item stores. It cannot find one that this transaction is about to
    -- store, and a new link cannot find a cited address that it is about to store.
    if v_unstored <> '{}' or c.unlinked_addresses <> '{}' then
        ` + store.SharedValueLocksSQL("issues", "v_unstored") + `
        ` + store.SharedValueLocksSQL("issue_external_links", "c.unlinked_addresses") + `
        if exists (select from public.issues i where i.key = any(v_unstored))
                or exists (select from public.issue_external_links l where lower(l.url) = any(c.unlinked_addresses)) then
            select * into c from public.pull_request_item_claims(p_repo, p_number);
        end if;
    end if;
    return query select c.issue_keys, c.unread, c.own_claimed, c.words_unread, c.unfound_issue_keys;
end $$;

create or replace function public.refresh_pull_request_item_claims(p_repo text, p_number integer) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    v_repo text := regexp_replace(lower(p_repo), '\.git$', '');
    v_keys text[];
    v_unread boolean;
    v_own_claimed boolean;
    v_words_unread boolean;
    v_unfound text[];
begin
    if v_repo is null or v_repo = '' or p_number is null or p_number < 1 then
        return;
    end if;
    select c.issue_keys, c.unread, c.own_claimed, c.words_unread, c.unfound_issue_keys
    into v_keys, v_unread, v_own_claimed, v_words_unread, v_unfound
    from public.settled_pull_request_item_claims(v_repo, p_number) c;

    update public.pull_request_heads h
    set item_claim_issue_keys = v_keys, item_claims_unread = v_unread,
        item_own_claimed = v_own_claimed, item_words_unread = v_words_unread
    where regexp_replace(lower(h.repo), '\.git$', '') = v_repo and h.number = p_number
        and (h.item_claim_issue_keys is distinct from v_keys or h.item_claims_unread is distinct from v_unread
            or h.item_own_claimed is distinct from v_own_claimed or h.item_words_unread is distinct from v_words_unread);

    update public.pull_request_items i
    set unfound_issue_keys = v_unfound
    where i.repo = v_repo and i.number = p_number and i.unfound_issue_keys is distinct from v_unfound;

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
select public.settle_pull_request_item_claim_marks(p_repo, p_number, jsonb_build_array(jsonb_build_object('head_sha', '',
    'first_unread_at', coalesce((select min(h.event_at) from public.pull_request_heads h
        where regexp_replace(lower(h.repo), '\.git$', '') = regexp_replace(lower(p_repo), '\.git$', '') and h.number = p_number), now()))))
$$;

` + itemClaimMarksTriggersSQL() + `

-- Exclude raw item-claim protection columns from delivery change logging to prevent event churn.
create or replace function public.delivery_pull_requests_changed() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    ignored constant text[] := array['updated_at', 'attribution_checked_at', 'facts_refused_at', 'attribution_tried_at',
        'attribution_gone_since', 'attribution_retry_after', 'deploy_id', 'deploy_merge_sha', 'deploy_attributed_at',
        'project_key', 'owner', 'parties', 'target_project_keys', 'target_owner_required', 'target_parties',
        'copied_project_keys', 'copied_owner_required', 'copied_parties',
        'item_claim_issue_keys', 'item_claims_unread', 'item_own_claimed', 'item_words_unread', 'source_rule_required', 'words_unread'];
begin
    if tg_op = 'INSERT' then
        perform delivery_change_log('pull_request', null, new.repo, new.number::text, null, new.merged_at);
    elsif tg_op = 'DELETE' then
        perform delivery_change_log('pull_request', null, old.repo, old.number::text, old.merged_at, null);
    elsif (to_jsonb(old) - ignored) is distinct from (to_jsonb(new) - ignored) then
        perform delivery_change_log('pull_request', null, new.repo, new.number::text, old.merged_at, new.merged_at);
    end if;
    return null;
end $$;

` + itemClaimMarksTriggerDDL() + `

revoke all on function
    public.pull_request_item_pick(text, text[], text[], text[], text[], text, text[], text[], text[]),
    public.pull_request_item_cited_keys(text, text[]),
    public.pull_request_item_claims(text, integer),
    public.settled_pull_request_item_claims(text, integer),
    public.refresh_pull_request_item_claims(text, integer),
    public.fill_pull_request_item_claims(text, integer),
    public.pull_request_heads_item_claims(),
    public.pull_request_items_item_heads(),
    public.pull_request_items_first_unread_at(),
    public.pull_request_former_heads_item_heads(),
    public.delivery_pull_requests_item_claims(),
    public.issue_external_links_item_claims(),
    public.refresh_issue_pull_request_item_claims(text[]),
    public.issues_item_claims(),
    public.projects_item_claims(),
    public.delivery_pull_requests_changed()
from public, dispatch_app, dispatch_row_limited;
`)
	b.WriteString(pullRequestItemAdmissionSQL())
	return b.String()
}

// ItemClaimDownSQL is the reverse of ItemClaimSQL.
func ItemClaimDownSQL() string {
	return `set local lock_timeout = '500ms';

` + itemClaimMarksTriggerDownSQL() + itemClaimMarksDownSQL() + `
drop function if exists public.projects_item_claims();
drop function if exists public.issues_item_claims();
drop function if exists public.refresh_issue_pull_request_item_claims(text[]);
drop function if exists public.issue_external_links_item_claims();
drop function if exists public.delivery_pull_requests_item_claims();
drop function if exists public.pull_request_former_heads_item_heads();
drop function if exists public.pull_request_items_item_heads();
drop function if exists public.pull_request_items_first_unread_at();
drop function if exists public.pull_request_heads_item_claims();
drop function if exists public.fill_pull_request_item_claims(text, integer);
drop function if exists public.pull_request_item_admission(text, integer);
drop function if exists public.pull_request_items_admission(text[], integer[]);
drop function if exists public.pull_request_item_current_claims(text, integer);
drop function if exists public.pull_request_repository_named_unseen(text, text[]);
drop function if exists public.refresh_pull_request_item_claims(text, integer);
drop function if exists public.settled_pull_request_item_claims(text, integer);
drop function if exists public.pull_request_item_claims(text, integer);
drop function if exists public.pull_request_item_cited_keys(text, text[]);
drop function if exists public.pull_request_item_pick(text, text[], text[], text[], text[], text, text[], text[], text[]);

create or replace function public.delivery_pull_requests_changed() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    ignored constant text[] := array['updated_at', 'attribution_checked_at', 'facts_refused_at', 'attribution_tried_at',
        'attribution_gone_since', 'attribution_retry_after', 'deploy_id', 'deploy_merge_sha', 'deploy_attributed_at',
        'project_key', 'owner', 'parties', 'target_project_keys', 'target_owner_required', 'target_parties',
        'copied_project_keys', 'copied_owner_required', 'copied_parties'];
begin
    if tg_op = 'INSERT' then
        perform delivery_change_log('pull_request', null, new.repo, new.number::text, null, new.merged_at);
    elsif tg_op = 'DELETE' then
        perform delivery_change_log('pull_request', null, old.repo, old.number::text, old.merged_at, null);
    elsif (to_jsonb(old) - ignored) is distinct from (to_jsonb(new) - ignored) then
        perform delivery_change_log('pull_request', null, new.repo, new.number::text, old.merged_at, new.merged_at);
    end if;
    return null;
end $$;
revoke all on function public.delivery_pull_requests_changed() from public;

drop table if exists public.pull_request_item_heads;
drop table if exists public.pull_request_items;
`
}

// ItemClaimColumns is, for each table that keeps the claims of a pull request, the SQL that adds their columns and the SQL
// that drops them.
func ItemClaimColumns() (up, down map[string]string) {
	up, down = map[string]string{}, map[string]string{}
	for _, table := range []string{"delivery_pull_requests", "pull_request_heads"} {
		up[table] = `alter table public.` + table + `
    add column item_claim_issue_keys text[],
    add column item_claims_unread boolean,
    add column item_own_claimed boolean,
    add column item_words_unread boolean;
do $$
begin
    if exists (select from pg_roles where rolname = 'dispatch_reader') then
        grant select (item_claim_issue_keys, item_claims_unread, item_own_claimed, item_words_unread) on public.` + table + ` to dispatch_reader;
    end if;
end $$;
`
		down[table] = `alter table public.` + table + `
    drop column if exists item_words_unread,
    drop column if exists item_own_claimed,
    drop column if exists item_claims_unread,
    drop column if exists item_claim_issue_keys;
`
	}
	return up, down
}
