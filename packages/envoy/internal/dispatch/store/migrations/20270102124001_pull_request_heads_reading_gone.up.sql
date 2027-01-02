-- 20270102124001_pull_request_heads_reading_gone.up.sql: pull_request_heads loses the stored reading of the commits, which stands in pull_request_items.
--
-- The file compares the two places under its lock, and it fails where they differ. The release with 20270102114523 writes and
-- reads a reading only by store_pull_request_commit_keys and the item. A call of that function has locked its head row before, so
-- the lock waits for a call that still runs the older text.
--
-- No .down.sql: the function writes each reading into the item, and nothing reads the columns.
set local lock_timeout = '1s';
lock table public.pull_request_heads in access exclusive mode;

do $$
declare
    v_apart text;
begin
    select string_agg(a.repo || '#' || a.number, ', ') into v_apart from public.pull_request_commit_readings_apart() a;
    if v_apart is not null then
        raise exception 'the item and the head row say different readings of the commits: %', v_apart;
    end if;
end
$$;

drop trigger pull_request_heads_reading_to_item_insert on public.pull_request_heads;
drop trigger pull_request_heads_reading_to_item_delete on public.pull_request_heads;
drop trigger pull_request_heads_reading_to_item_update on public.pull_request_heads;
-- squawk-ignore ban-drop-function
drop function public.pull_request_heads_reading_to_item();
-- squawk-ignore ban-drop-function
drop function public.pull_request_commit_readings_apart();
alter table public.pull_request_heads
  -- The release with 20270102114523 stopped using pull_request_heads.commit_keys_head.
  -- squawk-ignore ban-drop-column
  drop column commit_keys_head,
  -- The release with 20270102114523 stopped using pull_request_heads.commit_keys_base.
  -- squawk-ignore ban-drop-column
  drop column commit_keys_base,
  -- The release with 20270102114523 stopped using pull_request_heads.commit_keys_version.
  -- squawk-ignore ban-drop-column
  drop column commit_keys_version,
  -- The release with 20270102114523 stopped using pull_request_heads.commit_keys.
  -- squawk-ignore ban-drop-column
  drop column commit_keys,
  -- The release with 20270102114523 stopped using pull_request_heads.commit_trailer_keys.
  -- squawk-ignore ban-drop-column
  drop column commit_trailer_keys;

create or replace function public.store_pull_request_commit_keys(p_repo text, p_number integer, p_head text, p_base text, p_keys text[], p_trailer_keys text[], p_version integer) returns void
    language plpgsql
    set search_path to pg_catalog, public, pg_temp
    as $$
declare
    v_item text := regexp_replace(lower(p_repo), '\.git$', '');
    v_gone text[];
begin
    if not exists (select from public.pull_request_heads h
        where h.repo = p_repo and h.number = p_number and (p_head is null or h.head_sha = p_head and h.base_ref = p_base)) then
        return;
    end if;
    if p_head is not null then
        insert into public.pull_request_items (repo, number) values (v_item, p_number) on conflict do nothing;
    end if;
    select array(select unnest(public.pull_request_item_reading_list(i.commit_reading_head, i.commit_reading_keys, i.own_inputs, 'CommitKeys') || public.pull_request_item_reading_list(i.commit_reading_head, i.commit_reading_trailer_keys, i.own_inputs, 'CommitTrailerKeys')) except select unnest(p_keys || p_trailer_keys)) into v_gone
    from public.pull_request_items i where i.repo = v_item and i.number = p_number
        and (i.commit_reading_head, i.commit_reading_base, i.commit_reading_version, public.pull_request_item_reading_list(i.commit_reading_head, i.commit_reading_keys, i.own_inputs, 'CommitKeys'), public.pull_request_item_reading_list(i.commit_reading_head, i.commit_reading_trailer_keys, i.own_inputs, 'CommitTrailerKeys'))
            is distinct from (p_head, p_base, p_version, coalesce(p_keys, '{}'), coalesce(p_trailer_keys, '{}'));
    if not found then
        return;
    end if;
    update public.pull_request_items i
    set commit_reading_head = p_head, commit_reading_base = p_base, commit_reading_version = p_version,
        commit_reading_keys = coalesce(p_keys, '{}'), commit_reading_trailer_keys = coalesce(p_trailer_keys, '{}')
    where i.repo = v_item and i.number = p_number;
    perform public.maintain_pull_request_item_claims(jsonb_build_array(jsonb_build_object('repo', v_item, 'number', p_number, 'head_sha', '', 'own_issue_keys', v_gone)), true);
end
$$;

create trigger pull_request_heads_reading_leaves after delete or update of repo, number on public.pull_request_heads
    for each row execute function public.pull_request_heads_reading_leaves();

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
                read_inputs_digest from new_rows
            except
            select repo, number, head_sha, head_ref, base_ref, read_via, issue_key, attribution_source, title,
                read_inputs_digest from old_rows
            union all
            -- Without an item, a replaced commit is known only here.
            select repo, number, head_sha, head_ref, base_ref, read_via, issue_key, attribution_source, title,
                read_inputs_digest from (
                select *, max(head_sha) filter (where written) over (partition by repo, number) as head_after
                from (select repo, number, head_sha, head_ref, base_ref, read_via, issue_key, attribution_source, title,
                read_inputs_digest, false as written from old_rows union all select repo, number, head_sha, head_ref, base_ref, read_via, issue_key, attribution_source, title,
                read_inputs_digest, true from new_rows) h
            ) o
            where not o.written and o.head_sha <> '' and o.head_after <> o.head_sha
                and not exists (select from public.pull_request_items i
                where i.repo = regexp_replace(lower(o.repo), '\.git$', '') and i.number = o.number)
        ) h;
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
                ) k(key)
                order by k.key
            ),
            -- A complete attribution without an issue proves nothing here: it passes over a key that it cannot hold, and reads no
            -- commit where no project recorded GitHub's id of the repository.
            'own_unread', n.words_unread and not n.own_decided,
            'own_words_unread', n.words_unread))
        from (
            select h.repo, h.number, h.head_sha, h.base_ref, h.head_ref, h.title, h.read_inputs_digest, h.issue_key, h.attribution_source, h.read_via
            from jsonb_populate_recordset(null::public.pull_request_heads, v_removed) h
        ) h
        cross join lateral (select regexp_replace(lower(h.repo), '\.git$', '') as repo) named
        cross join lateral (
            select named.repo, h.issue_key is not null and h.attribution_source in ('branch', 'title_body', 'title', 'commit_message') as own_decided,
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
