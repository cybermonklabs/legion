-- 20261210180438_owner_lookup_document_anchor_target_asks.up.sql — ids of asks whose anchor
-- targets one document, independent of the document an ask block names.
--
-- Docs' anchor reads run on joined request transactions as well as the system store. JSON
-- extraction, regex and uuid casts on asks' own columns are not leakproof, so under row security
-- a direct read loses asks_anchor_artifact_id's Index Cond. This owner lookup uses migration
-- 0148's exact guarded expression and partial predicate. The guard leaves uppercase and
-- uncastable artifact ids unmatched without raising; block_artifact_id does not change the match.
-- dispatch_document_anchored_asks instead keys the block document first, and
-- dispatch_document_block_anchors requires a block_id, so neither answers this set.
--
-- The caller supplies a canonical document id it holds under its document owner's lock. The
-- function returns ids alone, applies no new visibility rule and writes nothing. Docs re-reads
-- those asks by primary key under the caller's RLS, retaining the original text comparison,
-- mark and state filters and ordering. Hidden rows therefore stay hidden. Like the existing
-- anchored-comments lookup it is SQL, stable, parallel safe, rows 10, with search_path pinned
-- and its table schema-qualified. PUBLIC keeps EXECUTE by store's reviewedPublicCalls rule:
-- this is read-only and answers nothing the read login cannot itself read. The role
-- migration grants dispatch_app EXECUTE explicitly too. The catalog check holds its grants.
--
-- Only the catalog is changed: applying this migration reads or rewrites no table row, takes
-- no lock above ACCESS SHARE on an existing table. It expands the
-- schema; the previous release names no such function, so rollback is an image rollback.
create function public.dispatch_document_anchor_target_asks(artifact uuid)
returns table (id uuid)
language sql stable parallel safe rows 10 security definer set search_path = pg_catalog, public
as $$
	select id from public.asks
	where anchor is not null
	  and (case when anchor->>'artifact_id' ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (anchor->>'artifact_id')::uuid end) = $1
$$;
