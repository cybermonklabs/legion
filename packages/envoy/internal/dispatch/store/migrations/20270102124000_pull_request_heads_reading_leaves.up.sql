-- 20270102124000_pull_request_heads_reading_leaves.up.sql: the function of the trigger that moves or ends a stored reading with its head row.
--
-- A row that gets another repository name or number takes the reading along. With a row that goes the reading ends, and its keys
-- stay with the item unless a whole read at a later commit left them out.
create function public.pull_request_heads_reading_leaves() returns trigger
    language plpgsql security definer
    set search_path to pg_catalog, public, pg_temp
    as $$
declare
    v_item text := regexp_replace(lower(old.repo), '\.git$', '');
    v_reading record;
begin
    if tg_op = 'UPDATE' and (regexp_replace(lower(new.repo), '\.git$', ''), new.number) is not distinct from (v_item, old.number) then
        return null;
    end if;
    select i.commit_reading_head as head, i.commit_reading_base as base, i.commit_reading_version as version,
        public.pull_request_item_reading_list(i.commit_reading_head, i.commit_reading_keys, i.own_inputs, 'CommitKeys') as keys,
        public.pull_request_item_reading_list(i.commit_reading_head, i.commit_reading_trailer_keys, i.own_inputs, 'CommitTrailerKeys') as trailer_keys,
        tg_op = 'UPDATE'
            or (i.commit_reading_head, i.commit_reading_base, i.commit_reading_version) is not distinct from (h.head_sha, h.base_ref, 1)
            or not coalesce((s.own_inputs->>'version')::integer = 1
        and jsonb_typeof(s.own_inputs->'inputs'->'CommitKeys') = 'array'
        and jsonb_typeof(s.own_inputs->'inputs'->'CommitTrailerKeys') = 'array' and not (h.head_sha is distinct from s.own_inputs->>'head_sha'
            or h.base_ref is distinct from s.own_inputs->>'base_ref'
            or h.head_ref is distinct from s.own_inputs->>'head_ref'
            or h.title is distinct from s.own_inputs->>'title'
            or h.read_inputs_digest is distinct from s.own_inputs->>'read_inputs_digest'), false) as kept
    into v_reading
    from public.pull_request_items i cross join lateral (select i.own_inputs) s cross join (select old.*) h
    where i.repo = v_item and i.number = old.number and i.commit_reading_head is not null;
    if not found then
        return null;
    end if;
    update public.pull_request_items i set commit_reading_head = null where i.repo = v_item and i.number = old.number;
    if v_reading.kept then
        perform public.maintain_pull_request_item_claims(jsonb_build_array(jsonb_build_object('repo', v_item, 'number', old.number, 'head_sha', '', 'own_issue_keys', v_reading.keys || v_reading.trailer_keys)), true);
    end if;
    if tg_op = 'UPDATE' then
        insert into public.pull_request_items (repo, number) values (regexp_replace(lower(new.repo), '\.git$', ''), new.number) on conflict do nothing;
        update public.pull_request_items i
        set commit_reading_head = v_reading.head, commit_reading_base = v_reading.base, commit_reading_version = v_reading.version,
            commit_reading_keys = v_reading.keys, commit_reading_trailer_keys = v_reading.trailer_keys
        where i.repo = regexp_replace(lower(new.repo), '\.git$', '') and i.number = new.number;
    end if;
    return null;
end
$$;
revoke all on function public.pull_request_heads_reading_leaves() from public;
