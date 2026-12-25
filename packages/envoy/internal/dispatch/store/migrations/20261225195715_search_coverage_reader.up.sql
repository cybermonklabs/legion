-- The global coverage report reads kept counts only after checking this statement's viewer.
create function public.dispatch_search_coverage(identity text)
returns table (delta_rows bigint, filled boolean, kind text, indexed boolean, items bigint, current bigint, failed bigint, oldest bigint)
language plpgsql stable security definer
set search_path = pg_catalog, public, pg_temp
as $$
begin
  if nullif(current_setting('dispatch.viewer_open', true), '') is null then
    raise exception 'the search coverage report has no viewer' using errcode = 'P0002';
  end if;
  if not public.dispatch_search_sees_every_project() then
    raise exception 'the search coverage report is outside this viewer' using errcode = 'P0002';
  end if;
  return query
    with deltas as materialized (
      select d.kind, d.model, d.matched, d.dead, d.items from public.search_coverage_deltas d limit 100001
    ), classes as materialized (
      select c.kind, c.model, c.matched, c.dead, sum(c.items)::bigint as items
        from (select b.kind, b.model, b.matched, b.dead, b.items from public.search_coverage_counts b
              union all select * from deltas) c
       group by c.kind, c.model, c.matched, c.dead
    ), covered(kind) as (values ('issue'::text), ('document_block'), ('comment_block'), ('message_block'), ('ask_part')),
    counts as (
      select k.kind, true as indexed, coalesce(sum(c.items), 0)::bigint as items,
        coalesce(sum(c.items) filter (where c.matched and identity <> '' and c.model = identity), 0)::bigint as current,
        coalesce(sum(c.items) filter (where c.dead and not (c.matched and identity <> '' and c.model = identity)), 0)::bigint as failed,
        case when k.kind = 'issue' then least(
          (select s.waited_since from public.search_coverage_issues s where not s.dead and s.has_text and not s.matched order by s.waited_since limit 1),
          (select min((select s.waited_since from public.search_coverage_issues s where not s.dead and s.model = other.model and s.has_text and s.matched order by s.waited_since limit 1))
             from classes other where other.kind = 'issue' and other.matched and not other.dead and other.items > 0 and (identity = '' or other.model <> identity)))
        else least(
          (select e.pending_since from public.embeddings e where e.kind = k.kind and not e.dead
            and e.kind ~ '^(document_block|comment_block|message_block|ask_part)$' and e.text_snapshot ~ '[^[:space:]]'
            and (e.embedding is null or e.embedded_hash is distinct from e.content_hash) order by e.pending_since limit 1),
          (select e.pending_since from public.embeddings e where e.kind = k.kind and not e.dead and e.model is null
            and e.kind ~ '^(document_block|comment_block|message_block|ask_part)$' and e.text_snapshot ~ '[^[:space:]]'
            and e.embedding is not null and e.embedded_hash = e.content_hash order by e.pending_since limit 1),
          (select min((select e.pending_since from public.embeddings e where e.kind = k.kind and not e.dead and e.model = other.model
            and e.kind ~ '^(document_block|comment_block|message_block|ask_part)$' and e.text_snapshot ~ '[^[:space:]]'
            and e.embedding is not null and e.embedded_hash = e.content_hash order by e.pending_since limit 1))
             from classes other where other.kind = k.kind and other.matched and not other.dead and other.items > 0 and (identity = '' or other.model <> identity))) end as oldest_at
        from covered k left join classes c on c.kind = k.kind group by k.kind
    )
    select (select count(*) from deltas), exists(select from public.search_coverage_filled f where f.id),
      c.kind, c.indexed, c.items, c.current, c.failed, floor(extract(epoch from now() - c.oldest_at))::bigint
      from counts c
    union all
    select (select count(*) from deltas), exists(select from public.search_coverage_filled f where f.id),
      k.kind, false, coalesce((select sum(c.items)::bigint from classes c where c.kind = k.kind), 0), 0::bigint, 0::bigint, null::bigint
      from (values ('component'::text), ('document_version'), ('result'), ('handoff')) k(kind)
    union all
    select (select count(*) from deltas), exists(select from public.search_coverage_filled f where f.id),
      'session'::text, false, coalesce((select jsonb_array_length(r.sessions)::bigint from public.route_roster r), 0), 0::bigint, 0::bigint, null::bigint;
end
$$;
revoke all on function public.dispatch_search_coverage(text) from public;
grant execute on function public.dispatch_search_coverage(text) to dispatch_app;
