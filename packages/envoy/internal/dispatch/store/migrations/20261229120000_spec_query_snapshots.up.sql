-- The stored snapshots of an issue's spec query, read by internal/dispatch/specanswer.
--
--   spec_query_snapshots  one row per revision of an issue's spec query that an approval request
--                         or a review recorded, written once and never changed: the revision; the
--                         sha256, in lower-case hex, of the canonical record of the settled nodes
--                         at that revision (specquery.Record), its definition and the record
--                         itself; the whole answer of the requirements read at that revision
--                         (specanswer.Answer) and the version of that answer's shape; and when it
--                         was taken.
--
-- specanswer.TakeSnapshot writes the row while it holds the issue's spec_query_heads row for share,
-- so no write of the issue's query commits between its read of the head and its read of the query.
--
-- A new table that the release before neither reads nor writes, so it rolls beside this one
-- (internal/dispatch/store/README.md, "Rolling releases").
create table spec_query_snapshots (
    issue_key text not null references spec_query_heads (issue_key) on delete cascade,
    revision bigint not null check (revision >= 0),
    digest text not null check (digest ~ '^[0-9a-f]{64}$'),
    definition text not null check (definition <> ''),
    record bytea not null,
    answer jsonb not null check (jsonb_typeof(answer) = 'object'),
    answer_version integer not null check (answer_version > 0),
    taken_at timestamptz not null,
    primary key (issue_key, revision)
);

do $$
begin
    if exists (select 1 from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        grant select (issue_key, revision, digest, definition, record, answer, answer_version, taken_at)
            on public.spec_query_snapshots to dispatch_reader;
    end if;
end
$$;
