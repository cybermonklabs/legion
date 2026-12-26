-- dispatch_search_coverage answers the counts that the writes keep, and answers no row where one of
-- them could count an item that the caller may not read: a project is private, the caller is a limited
-- member or does not see every project, or a comment or an ask is reserved for its author. It is
-- stable, so its checks and its counts read the calling statement's one snapshot. A reserved item is
-- judged by its graph_nodes row as well as by reader_person, which a row holds only once a key fill
-- has reached it.
--
-- The filtered count needs facts that row security hides: whether the counts are filled, how many
-- listed sessions the caller sees, and whether an author reservation exists. These scalar facts
-- disclose no item identity. A separate boolean check applies author reservations to a supplied
-- window, including reservations that the key fill has not yet copied to that window.
create function public.dispatch_search_coverage(identity text)
returns table (delta_rows bigint, filled boolean, kind text, indexed boolean, items bigint, current bigint, failed bigint, oldest bigint)
language plpgsql stable security definer
set search_path = pg_catalog, public, pg_temp
as $$
begin
  if not public.dispatch_viewer_open()
    or not public.dispatch_search_sees_every_project()
    or exists (select from public.projects p where p.visibility = 'private')
    or exists (select from public.graph_nodes n where n.visibility = 'author' and n.kind in ('ask', 'comment'))
    or exists (select from public.comments c where c.reader_person is not null)
    or exists (select from public.asks a where a.reader_person is not null)
  then
    return;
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

create function public.dispatch_search_coverage_facts()
returns table (filled boolean, sessions bigint, reserved boolean)
language sql stable security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select exists (select from public.search_coverage_filled f where f.id),
    (select count(*)
       from public.route_roster r cross join lateral jsonb_array_elements(r.sessions) listed
      where (viewer.open and not viewer.private)
         or public.session_clause_visible(listed.value ->> 'session_id', viewer.argument, true)),
    exists (select from public.graph_nodes n where n.visibility = 'author' and n.kind in ('ask', 'comment'))
      or exists (select from public.comments c where c.reader_person is not null)
      or exists (select from public.asks a where a.reader_person is not null)
    from (select public.dispatch_viewer_open() as open,
                 exists (select from public.projects p where p.visibility = 'private') as private,
                 jsonb_build_object('open', public.dispatch_viewer_open(), 'person', public.dispatch_viewer_person(),
                   'sees', to_jsonb(public.dispatch_viewer_projects())) as argument) viewer
$$;
revoke all on function public.dispatch_search_coverage_facts() from public;
grant execute on function public.dispatch_search_coverage_facts() to dispatch_app;

create function public.dispatch_search_coverage_author_visible(window_kind text, window_id text)
returns boolean
language sql stable security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select $1 in ('comment_block', 'ask_part')
    and not exists (
      select from public.graph_nodes n
       where n.kind = case $1 when 'comment_block' then 'comment' when 'ask_part' then 'ask' end
         and n.id = split_part(split_part($2, '#', 1), '/', 2)
         and n.visibility = 'author'
         and coalesce(nullif(public.user_threads_login(n.made_by ->> 'owner'), ''),
               case when n.made_by ->> 'kind' = 'user' then public.user_threads_login(n.made_by ->> 'id') end, '')
             is distinct from public.dispatch_viewer_person())
    and not exists (
      select from public.comments c
       where $1 = 'comment_block' and c.id::text = split_part(split_part($2, '#', 1), '/', 2)
         and c.reader_person is not null and c.reader_person is distinct from public.dispatch_viewer_person())
    and not exists (
      select from public.asks a
       where $1 = 'ask_part' and a.id::text = split_part(split_part($2, '#', 1), '/', 2)
         and a.reader_person is not null and a.reader_person is distinct from public.dispatch_viewer_person())
$$;
revoke all on function public.dispatch_search_coverage_author_visible(text, text) from public;
grant execute on function public.dispatch_search_coverage_author_visible(text, text) to dispatch_app;
