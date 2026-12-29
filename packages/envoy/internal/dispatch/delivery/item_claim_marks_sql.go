package delivery

import (
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// itemHeldUnderEveryName is whether settle_pull_request_item_claim_marks finds the pull request itself, under any name of its
// repository. A link alone does not tell a pull request from an issue.
const itemHeldUnderEveryName = `(exists (select from jsonb_to_recordset(v_writes) w(head_sha text) where w.head_sha is not null)
            or exists (select from public.pull_request_heads h
                where regexp_replace(lower(h.repo), '\.git$', '') = any(v_names) and h.number = p_number)
            or exists (select from public.pull_request_former_heads f
                where regexp_replace(lower(f.repo), '\.git$', '') = any(v_names) and f.number = p_number)
            or exists (select from public.delivery_pull_requests d
                where regexp_replace(lower(d.repo), '\.git$', '') = any(v_names) and d.number = p_number)
            or exists (select from public.pull_request_items i where i.repo = any(v_names) and i.repo <> v_repo and i.number = p_number))`

func itemClaimMarksSQL() string {
	return `create table public.pull_request_item_claim_marks (
    id bigint generated always as identity primary key,
    repo text not null,
    -- GitHub PullRequest.number is a signed 32-bit GraphQL Int.
    -- https://docs.github.com/en/graphql/reference/other#int
    -- squawk-ignore prefer-bigint-over-int
    number integer not null,
    writer_xid xid8 not null default pg_current_xact_id(),
    created_at timestamptz not null default now(),
    head_sha text,
    head_ref text,
    read_via text,
    own_issue_keys text[] not null default '{}',
    own_unread boolean not null default false,
    own_words_unread boolean
);
create index pull_request_item_claim_marks_item on public.pull_request_item_claim_marks (repo, number, id);
create index pull_request_item_claim_marks_writer on public.pull_request_item_claim_marks (writer_xid, id);
alter table only public.pull_request_item_claim_marks enable row level security;
create policy dispatch_row_security on public.pull_request_item_claim_marks to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.pull_request_item_claim_marks using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke all on public.pull_request_item_claim_marks from public, dispatch_app, dispatch_row_limited;

create function public.pull_request_item_claim_marks_notify() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    if exists (select from inserted_marks) then
        perform pg_notify('dispatch_item_claim_marks', '');
        raise info 'dispatch_item_claim_marks' using detail = pg_current_xact_id()::text;
    end if;
    return null;
end $$;
create trigger pull_request_item_claim_marks_notify after insert on public.pull_request_item_claim_marks
    referencing new table as inserted_marks for each statement execute function public.pull_request_item_claim_marks_notify();

create function public.settle_pull_request_item_claim_marks(p_repo text, p_number integer, p_writes jsonb default '[]') returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    v_repo text := regexp_replace(lower(p_repo), '\.git$', '');
    v_names text[];
    v_seen_ids bigint[];
    v_writes jsonb;
    v_claims text[];
begin
    if p_number = ` + renamedRepositoryNumber + ` then
        perform public.settle_repository_rename(v_repo);
        return;
    end if;
    perform pg_advisory_xact_lock(` + refs.PullRequestHeadLockKeyOf("v_repo") + `) from (values (p_number)) pr(number);
    ` + store.SharedValueLocksSQL("github_repository_names", "array[v_repo]") + `
    v_names := array(select every.name from public.repository_names_of(v_repo) every(name));
    select array_agg(m.id), coalesce(jsonb_agg(to_jsonb(m)), '[]'::jsonb) || p_writes into v_seen_ids, v_writes
    from public.pull_request_item_claim_marks m where m.repo = v_repo and m.number = p_number;
    if v_writes = '[]'::jsonb then
        return;
    end if;
    perform 1 from public.pull_request_heads h where regexp_replace(lower(h.repo), '\.git$', '') = v_repo and h.number = p_number
        order by h.repo for no key update;
    select i.item_claim_issue_keys into v_claims from public.pull_request_items i where i.repo = v_repo and i.number = p_number for no key update;
    perform 1 from public.delivery_pull_requests d where regexp_replace(lower(d.repo), '\.git$', '') = v_repo and d.number = p_number
        order by d.repo for no key update;
    -- A name that another repository took over keeps no item that only the one before it gave.
    if exists (select from public.github_repository_names own where own.name = v_repo and own.former)
            and not exists (select from public.pull_request_item_former_claims f
                where f.repo = v_repo and f.number = p_number and f.issue_keys <> '{}') then
        delete from public.pull_request_items i
        where i.repo = v_repo and i.number = p_number
            and i.own_inputs is null and i.own_issue_keys = '{}' and not i.own_claims_unread and i.own_words_unread is null
            and not ` + itemHeldUnderEveryName + `;
        if found then
            delete from public.pull_request_item_heads i where i.repo = v_repo and i.number = p_number;
        end if;
    end if;
    -- A new item takes its claims with its first keys. A later update of them would stamp every row about the pull request.
    -- A link or an issue can bring the first settlement. It gives the stored rows their claims, and the fill then passes
    -- over them, so it makes their item too.
    if not exists (select from public.pull_request_items i where i.repo = v_repo and i.number = p_number) then
        insert into public.pull_request_items (repo, number, item_claim_issue_keys, item_claims_unread, item_own_claimed, item_words_unread,
            unfound_issue_keys, cited_addresses, first_unread_at)
        select v_repo, p_number, c.issue_keys, c.unread, c.own_claimed, c.words_unread, c.unfound_issue_keys, c.cited_addresses,
            (select min(w.first_unread_at) from jsonb_to_recordset(v_writes) w(first_unread_at timestamptz))
        from public.settled_pull_request_item_claims(v_repo, p_number) c
        where ` + itemHeldUnderEveryName + `
        on conflict do nothing;
    end if;
    -- Each record of a commit stamps every row about it, so a former head adds none to a commit that has one.
    insert into public.pull_request_item_heads (repo, number, head_sha, head_ref, read_via)
    select distinct v_repo, p_number, lower(w.head_sha), coalesce(w.head_ref, ''), through.repo
    from jsonb_to_recordset(v_writes) w(head_sha text, head_ref text, read_via text)
    cross join lateral public.repository_names_of(coalesce(w.read_via, '')) through(repo)
    where w.head_sha <> '' and (w.head_ref <> '' or not exists (select from public.pull_request_item_heads held
        where held.repo = v_repo and held.number = p_number and held.head_sha = lower(w.head_sha) and held.read_via = through.repo))
    on conflict do nothing;
    if cardinality(v_names) > 1 then
        -- A row about a commit names the repository as whoever wrote it did.
        insert into public.pull_request_item_heads (repo, number, head_sha, head_ref, read_via)
        select distinct v_repo, p_number, i.head_sha, i.head_ref, i.read_via
        from public.pull_request_item_heads i
        where i.repo = any(v_names) and i.repo <> v_repo and i.number = p_number
            and exists (select from public.pull_request_items held where held.repo = v_repo and held.number = p_number)
            and (i.head_ref <> '' or not exists (select from public.pull_request_item_heads held
                where held.repo = v_repo and held.number = p_number and held.head_sha = i.head_sha and held.read_via = i.read_via))
        on conflict do nothing;
    end if;
    -- The repository that a head is read through holds rows of its former commits too. So does a name that went to another
    -- repository: only the commit tells whose they are, as both can have a branch of one name.
    insert into public.pull_request_item_heads (repo, number, head_sha, head_ref, read_via)
    select distinct i.repo, i.number, i.head_sha, case when through.lost then '' else i.head_ref end, through.read_via
    from public.pull_request_item_heads i
    cross join (
        select lost.name as read_via, true as lost
        from public.github_repository_names own
        join public.github_repository_names lost on lost.repository_id = own.repository_id and lost.former
        where own.name = v_repo and not own.former
        union all
        select distinct every.name, false
        from public.pull_request_heads h
        cross join lateral public.repository_names_of(h.read_via) every(name)
        where regexp_replace(lower(h.repo), '\.git$', '') = v_repo and h.number = p_number and h.read_via <> ''
    ) through
    where i.repo = v_repo and i.number = p_number
        and not exists (select from public.pull_request_item_heads held
            where held.repo = i.repo and held.number = i.number and held.head_sha = i.head_sha and held.read_via = through.read_via)
    on conflict do nothing;
    update public.pull_request_items i
    set own_issue_keys = array(select distinct k.key from (
            select unnest(i.own_issue_keys) as key
            union all
            select unnest(w.own_issue_keys) from jsonb_to_recordset(v_writes) w(own_issue_keys text[])
        ) k order by k.key),
        own_claims_unread = i.own_claims_unread
            or exists (select from jsonb_to_recordset(v_writes) w(own_unread boolean) where w.own_unread),
        own_words_unread = case
            when exists (select from jsonb_to_recordset(v_writes) w(own_words_unread boolean) where w.own_words_unread) then true
            when exists (select from jsonb_to_recordset(v_writes) w(own_words_unread boolean) where w.own_words_unread is false) then coalesce(i.own_words_unread, false)
            else i.own_words_unread end,
        item_claims_gone_since = case
            when exists (select from jsonb_to_recordset(v_writes) w(own_unread boolean) where w.own_unread) then null
            else i.item_claims_gone_since end,
        item_claims_retry_after = case
            when exists (select from jsonb_to_recordset(v_writes) w(own_unread boolean) where w.own_unread) then null
            else i.item_claims_retry_after end
    where i.repo = v_repo and i.number = p_number
        and exists (select from jsonb_to_recordset(v_writes) w(own_issue_keys text[], own_unread boolean, own_words_unread boolean)
            where cardinality(w.own_issue_keys) > 0 or w.own_unread or w.own_words_unread is not null);
    with owed as (
        select (array_agg(h.head_sha order by h.repo) filter (where ` + itemClaimInputsDiffer + `))[1] as head_sha
        from public.pull_request_items s
        join public.pull_request_heads h on regexp_replace(lower(h.repo), '\.git$', '') = s.repo and h.number = s.number
        where s.repo = v_repo and s.number = p_number and ` + itemClaimInputsWhole + `
        group by s.repo
    )
    update public.pull_request_items i set own_words_owed_head = owed.head_sha, item_claims_retry_after = null
    from owed where i.repo = v_repo and i.number = p_number and i.own_words_owed_head is distinct from owed.head_sha;
    perform public.refresh_pull_request_item_claims(v_repo, p_number);
    -- The rows that the repository stored under a name which it lost since then are judged by that name.
    insert into public.pull_request_item_claim_marks (repo, number)
    select lost.name, p_number
    from public.github_repository_names own
    join public.github_repository_names lost on lost.repository_id = own.repository_id and lost.former
    join public.pull_request_item_former_claims f on f.repo = lost.name and f.number = p_number
    join public.pull_request_items i on i.repo = own.name and i.number = p_number
    where own.name = v_repo and not own.former and i.item_claim_issue_keys is distinct from v_claims;
    delete from public.pull_request_item_claim_marks m where m.id = any(v_seen_ids);
end $$;

create function public.maintain_pull_request_item_claims(p_writes jsonb, p_writer boolean default false) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    v_marked jsonb := '[]';
    r record;
begin
    if p_writer then
        v_marked := coalesce(nullif(current_setting('dispatch.pull_request_item_writers', true), ''), '[]')::jsonb;
    end if;
    ` + store.SharedValueLocksSQL("github_repository_names", `(select array_agg(regexp_replace(lower(w.repo), '\.git$', '')) from jsonb_to_recordset(p_writes) w(repo text))`) + `
    -- What a removed row leaves stands with the item of its own name, where a later read of the words ends it.
    insert into public.pull_request_item_claim_marks (repo, number, head_sha, head_ref, read_via, own_issue_keys, own_unread, own_words_unread)
    select distinct every.name, w.number, w.head_sha, w.head_ref, w.read_via,
        case when every.name = n.repo then coalesce(w.own_issue_keys, '{}'::text[]) else '{}'::text[] end,
        every.name = n.repo and coalesce(w.own_unread, false), case when every.name = n.repo then w.own_words_unread end
    from jsonb_to_recordset(p_writes) w(repo text, number integer, head_sha text, head_ref text, read_via text,
        own_issue_keys text[], own_unread boolean, own_words_unread boolean)
    cross join lateral (select regexp_replace(lower(w.repo), '\.git$', '') as repo) n
    cross join lateral public.repository_names_of(n.repo) every(name)
    where n.repo <> '' and w.number > 0 and (every.name <> n.repo or not (v_marked ? (n.repo || '#' || w.number::text)));
    for r in
        select item.repo, item.number, item.writes
        from (
            select regexp_replace(lower(w.value->>'repo'), '\.git$', '') as repo, (w.value->>'number')::integer as number,
                jsonb_agg(w.value) as writes
            from jsonb_array_elements(p_writes) w(value)
            group by 1, 2
        ) item
        where v_marked ? (item.repo || '#' || item.number::text)
        order by ` + refs.PullRequestHeadLockKeyOf("item.repo") + `
    loop
        perform public.settle_pull_request_item_claim_marks(r.repo, r.number, r.writes);
    end loop;
end $$;

revoke all on function
    public.pull_request_item_claim_marks_notify(),
    public.settle_pull_request_item_claim_marks(text, integer, jsonb),
    public.maintain_pull_request_item_claims(jsonb, boolean)
from public, dispatch_app, dispatch_row_limited;
`
}

func itemClaimMarksDownSQL() string {
	return `drop function if exists public.maintain_pull_request_item_claims(jsonb, boolean);
drop function if exists public.settle_pull_request_item_claim_marks(text, integer, jsonb);
drop table if exists public.pull_request_item_claim_marks;
drop function if exists public.pull_request_item_claim_marks_notify();
`
}
