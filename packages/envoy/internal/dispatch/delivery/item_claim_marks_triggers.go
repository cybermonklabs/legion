//go:build testhooks

package delivery

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	itemClaimHeadInputs = `repo, number, head_sha, head_ref, base_ref, read_via, issue_key, attribution_source, title,
                commit_keys, commit_trailer_keys, commit_keys_head, commit_keys_base, commit_keys_version, read_inputs_digest`
	itemClaimDeliveryInputs = `repo, number, title, url, issue_key, attribution_title_keys, attribution_cited_issues, attribution_branch_keys,
                attribution_commit_keys, attribution_body_trailer_keys, attribution_commit_trailer_keys, attribution_title_only_keys,
                attribution_head_repo, attribution_inputs_stale`
	itemClaimDeliveryKeys = `coalesce(d.attribution_title_keys, '{}'::text[]) || coalesce(d.attribution_branch_keys, '{}'::text[])
                    || coalesce(d.attribution_commit_keys, '{}'::text[]) || coalesce(d.attribution_body_trailer_keys, '{}'::text[])
                    || coalesce(d.attribution_commit_trailer_keys, '{}'::text[]) || coalesce(d.attribution_title_only_keys, '{}'::text[])`
	itemClaimHeadWrite = `jsonb_build_object('repo', regexp_replace(lower(h.repo), '\.git$', ''), 'number', h.number, 'head_sha', h.head_sha, 'head_ref', h.head_ref, 'read_via', h.read_via)`
)

func itemClaimRemovedHeadsSQL(removed string) string {
	return `select jsonb_agg(` + itemClaimHeadWrite + ` || jsonb_build_object(
            'own_issue_keys', array(
                select distinct k.key
                from public.attribution_keys(h.repo, h.head_ref, h.title, '', array[]::text[]) ak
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
            select ` + itemClaimHeadColumns + `, h.read_via
            from jsonb_populate_recordset(null::public.pull_request_heads, ` + removed + `) h
        ) h
        cross join lateral (select regexp_replace(lower(h.repo), '\.git$', '') as repo) named
        cross join lateral (
            select named.repo, h.issue_key is not null and h.attribution_source in ` + itemClaimOwnSources + ` as own_decided,
                exists (select from public.pull_request_items s
                    where s.repo = named.repo and s.number = h.number and ` + itemClaimInputsWhole + `
                        and not ` + itemClaimInputsDiffer + `) as words_present,
                not exists (select from public.pull_request_items s
                    where s.repo = named.repo and s.number = h.number and ` + itemClaimInputsWhole + `
                        and (not ` + itemClaimInputsDiffer + ` or s.own_words_owed_head is not null and s.item_claims_gone_since is null
                            and not s.own_claims_unread and s.own_words_unread is not true)) as words_unread
        ) n`
}

func itemClaimRemovedDeliveriesSQL(removed string) string {
	return `select jsonb_agg(jsonb_build_object(
            'repo', n.repo, 'number', d.number, 'head_sha', '',
            'own_issue_keys', array(
                select distinct k.key
                from public.attribution_keys(d.repo, '', d.title, '', array[]::text[]) ak
                cross join lateral unnest(
                    coalesce(ak.title_keys, '{}'::text[]) || ` + itemClaimDeliveryKeys + `
                ) k(key)
                order by k.key
            ),
            'own_cited_issues', coalesce(d.attribution_cited_issues, '{}'::text[]),
            'own_unread', n.unread or (coalesce(cardinality(d.attribution_cited_issues), 0) > 0
                and not exists (select from public.pull_request_items s
                    where s.repo = n.repo and s.number = d.number and ` + itemClaimInputsWhole + `
                        and coalesce(s.own_inputs->'inputs'->'CitedIssues', '[]'::jsonb) @> to_jsonb(d.attribution_cited_issues))),
            'own_words_unread', n.unread or not exists (select from public.pull_request_items s
                where s.repo = n.repo and s.number = d.number and ` + itemClaimInputsWhole + `)))
        from jsonb_populate_recordset(null::public.delivery_pull_requests, ` + removed + `) d
        cross join lateral (
            select regexp_replace(lower(d.repo), '\.git$', '') as repo,
                ` + itemClaimDeliveryUnread + ` as unread
        ) n`
}

func itemClaimLeftKeySQL(columns ...string) string {
	same := make([]string, len(columns))
	for index, column := range columns {
		same[index] = "coalesce(o." + column + ", n." + column + ")"
	}
	return `select jsonb_agg(r.gone) into v_removed
        from (
            select apart.gone, bool_or(apart.gone is null) over (partition by apart.repo, apart.number, apart.same) as respelled
            from (
                select to_jsonb(o) as gone, regexp_replace(lower(coalesce(o.repo, n.repo)), '\.git$', '') as repo, coalesce(o.number, n.number) as number,
                    jsonb_build_array(` + strings.Join(same, ", ") + `) as same
                from old_rows o full join new_rows n on n.repo = o.repo and n.number = o.number
                where o.repo is null or n.repo is null
            ) apart
        ) r
        where r.gone is not null and not r.respelled;`
}

func itemClaimDroppedKeysSQL(keys, trailerKeys string) string {
	named := func(row string) string {
		return "coalesce(" + row + "." + keys + ", '{}'::text[]) || coalesce(" + row + "." + trailerKeys + ", '{}'::text[])"
	}
	return `-- A list of commits that replaces another can be cut off. The keys that it lacks stay with the item until a whole read.
        select coalesce(v_writes, '[]'::jsonb) || coalesce(jsonb_agg(jsonb_build_object('repo', dropped.repo, 'number', dropped.number, 'head_sha', '', 'own_issue_keys', dropped.keys)), '[]'::jsonb)
        into v_writes
        from (
            select gone.repo, gone.number, array_agg(gone.key order by gone.key) as keys
            from (
                select regexp_replace(lower(o.repo), '\.git$', '') as repo, o.number, k.key
                from old_rows o cross join lateral unnest(` + named("o") + `) k(key)
                except
                select regexp_replace(lower(n.repo), '\.git$', ''), n.number, k.key
                from new_rows n cross join lateral unnest(` + named("n") + `) k(key)
            ) gone
            group by gone.repo, gone.number
        ) dropped;`
}

func itemClaimMarksTriggersSQL() string {
	return `create or replace function public.pull_request_heads_item_claims() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
    v_writes jsonb;
    v_removed jsonb;
begin
    if tg_op = 'INSERT' then
        select jsonb_agg(` + itemClaimHeadWrite + `) into v_writes from new_rows h;
    elsif tg_op = 'DELETE' then
        select jsonb_agg(to_jsonb(o)) into v_removed from old_rows o;
    else
        select jsonb_agg(` + itemClaimHeadWrite + `) into v_writes from (
            select ` + itemClaimHeadInputs + ` from new_rows
            except
            select ` + itemClaimHeadInputs + ` from old_rows
            union all
            -- Without an item, a replaced commit is known only here.
            select ` + itemClaimHeadInputs + ` from (
                select *, max(head_sha) filter (where written) over (partition by repo, number) as head_after
                from (select ` + itemClaimHeadInputs + `, false as written from old_rows union all select ` + itemClaimHeadInputs + `, true from new_rows) h
            ) o
            where not o.written and o.head_sha <> '' and o.head_after <> o.head_sha
                and not exists (select from public.pull_request_items i
                where i.repo = regexp_replace(lower(o.repo), '\.git$', '') and i.number = o.number)
        ) h;
        ` + itemClaimDroppedKeysSQL("commit_keys", "commit_trailer_keys") + `
        ` + itemClaimLeftKeySQL("head_sha") + `
    end if;
    if v_removed is not null then
        v_writes := coalesce(v_writes, '[]'::jsonb) || (
        ` + itemClaimRemovedHeadsSQL("v_removed") + `);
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
            select ` + itemClaimDeliveryInputs + ` from new_rows
            except
            select ` + itemClaimDeliveryInputs + ` from old_rows
        ) d;
        ` + itemClaimDroppedKeysSQL("attribution_commit_keys", "attribution_commit_trailer_keys") + `
        ` + itemClaimLeftKeySQL("url", "issue_key", "attribution_title_keys", "attribution_cited_issues", "attribution_branch_keys",
		"attribution_commit_keys", "attribution_body_trailer_keys", "attribution_commit_trailer_keys", "attribution_title_only_keys",
		"attribution_head_repo", "attribution_inputs_stale") + `
    end if;
    if v_removed is not null then
        v_writes := coalesce(v_writes, '[]'::jsonb) || (
        ` + itemClaimRemovedDeliveriesSQL("v_removed") + `);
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
    v_cited := array(select distinct ` + store.GitHubItemNamed("u.url") + ` from unnest(v_urls) u(url) where ` + store.GitHubItemOfLink("u.url") + ` is not null);
    -- Every row of the statement is in before the first lock, so the order in which a server stores its links makes no difference.
    if tg_op <> 'DELETE' then
        ` + strings.ReplaceAll(store.SaveValueLocksSQL("issue_external_links", "v_cited"), "\n", "\n        ") + `
    end if;
    with urls as materialized (
        select u.url, regexp_match(u.url, '` + refs.GitHubItemLinkPattern + `') as part from unnest(v_urls) u(url)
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
        from public.issue_external_links l cross join lateral (select ` + store.GitHubItemNamed("l.url") + ` as item offset 0) address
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
`
}

type itemClaimTrigger struct {
	table, function string
	operations      []string
}

var itemClaimTriggers = []itemClaimTrigger{
	{"pull_request_heads", "pull_request_heads_item_claims", []string{"insert", "update", "delete"}},
	{"pull_request_former_heads", "pull_request_former_heads_item_heads", []string{"insert", "update", "delete"}},
	{"delivery_pull_requests", "delivery_pull_requests_item_claims", []string{"insert", "update", "delete"}},
	{"issue_external_links", "issue_external_links_item_claims", []string{"insert", "update", "delete"}},
	{"workflow_task_pull_requests", "workflow_task_pull_requests_item_claims", []string{"insert", "update", "delete"}},
	{"issues", "issues_item_claims", []string{"insert", "update"}},
	{"projects", "projects_item_claims", []string{"update"}},
}

func itemClaimMarksTriggerDDL() string {
	var b strings.Builder
	for _, trigger := range itemClaimTriggers {
		for _, operation := range trigger.operations {
			b.WriteString("create trigger " + trigger.function + "_" + operation + " after " + operation + " on public." + trigger.table + " referencing")
			if operation != "insert" {
				b.WriteString(" old table as old_rows")
			}
			if operation != "delete" {
				b.WriteString(" new table as new_rows")
			}
			b.WriteString("\n    for each statement execute function public." + trigger.function + "();\n")
		}
	}
	b.WriteString(store.ValueLockTriggerSQL("issues", "new.key", "key"))
	b.WriteString("create trigger pull_request_items_first_unread_at\n" +
		"    before insert or update of item_claims_unread, item_words_unread, own_words_owed_head on public.pull_request_items\n" +
		"    for each row execute function public.pull_request_items_first_unread_at();\n")
	b.WriteString("create trigger pull_request_items_item_heads after insert on public.pull_request_items\n" +
		"    for each row execute function public.pull_request_items_item_heads();\n")
	return b.String()
}
