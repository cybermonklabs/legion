-- 20261221131500_related_rows_by_key.up.sql
--
-- related_comments_by_id, related_asks_by_id, related_messages_by_id and related_issues_by_key read
-- the rows of one table whose key is in an array: the related-item check's reads of every matched
-- comment, ask and message, and of the issues of those posts and of its documents near the page
-- (api.relatedCoordination). They are functions, not scans in the check's text, for one setting:
--
-- - The check computes each array in its own statement, and the planner reckons an array it cannot
--   see at ten keys, so it reads one by an index scan: one heap page after another, in key order,
--   each read waiting for the last. On a copy of production, cold, on a node of 1.34 ms a random
--   read, a check whose word ties 699 comments read them so in 1.6 s. With plain index scans off,
--   the planner reads the array by one bitmap heap scan, which reads the same pages in page order
--   with reads in flight ahead of it: 1.0 s.
-- - Turning index scans off for the check's whole statement turned its other reads into sorts and
--   wider scans, so the setting has to hold for these reads alone.
--
-- PostgreSQL never inlines a function that sets a setting: it plans the function's statement on
-- its own under the setting and restores it when the function returns, so no other read of the
-- check runs under it. search_path is pg_catalog, and each table is named with its schema, so no
-- object of another schema stands in for one.
--
-- `create function` changes no row and takes no lock on these tables stronger than ACCESS SHARE,
-- which the validator of each function's body takes, and no build that serves while a release rolls
-- calls them but the one that ships with them.
create function public.related_comments_by_id(ids uuid[])
returns table (id uuid, issue_key text, artifact_id uuid, anchor jsonb, created_at timestamptz, deleted_at timestamptz)
language sql stable
set enable_indexscan = off
set search_path = pg_catalog
as $$
  select c.id, c.issue_key, c.artifact_id, c.anchor, c.created_at, c.deleted_at from public.comments c where c.id = any(ids)
$$;

create function public.related_asks_by_id(ids uuid[])
returns table (id uuid, issue_key text, artifact_id uuid, block_artifact_id uuid, block_id text, anchor jsonb, created_at timestamptz)
language sql stable
set enable_indexscan = off
set search_path = pg_catalog
as $$
  select k.id, k.issue_key, k.artifact_id, k.block_artifact_id, k.block_id, k.anchor, k.created_at from public.asks k where k.id = any(ids)
$$;

create function public.related_messages_by_id(ids uuid[])
returns table (id uuid, issue_key text, deleted_at timestamptz)
language sql stable
set enable_indexscan = off
set search_path = pg_catalog
as $$
  select m.id, m.issue_key, m.deleted_at from public.messages m where m.id = any(ids)
$$;

create function public.related_issues_by_key(keys text[])
returns table (key text, title text, status text, updated_at timestamptz, project_key text)
language sql stable
set enable_indexscan = off
set search_path = pg_catalog
as $$
  select i.key, i.title, i.status, i.updated_at, i.project_key from public.issues i where i.key = any(keys)
$$;
