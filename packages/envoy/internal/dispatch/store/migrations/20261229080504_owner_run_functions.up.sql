-- Functions that a request runs as the tables' owner, and trigger functions of a request's writes that keep the server's own
-- work. The file makes functions and changes the rights of others, so it locks no table.

-- dispatch_search_coverage answers the counts that the writes keep, and answers no row where one of
-- them could count an item that the caller may not read: a project is private or is being made private, or
-- the caller is a limited member or does not see every project. It is stable, so its checks and its counts
-- read the calling statement's one snapshot.
create function public.dispatch_search_coverage(identity text)
returns table (delta_rows bigint, kind text, indexed boolean, items bigint, current bigint, failed bigint, oldest bigint)
language plpgsql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
begin
  if not public.dispatch_viewer_open()
    or not public.dispatch_search_sees_every_project()
    or public.dispatch_privacy_active()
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
    select (select count(*) from deltas),
      c.kind, c.indexed, c.items, c.current, c.failed, floor(extract(epoch from now() - c.oldest_at))::bigint
      from counts c
    union all
    select (select count(*) from deltas),
      k.kind, false, coalesce((select sum(c.items)::bigint from classes c where c.kind = k.kind), 0), 0::bigint, 0::bigint, null::bigint
      from (values ('component'::text), ('document_version'), ('result'), ('handoff')) k(kind)
    union all
    select (select count(*) from deltas),
      'session'::text, false, coalesce((select jsonb_array_length(r.sessions)::bigint from public.route_roster r), 0), 0::bigint, 0::bigint, null::bigint;
end
$$;
revoke all on function public.dispatch_search_coverage(text) from public;
grant execute on function public.dispatch_search_coverage(text) to dispatch_app;

-- A supplied viewer's project privacy predicates read present project facts beyond request row filtering.
create function public.dispatch_project_hidden_private(project_key text, projects text[]) returns boolean
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select exists (
    select from public.projects p
    where p.key = $1 and p.visibility is distinct from 'public'
      and not coalesce(p.key = any($2), false)
  )
$$;
revoke all on function public.dispatch_project_hidden_private(text, text[]) from public;
grant execute on function public.dispatch_project_hidden_private(text, text[]) to dispatch_app;

-- Cache keys come from source text already admitted by its own policy. The cache mixes projects,
-- so only this exact hash/mode read runs as owner; direct request reads remain closed.
create function public.dispatch_read_display_trees(tree_version integer, sums bytea[], modes smallint[])
returns table (sum bytea, mode smallint, tree bytea)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select candidate.sum, candidate.mode, candidate.tree
  from (
    select stored.sum, stored.mode, stored.tree
    from public.text_trees stored
    where stored.version = $1 and stored.mode = any($3) and stored.sum = any($2)
    offset 0
  ) candidate
  where exists (
    select 1
    from unnest($2, $3) as requested (sum, mode)
    where requested.sum = candidate.sum and requested.mode = candidate.mode
  )
$$;
revoke all on function public.dispatch_read_display_trees(integer, bytea[], smallint[]) from public;
revoke all on function public.dispatch_read_display_trees(integer, bytea[], smallint[]) from dispatch_row_limited;
grant execute on function public.dispatch_read_display_trees(integer, bytea[], smallint[]) to dispatch_app;

-- A write of an external link records owed check reads in server-only storage, which no request may write itself.
-- Only the function's rights change; earlier builds retain their writers and need only an image rollback.
alter function public.check_states_owe_external_link() security definer;
alter function public.check_states_owe_external_link() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.check_states_owe_external_link() from public;

-- Content writes maintain complete check obligations and approval stamps without granting request access to server-only work.
-- Only trigger-function metadata changes; earlier builds retain their writers and need only an image rollback.
alter function public.check_states_owe_result() security definer;
alter function public.check_states_owe_result() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.check_states_owe_result() from public;
alter function public.check_states_owe_retraction() security definer;
alter function public.check_states_owe_retraction() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.check_states_owe_retraction() from public;
alter function public.check_states_owe_check_block() security definer;
alter function public.check_states_owe_check_block() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.check_states_owe_check_block() from public;
alter function public.check_states_notify_unstamped_publication() security definer;
alter function public.check_states_notify_unstamped_publication() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.check_states_notify_unstamped_publication() from public;
