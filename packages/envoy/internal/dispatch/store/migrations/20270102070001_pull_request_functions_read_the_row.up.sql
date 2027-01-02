-- merge_bot_claim_candidates reads the row of a pull request alone. It needs the index pull_request_heads_named_issue, so this
-- file stops where that index is not built.
do $$
begin
    if not exists (select from pg_catalog.pg_index where indexrelid = pg_catalog.to_regclass('public.pull_request_heads_named_issue') and indisvalid and indisready) then
        raise exception 'the index pull_request_heads_named_issue is not built yet';
    end if;
end
$$;
create or replace function public.merge_bot_claim_candidates(p_issue text) returns table (repo text, number integer)
    language sql stable
    as $$
    select lower(h.repo), h.number
    from pull_request_heads h
    cross join lateral check_states_issue_repo(h.named_issue_key) r
    where h.named_issue_key = p_issue and h.named_issue_key <> ''
        and coalesce(not r.too_deep and lower(r.repo) = lower(h.repo), false)
    union
    select part[1] || '/' || part[2], case when pg_input_is_valid(part[3], 'integer') then part[3]::integer end
    from issue_external_links l
    cross join lateral regexp_match(lower(l.url), '^https://github[.]com/([^/]+)/([^/]+)/pull/([1-9][0-9]*)$') as parsed(part)
    where l.issue_key = p_issue
$$;
