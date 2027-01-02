-- 20270102150000_pull_request_item_commits_owe.up.sql: the function of the triggers that mark what a replaced commit owes.
--
-- check_scope_owe_former_head and check_states_owe_former_head do it for pull_request_former_heads. A commit can have several
-- rows in pull_request_item_heads, so this one marks each open pull request once for a statement. For a commit that
-- becomes a replaced one, or is none any more, it calls the functions that both of them call. For a later event it calls
-- check_scope_owe_pull alone, as check_scope_owe_former_head_update does.
create function public.pull_request_item_heads_owe() returns trigger
    language plpgsql security definer
    set search_path to pg_catalog, public, pg_temp
    as $$
declare
    v_pulls jsonb;
    v_pull record;
begin
    if tg_op = 'INSERT' then
        select jsonb_agg(distinct jsonb_build_object('repo', n.repo, 'number', n.number, 'states', true)) into v_pulls
        from new_rows n where n.left_at is not null;
    else
        select jsonb_agg(distinct jsonb_build_object('repo', n.repo, 'number', n.number, 'states', (n.left_at is null) <> (o.left_at is null))) into v_pulls
        from new_rows n join old_rows o on o.repo = n.repo and o.number = n.number and o.head_sha = n.head_sha and o.head_ref = n.head_ref and o.read_via = n.read_via
        where (n.left_at is null, n.left_event_at) is distinct from (o.left_at is null, o.left_event_at);
    end if;
    for v_pull in
        select h.repo, h.number, bool_or(p.states) as states
        from jsonb_to_recordset(v_pulls) p(repo text, number integer, states boolean)
        join public.pull_request_heads h on h.number = p.number and regexp_replace(lower(h.repo), '\.git$', '') = p.repo
        where h.state = 'open' group by h.repo, h.number order by h.repo, h.number
    loop
        if v_pull.states then
            perform public.check_states_owe_pull_request(v_pull.repo, v_pull.number);
        end if;
        perform public.check_scope_owe_pull(v_pull.repo, v_pull.number);
    end loop;
    return null;
end
$$;
revoke all on function public.pull_request_item_heads_owe() from public;
