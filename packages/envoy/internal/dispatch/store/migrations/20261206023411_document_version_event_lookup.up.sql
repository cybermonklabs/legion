-- 20261206023411_document_version_event_lookup.up.sql
-- decisionread's shaped links name the event that wrote a visible document version. JSON
-- extraction is not leakproof: under the request role the expression index cannot key it.
-- As with the listed document/ask event lookups, the owner finds the event by a visible row's
-- key and returns its id alone. The document's own policy is checked here, too. No table is
-- written; PUBLIC gains no owner-write path. This catalog-only addition rolls beside old builds.
-- The body's first use of the version casts it to integer before text, so that the body, read
-- and planned on its own as a plan test reads it, takes its second parameter as the integer the
-- function declares, which `$2 = 1` below compares.
create function public.dispatch_document_version_event(document uuid, version integer)
returns table (id bigint)
language sql stable rows 1 security definer set search_path = pg_catalog, public
as $$
    select found.id
    from public.artifacts a
    cross join lateral (
        (select e.id from public.events e
         where e.type = 'artifact.version' and e.payload->>'artifact_id' = a.id::text
           and e.payload->'version'->>'number' = $2::integer::text
           and (e.issue_key = a.issue_key or e.artifact_id = a.id)
         order by e.id desc limit 1)
        union all
        (select e.id from public.events e
         where $2 = 1 and e.type = 'artifact.created' and e.payload->'artifact'->>'id' = a.id::text
           and (e.issue_key = a.issue_key or e.artifact_id = a.id)
         order by e.id desc limit 1)
        union all
        (select e.id from public.events e
         where $2 = 1 and a.is_primary and e.type = 'issue.created' and e.issue_key = a.issue_key
         order by e.id desc limit 1)
    ) found
    where a.id = $1 and ((select public.dispatch_caller_reads_every_row())
        or public.dispatch_artifact_visible(a.id))
    order by found.id desc limit 1
$$;
