CREATE OR REPLACE FUNCTION public.dispatch_bm25_sql(p_words text, p_projects text[], p_must text, p_status text, p_author text, p_since timestamp with time zone, p_until timestamp with time zone, p_seen jsonb, p_name_query text, p_kinds text[], p_depth integer, p_total_cap integer, p_missing text[], p_count_only boolean)
 RETURNS text
 LANGUAGE plpgsql
 STABLE SECURITY INVOKER
 SET search_path TO 'pg_catalog', 'public'
AS $function$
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
        when 'issue' then case when (select public.dispatch_viewer_projects()) is not null then coalesce((select (select public.dispatch_viewer_projects()) @> array[item_row.project_key] from public.issues item_row where item_row.key = %1$s.id), false) else public.dispatch_issue_visible(%1$s.id) end
        when 'document' then coalesce((select case when item_row.rule_project is not null and (select public.dispatch_viewer_projects()) is not null then (select public.dispatch_viewer_projects()) @> array[item_row.rule_project] else public.dispatch_artifact_row_visible(item_row.issue_key, item_row.project_key, item_row.session_id) end from public.artifacts item_row where item_row.id = case when %1$s.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then %1$s.id::uuid end), false)
        when 'comment' then coalesce((select case when item_row.rule_project is not null and (select public.dispatch_viewer_projects()) is not null then (select public.dispatch_viewer_projects()) @> array[item_row.rule_project] else public.dispatch_issue_or_document_visible(item_row.issue_key, item_row.artifact_id) end from public.comments item_row where item_row.id = case when %1$s.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then %1$s.id::uuid end), false)
        when 'ask' then coalesce((select case when item_row.rule_project is not null and (select public.dispatch_viewer_projects()) is not null then (select public.dispatch_viewer_projects()) @> array[item_row.rule_project] else public.dispatch_issue_or_document_visible(item_row.issue_key, item_row.artifact_id) end from public.asks item_row where item_row.id = case when %1$s.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then %1$s.id::uuid end), false)
        when 'message' then coalesce((select case when (select public.dispatch_viewer_projects()) is not null and (item_row.rule_project is not null or (item_row.issue_key is null and item_row.source_project is not null))
			then (select public.dispatch_viewer_projects()) @> array_remove(array[item_row.rule_project, case when item_row.issue_key is null then item_row.source_project end], null)
				and (item_row.issue_key is not null or public.dispatch_message_visible(item_row.id, item_row.author, item_row.target, item_row.in_reply_to))
			else public.dispatch_message_row_visible(item_row.id, item_row.issue_key, item_row.author, item_row.target, item_row.in_reply_to) end from public.messages item_row where item_row.id = case when %1$s.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then %1$s.id::uuid end), false)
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
            where a.id = case when s.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then s.id::uuid end and a.kind = 'doc' and %2$s offset 0)
        when 'comment' then exists (select from public.comments c
            left join public.issues i on i.key = c.issue_key
            left join public.artifacts a on a.id = c.artifact_id
            where c.id = case when s.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then s.id::uuid end and c.deleted_at is null and %3$s offset 0)
        when 'ask' then exists (select from public.asks k
            left join public.issues i on i.key = k.issue_key
            left join public.artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
            where k.id = case when s.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then s.id::uuid end and %3$s offset 0)
        when 'message' then exists (select from public.messages m join public.issues i on i.key = m.issue_key
            where m.id = case when s.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then s.id::uuid end and m.deleted_at is null and %1$s offset 0)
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
            where post.id = case when s.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then s.id::uuid end and post.deleted_at is null) is not null)
        and (s.kind <> 'message' or (select post.id from public.messages post
            where post.id = case when s.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then s.id::uuid end and post.deleted_at is null) is not null) /* bm25 stands end */$sql$;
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

CREATE OR REPLACE FUNCTION public.dispatch_bm25_item_matches(p_kind text, p_id text, p_words text, p_must text, p_with_words boolean)
 RETURNS TABLE(kind text, id text)
 LANGUAGE sql
 STABLE SECURITY DEFINER ROWS 1
 SET search_path TO 'pg_catalog', 'public'
AS $function$
    select s.kind, s.id from public.search_items s
    where s.kind = $1 and s.id = $2
      and ((select public.dispatch_caller_reads_every_row()) or case s.kind
        when 'issue' then case when (select public.dispatch_viewer_projects()) is not null then coalesce((select (select public.dispatch_viewer_projects()) @> array[item_row.project_key] from public.issues item_row where item_row.key = s.id), false) else public.dispatch_issue_visible(s.id) end
        when 'document' then coalesce((select case when item_row.rule_project is not null and (select public.dispatch_viewer_projects()) is not null then (select public.dispatch_viewer_projects()) @> array[item_row.rule_project] else public.dispatch_artifact_row_visible(item_row.issue_key, item_row.project_key, item_row.session_id) end from public.artifacts item_row where item_row.id = case when s.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then s.id::uuid end), false)
        when 'comment' then coalesce((select case when item_row.rule_project is not null and (select public.dispatch_viewer_projects()) is not null then (select public.dispatch_viewer_projects()) @> array[item_row.rule_project] else public.dispatch_issue_or_document_visible(item_row.issue_key, item_row.artifact_id) end from public.comments item_row where item_row.id = case when s.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then s.id::uuid end), false)
        when 'ask' then coalesce((select case when item_row.rule_project is not null and (select public.dispatch_viewer_projects()) is not null then (select public.dispatch_viewer_projects()) @> array[item_row.rule_project] else public.dispatch_issue_or_document_visible(item_row.issue_key, item_row.artifact_id) end from public.asks item_row where item_row.id = case when s.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then s.id::uuid end), false)
        when 'message' then coalesce((select case when (select public.dispatch_viewer_projects()) is not null and (item_row.rule_project is not null or (item_row.issue_key is null and item_row.source_project is not null))
			then (select public.dispatch_viewer_projects()) @> array_remove(array[item_row.rule_project, case when item_row.issue_key is null then item_row.source_project end], null)
				and (item_row.issue_key is not null or public.dispatch_message_visible(item_row.id, item_row.author, item_row.target, item_row.in_reply_to))
			else public.dispatch_message_row_visible(item_row.id, item_row.issue_key, item_row.author, item_row.target, item_row.in_reply_to) end from public.messages item_row where item_row.id = case when s.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then s.id::uuid end), false)
        else false end)
      and ($4 = '' or s.search operator(pg_catalog.@@) $4::tsquery)
      and (not $5 or (numnode(plainto_tsquery('english', $3)) > 0 and
            s.search operator(pg_catalog.@@) replace(plainto_tsquery('english', $3)::text, ' & ', ' | ')::tsquery
          or numnode(plainto_tsquery('english', $3)) = 0 and $4 <> '' and s.search operator(pg_catalog.@@) $4::tsquery))
$function$;

CREATE FUNCTION public.dispatch_bm25_item_matches_for_projects(p_kind text, p_id text, p_words text, p_must text, p_with_words boolean, p_viewer_projects text[])
 RETURNS TABLE(kind text, id text)
 LANGUAGE sql
 STABLE SECURITY DEFINER ROWS 1
 SET search_path TO 'pg_catalog', 'public'
AS $function$
    select s.kind, s.id from public.search_items s
    where s.kind = $1 and s.id = $2
      and ((select public.dispatch_caller_reads_every_row()) or case s.kind
        when 'issue' then case when $6 is not null then coalesce((select $6 @> array[item_row.project_key] from public.issues item_row where item_row.key = s.id), false) else public.dispatch_issue_visible(s.id) end
        when 'document' then coalesce((select case when item_row.rule_project is not null and $6 is not null then $6 @> array[item_row.rule_project] else public.dispatch_artifact_row_visible(item_row.issue_key, item_row.project_key, item_row.session_id) end from public.artifacts item_row where item_row.id = case when s.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then s.id::uuid end), false)
        when 'comment' then coalesce((select case when item_row.rule_project is not null and $6 is not null then $6 @> array[item_row.rule_project] else public.dispatch_issue_or_document_visible(item_row.issue_key, item_row.artifact_id) end from public.comments item_row where item_row.id = case when s.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then s.id::uuid end), false)
        when 'ask' then coalesce((select case when item_row.rule_project is not null and $6 is not null then $6 @> array[item_row.rule_project] else public.dispatch_issue_or_document_visible(item_row.issue_key, item_row.artifact_id) end from public.asks item_row where item_row.id = case when s.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then s.id::uuid end), false)
        when 'message' then coalesce((select case when $6 is not null and (item_row.rule_project is not null or (item_row.issue_key is null and item_row.source_project is not null))
			then $6 @> array_remove(array[item_row.rule_project, case when item_row.issue_key is null then item_row.source_project end], null)
				and (item_row.issue_key is not null or public.dispatch_message_visible(item_row.id, item_row.author, item_row.target, item_row.in_reply_to))
			else public.dispatch_message_row_visible(item_row.id, item_row.issue_key, item_row.author, item_row.target, item_row.in_reply_to) end from public.messages item_row where item_row.id = case when s.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then s.id::uuid end), false)
        else false end)
      and ($4 = '' or s.search operator(pg_catalog.@@) $4::tsquery)
      and (not $5 or (numnode(plainto_tsquery('english', $3)) > 0 and
            s.search operator(pg_catalog.@@) replace(plainto_tsquery('english', $3)::text, ' & ', ' | ')::tsquery
          or numnode(plainto_tsquery('english', $3)) = 0 and $4 <> '' and s.search operator(pg_catalog.@@) $4::tsquery))
$function$;
