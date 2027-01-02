-- 20270102075001_pull_request_claims_from_the_item.up.sql: pull_request_heads no longer repeats which issues claim a pull request.
--
-- pull_request_items holds the claims, and delivery_pull_requests still repeats them.
-- Each issue that a commit names and that exists is among the claims of the item, so the search there finds it. A pull request
-- without an item is judged by its words at each read. The release before calls these two functions too, and names none of the
-- four columns that 20270102075002 drops.
CREATE OR REPLACE FUNCTION public.refresh_pull_request_item_claims(p_repo text, p_number integer)
 RETURNS void
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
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
end $function$
;

CREATE OR REPLACE FUNCTION public.refresh_issue_pull_request_item_claims(p_keys text[])
 RETURNS void
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
 SET plan_cache_mode TO 'force_custom_plan'
AS $function$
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
end $function$
;
