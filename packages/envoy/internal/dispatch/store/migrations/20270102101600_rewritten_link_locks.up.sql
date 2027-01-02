-- 20270102101600_rewritten_link_locks.up.sql: a link that gets another address takes the lock on that address, as a new link does.
--
-- The server rewrites a stored link in an unusual form to the usual address of its pull request or issue. Without the
-- lock, a pull request whose words cite that address and the rewrite can both commit without reading each other, and the
-- pull request then misses the issue of the link.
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
    if tg_op <> 'DELETE' then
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
