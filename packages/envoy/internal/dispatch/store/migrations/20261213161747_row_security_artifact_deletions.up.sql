-- 20261213161747_row_security_artifact_deletions.up.sql
-- artifact_deletions follows its artifact_id (class D), including the retained count after a
-- restore. The non-forced policy leaves the owner, earlier builds and read logins unchanged.
-- The grant is explicit for an upgrade that already applied the request-role migration before
-- this table existed; a fresh database also receives its blanket and default table grants.
--
-- ENABLE ROW LEVEL SECURITY and CREATE POLICY change only the catalog, taking ACCESS EXCLUSIVE
-- on artifact_deletions for this short transaction, bounded by the runner's lock_timeout. No
-- other application table is locked, read or rewritten. An image rollback leaves this policy
-- and its grants in place; an earlier owner-login build keeps all retained data and access.
--
-- The mark's immediate row triggers call question_document_bump, whose EXECUTE is deliberately
-- withheld from dispatch_app. Like the other question-revision trigger functions, their function
-- runs as owner with a pinned search_path, passing only OLD and NEW artifact_id to the bump.
-- Delete and restore still write the mark as dispatch_app; no request can call the bump directly.
alter table public.artifact_deletions enable row level security;
create policy viewer on public.artifact_deletions for all to public
    using ((select not dispatch_request_role())
        or (select dispatch_viewer_open() and not dispatch_viewer_private())
        or dispatch_artifact_visible(artifact_deletions.artifact_id))
    with check ((select not dispatch_request_role())
        or (select dispatch_viewer_open() and not dispatch_viewer_private())
        or dispatch_artifact_visible(artifact_deletions.artifact_id));
grant select, insert, update, delete on public.artifact_deletions to dispatch_app;
alter function public.artifact_deletions_question_revisions() security definer;
alter function public.artifact_deletions_question_revisions() set search_path = pg_catalog, public;

-- Both shadow lookups receive only the document key from a mark read under viewer row security.
-- JSON extraction is not leakproof, so these stable owner reads preserve events_artifact_deleted.
-- OFFSET 0 keeps the cut and subtype outside the document-keyed scan: neither events_created_at
-- nor the partial index's id order may replace the bound on this document's events. Generic plans
-- keep that bound for every caller and cut. PUBLIC may execute these read-only functions, as it
-- may execute dispatch_artifact_renamed_after; they expose only their keyed document's events.
-- CREATE FUNCTION locks no application table and rewrites no row. Earlier builds name neither
-- function, so leaving them behind requires no rollback step.
create function public.dispatch_artifact_deletes_at(artifact text, cut timestamptz)
returns table (id bigint)
language sql stable parallel safe rows 10 security definer set search_path = pg_catalog, public
set plan_cache_mode = force_generic_plan
as $$
    select e.id from (
        select id, type, created_at from public.events
        where payload->'artifact'->>'id' = $1::text
            and type in ('artifact.removed', 'artifact.restored') offset 0
    ) e where e.type = 'artifact.removed' and e.created_at <= $2::timestamptz
$$;

create function public.dispatch_artifact_deletion_at(artifact text, cut timestamptz)
returns table (type text, created_at timestamptz, actor jsonb)
language sql stable parallel safe rows 1 security definer set search_path = pg_catalog, public
set plan_cache_mode = force_generic_plan
as $$
    select e.type, e.created_at, e.actor from (
        select id, type, created_at, actor from public.events
        where payload->'artifact'->>'id' = $1::text
            and type in ('artifact.removed', 'artifact.restored') offset 0
    ) e where e.created_at <= $2::timestamptz order by e.id desc limit 1
$$;
