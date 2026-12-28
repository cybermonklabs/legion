-- PostgreSQL's jsonb operator ->> is not leakproof, so a policy keeps a request's condition on anchor->>'artifact_id'
-- out of asks_anchor_block_id_idx and comments_anchor_block_id_idx. Each function searches its index as the owner and
-- gives only the ids of the rows that the caller's policy admits.
create function public.dispatch_ask_block_anchor_keys(document_id text) returns table (id uuid)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select t.id
    from public.asks t
   where t.anchor->>'artifact_id' = document_id
     and t.anchor->>'block_id' is not null
     and t.anchor->>'block_id' <> ''
     and ((("t"."project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("t"."project_key" is null and ((select public.dispatch_viewer_open())))))
$$;
revoke all on function public.dispatch_ask_block_anchor_keys(text) from public;
grant execute on function public.dispatch_ask_block_anchor_keys(text) to dispatch_app;
create function public.dispatch_comment_block_anchor_keys(document_id text) returns table (id uuid)
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select t.id
    from public.comments t
   where t.anchor->>'artifact_id' = document_id
     and t.anchor->>'block_id' is not null
     and t.anchor->>'block_id' <> ''
     and ((("t"."project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "t"."project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("t"."project_key" is null and ((select public.dispatch_viewer_open())))))
$$;
revoke all on function public.dispatch_comment_block_anchor_keys(text) from public;
grant execute on function public.dispatch_comment_block_anchor_keys(text) to dispatch_app;
