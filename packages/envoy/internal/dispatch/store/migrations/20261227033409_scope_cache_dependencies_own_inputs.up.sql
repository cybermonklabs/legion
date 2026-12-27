-- 20261227033409_scope_cache_dependencies_own_inputs.up.sql
--
-- A comment with no anchor or owner of its own records its ask, its reply_to comment and its own
-- issue's spec as dependencies together. A reader for whom that ask or reply_to comment is hidden
-- only by project or conversation access resolves the comment from its own remaining inputs
-- (refs.ScopeColumn): its reply chain when the ask is the hidden one, and its own issue's spec
-- when the reply_to comment is. The set stays a superset across readers.
--
-- Only the body of scope_cache_dependencies changes, so store.ScopeCacheManifest changes with it.
-- A build whose manifest differs from the stored definition refills the dependency projection
-- under its own definition before any reader trusts it (refs.ScopeCache.Pass), so facts the
-- earlier body recorded are never read as complete. An image rollback keeps this body: the
-- earlier build finds a manifest it does not know, records nothing, and reads with no projection
-- until the earlier body is restored.
set local lock_timeout = '500ms';

create or replace function public.scope_cache_dependencies(node_kind text, node_key text)
returns table (kind text, key text) language plpgsql stable as $$
declare
  held record;
  document uuid;
  holder text;
begin
  if node_kind = 'artifact' then
    return query select v.kind, v.key from public.artifacts a
      cross join lateral (values ('session'::text, a.session_id), ('session_mode'::text, 'projects'::text)) v (kind, key)
      where a.id = public.scope_cache_uuid(node_key) and a.project_key is null and a.session_id is not null;
  elsif node_kind = 'spec' then
    return query select 'artifact'::text, a.id::text from public.artifacts a where a.issue_key = node_key and a.is_primary limit 1;
  elsif node_kind = 'ask' then
    for held in select k.issue_key, k.artifact_id, k.block_artifact_id, k.anchor from public.asks k
        where k.id = public.scope_cache_uuid(node_key) loop
      if held.issue_key is not null then
        return query select 'issue'::text, held.issue_key::text;
      end if;
      if held.artifact_id is not null then
        return query select 'artifact'::text, held.artifact_id::text;
      end if;
      document := coalesce(held.block_artifact_id, public.scope_cache_uuid(held.anchor->>'artifact_id'), held.artifact_id);
      if document is not null then
        return query select 'artifact'::text, document::text;
      elsif held.issue_key is not null then
        return query select 'spec'::text, held.issue_key::text;
      end if;
    end loop;
  elsif node_kind = 'comment' then
    for held in select c.issue_key, c.artifact_id, c.ask_id, c.reply_to, c.replies_to_block, c.anchor
        from public.comments c where c.id = public.scope_cache_uuid(node_key) loop
      if held.issue_key is not null then
        return query select 'issue'::text, held.issue_key::text;
      end if;
      if held.artifact_id is not null then
        return query select 'artifact'::text, held.artifact_id::text;
      end if;
      document := coalesce(public.scope_cache_uuid(held.anchor->>'artifact_id'), held.artifact_id);
      if document is not null then
        return query select 'artifact'::text, document::text;
      else
        if held.ask_id is not null then
          return query select 'ask'::text, held.ask_id::text;
        end if;
        if held.reply_to is not null then
          return query select 'comment'::text, held.reply_to::text;
        end if;
        if held.issue_key is not null then
          return query select 'spec'::text, held.issue_key::text;
        end if;
      end if;
      holder := pg_catalog.split_part(held.replies_to_block, '/', 1);
      document := public.scope_cache_uuid(pg_catalog.split_part(pg_catalog.split_part(held.replies_to_block, '/', 2), '#', 1));
      if holder in ('artifact', 'ask', 'comment', 'message') and document is not null then
        return query select holder, document::text;
      end if;
    end loop;
  elsif node_kind = 'message' then
    for held in select m.issue_key from public.messages m
        where m.id = public.scope_cache_uuid(node_key) and m.issue_key is not null loop
      return query select 'issue'::text, held.issue_key::text;
      return query select 'spec'::text, held.issue_key::text;
    end loop;
  end if;
end $$;
