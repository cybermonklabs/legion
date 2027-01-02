-- The functions of the next file's triggers. They lock no table, so a refused try of its locks makes none of them again.
-- The issues that claim each pull request, and the commits it had. Both stay after its live head is deleted.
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

create table public.pull_request_item_claim_marks (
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

create function public.settle_pull_request_item_claim_marks(p_repo text, p_number integer, p_writes jsonb default '[]') returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    v_repo text := lower(p_repo);
    v_seen_ids bigint[];
    v_writes jsonb;
    v_left text[];
    v_whole boolean;
begin
    perform pg_advisory_xact_lock(hashtextextended('pull-request-link-read:' || lower(v_repo) || '#' || number::text, 0)) from (values (p_number)) pr(number);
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
        perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select distinct ((hashtext('issues') & -1024) | (hashtext(nullif(value, '')) & 1023)) as key from unnest(v_left) value order by key) named;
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
            where s.repo = v_repo and s.number = p_number and not s.own_claims_unread and s.own_words_unread is not true and (s.own_inputs->>'version')::integer = 1
        and jsonb_typeof(s.own_inputs->'inputs'->'CommitKeys') = 'array'
        and jsonb_typeof(s.own_inputs->'inputs'->'CommitTrailerKeys') = 'array'
            group by s.repo having not bool_or((h.head_sha is distinct from s.own_inputs->>'head_sha'
            or h.base_ref is distinct from s.own_inputs->>'base_ref'
            or h.head_ref is distinct from s.own_inputs->>'head_ref'
            or h.title is distinct from s.own_inputs->>'title'
            or h.read_inputs_digest is distinct from s.own_inputs->>'read_inputs_digest')))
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
        select (array_agg(h.head_sha order by h.repo) filter (where (h.head_sha is distinct from s.own_inputs->>'head_sha'
            or h.base_ref is distinct from s.own_inputs->>'base_ref'
            or h.head_ref is distinct from s.own_inputs->>'head_ref'
            or h.title is distinct from s.own_inputs->>'title'
            or h.read_inputs_digest is distinct from s.own_inputs->>'read_inputs_digest')))[1] as head_sha
        from public.pull_request_items s
        join public.pull_request_heads h on regexp_replace(lower(h.repo), '\.git$', '') = s.repo and h.number = s.number
        where s.repo = v_repo and s.number = p_number and (s.own_inputs->>'version')::integer = 1
        and jsonb_typeof(s.own_inputs->'inputs'->'CommitKeys') = 'array'
        and jsonb_typeof(s.own_inputs->'inputs'->'CommitTrailerKeys') = 'array'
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
        order by hashtextextended('pull-request-link-read:' || lower(item.repo) || '#' || number::text, 0)
    loop
        perform public.settle_pull_request_item_claim_marks(r.repo, r.number, r.writes);
    end loop;
end $$;

revoke all on function
    public.pull_request_item_claim_marks_notify(),
    public.settle_pull_request_item_claim_marks(text, integer, jsonb),
    public.maintain_pull_request_item_claims(jsonb, boolean)
from public, dispatch_app, dispatch_row_limited;


create or replace function public.pull_request_item_pick(
    text, text[], text[], text[], text[], text, text[], text[], text[]
) returns table (issue_key text, source text)
language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$
-- This tells only whether a row's own words chose its issue, and claims nothing. It compares the repository's name, so it
-- needs none of GitHub's ids. Where it finds nothing, the claims stay unread.
select picked.key, picked.source
from (
with recursive cited_held as materialized (
		with recursive cited as (
			select distinct $6 as pr_repo, 0 as pr_number, 0 as pr_repo_id, u.n, l.issue_key as key
			from  unnest($3::text[]) with ordinality u(url, n)
				cross join lateral unnest(array[lower(u.url)]) s(spelling)
				join issue_external_links l on lower(l.url) = s.spelling
		), subjects as (select distinct key from cited), repo_chain as (
		select i.key as start, i.project_key, i.parent_key, i.repo, 0 as depth
		from subjects s join issues i on i.key = s.key
		union all
		select c.start, c.project_key, p.parent_key, p.repo, c.depth + 1
		from repo_chain c join issues p on p.key = c.parent_key and p.project_key = c.project_key
		where c.repo is null and c.depth < 32
	), repo as (
		select c.start as key,
		       max(c.repo) as owned,
		       bool_or(c.depth = 32 and c.repo is null and c.parent_key is not null) as too_deep
		from repo_chain c
		group by c.start
	)
		select c.pr_repo, c.pr_number,
			pg_catalog.array_agg(c.key order by c.n, c.key collate "C") as keys,
			pg_catalog.array_agg(c.n order by c.n, c.key collate "C") as ns
		from cited c
			left join issues i on i.key = c.key
			left join repo on repo.key = i.key
	left join projects repo_default on repo_default.key = i.project_key
		where coalesce(not coalesce(repo.too_deep, false) and lower(coalesce(repo.owned, repo_default.default_repo)) = lower(c.pr_repo), false)
		group by c.pr_repo, c.pr_number
	), keys_held as materialized (
		with recursive named as (
			select distinct $6 as pr_repo, $6 as pr_check_repo, 0 as pr_number, 0 as pr_repo_id, u.key
			from  unnest($4::text[] || $2::text[] || $5::text[]) u(key)
		), subjects as (select distinct key from named), repo_chain as (
		select i.key as start, i.project_key, i.parent_key, i.repo, 0 as depth
		from subjects s join issues i on i.key = s.key
		union all
		select c.start, c.project_key, p.parent_key, p.repo, c.depth + 1
		from repo_chain c join issues p on p.key = c.parent_key and p.project_key = c.project_key
		where c.repo is null and c.depth < 32
	), repo as (
		select c.start as key,
		       max(c.repo) as owned,
		       bool_or(c.depth = 32 and c.repo is null and c.parent_key is not null) as too_deep
		from repo_chain c
		group by c.start
	), holding as (
			select n.pr_repo, n.pr_number, n.key, coalesce(not coalesce(repo.too_deep, false) and lower(coalesce(repo.owned, repo_default.default_repo)) = lower(n.pr_repo), false) as held
			from named n
				join issues i on i.key = n.key
				left join repo on repo.key = i.key
	left join projects repo_default on repo_default.key = i.project_key
			where coalesce(not coalesce(repo.too_deep, false) and lower(coalesce(repo.owned, repo_default.default_repo)) = lower(n.pr_repo), false) or false
		)
		select h.pr_repo, h.pr_number, pg_catalog.array_agg(h.key) filter (where h.held) as keys,
			pg_catalog.array_agg(h.key) as declared
		from holding h
		group by h.pr_repo, h.pr_number
	), candidates as (
	select s.key, s.source, s.rank, s.n from (
	select u.key, u.source, u.rank, u.n, u.rank = min(u.rank) over () as first_source from (
		select l.issue_key as key, 'external_link' as source, 0 as rank, 0 as n
			from issue_external_links l where lower(l.url) = any(array[lower($1)])
		union all
		select k.key, 'github_issue_link', 1, k.n
			from unnest((select h.keys from cited_held h), (select h.ns from cited_held h)) k(key, n)
		union all
		select b.key, 'branch', 2, b.n
			from unnest($4::text[]) with ordinality b(key, n) where b.key = any(case
				when (select count(distinct d.key) from unnest($4::text[]) d(key) where d.key = any((select k.declared from keys_held k)::text[])) = 1
				then (select k.declared from keys_held k)::text[] else (select k.keys from keys_held k)::text[] end)
		union all
		select t.key, 'title_body', 3, 1
			from (select coalesce(
				(select min(d.key) from unnest($9::text[]) d(key) where d.key = any((select k.declared from keys_held k)::text[]) having count(*) = 1),
				(select min(h.key) from unnest($9::text[]) h(key) where h.key = any((select k.keys from keys_held k)::text[]) having count(*) = 1)) as key) t
			where t.key is not null
		union all
		select t.key, 'title_body', 4, t.n
			from unnest($7::text[]) with ordinality t(key, n)
		union all
		select m.key, 'commit_message', 5, m.n
			from unnest($8::text[]) with ordinality m(key, n)
		union all
		select t.key, 'title_body', 6, t.n
			from unnest($2::text[]) with ordinality t(key, n) where t.key = any((select k.keys from keys_held k)::text[])
		union all
		select m.key, 'commit_message', 7, m.n
			from unnest($5::text[]) with ordinality m(key, n) where m.key = any((select k.keys from keys_held k)::text[])
	) u
	) s where s.first_source order by s.n, s.key collate "C" limit 25
), subjects as (
	select distinct key from candidates where key is not null
), repo_chain as (
		select i.key as start, i.project_key, i.parent_key, i.repo, 0 as depth
		from subjects s join issues i on i.key = s.key
		union all
		select c.start, c.project_key, p.parent_key, p.repo, c.depth + 1
		from repo_chain c join issues p on p.key = c.parent_key and p.project_key = c.project_key
		where c.repo is null and c.depth < 32
	), repo as (
		select c.start as key,
		       max(c.repo) as owned,
		       bool_or(c.depth = 32 and c.repo is null and c.parent_key is not null) as too_deep
		from repo_chain c
		group by c.start
	)
select c.key, c.source, c.rank, c.n, coalesce(not coalesce(repo.too_deep, false) and lower(coalesce(repo.owned, repo_default.default_repo)) = lower($6), false) as held
from candidates c
	left join issues i on i.key = c.key
	left join repo on repo.key = i.key
	left join projects repo_default on repo_default.key = i.project_key
order by c.n, c.key collate "C"
) picked
where picked.held
order by picked.n, picked.key collate "C"
limit 1
$$;

create or replace function public.pull_request_item_named_keys(p_head_ref text, p_title text, out title_keys text[], out branch_keys text[])
language sql immutable parallel safe set search_path = pg_catalog as $$
-- The keys of issues that a pull request's title and the name of its branch write, each once and in their order.
select (select coalesce(array_agg(t.key order by t.n), '{}'::text[])
        from (select r.m[1] as key, min(r.n) as n
            from regexp_matches(coalesce(p_title, '') collate "C",
                '(?<![A-Za-z0-9_])([A-Z][A-Z0-9]{1,9}-[1-9][0-9]*)(?![A-Za-z0-9_])', 'g') with ordinality r(m, n)
            where octet_length(r.m[1]) <= 1024 group by r.m[1]) t),
    (select coalesce(array_agg(t.key order by t.n), '{}'::text[])
        from (select r.m[1] as key, min(r.n) as n
            from regexp_matches(translate(coalesce(p_head_ref, '') collate "C", 'abcdefghijklmnopqrstuvwxyzıſ', 'ABCDEFGHIJKLMNOPQRSTUVWXYZIS'),
                '(?<![A-Za-z0-9_])([A-Z][A-Z0-9]{1,9}-[1-9][0-9]*)(?![A-Za-z0-9_])', 'g') with ordinality r(m, n)
            where octet_length(r.m[1]) <= 1024 group by r.m[1]) t)
$$;

create or replace function public.pull_request_item_cited_keys(text, text[]) returns text[]
language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$
-- Every issue that links a cited GitHub issue counts: whatever repository its project uses, whether GitHub's id of that
-- repository is known or not, and for a pull request from a fork. A citation can only hide a pull request, so a condition
-- that attribution needs to choose one issue would open it here.
select coalesce(array_agg(distinct l.issue_key order by l.issue_key), '{}'::text[])
from public.issue_external_links l
    where substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$') is not null and substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$') = any(array(
        select spelled.item
        from unnest(array(select regexp_replace(substring(lower(cited.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$'), '\.git(/(?:issues|pull)/[0-9]+)$', '\1') from unnest($2) cited(url))) named(item)
        cross join lateral unnest(array[
            case when named.item !~ '\.git/(?:issues|pull)/[0-9]+$' then named.item end,
            regexp_replace(named.item, '(/(?:issues|pull)/[0-9]+)$', '.git\1')]) spelled(item)))
$$;

create or replace function public.pull_request_item_claims(p_repo text, p_number integer)
returns table (issue_keys text[], unread boolean, own_claimed boolean, words_unread boolean, unfound_issue_keys text[],
    cited_addresses text[])
language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$
with norm as (
    select lower(p_repo) as repo
), heads as materialized (
    select h.repo, h.number, h.head_sha, h.base_ref, h.head_ref, h.title, h.read_inputs_digest, h.issue_key, h.attribution_source,
        h.commit_keys, h.commit_trailer_keys, coalesce(h.commit_keys_head = h.head_sha and h.commit_keys_base = h.base_ref and h.commit_keys_version = 1, false) as commits_current
    from public.pull_request_heads h cross join norm n
    where regexp_replace(lower(h.repo), '\.git$', '') = n.repo and h.number = p_number
), deliveries as materialized (
    select n.repo, d.title, d.issue_key, d.url, d.attribution_title_keys, d.attribution_cited_issues, d.attribution_branch_keys,
        d.attribution_commit_keys, d.attribution_body_trailer_keys, d.attribution_commit_trailer_keys,
        d.attribution_title_only_keys, d.attribution_head_repo,
        ((attribution_title_keys is null or attribution_body_trailer_keys is null or attribution_head_repo is null or attribution_title_only_keys is null or attribution_inputs_stale) or attribution_commit_keys is null or attribution_commit_trailer_keys is null) as unread
    from public.delivery_pull_requests d, norm n
    where regexp_replace(lower(d.repo), '\.git$', '') = n.repo and d.number = p_number
), saved as materialized (
    select s.own_inputs, s.item_claims_gone_since is not null as refused,
        not exists (select from heads h where (h.head_sha is distinct from s.own_inputs->>'head_sha'
            or h.base_ref is distinct from s.own_inputs->>'base_ref'
            or h.head_ref is distinct from s.own_inputs->>'head_ref'
            or h.title is distinct from s.own_inputs->>'title'
            or h.read_inputs_digest is distinct from s.own_inputs->>'read_inputs_digest')) as present
    from public.pull_request_items s cross join norm n
    where s.repo = n.repo and s.number = p_number and (s.own_inputs->>'version')::integer = 1
        and jsonb_typeof(s.own_inputs->'inputs'->'CommitKeys') = 'array'
        and jsonb_typeof(s.own_inputs->'inputs'->'CommitTrailerKeys') = 'array'
), kept as materialized (
    select i.own_issue_keys, i.own_cited_issues, i.own_claims_unread as unread, i.own_words_unread as words_unread, true as observed
    from public.pull_request_items i cross join norm n
    where i.repo = n.repo and i.number = p_number
    union all
    select m.own_issue_keys, m.own_cited_issues, m.own_unread, m.own_words_unread, m.head_sha is not null
    from public.pull_request_item_claim_marks m cross join norm n
    where m.repo = n.repo and m.number = p_number
), words as materialized (
    select false as present, d.url, d.attribution_title_keys as title_keys, d.attribution_cited_issues as cited_issues,
        d.attribution_branch_keys as branch_keys, d.attribution_commit_keys as commit_keys,
        d.attribution_body_trailer_keys as body_trailer_keys, d.attribution_commit_trailer_keys as commit_trailer_keys,
        d.attribution_title_only_keys as title_only_keys, d.attribution_head_repo as head_repo
    from deliveries d where not d.unread
    union all
    select s.present, s.own_inputs->>'url', parsed."TitleKeys", parsed."CitedIssues", parsed."BranchKeys", parsed."CommitKeys",
        parsed."BodyTrailerKeys", parsed."CommitTrailerKeys", parsed."TitleOnlyKeys", parsed."HeadRepo"
    from saved s
    cross join lateral jsonb_to_record(s.own_inputs->'inputs') as parsed(
        "TitleKeys" text[], "CitedIssues" text[], "BranchKeys" text[], "CommitKeys" text[],
        "BodyTrailerKeys" text[], "CommitTrailerKeys" text[], "TitleOnlyKeys" text[], "HeadRepo" text)
), linked as materialized (
    select lk.issue_key
    from norm n
    cross join lateral (select distinct l.issue_key
		from public.issue_external_links l
		where substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$') is not null
			and substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$') = any(array[(n.repo)::text || '.git/pull/' || (p_number)::text, case when right((n.repo)::text, 4) <> '.git' then (n.repo)::text || '/pull/' || (p_number)::text end, (n.repo)::text || '.git/issues/' || (p_number)::text, case when right((n.repo)::text, 4) <> '.git' then (n.repo)::text || '/issues/' || (p_number)::text end])) lk
    union
    select b.issue_key
    from public.workflow_task_pull_requests b cross join norm n
    where b.repo = n.repo and b.number = p_number
), cited as materialized (
    select k.issue_key, bool_and(w.late) as late
    from norm n
    cross join (
        select cited_issues, false as late from words
        union all
        select attribution_cited_issues, true from deliveries where unread
        union all
        select own_cited_issues, true from kept
    ) w
    cross join lateral unnest(public.pull_request_item_cited_keys(n.repo, w.cited_issues)) k(issue_key)
    group by k.issue_key
), stored as materialized (
    select
        exists (select from heads) as has_heads,
        exists (select from heads) or exists (select from deliveries) or exists (select from kept where observed) as observed,
        exists (select from words where present) as words_present,
        exists (select from words where present) or exists (select from saved where not refused)
            and not exists (select from kept where kept.unread or kept.words_unread) as words_read,
        exists (select from kept where kept.unread) as kept_unread,
        exists (select from deliveries) as has_deliveries,
        exists (select from kept where kept.words_unread) as kept_words_unread,
        exists (select from kept where kept.words_unread is false) as kept_words_read,
        case
            when exists (select from heads) then
                exists (select from heads where issue_key is not null and attribution_source in ('branch', 'title_body', 'title', 'commit_message'))
            when exists (select from deliveries where issue_key is not null) then
                not exists (
                    select from deliveries d cross join norm n
                    where d.issue_key is not null and (
                        d.unread
                        or not exists (
                            select from public.pull_request_item_pick(
                                d.url, d.attribution_title_keys, d.attribution_cited_issues, d.attribution_branch_keys,
                                d.attribution_commit_keys, n.repo, d.attribution_body_trailer_keys,
                                d.attribution_commit_trailer_keys, d.attribution_title_only_keys
                            ) p
                            where p.issue_key = d.issue_key
                                and p.source in ('branch', 'title_body', 'title', 'commit_message')
                                and regexp_replace(lower(coalesce(d.attribution_head_repo, '')), '\.git$', '') = n.repo
                        )
                    )
                )
            else false
        end as own_decided
), decision as materialized (
    -- The words that chose its issue can name others too. So until all of them were read, they lift neither a link nor a
    -- linked GitHub issue that the pull request cites.
    select s.*, exists (select from linked) or exists (select from cited)
        or exists (select from heads where attribution_source in ('external_link', 'github_issue_link', 'task_binding'))
        or not s.own_decided and not s.has_heads and exists (select from deliveries where issue_key is not null) as is_linked
    from stored s
), claim_words as materialized (
    select * from words
    union all
    -- A merged pull request without a head row has its title here alone, and until the head that stands was read whole, no later
    -- write takes back a key that the row stored. They add claims, and leave the words unread.
    select false, d.url, coalesce(ak.title_keys, '{}'::text[]) || coalesce(d.attribution_title_keys, '{}'::text[]),
        d.attribution_cited_issues, d.attribution_branch_keys, d.attribution_commit_keys, d.attribution_body_trailer_keys,
        d.attribution_commit_trailer_keys, d.attribution_title_only_keys, d.attribution_head_repo
    from deliveries d
    cross join decision dec
    cross join lateral public.pull_request_item_named_keys('', d.title) ak
    where d.unread and not (dec.has_heads and dec.words_present)
), raw_own (issue_key) as (
    select k.key
    from claim_words w
    cross join lateral unnest(
        coalesce(w.title_keys, '{}'::text[]) || coalesce(w.branch_keys, '{}'::text[])
        || coalesce(w.commit_keys, '{}'::text[]) || coalesce(w.body_trailer_keys, '{}'::text[])
        || coalesce(w.commit_trailer_keys, '{}'::text[]) || coalesce(w.title_only_keys, '{}'::text[])
    ) k(key)
    union
    select k.key
    from heads h
    cross join decision dec
    cross join lateral public.pull_request_item_named_keys(h.head_ref, h.title) ak
    -- GitHub cuts a long list of commits off. So until the head that stands was read whole, a push takes back no key that an
    -- older commit named.
    cross join lateral unnest(
        coalesce(ak.title_keys, '{}'::text[]) || coalesce(ak.branch_keys, '{}'::text[])
        || coalesce(h.commit_keys, '{}'::text[]) || coalesce(h.commit_trailer_keys, '{}'::text[])
    ) k(key)
    where not dec.words_present
    union
    select k.key
    from kept
    cross join decision dec
    cross join lateral unnest(kept.own_issue_keys) k(key)
    where not dec.has_heads or not dec.words_present
), own_named (issue_key) as (
    select distinct i.key
    from raw_own r
    join public.issues i on i.key = r.issue_key
), claimed (issue_key) as (
    select issue_key from heads where issue_key is not null
    union
    select issue_key from deliveries where issue_key is not null
    union
    select lk.issue_key from linked lk
    union
    select c.issue_key from cited c cross join decision dec
    where not dec.own_decided and not (c.late and dec.has_heads and dec.words_present)
    union
    select issue_key from own_named
)
select
    coalesce((select array_agg(distinct issue_key order by issue_key) from claimed where issue_key is not null), '{}'::text[]) as issue_keys,
    (not dec.words_read and dec.observed and dec.is_linked)
        or (not dec.has_heads and dec.kept_unread) as unread,
    dec.own_decided or exists (select from own_named) as own_claimed,
    case when dec.words_read then not dec.has_heads and dec.kept_words_unread
        else dec.observed and (dec.has_heads or dec.has_deliveries or dec.kept_words_unread or not dec.kept_words_read)
    end as words_unread,
    array(select r.issue_key from raw_own r
        where not exists (select from public.issues i where i.key = r.issue_key) order by r.issue_key) as unfound_issue_keys,
    array(select distinct regexp_replace(substring(lower(c.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$'), '\.git(/(?:issues|pull)/[0-9]+)$', '\1') from (
            select d.attribution_cited_issues as urls from deliveries d
            union all
            select kept.own_cited_issues from kept
            union all
            select array(select jsonb_array_elements_text(s.own_inputs->'inputs'->'CitedIssues')) from saved s
            where jsonb_typeof(s.own_inputs->'inputs'->'CitedIssues') = 'array'
        ) cited cross join lateral unnest(cited.urls) c(url) where substring(lower(c.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$') is not null order by 1) as cited_addresses
from decision dec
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
        perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select distinct ((hashtext('issues') & -1024) | (hashtext(nullif(value, '')) & 1023)) as key from unnest(v_unstored) value order by key) named;
        perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select distinct ((hashtext('issue_external_links') & -1024) | (hashtext(nullif(value, '')) & 1023)) as key from unnest(v_uncited) value order by key) named;
        if exists (select from public.issues i where i.key = any(v_unstored))
                or (array(select l.issue_key from public.issue_external_links l
    where substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$') is not null and substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$') = any(array(
        select spelled.item
        from unnest(v_uncited) named(item)
        cross join lateral unnest(array[
            case when named.item !~ '\.git/(?:issues|pull)/[0-9]+$' then named.item end,
            regexp_replace(named.item, '(/(?:issues|pull)/[0-9]+)$', '.git\1')]) spelled(item)))) <> '{}') then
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
                    || coalesce(d.attribution_title_keys, '{}'::text[]) || coalesce(d.attribution_branch_keys, '{}'::text[])
                    || coalesce(d.attribution_commit_keys, '{}'::text[]) || coalesce(d.attribution_body_trailer_keys, '{}'::text[])
                    || coalesce(d.attribution_commit_trailer_keys, '{}'::text[]) || coalesce(d.attribution_title_only_keys, '{}'::text[])) key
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
    perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select distinct ((hashtext('issues') & -1024) | (hashtext(nullif(value, '')) & 1023)) as key from unnest(v_unstored) value order by key) named;
    perform pg_advisory_xact_lock_shared(1397052244, named.key) from (select distinct ((hashtext('issue_external_links') & -1024) | (hashtext(nullif(value, '')) & 1023)) as key from unnest(v_uncited) value order by key) named;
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

create or replace function public.pull_request_heads_item_claims() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    v_writes jsonb;
    v_removed jsonb;
begin
    if tg_op = 'INSERT' then
        select jsonb_agg(jsonb_build_object('repo', regexp_replace(lower(h.repo), '\.git$', ''), 'number', h.number, 'head_sha', h.head_sha, 'head_ref', h.head_ref, 'read_via', h.read_via)) into v_writes from new_rows h;
    elsif tg_op = 'DELETE' then
        select jsonb_agg(to_jsonb(o)) into v_removed from old_rows o;
    else
        select jsonb_agg(jsonb_build_object('repo', regexp_replace(lower(h.repo), '\.git$', ''), 'number', h.number, 'head_sha', h.head_sha, 'head_ref', h.head_ref, 'read_via', h.read_via)) into v_writes from (
            select repo, number, head_sha, head_ref, base_ref, read_via, issue_key, attribution_source, title,
                commit_keys, commit_trailer_keys, commit_keys_head, commit_keys_base, commit_keys_version, read_inputs_digest from new_rows
            except
            select repo, number, head_sha, head_ref, base_ref, read_via, issue_key, attribution_source, title,
                commit_keys, commit_trailer_keys, commit_keys_head, commit_keys_base, commit_keys_version, read_inputs_digest from old_rows
            union all
            -- Without an item, a replaced commit is known only here.
            select repo, number, head_sha, head_ref, base_ref, read_via, issue_key, attribution_source, title,
                commit_keys, commit_trailer_keys, commit_keys_head, commit_keys_base, commit_keys_version, read_inputs_digest from (
                select *, max(head_sha) filter (where written) over (partition by repo, number) as head_after
                from (select repo, number, head_sha, head_ref, base_ref, read_via, issue_key, attribution_source, title,
                commit_keys, commit_trailer_keys, commit_keys_head, commit_keys_base, commit_keys_version, read_inputs_digest, false as written from old_rows union all select repo, number, head_sha, head_ref, base_ref, read_via, issue_key, attribution_source, title,
                commit_keys, commit_trailer_keys, commit_keys_head, commit_keys_base, commit_keys_version, read_inputs_digest, true from new_rows) h
            ) o
            where not o.written and o.head_sha <> '' and o.head_after <> o.head_sha
                and not exists (select from public.pull_request_items i
                where i.repo = regexp_replace(lower(o.repo), '\.git$', '') and i.number = o.number)
        ) h;
        -- A list of commits that replaces another can be cut off. The keys that it lacks stay with the item until a whole read.
        select coalesce(v_writes, '[]'::jsonb) || coalesce(jsonb_agg(jsonb_build_object('repo', dropped.repo, 'number', dropped.number, 'head_sha', '', 'own_issue_keys', dropped.keys)), '[]'::jsonb)
        into v_writes
        from (
            select gone.repo, gone.number, array_agg(gone.key order by gone.key) as keys
            from (
                select regexp_replace(lower(o.repo), '\.git$', '') as repo, o.number, k.key
                from old_rows o cross join lateral unnest(coalesce(o.commit_keys, '{}'::text[]) || coalesce(o.commit_trailer_keys, '{}'::text[])) k(key)
                except
                select regexp_replace(lower(n.repo), '\.git$', ''), n.number, k.key
                from new_rows n cross join lateral unnest(coalesce(n.commit_keys, '{}'::text[]) || coalesce(n.commit_trailer_keys, '{}'::text[])) k(key)
            ) gone
            group by gone.repo, gone.number
        ) dropped;
        select jsonb_agg(r.gone) into v_removed
        from (
            select apart.gone, bool_or(apart.gone is null) over (partition by apart.repo, apart.number, apart.same) as respelled
            from (
                select to_jsonb(o) as gone, regexp_replace(lower(coalesce(o.repo, n.repo)), '\.git$', '') as repo, coalesce(o.number, n.number) as number,
                    jsonb_build_array(coalesce(o.head_sha, n.head_sha)) as same
                from old_rows o full join new_rows n on n.repo = o.repo and n.number = o.number
                where o.repo is null or n.repo is null
            ) apart
        ) r
        where r.gone is not null and not r.respelled;
    end if;
    if v_removed is not null then
        v_writes := coalesce(v_writes, '[]'::jsonb) || (
        select jsonb_agg(jsonb_build_object('repo', regexp_replace(lower(h.repo), '\.git$', ''), 'number', h.number, 'head_sha', h.head_sha, 'head_ref', h.head_ref, 'read_via', h.read_via) || jsonb_build_object(
            'own_issue_keys', array(
                select distinct k.key
                from public.pull_request_item_named_keys(h.head_ref, h.title) ak
                cross join lateral unnest(
                    case when n.own_decided then array[h.issue_key] else '{}'::text[] end
                    || coalesce(ak.title_keys, '{}'::text[]) || coalesce(ak.branch_keys, '{}'::text[])
                    || case when h.commits_current or not n.words_present then coalesce(h.commit_keys, '{}'::text[]) || coalesce(h.commit_trailer_keys, '{}'::text[]) else '{}'::text[] end
                ) k(key)
                order by k.key
            ),
            -- A complete attribution without an issue proves nothing here: it passes over a key that it cannot hold, and reads no
            -- commit where no project recorded GitHub's id of the repository.
            'own_unread', n.words_unread and not n.own_decided,
            'own_words_unread', n.words_unread))
        from (
            select h.repo, h.number, h.head_sha, h.base_ref, h.head_ref, h.title, h.read_inputs_digest, h.issue_key, h.attribution_source,
        h.commit_keys, h.commit_trailer_keys, coalesce(h.commit_keys_head = h.head_sha and h.commit_keys_base = h.base_ref and h.commit_keys_version = 1, false) as commits_current, h.read_via
            from jsonb_populate_recordset(null::public.pull_request_heads, v_removed) h
        ) h
        cross join lateral (select regexp_replace(lower(h.repo), '\.git$', '') as repo) named
        cross join lateral (
            select named.repo, h.issue_key is not null and h.attribution_source in ('branch', 'title_body', 'title', 'commit_message') as own_decided,
                exists (select from public.pull_request_items s
                    where s.repo = named.repo and s.number = h.number and (s.own_inputs->>'version')::integer = 1
        and jsonb_typeof(s.own_inputs->'inputs'->'CommitKeys') = 'array'
        and jsonb_typeof(s.own_inputs->'inputs'->'CommitTrailerKeys') = 'array'
                        and not (h.head_sha is distinct from s.own_inputs->>'head_sha'
            or h.base_ref is distinct from s.own_inputs->>'base_ref'
            or h.head_ref is distinct from s.own_inputs->>'head_ref'
            or h.title is distinct from s.own_inputs->>'title'
            or h.read_inputs_digest is distinct from s.own_inputs->>'read_inputs_digest')) as words_present,
                not exists (select from public.pull_request_items s
                    where s.repo = named.repo and s.number = h.number and (s.own_inputs->>'version')::integer = 1
        and jsonb_typeof(s.own_inputs->'inputs'->'CommitKeys') = 'array'
        and jsonb_typeof(s.own_inputs->'inputs'->'CommitTrailerKeys') = 'array'
                        and (not (h.head_sha is distinct from s.own_inputs->>'head_sha'
            or h.base_ref is distinct from s.own_inputs->>'base_ref'
            or h.head_ref is distinct from s.own_inputs->>'head_ref'
            or h.title is distinct from s.own_inputs->>'title'
            or h.read_inputs_digest is distinct from s.own_inputs->>'read_inputs_digest') or s.own_words_owed_head is not null and s.item_claims_gone_since is null
                            and not s.own_claims_unread and s.own_words_unread is not true)) as words_unread
        ) n);
    end if;
    perform public.maintain_pull_request_item_claims(v_writes, true);
    return null;
end $$;

create or replace function public.pull_request_items_first_unread_at() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    if not (new.item_claims_unread or new.item_words_unread or new.own_words_owed_head is not null) then
        new.first_unread_at := null;
    elsif new.first_unread_at is null then
        -- A mark can be settled long after the write that left it, and is deleted only after this.
        new.first_unread_at := coalesce((select min(m.created_at) from public.pull_request_item_claim_marks m
            where m.repo = new.repo and m.number = new.number), now());
    end if;
    return new;
end $$;

-- An item holds every commit that was stored before it, whoever makes it, and each write adds its own. So where there is an
-- item, no commit of the pull request is known only to a row that a push replaces or a close deletes.
create or replace function public.pull_request_items_item_heads() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    insert into public.pull_request_item_heads (repo, number, head_sha, head_ref, read_via)
    select distinct new.repo, new.number, lower(stored.head_sha), coalesce(stored.head_ref, ''),
        regexp_replace(lower(coalesce(stored.read_via, '')), '\.git$', '')
    from (
        select h.head_sha, h.head_ref, h.read_via
        from public.pull_request_heads h
        where regexp_replace(lower(h.repo), '\.git$', '') = new.repo and h.number = new.number
        union all
        select f.head_sha, null, (
            select h.read_via from public.pull_request_heads h where lower(h.repo) = lower(f.repo) and h.number = f.number limit 1)
        from public.pull_request_former_heads f
        where regexp_replace(lower(f.repo), '\.git$', '') = new.repo and f.number = new.number
    ) stored
    where stored.head_sha <> '' and (stored.head_ref is not null or not exists (
        select from public.pull_request_heads h
        where regexp_replace(lower(h.repo), '\.git$', '') = new.repo and h.number = new.number and lower(h.head_sha) = lower(stored.head_sha)))
    on conflict do nothing;
    return null;
end $$;

create or replace function public.pull_request_former_heads_item_heads() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    v_writes jsonb;
begin
    if tg_op = 'INSERT' then
        select jsonb_agg(jsonb_build_object('repo', regexp_replace(lower(f.repo), '\.git$', ''), 'number', f.number, 'head_sha', f.head_sha, 'read_via', (
            select h.read_via from public.pull_request_heads h where lower(h.repo) = lower(f.repo) and h.number = f.number limit 1)))
        into v_writes from new_rows f where f.head_sha <> '';
    elsif tg_op = 'DELETE' then
        select jsonb_agg(jsonb_build_object('repo', regexp_replace(lower(f.repo), '\.git$', ''), 'number', f.number, 'head_sha', f.head_sha, 'read_via', (
            select h.read_via from public.pull_request_heads h where lower(h.repo) = lower(f.repo) and h.number = f.number limit 1)))
        into v_writes from old_rows f where f.head_sha <> '' and not exists (select from public.pull_request_items i
                where i.repo = regexp_replace(lower(f.repo), '\.git$', '') and i.number = f.number);
    else
        select jsonb_agg(jsonb_build_object('repo', regexp_replace(lower(f.repo), '\.git$', ''), 'number', f.number, 'head_sha', f.head_sha, 'read_via', (
            select h.read_via from public.pull_request_heads h where lower(h.repo) = lower(f.repo) and h.number = f.number limit 1)))
        into v_writes from (
            select repo, number, head_sha from new_rows
            except
            select repo, number, head_sha from old_rows
        ) f where f.head_sha <> '';
    end if;
    perform public.maintain_pull_request_item_claims(v_writes, true);
    return null;
end $$;

create or replace function public.delivery_pull_requests_item_claims() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    v_writes jsonb;
    v_removed jsonb;
begin
    if tg_op = 'INSERT' then
        select jsonb_agg(jsonb_build_object('repo', regexp_replace(lower(d.repo), '\.git$', ''), 'number', d.number, 'head_sha', '')) into v_writes from new_rows d;
    elsif tg_op = 'DELETE' then
        select jsonb_agg(to_jsonb(o)) into v_removed from old_rows o;
    else
        select jsonb_agg(jsonb_build_object('repo', regexp_replace(lower(d.repo), '\.git$', ''), 'number', d.number, 'head_sha', '')) into v_writes from (
            select repo, number, title, url, issue_key, attribution_title_keys, attribution_cited_issues, attribution_branch_keys,
                attribution_commit_keys, attribution_body_trailer_keys, attribution_commit_trailer_keys, attribution_title_only_keys,
                attribution_head_repo, attribution_inputs_stale from new_rows
            except
            select repo, number, title, url, issue_key, attribution_title_keys, attribution_cited_issues, attribution_branch_keys,
                attribution_commit_keys, attribution_body_trailer_keys, attribution_commit_trailer_keys, attribution_title_only_keys,
                attribution_head_repo, attribution_inputs_stale from old_rows
        ) d;
        -- A list of commits that replaces another can be cut off. The keys that it lacks stay with the item until a whole read.
        select coalesce(v_writes, '[]'::jsonb) || coalesce(jsonb_agg(jsonb_build_object('repo', dropped.repo, 'number', dropped.number, 'head_sha', '', 'own_issue_keys', dropped.keys)), '[]'::jsonb)
        into v_writes
        from (
            select gone.repo, gone.number, array_agg(gone.key order by gone.key) as keys
            from (
                select regexp_replace(lower(o.repo), '\.git$', '') as repo, o.number, k.key
                from old_rows o cross join lateral unnest(coalesce(o.attribution_commit_keys, '{}'::text[]) || coalesce(o.attribution_commit_trailer_keys, '{}'::text[])) k(key)
                except
                select regexp_replace(lower(n.repo), '\.git$', ''), n.number, k.key
                from new_rows n cross join lateral unnest(coalesce(n.attribution_commit_keys, '{}'::text[]) || coalesce(n.attribution_commit_trailer_keys, '{}'::text[])) k(key)
            ) gone
            group by gone.repo, gone.number
        ) dropped;
        select jsonb_agg(r.gone) into v_removed
        from (
            select apart.gone, bool_or(apart.gone is null) over (partition by apart.repo, apart.number, apart.same) as respelled
            from (
                select to_jsonb(o) as gone, regexp_replace(lower(coalesce(o.repo, n.repo)), '\.git$', '') as repo, coalesce(o.number, n.number) as number,
                    jsonb_build_array(coalesce(o.url, n.url), coalesce(o.issue_key, n.issue_key), coalesce(o.attribution_title_keys, n.attribution_title_keys), coalesce(o.attribution_cited_issues, n.attribution_cited_issues), coalesce(o.attribution_branch_keys, n.attribution_branch_keys), coalesce(o.attribution_commit_keys, n.attribution_commit_keys), coalesce(o.attribution_body_trailer_keys, n.attribution_body_trailer_keys), coalesce(o.attribution_commit_trailer_keys, n.attribution_commit_trailer_keys), coalesce(o.attribution_title_only_keys, n.attribution_title_only_keys), coalesce(o.attribution_head_repo, n.attribution_head_repo), coalesce(o.attribution_inputs_stale, n.attribution_inputs_stale)) as same
                from old_rows o full join new_rows n on n.repo = o.repo and n.number = o.number
                where o.repo is null or n.repo is null
            ) apart
        ) r
        where r.gone is not null and not r.respelled;
    end if;
    if v_removed is not null then
        v_writes := coalesce(v_writes, '[]'::jsonb) || (
        select jsonb_agg(jsonb_build_object(
            'repo', n.repo, 'number', d.number, 'head_sha', '',
            'own_issue_keys', array(
                select distinct k.key
                from public.pull_request_item_named_keys('', d.title) ak
                cross join lateral unnest(
                    coalesce(ak.title_keys, '{}'::text[]) || coalesce(d.attribution_title_keys, '{}'::text[]) || coalesce(d.attribution_branch_keys, '{}'::text[])
                    || coalesce(d.attribution_commit_keys, '{}'::text[]) || coalesce(d.attribution_body_trailer_keys, '{}'::text[])
                    || coalesce(d.attribution_commit_trailer_keys, '{}'::text[]) || coalesce(d.attribution_title_only_keys, '{}'::text[])
                ) k(key)
                order by k.key
            ),
            'own_cited_issues', coalesce(d.attribution_cited_issues, '{}'::text[]),
            'own_unread', n.unread or (coalesce(cardinality(d.attribution_cited_issues), 0) > 0
                and not exists (select from public.pull_request_items s
                    where s.repo = n.repo and s.number = d.number and (s.own_inputs->>'version')::integer = 1
        and jsonb_typeof(s.own_inputs->'inputs'->'CommitKeys') = 'array'
        and jsonb_typeof(s.own_inputs->'inputs'->'CommitTrailerKeys') = 'array'
                        and coalesce(s.own_inputs->'inputs'->'CitedIssues', '[]'::jsonb) @> to_jsonb(d.attribution_cited_issues))),
            'own_words_unread', n.unread or not exists (select from public.pull_request_items s
                where s.repo = n.repo and s.number = d.number and (s.own_inputs->>'version')::integer = 1
        and jsonb_typeof(s.own_inputs->'inputs'->'CommitKeys') = 'array'
        and jsonb_typeof(s.own_inputs->'inputs'->'CommitTrailerKeys') = 'array')))
        from jsonb_populate_recordset(null::public.delivery_pull_requests, v_removed) d
        cross join lateral (
            select regexp_replace(lower(d.repo), '\.git$', '') as repo,
                ((attribution_title_keys is null or attribution_body_trailer_keys is null or attribution_head_repo is null or attribution_title_only_keys is null or attribution_inputs_stale) or attribution_commit_keys is null or attribution_commit_trailer_keys is null) as unread
        ) n);
    end if;
    perform public.maintain_pull_request_item_claims(v_writes, true);
    return null;
end $$;

create or replace function public.issue_external_links_item_claims() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
-- The items are few at first, and a plan from then would read all of them for as long as a session keeps it.
set plan_cache_mode = force_custom_plan as $$
declare
    v_urls text[];
    v_cited text[];
    v_writes jsonb;
begin
    if tg_op = 'INSERT' then
        select array_agg(distinct lower(l.url)) into v_urls from new_rows l;
    elsif tg_op = 'DELETE' then
        select array_agg(distinct lower(l.url)) into v_urls from old_rows l;
    else
        select array_agg(distinct lower(l.url)) into v_urls from (
            (select issue_key, url from new_rows except select issue_key, url from old_rows)
            union all
            (select issue_key, url from old_rows except select issue_key, url from new_rows)
        ) l;
    end if;
    v_cited := array(select distinct regexp_replace(substring(lower(u.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$'), '\.git(/(?:issues|pull)/[0-9]+)$', '\1') from unnest(v_urls) u(url) where substring(lower(u.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$') is not null);
    -- Every row of the statement is in before the first lock, so the order in which a server stores its links makes no difference.
    if tg_op = 'INSERT' then
        declare
            v_limit constant integer := nullif(current_setting('dispatch.value_lock_limit', true), '');
            v_before constant text := current_setting('lock_timeout');
            v_key integer;
        begin
            for v_key in select distinct ((hashtext('issue_external_links') & -1024) | (hashtext(nullif(value, '')) & 1023)) as key from unnest(v_cited) value order by key loop
                if v_limit is not null then
                    perform set_config('lock_timeout', greatest(1, v_limit - 1000 * extract(epoch from clock_timestamp() - statement_timestamp()))::integer::text, true);
                end if;
                perform pg_advisory_xact_lock(1397052244, v_key);
            end loop;
            if v_limit is not null then
                perform set_config('lock_timeout', v_before, true);
            end if;
        end;
    end if;
    with urls as materialized (
        select u.url, regexp_match(u.url, '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+)/([^/?#]+)/(?:issues|pull)/([1-9][0-9]*)(?:[/?#\s].*)?$') as part from unnest(v_urls) u(url)
    ), direct (repo, number) as (
        select regexp_replace(part[1] || '/' || part[2], '\.git$', ''),
            case when pg_input_is_valid(part[3], 'integer') then part[3]::integer end
        from urls where part is not null
    ), affected (repo, number) as (
        select repo, number from direct where number > 0
        union
        select i.repo, i.number from public.pull_request_items i where i.cited_addresses <> '{}' and public.item_search_hashes(i.cited_addresses) && public.item_search_hashes(v_cited)
    )
    select jsonb_agg(jsonb_build_object('repo', repo, 'number', number)) into v_writes from affected;
    perform public.maintain_pull_request_item_claims(v_writes);
    return null;
end $$;

create or replace function public.workflow_task_pull_requests_item_claims() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    v_writes jsonb;
begin
    if tg_op = 'INSERT' then
        select jsonb_agg(jsonb_build_object('repo', b.repo, 'number', b.number)) into v_writes from new_rows b;
    elsif tg_op = 'DELETE' then
        select jsonb_agg(jsonb_build_object('repo', b.repo, 'number', b.number)) into v_writes from old_rows b;
    else
        select jsonb_agg(jsonb_build_object('repo', b.repo, 'number', b.number)) into v_writes from (
            (select repo, number, issue_key from new_rows except select repo, number, issue_key from old_rows)
            union all
            (select repo, number, issue_key from old_rows except select repo, number, issue_key from new_rows)
        ) b;
    end if;
    perform public.maintain_pull_request_item_claims(v_writes);
    return null;
end $$;

create or replace function public.refresh_issue_pull_request_item_claims(p_keys text[]) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
-- The items are few at first, and a plan from then would read all of them for as long as a session keeps it.
set plan_cache_mode = force_custom_plan as $$
declare
    v_keys text[];
    v_writes jsonb;
begin
    with recursive subtree (key) as (
        select distinct k from unnest(p_keys) k where k is not null
        union
        select i.key from public.issues i join subtree s on i.parent_key = s.key
    )
    select array_agg(key) into v_keys from subtree;
    if v_keys is null then
        return;
    end if;
    -- One search for all keys compares each row that it finds with every key, which takes minutes for a subtree of thousands.
    -- The pattern of an address costs more than the searches, so it runs once for each link.
    with named as materialized (
        select public.item_search_hashes(array[key]) as hashes from unnest(v_keys) k(key)
    ), linked as materialized (
        select distinct public.item_search_hashes(array[address.item]) as hashes
        from public.issue_external_links l cross join lateral (select regexp_replace(substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$'), '\.git(/(?:issues|pull)/[0-9]+)$', '\1') as item offset 0) address
        where l.issue_key = any(v_keys) and address.item is not null
    ), affected (repo, number) as (
        select regexp_replace(lower(h.repo), '\.git$', ''), h.number from public.pull_request_heads h where h.issue_key = any(v_keys)
        union
        select regexp_replace(lower(h.repo), '\.git$', ''), h.number from named n join public.pull_request_heads h
            on public.item_search_hashes(h.item_claim_issue_keys || h.commit_keys || h.commit_trailer_keys) && n.hashes
        union
        select regexp_replace(lower(d.repo), '\.git$', ''), d.number from public.delivery_pull_requests d where d.issue_key = any(v_keys)
        union
        select regexp_replace(lower(d.repo), '\.git$', ''), d.number from named n join public.delivery_pull_requests d
            on public.item_search_hashes(d.item_claim_issue_keys || d.attribution_title_keys || d.attribution_branch_keys || d.attribution_commit_keys
                || d.attribution_body_trailer_keys || d.attribution_commit_trailer_keys || d.attribution_title_only_keys) && n.hashes
        union
        select i.repo, i.number from named n join public.pull_request_items i
            on public.item_search_hashes(i.own_issue_keys || i.item_claim_issue_keys) && n.hashes
        union
        select i.repo, i.number from linked l join public.pull_request_items i
            on i.cited_addresses <> '{}' and public.item_search_hashes(i.cited_addresses) && l.hashes
    )
    select jsonb_agg(jsonb_build_object('repo', repo, 'number', number)) into v_writes from affected;
    perform public.maintain_pull_request_item_claims(v_writes);
end $$;

create or replace function public.issues_item_claims() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp
-- The items are few at first, and a plan from then would read all of them for as long as a session keeps it.
set plan_cache_mode = force_custom_plan as $$
declare
    v_keys text[];
    v_writes jsonb;
begin
    if tg_op = 'INSERT' then
        -- No row names an issue before it exists. Only words do, and a pull request without an item is judged by them at each read.
        select array_agg(i.key) into v_keys from new_rows i;
        select jsonb_agg(jsonb_build_object('repo', i.repo, 'number', i.number)) into v_writes
        from public.pull_request_items i where i.unfound_issue_keys <> '{}' and public.item_search_hashes(i.unfound_issue_keys) && public.item_search_hashes(v_keys);
        perform public.maintain_pull_request_item_claims(v_writes);
        return null;
    end if;
    select array_agg(distinct i.key) into v_keys from (
        (select key, parent_key, repo from new_rows except select key, parent_key, repo from old_rows)
        union all
        (select key, parent_key, repo from old_rows except select key, parent_key, repo from new_rows)
    ) i;
    perform public.refresh_issue_pull_request_item_claims(v_keys);
    return null;
end $$;

create or replace function public.projects_item_claims() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    v_writes jsonb;
begin
    -- Each event of a project updates its row, and the statement below reads the pull requests before it compares the setting.
    if not exists (select from new_rows n join old_rows o on o.key = n.key where lower(n.default_repo) is distinct from lower(o.default_repo)) then
        return null;
    end if;
    -- A default repository decides only whether the words of a pull request of that repository chose its issue. A head row says so
    -- by itself, and without an issue there is nothing to say.
    select jsonb_agg(distinct jsonb_build_object('repo', moved.repo, 'number', d.number)) into v_writes
    from new_rows n join old_rows o on o.key = n.key
    cross join lateral unnest(array[regexp_replace(lower(o.default_repo), '\.git$', ''), regexp_replace(lower(n.default_repo), '\.git$', '')]) moved(repo)
    join public.delivery_pull_requests d on regexp_replace(lower(d.repo), '\.git$', '') = moved.repo
    where lower(n.default_repo) is distinct from lower(o.default_repo) and d.issue_key is not null
        and not exists (select from public.pull_request_heads h where regexp_replace(lower(h.repo), '\.git$', '') = moved.repo and h.number = d.number);
    perform public.maintain_pull_request_item_claims(v_writes);
    return null;
end $$;


create or replace function public.issues_value_lock() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    if not exists (select from public.issues held where held.key = new.key) then
        declare
            v_limit constant integer := nullif(current_setting('dispatch.value_lock_limit', true), '');
            v_before constant text := current_setting('lock_timeout');
            v_key integer;
        begin
            for v_key in select distinct ((hashtext('issues') & -1024) | (hashtext(nullif(value, '')) & 1023)) as key from unnest(array[new.key]) value order by key loop
                if v_limit is not null then
                    perform set_config('lock_timeout', greatest(1, v_limit - 1000 * extract(epoch from clock_timestamp() - statement_timestamp()))::integer::text, true);
                end if;
                perform pg_advisory_xact_lock(1397052244, v_key);
            end loop;
            if v_limit is not null then
                perform set_config('lock_timeout', v_before, true);
            end if;
        end;
    end if;
    return new;
end $$;
revoke all on function public.issues_value_lock() from public, dispatch_app, dispatch_row_limited;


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
create or replace function public.pull_request_repository_named_unseen(p_repo text, p_projects text[]) returns boolean
language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$
select (exists (select from public.projects naming_project where naming_project.default_repo = any((array[case when right(p_repo, 4) <> '.git' then p_repo end, p_repo || '.git'])::text[]) and naming_project.key = any((unseen.projects)::text[]))
		or exists (select from public.architecture_sources naming_source where lower(naming_source.repo) = any((array[case when right(p_repo, 4) <> '.git' then p_repo end, p_repo || '.git'])::text[]) and naming_source.project_key = any((unseen.projects)::text[]))
		or exists (select from public.spec_sources naming_spec where lower(naming_spec.repo) = any((array[case when right(p_repo, 4) <> '.git' then p_repo end, p_repo || '.git'])::text[]) and naming_spec.project_key = any((unseen.projects)::text[]))
		or exists (select from public.issues naming_issue where naming_issue.repo is not null and lower(naming_issue.repo) = any((array[case when right(p_repo, 4) <> '.git' then p_repo end, p_repo || '.git'])::text[]) and naming_issue.project_key = any((unseen.projects)::text[]))
		or exists (select from public.pull_request_heads naming_head where naming_head.issue_key is not null and lower(naming_head.repo) = any((array[case when right(p_repo, 4) <> '.git' then p_repo end, p_repo || '.git'])::text[]) and split_part(naming_head.issue_key, '-', 1) = any((unseen.projects)::text[]))
		or exists (select from public.pull_request_heads naming_head where naming_head.issue_key is not null and naming_head.read_via is not null and lower(naming_head.read_via) = any((array[case when right(p_repo, 4) <> '.git' then p_repo end, p_repo || '.git'])::text[]) and split_part(naming_head.issue_key, '-', 1) = any((unseen.projects)::text[]))
		or exists (select from public.delivery_pull_requests naming_delivery where naming_delivery.issue_key is not null and lower(naming_delivery.repo) = any((array[case when right(p_repo, 4) <> '.git' then p_repo end, p_repo || '.git'])::text[]) and split_part(naming_delivery.issue_key, '-', 1) = any((unseen.projects)::text[]))
		or exists (select from public.pull_request_closes naming_close where naming_close.closed_at is null and naming_close.dropped_at is null
			and (exists (select from public.pull_request_heads naming_head where naming_head.repo = naming_close.repo and naming_head.number = naming_close.number)
				or exists (select from public.pull_request_heads naming_head where lower(naming_head.repo) = lower(naming_close.repo) and naming_head.number = naming_close.number)) and lower(naming_close.repo) = any((array[case when right(p_repo, 4) <> '.git' then p_repo end, p_repo || '.git'])::text[]) and split_part(naming_close.issue_key, '-', 1) = any((unseen.projects)::text[]))
		or exists (select from public.check_results naming_result where naming_result.commit_repo is not null and lower(naming_result.commit_repo) = any((array[case when right(p_repo, 4) <> '.git' then p_repo end, p_repo || '.git'])::text[]) and split_part(naming_result.check_issue_key, '-', 1) = any((unseen.projects)::text[]))
		or exists (select from public.merge_window_stack_lending naming_stack
			join public.issues naming_lower on naming_lower.key = naming_stack.lower_issue
			join public.issues naming_lender on naming_lender.key = naming_stack.lender_issue
			cross join lateral (values (naming_lower.project_key), (naming_lender.project_key)) naming_endpoint (project) where lower(naming_stack.repo) = any((array[case when right(p_repo, 4) <> '.git' then p_repo end, p_repo || '.git'])::text[]) and naming_endpoint.project = any((unseen.projects)::text[]))
		or exists (select from public.merge_bot_staging_left naming_left join public.issues naming_issue on naming_issue.key = naming_left.issue_key where naming_left.told_at is null and lower(naming_left.repo) = any((array[case when right(p_repo, 4) <> '.git' then p_repo end, p_repo || '.git'])::text[]) and naming_issue.project_key = any((unseen.projects)::text[]))
		or exists (select from public.merge_bot_stagings naming_staging
			cross join lateral jsonb_array_elements(case when jsonb_typeof(naming_staging.members) = 'array' then naming_staging.members else '[]' end) naming_member
			join public.issues naming_issue on naming_issue.key = naming_member -> 'rank' ->> 'issue_key' where naming_staging.verdict in ('unknown', 'stalled') and cardinality(naming_staging.told_members) <
				case when jsonb_typeof(naming_staging.members) = 'array' then jsonb_array_length(naming_staging.members) else 0 end
			and not (naming_member ->> 'number')::int = any(naming_staging.told_members) and lower(naming_staging.repo) = any((array[case when right(p_repo, 4) <> '.git' then p_repo end, p_repo || '.git'])::text[]) and naming_issue.project_key = any((unseen.projects)::text[]))
		or exists (select from public.issue_external_links naming_link where substring(lower(naming_link.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$') is not null and substring(lower(naming_link.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$') = any((array[case when right(p_repo, 4) <> '.git' then p_repo end, p_repo || '.git'])::text[]) and split_part(naming_link.issue_key, '-', 1) = any((unseen.projects)::text[])))
from (select array(select p.key from public.projects p
	where not exists (select from unnest(p_projects) seen(key) where seen.key = p.key)) as projects offset 0) unseen
$$;

create or replace function public.pull_request_item_current_claims(p_repo text, p_number integer)
returns table (issue_keys text[], unread boolean, own_claimed boolean, words_unread boolean, observed boolean)
language plpgsql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$
begin
	return query select i.item_claim_issue_keys, i.item_claims_unread, i.item_own_claimed, i.item_words_unread, true
		from public.pull_request_items i
		where i.repo = p_repo and i.number = p_number and not i.item_claims_unread
			and not exists (select from public.pull_request_item_claim_marks m where m.repo = i.repo and m.number = i.number);
	if not found then
		return query select c.issue_keys, c.unread, c.own_claimed, c.words_unread,
			(exists (select from public.pull_request_items i where i.repo = p_repo and i.number = p_number)
				or exists (select from public.pull_request_heads h where regexp_replace(lower(h.repo), '\.git$', '') = p_repo and h.number = p_number)
				or exists (select from public.delivery_pull_requests d where regexp_replace(lower(d.repo), '\.git$', '') = p_repo and d.number = p_number))
		from public.pull_request_item_claims(p_repo, p_number) c;
	end if;
end $$;

create or replace function public.pull_request_items_admission(p_repos text[], p_numbers integer[])
returns table (repo text, number integer, admitted boolean, target_project_keys text[])
language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp
set plan_cache_mode = force_generic_plan as $$
with viewer as materialized (
	select seen.projects, public.dispatch_projects_cover_all(seen.projects) as every_project, public.dispatch_viewer_open() as open,
		coalesce(current_setting('dispatch.viewer_open', true) in ('true', 'false'), false) as bound
	from (select public.dispatch_viewer_projects() as projects offset 0) seen
), listed as materialized (
	select p.repo as listed_repo, regexp_replace(lower(p.repo), '\.git$', '') as repo, p.number
	from unnest(p_repos, p_numbers) p(repo, number)
), claims as materialized (
	select l.listed_repo, l.repo, l.number, held.*
	from listed l cross join lateral public.pull_request_item_current_claims(l.repo, l.number) held
), named as materialized (
		select r.repo, public.pull_request_repository_named_unseen(r.repo, (select v.projects from viewer v)::text[]) as unseen
		from (select distinct c.repo from claims c where c.words_unread or not c.observed) r
	)
select c.listed_repo, c.number, d.admitted, d.target_project_keys
from claims c cross join viewer v cross join lateral (
with metadata as materialized (
		select coalesce((select array_agg(distinct i.project_key order by i.project_key)
				from unnest(c.issue_keys) k(key)
				join public.issues i on i.key = k.key), '{}'::text[]) as projects,
			c.observed as observed
	), decision as materialized (
		select not (v.bound)
				or not (m.projects <@ coalesce((v.projects)::text[], '{}'::text[]))
				or (c.unread and not (v.every_project))
				or (m.observed and not (v.open) and (not c.own_claimed or c.words_unread))
				or (m.observed and c.words_unread and not (v.every_project) and coalesce((select n.unseen from named n where n.repo = c.repo), true)) as hidden,
			not m.observed and not (v.every_project) and (exists (select distinct l.issue_key
		from public.issue_external_links l
		where substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$') is not null
			and substring(lower(l.url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$') = any(array[(c.repo)::text || '.git/pull/' || (c.number)::text, case when right((c.repo)::text, 4) <> '.git' then (c.repo)::text || '/pull/' || (c.number)::text end, (c.repo)::text || '.git/issues/' || (c.number)::text, case when right((c.repo)::text, 4) <> '.git' then (c.repo)::text || '/issues/' || (c.number)::text end])) or coalesce((select n.unseen from named n where n.repo = c.repo), true)) as unknown_kind,
			m.projects
		from metadata m
	)
	select d.hidden, not d.hidden and d.unknown_kind as unobserved_kind,
		case when d.hidden or d.unknown_kind then '{}'::text[]
			when c.unread then array(select key from unnest(array['*']::text[] || d.projects) k(key) order by key collate "C")
			else d.projects end as target_project_keys,
		not d.hidden and not d.unknown_kind as admitted
	from decision d
) d
$$;

create or replace function public.pull_request_item_admission(p_repo text, p_number integer)
returns table (admitted boolean, target_project_keys text[])
language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp as $$
select a.admitted, a.target_project_keys from public.pull_request_items_admission(array[p_repo], array[p_number]) a
$$;
revoke all on function
	public.pull_request_repository_named_unseen(text, text[]),
	public.pull_request_item_current_claims(text, integer),
	public.pull_request_items_admission(text[], integer[]),
	public.pull_request_item_admission(text, integer)
from public, dispatch_app, dispatch_row_limited;
grant execute on function
	public.pull_request_items_admission(text[], integer[]),
	public.pull_request_item_admission(text, integer)
to dispatch_app;
alter table "public"."pull_request_item_heads" add column "target_project_keys" text[], add column "target_owner_required" boolean, add column "target_parties" text[], add column "source_rule_required" boolean, add column "words_unread" boolean, add column "copied_project_keys" text[], add column "copied_owner_required" boolean, add column "copied_parties" text[];
alter table "public"."pull_request_items" add column "target_project_keys" text[], add column "target_owner_required" boolean, add column "target_parties" text[], add column "source_rule_required" boolean, add column "words_unread" boolean, add column "copied_project_keys" text[], add column "copied_owner_required" boolean, add column "copied_parties" text[];
