-- The search index is owner bookkeeping, not a request-readable copy of every project's text.
-- These F3 candidates use the existing item-policy functions before every depth and count limit.
-- Their callers re-read the original items by primary key under row security.
--
-- pg_textsearch needs a literal query in each ordered FROM subquery to keep Block-Max WAND.
-- The owner-only invoker renderer takes typed search inputs, never SQL, and is shared by the
-- executor and the plan tests. Every interpolated value is quoted; object and index names are
-- fixed here. It cannot execute a statement. No request role receives EXECUTE on the renderer.
--
-- p_missing names the search indexes that are not built yet (store.MissingSearchIndexes), as
-- while a deploy builds them in the background. A scan that names a missing bm25 index fails,
-- and a list read without its index can read search_items whole, so the renderer names only
-- built indexes: a kind's body scan needs that kind's text index, the title list needs all three
-- name indexes, the newest list needs search_items_kind_written_at, and the count needs
-- search_items_search. While search_items_bm25 is missing, each body scan supplies its own
-- kind's score in place of the score scan over every kind.
--
-- CREATE FUNCTION takes no application-table lock and reads no application row. This migration
-- precedes the request-role grants. Rollback is an image rollback; no existing signature changes.
create function public.dispatch_bm25_sql(
    p_words text, p_projects text[], p_must text, p_status text, p_author text,
    p_since timestamptz, p_until timestamptz, p_seen jsonb, p_name_query text,
    p_kinds text[], p_depth integer, p_total_cap integer, p_missing text[],
    p_count_only boolean) returns text
language plpgsql stable security invoker set search_path = pg_catalog, public
as $function$
declare
    words text := quote_literal(coalesce(p_words, ''));
    must text := quote_literal(coalesce(p_must, ''));
    name_query text := quote_literal(coalesce(p_name_query, ''));
    score_depth_cap constant integer := 10000;
    score_depth integer := 0;
    seen text := quote_nullable(p_seen) || '::jsonb';
    every_text_built boolean := not coalesce('search_items_bm25' = any(p_missing), false);
    names_built boolean := not coalesce('search_items_name_bm25' = any(p_missing)
        or 'search_items_name_bm25_issue' = any(p_missing)
        or 'search_items_name_bm25_document' = any(p_missing), false);
    newest_built boolean := not coalesce('search_items_kind_written_at' = any(p_missing), false);
    count_built boolean := not coalesce('search_items_search' = any(p_missing), false);
    issue_project_filter text := 'true';
    artifact_project_filter text := 'true';
    owned_project_filter text := 'true';
    visibility_sql text;
    visibility text;
    name_visibility text;
    author_visibility_sql text;
    author_visibility text;
    name_author_visibility text;
    owner_filter text;
    filter_tail text;
    filters text;
    few_filters text;
    stands text;
    any_word text;
    matches text;
    names text;
    few text;
    ranked text;
    body_score text := '';
    title_score text := '';
    kind_scores text := '';
    score_scan text := '';
    score text;
    title text := '';
    scans text[] := array[]::text[];
    newest text[] := array[]::text[];
    named text[] := array[]::text[];
    lists text[] := array[]::text[];
    item_kind text;
    kind_literal text;
    body_index text;
    name_index text;
begin
    if cardinality(p_projects) > 0 then
        issue_project_filter := format('%s = any(%L::text[])', 'i.project_key', p_projects);
        artifact_project_filter := format('%s = any(%L::text[])', 'a.project_key', p_projects);
        owned_project_filter := format('%s = any(%L::text[])', 'coalesce(i.project_key, a.project_key)', p_projects);
    end if;
    visibility_sql := $sql$ ((select public.dispatch_caller_reads_every_row()) or case %1$s.kind
        when 'issue' then public.dispatch_issue_visible(%1$s.id)
        when 'document' then public.dispatch_artifact_visible(public.dispatch_uuid_of(%1$s.id))
        when 'comment' then public.dispatch_comment_visible(public.dispatch_uuid_of(%1$s.id))
        when 'ask' then public.dispatch_ask_visible(public.dispatch_uuid_of(%1$s.id))
        when 'message' then public.dispatch_message_id_visible(public.dispatch_uuid_of(%1$s.id))
        else false end) $sql$;
    visibility := format(visibility_sql, 's');
    name_visibility := format(visibility_sql, 'n');
    -- refs.VisibleEnd(searchRowKinds, s.node_kind, s.node_id, true, seen): each of these
    -- kinds compares its proved author, through graphstore.AuthorIsSQL's canonical author key.
    author_visibility_sql := $sql$/* bm25 author */ coalesce((select visible_node.visibility <> 'author' or
        coalesce(public.dispatch_graph_author(visible_node.made_by) =
            jsonb_build_object('kind', (%2$s -> 'author')->>'kind', 'id',
                case when (%2$s -> 'author')->>'kind' = 'person'
                then public.user_threads_login((%2$s -> 'author')->>'id')
                else (%2$s -> 'author')->>'id' end), false)
        from public.graph_nodes visible_node
        where visible_node.kind = %1$s.node_kind and visible_node.id = %1$s.node_id), true) /* bm25 author end */$sql$;
    author_visibility := format(author_visibility_sql, 's', seen);
    name_author_visibility := format(author_visibility_sql, 'n', seen);
    -- OFFSET 0 keeps each owner probe on its item-key lookup, not a whole-table hashed scan.
    owner_filter := format($sql$(case s.kind
        when 'issue' then exists (select from public.issues i
            where i.key = s.id and %1$s offset 0)
        when 'document' then exists (select from public.artifacts a
            join public.projects p on p.key = a.project_key
            join public.document_search d on d.artifact_id = a.id
            join public.artifact_versions v on v.artifact_id = a.id and v.number = d.number
            where a.id = public.dispatch_uuid_of(s.id) and a.kind = 'doc' and %2$s offset 0)
        when 'comment' then exists (select from public.comments c
            left join public.issues i on i.key = c.issue_key
            left join public.artifacts a on a.id = c.artifact_id
            where c.id = public.dispatch_uuid_of(s.id) and c.deleted_at is null and %3$s offset 0)
        when 'ask' then exists (select from public.asks k
            left join public.issues i on i.key = k.issue_key
            left join public.artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
            where k.id = public.dispatch_uuid_of(s.id) and %3$s offset 0)
        when 'message' then exists (select from public.messages m join public.issues i on i.key = m.issue_key
            where m.id = public.dispatch_uuid_of(s.id) and m.deleted_at is null and %1$s offset 0)
        else false end)$sql$,
        issue_project_filter, artifact_project_filter, owned_project_filter);
    filter_tail := format($sql$
        and (%1$L = '' or exists (select from public.issues i where i.key = s.issue_key and i.status = %1$L))
        and (%2$L = '' or s.author->>'id' = %2$L)
        and (%3$L::timestamptz is null or
            case when s.kind = 'issue' then (select i.updated_at from public.issues i where i.key = s.id)
                 else s.written_at end >= %3$L::timestamptz)
        and (%4$L::timestamptz is null or
            case when s.kind = 'issue' then (select i.updated_at from public.issues i where i.key = s.id)
                 else s.written_at end < %4$L::timestamptz)
        and (%5$s = '' or s.search operator(pg_catalog.@@) %5$s::tsquery)
        and %6$s$sql$, coalesce(p_status, ''), coalesce(p_author, ''), p_since, p_until, must, author_visibility);
    filters := format($sql$
        and %1$s and %2$s
        and s.kind = any(%3$L::text[])%4$s$sql$, visibility, owner_filter, p_kinds, filter_tail);
    few_filters := format($sql$
        and %1$s and %2$s%3$s$sql$, visibility, owner_filter, filter_tail);
    -- IS NOT NULL leaves the count's row estimate intact. IS NULL estimates few surviving rows,
    -- which can push the custom plan past the generic plan that reads a negation's GIN index whole.
    stands := $sql$/* bm25 stands */
        and (s.kind <> 'comment' or (select post.id from public.comments post
            where post.id = public.dispatch_uuid_of(s.id) and post.deleted_at is null) is not null)
        and (s.kind <> 'message' or (select post.id from public.messages post
            where post.id = public.dispatch_uuid_of(s.id) and post.deleted_at is null) is not null) /* bm25 stands end */$sql$;
    any_word := format($sql$numnode(plainto_tsquery('english', %1$s)) > 0
        and s.search operator(pg_catalog.@@)
            replace(plainto_tsquery('english', %1$s)::text, ' & ', ' | ')::tsquery$sql$, words);
    matches := format($sql$(%1$s or numnode(plainto_tsquery('english', %2$s)) = 0
        and %3$s <> '' and s.search operator(pg_catalog.@@) %3$s::tsquery)$sql$, any_word, words, must);
    if p_count_only then
        -- Without its GIN index the count would read search_items whole: the page statement
        -- counts the hits it found by key instead (api's searchBM25Totals).
        if not count_built then
            return 'select null::text as kind, null::text as id where false';
        end if;
        return 'select s.kind, s.id from public.search_items s where ' || matches || filters || stands || ' limit ' || (p_total_cap + 1)::text;
    end if;
    -- Decide this as the owner function's caller, not from caller-supplied SQL or a depth input.
    -- Hidden matches must not decide which source scores a restricted viewer's candidates.
    -- Narrowed candidates can stand deep in the all-kinds index, so score them from text too.
    -- Write an integer literal: pg_textsearch 1.5.1 gives its top-k hint only to an int8 Const.
    if every_text_built and public.dispatch_caller_reads_every_row()
        and array['issue', 'document', 'comment', 'ask', 'message'] <@ p_kinds
        and p_until is null and coalesce(p_status, '') = '' and coalesce(p_author, '') = ''
        and p_since is null then
        score_depth := score_depth_cap;
    end if;
    -- Without the index over every kind, each body scan supplies its row's score from its own
    -- kind's index, and a title scan supplies none.
    if not every_text_built then
        body_score := ', public.bm25_get_current_score() as score';
        title_score := ', null::float8 as score';
    end if;
    -- The title-list switch counts only visible names, before the depth+1 limit. It keeps main's
    -- unscoped threshold: narrowing by project/status/author/date happens in the actual scans.
    names := format($sql$select n.ctid from public.search_items n
        where n.name <> '' and (n.name || '') operator(pg_catalog.@@) plainto_tsquery('english', %1$s)
          and %2$s and %3$s
        limit %4$s$sql$, name_query, name_visibility, name_author_visibility, p_depth + 1);
    -- pg_textsearch's Boolean scan accepts at most 64 operands: an AND has 2*64-1 = 127 nodes.
    few := format($sql$/* bm25 few */ case when numnode(plainto_tsquery('english', %1$s)) between 1 and 127
        then (select count(*) from (%2$s) named) <= %3$s else false end /* bm25 few end */$sql$, name_query, names, p_depth);
    ranked := format($sql$/* bm25 ranked */ case when numnode(plainto_tsquery('english', %1$s)) = 0 then false
        when numnode(plainto_tsquery('english', %1$s)) > 127 then true
        else (select count(*) from (%2$s) named) > %3$s end /* bm25 ranked end */$sql$, name_query, names, p_depth);
    foreach item_kind in array array['issue', 'document', 'comment', 'ask', 'message'] loop
        if not coalesce(item_kind = any(p_kinds), false) then
            continue;
        end if;
        kind_literal := quote_literal(item_kind);
        -- item_kind comes only from the fixed array above, never from an input identifier.
        body_index := quote_literal('public.search_items_bm25_' || item_kind);
        if not coalesce(('search_items_bm25_' || item_kind) = any(p_missing), false) then
            scans := array_append(scans, format($sql$(select s.kind, s.id, s.written_at, s.ctid as item, s.name, true as body%7$s
                from public.search_items s
                where s.kind = %1$s and %2$s%3$s
                order by s.text operator(public.<@>) public.to_bm25query(%4$s, %5$s)
                limit %6$s)$sql$, kind_literal, any_word, filters, words, body_index, p_depth, body_score));
            if not every_text_built then
                -- A title-only candidate of this kind is scored from its text on its kind's index.
                kind_scores := kind_scores || format($sql$
                    when %1$s then public.bm25_text_bm25query_score((select candidate_text.text from public.search_items candidate_text
                        where candidate_text.ctid = c.item), public.to_bm25query(%2$s, %3$s))$sql$, kind_literal, words, body_index);
            end if;
        end if;
        if names_built and item_kind in ('issue', 'document') then
            named := array_append(named, item_kind);
            name_index := quote_literal('public.search_items_name_bm25_' || item_kind);
            scans := array_append(scans, format($sql$(select s.kind, s.id, s.written_at, s.ctid as item, s.name, false as body%8$s
                from public.search_items s
                where s.kind = %1$s and %2$s and s.name <> '' and %3$s
                  and to_tsvector('english', s.name) operator(pg_catalog.@@) plainto_tsquery('english', %4$s)%5$s
                order by s.name operator(public.<@>) public.to_bm25query(%4$s, %6$s)
                limit %7$s)$sql$, kind_literal, any_word, ranked, name_query, filters, name_index, p_depth, title_score));
        end if;
        if newest_built then
            newest := array_append(newest, format($sql$(select 'keyword' as list, s.kind, s.id, s.written_at, null::float8 as first, null::float8 as second
                from public.search_items s
                where s.kind = %1$s and numnode(plainto_tsquery('english', %2$s)) = 0 and %3$s <> ''%4$s%5$s
                order by s.written_at desc, s.id
                limit %6$s)$sql$, kind_literal, words, must, filters, stands, p_depth));
        end if;
    end loop;
    if cardinality(named) > 0 then
        -- IS TRUE keeps the kind test from using an index, so the few names are read only by CTID.
        scans := array_append(scans, format($sql$(select s.kind, s.id, s.written_at, s.ctid as item, s.name, false as body%7$s
            from public.search_items s
            where s.ctid = any(array(%1$s)) and %2$s
              and (s.kind = any(%3$L::text[])) is true and %4$s and s.name <> ''
              and to_tsvector('english', s.name) operator(pg_catalog.@@) plainto_tsquery('english', %5$s)%6$s)$sql$,
            names, few, named, any_word, name_query, few_filters, title_score));
    end if;
    if cardinality(scans) > 0 then
        if every_text_built then
            score_scan := format($sql$
            cross join lateral (select array_agg(g.item) as items, array_agg(g.score) as scores
                from (select top.item, top.score
                    from (select s.ctid as item, public.bm25_get_current_score() as score
                        from public.search_items s
                        order by (s.text || '') operator(public.<@>) public.to_bm25query(%1$s, 'public.search_items_bm25')
                        limit %2$s) top
                    where top.item = any(found.items)
                    limit coalesce(cardinality(found.items), 0)) g) scored$sql$, words, score_depth);
            score := format($sql$coalesce(scored.scores[array_position(scored.items, c.item)],
                    public.bm25_text_bm25query_score((select candidate_text.text from public.search_items candidate_text
                        where candidate_text.ctid = c.item), public.to_bm25query(%1$s, 'public.search_items_bm25')))$sql$, words);
        else
            -- min() skips a title scan's null, so a hit both scans found keeps its body score.
            score := 'coalesce(c.score, ' || case when kind_scores = '' then 'null::float8'
                else 'case c.kind' || kind_scores || ' end' end || ')';
        end if;
        if names_built then
            title := format($sql$
                union all select 'title', public.bm25_text_bm25query_score(c.name, public.to_bm25query(%1$s, 'public.search_items_name_bm25')), cs.score
                where c.name <> '' and to_tsvector('english', c.name) operator(pg_catalog.@@) plainto_tsquery('english', %1$s)$sql$, name_query);
        end if;
        lists := array_append(lists, format($sql$select v.list, c.kind, c.id, c.written_at, v.first, v.second
            from (select array_agg(kind) as kinds, array_agg(id) as ids, array_agg(written_at) as written,
                    array_agg(name) as names, array_agg(body) as bodies, array_agg(item) as items%5$s
                from (select kind, id, any_value(written_at) as written_at, any_value(name) as name,
                        bool_or(body) as body, any_value(item) as item%6$s
                    from (%1$s) candidates group by kind, id) grouped) found%2$s
            cross join lateral unnest(found.kinds, found.ids, found.written, found.names, found.bodies, found.items%7$s)
                as c(kind, id, written_at, name, body, item%8$s)
            cross join lateral (select %3$s as score offset 0) cs
            cross join lateral (select 'keyword' as list, cs.score as first, null::float8 as second where c.body%4$s) v$sql$,
            array_to_string(scans, E'\nunion all\n'), score_scan, score, title,
            case when every_text_built then '' else ', array_agg(score) as scores' end,
            case when every_text_built then '' else ', min(score) as score' end,
            case when every_text_built then '' else ', found.scores' end,
            case when every_text_built then '' else ', score' end));
    end if;
    if cardinality(newest) > 0 then
        lists := array_append(lists, array_to_string(newest, E'\nunion all\n'));
    end if;
    if cardinality(lists) = 0 then
        return 'select null::text as list, null::text as kind, null::text as id, null::timestamptz as written_at where false';
    end if;
    return format($sql$select list, kind, id, written_at
        from (%1$s) lists
        order by list, first, second, written_at desc, kind, id$sql$, array_to_string(lists, E'\nunion all\n'));
end;
$function$;

revoke all on function public.dispatch_bm25_sql(text, text[], text, text, text, timestamptz, timestamptz, jsonb, text, text[], integer, integer, text[], boolean) from public;

-- The sorted stream's negative per-list place preserves main's ordering. written_at is the
-- cached timestamp main exposes for project-level documents; no text or name leaves this step.
create function public.dispatch_bm25_candidates(
    p_words text, p_projects text[], p_must text, p_status text, p_author text,
    p_since timestamptz, p_until timestamptz, p_seen jsonb, p_name_query text,
    p_kinds text[], p_depth integer, p_total_cap integer, p_missing text[])
returns table(list text, kind text, id text, rank float8, written_at timestamptz)
language plpgsql stable rows 10 security definer set search_path = pg_catalog, public
as $function$
declare
    candidate record;
    previous_list text;
    position bigint := 0;
begin
    for candidate in execute public.dispatch_bm25_sql(p_words, p_projects, p_must, p_status, p_author,
            p_since, p_until, p_seen, p_name_query, p_kinds, p_depth, p_total_cap, p_missing, false) loop
        if candidate.list is distinct from previous_list then
            previous_list := candidate.list;
            position := 0;
        end if;
        position := position + 1;
        list := candidate.list;
        kind := candidate.kind;
        id := candidate.id;
        rank := -position::float8;
        written_at := candidate.written_at;
        return next;
    end loop;
end;
$function$;

create function public.dispatch_bm25_matches(
    p_words text, p_projects text[], p_must text, p_status text, p_author text,
    p_since timestamptz, p_until timestamptz, p_seen jsonb, p_name_query text,
    p_kinds text[], p_depth integer, p_total_cap integer, p_missing text[]) returns table(kind text, id text)
language plpgsql stable rows 10 security definer set search_path = pg_catalog, public
as $function$
begin
    return query execute public.dispatch_bm25_sql(p_words, p_projects, p_must, p_status, p_author,
        p_since, p_until, p_seen, p_name_query, p_kinds, p_depth, p_total_cap, p_missing, true);
end;
$function$;

-- A meaning candidate and an unmatched fused hit already name their item. Keep this vector test
-- on the owner-only projection, by its primary key, and re-use the same canonical policy rule.
create function public.dispatch_bm25_item_matches(
    p_kind text, p_id text, p_words text, p_must text, p_with_words boolean)
returns table(kind text, id text)
language sql stable rows 1 security definer set search_path = pg_catalog, public
as $function$
    select s.kind, s.id from public.search_items s
    where s.kind = $1 and s.id = $2
      and ((select public.dispatch_caller_reads_every_row()) or case s.kind
        when 'issue' then public.dispatch_issue_visible(s.id)
        when 'document' then public.dispatch_artifact_visible(public.dispatch_uuid_of(s.id))
        when 'comment' then public.dispatch_comment_visible(public.dispatch_uuid_of(s.id))
        when 'ask' then public.dispatch_ask_visible(public.dispatch_uuid_of(s.id))
        when 'message' then public.dispatch_message_id_visible(public.dispatch_uuid_of(s.id))
        else false end)
      and ($4 = '' or s.search operator(pg_catalog.@@) $4::tsquery)
      and (not $5 or (numnode(plainto_tsquery('english', $3)) > 0 and
            s.search operator(pg_catalog.@@) replace(plainto_tsquery('english', $3)::text, ' & ', ' | ')::tsquery
          or numnode(plainto_tsquery('english', $3)) = 0 and $4 <> '' and s.search operator(pg_catalog.@@) $4::tsquery))
$function$;
