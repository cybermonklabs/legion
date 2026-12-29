-- The head of each issue's spec query: its requirement and check nodes, read by
-- internal/dispatch/specquery.
--
--   spec_query_heads  one row per issue on which a requirement or a check was written, made by
--                     the first such write and never deleted while the issue stands: the
--                     revision of the query, advanced by one by each write of the issue's
--                     requirement and check nodes; the sha256, in lower-case hex, of the canonical
--                     record of the settled nodes that write left (specquery.Record); the
--                     definition of that record (specquery.Definition); and the write's time.
--
-- The graph store's common writer (graphstore.Write and WriteEach) makes the row and advances it
-- in the transaction of the write (specquery.Advance). It takes the row for no key update before it
-- reads the nodes, so two writers of one issue's nodes advance it one after the other, and each
-- reads the nodes the one before it committed.
--
-- A new table that the release before neither reads nor writes, so it rolls beside this one
-- (internal/dispatch/store/README.md, "Rolling releases").
create table spec_query_heads (
    issue_key text primary key references issues (key) on delete cascade,
    revision bigint not null check (revision >= 0),
    digest text not null check (digest ~ '^[0-9a-f]{64}$'),
    definition text not null check (definition <> ''),
    changed_at timestamptz not null
);

do $$
begin
    if exists (select 1 from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        grant select (issue_key, revision, digest, definition, changed_at)
            on public.spec_query_heads to dispatch_reader;
    end if;
end
$$;
