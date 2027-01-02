//go:build testhooks

package delivery

import (
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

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
    own_cited_issues text[] not null default '{}',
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
    v_repo text := lower(p_repo);
    v_seen_ids bigint[];
    v_writes jsonb;
    v_left text[];
    v_whole boolean;
begin
    perform pg_advisory_xact_lock(` + store.PullRequestHeadLockKeyOf("v_repo") + `) from (values (p_number)) pr(number);
    select array_agg(m.id), coalesce(jsonb_agg(to_jsonb(m)), '[]'::jsonb) || p_writes into v_seen_ids, v_writes
    from public.pull_request_item_claim_marks m where m.repo = v_repo and m.number = p_number;
    if v_writes = '[]'::jsonb then
        return;
    end if;
    perform 1 from public.pull_request_heads h where regexp_replace(lower(h.repo), '\.git$', '') = v_repo and h.number = p_number
        order by h.repo collate "C" for no key update;
    perform 1 from public.pull_request_items i where i.repo = v_repo and i.number = p_number for no key update;
    perform 1 from public.delivery_pull_requests d where regexp_replace(lower(d.repo), '\.git$', '') = v_repo and d.number = p_number
        order by d.repo collate "C" for no key update;
    -- The first settlement of a new item reads none of the keys that p_writes leaves, and can lock an address. Every key is
    -- locked before an address.
    v_left := array(
        select named.key
        from jsonb_to_recordset(p_writes) w(own_issue_keys text[])
        cross join lateral unnest(w.own_issue_keys) named(key)
        where not exists (select from public.issues i where i.key = named.key)
            and not exists (select from public.pull_request_items i where i.repo = v_repo and i.number = p_number)
    );
    if v_left <> '{}' then
        v_left := v_left || (select c.unfound_issue_keys from public.pull_request_item_claims(v_repo, p_number) c);
        ` + store.SharedValueLocksSQL("issues", "v_left") + `
    end if;
    -- A new item takes its claims with its first keys. A later update of them would stamp every row about the pull request.
    -- A link or an issue can bring the first settlement. It gives the stored rows their claims, and the fill then passes
    -- over them, so it makes their item too.
    insert into public.pull_request_items (repo, number, item_claim_issue_keys, item_claims_unread, item_own_claimed, item_words_unread,
        unfound_issue_keys, cited_addresses, first_unread_at)
    select v_repo, p_number, c.issue_keys, c.unread, c.own_claimed, c.words_unread, c.unfound_issue_keys, c.cited_addresses,
        (select min(w.first_unread_at) from jsonb_to_recordset(v_writes) w(first_unread_at timestamptz))
    from public.settled_pull_request_item_claims(v_repo, p_number) c
    where (exists (select from jsonb_to_recordset(v_writes) w(head_sha text) where w.head_sha is not null)
            or exists (select from public.pull_request_heads h
                where regexp_replace(lower(h.repo), '\.git$', '') = v_repo and h.number = p_number)
            or exists (select from public.pull_request_former_heads f
                where regexp_replace(lower(f.repo), '\.git$', '') = v_repo and f.number = p_number)
            or exists (select from public.delivery_pull_requests d
                where regexp_replace(lower(d.repo), '\.git$', '') = v_repo and d.number = p_number))
        and not exists (select from public.pull_request_items i where i.repo = v_repo and i.number = p_number)
    on conflict do nothing;
    -- Each record of a commit stamps every row about it, so a former head adds none to a commit that has one.
    insert into public.pull_request_item_heads (repo, number, head_sha, head_ref, read_via)
    select distinct v_repo, p_number, lower(w.head_sha), coalesce(w.head_ref, ''), through.repo
    from jsonb_to_recordset(v_writes) w(head_sha text, head_ref text, read_via text)
    cross join lateral (select regexp_replace(lower(coalesce(w.read_via, '')), '\.git$', '') as repo) through
    where w.head_sha <> '' and (w.head_ref <> '' or not exists (select from public.pull_request_item_heads held
        where held.repo = v_repo and held.number = p_number and held.head_sha = lower(w.head_sha) and held.read_via = through.repo))
    on conflict do nothing;
    -- The repository that a head is read through holds rows of its former commits too.
    insert into public.pull_request_item_heads (repo, number, head_sha, head_ref, read_via)
    select distinct i.repo, i.number, i.head_sha, i.head_ref, through.read_via
    from public.pull_request_item_heads i
    cross join (
        select distinct regexp_replace(lower(h.read_via), '\.git$', '') as read_via
        from public.pull_request_heads h
        where regexp_replace(lower(h.repo), '\.git$', '') = v_repo and h.number = p_number and h.read_via <> ''
    ) through
    where i.repo = v_repo and i.number = p_number
        and not exists (select from public.pull_request_item_heads held
            where held.repo = i.repo and held.number = i.number and held.head_sha = i.head_sha and held.read_via = through.read_via)
    on conflict do nothing;
    -- The write that left these keys and citations can be the one that read the pull request whole.
    v_whole := exists (
            select from public.pull_request_items s
            join public.pull_request_heads h on regexp_replace(lower(h.repo), '\.git$', '') = s.repo and h.number = s.number
            where s.repo = v_repo and s.number = p_number and not s.own_claims_unread and s.own_words_unread is not true and ` + itemClaimInputsWhole + `
            group by s.repo having not bool_or(` + itemClaimInputsDiffer + `))
        and not exists (select from jsonb_to_recordset(v_writes) w(own_unread boolean, own_words_unread boolean) where w.own_unread or w.own_words_unread);
    update public.pull_request_items i
    set own_issue_keys = case when v_whole then '{}'::text[]
            else array(select distinct k.key from (
                select unnest(i.own_issue_keys) as key
                union all
                select unnest(w.own_issue_keys) from jsonb_to_recordset(v_writes) w(own_issue_keys text[])
            ) k order by k.key) end,
        own_cited_issues = case when v_whole then '{}'::text[]
            else array(select distinct c.url from (
                select unnest(i.own_cited_issues) as url
                union all
                select unnest(w.own_cited_issues) from jsonb_to_recordset(v_writes) w(own_cited_issues text[])
            ) c order by c.url) end,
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
        and exists (select from jsonb_to_recordset(v_writes) w(own_issue_keys text[], own_cited_issues text[], own_unread boolean, own_words_unread boolean)
            where cardinality(w.own_issue_keys) > 0 or cardinality(w.own_cited_issues) > 0 or w.own_unread or w.own_words_unread is not null);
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
    delete from public.pull_request_item_claim_marks m where m.id = any(v_seen_ids);
end $$;

-- Each write names its item. The name of an item can itself end in .git, so only a writer that reads a repository as it
-- is stored elsewhere takes one .git off.
create function public.maintain_pull_request_item_claims(p_writes jsonb, p_writer boolean default false) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    v_marked jsonb := '[]';
    r record;
begin
    if p_writer then
        v_marked := coalesce(nullif(current_setting('dispatch.pull_request_item_writers', true), ''), '[]')::jsonb;
    end if;
    insert into public.pull_request_item_claim_marks (repo, number, head_sha, head_ref, read_via, own_issue_keys, own_cited_issues, own_unread, own_words_unread)
    select distinct w.repo, w.number, w.head_sha, w.head_ref, w.read_via, coalesce(w.own_issue_keys, '{}'::text[]),
        coalesce(w.own_cited_issues, '{}'::text[]), coalesce(w.own_unread, false), w.own_words_unread
    from jsonb_to_recordset(p_writes) w(repo text, number integer, head_sha text, head_ref text, read_via text,
        own_issue_keys text[], own_cited_issues text[], own_unread boolean, own_words_unread boolean)
    where w.repo <> '' and w.number > 0 and not (v_marked ? (w.repo || '#' || w.number::text));
    for r in
        select item.repo, item.number, item.writes
        from (
            select w.value->>'repo' as repo, (w.value->>'number')::integer as number,
                jsonb_agg(w.value) as writes
            from jsonb_array_elements(p_writes) w(value)
            group by 1, 2
        ) item
        where v_marked ? (item.repo || '#' || item.number::text)
        order by ` + store.PullRequestHeadLockKeyOf("item.repo") + `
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
