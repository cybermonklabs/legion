-- 20261218170505_ci_check_maps.up.sql
--
-- The CI checks maps the architecture importer reads from each repository's
-- .dispatch/ci-checks.yaml, in two tables.
--
--   ci_check_maps
--                 one row for each distinct text of a repository's file:
--     id          the row's identity, which ci_check_map_heads.map_id names.
--     repo        the repository's owner/name, lower-cased (refs.RepoKey, the form the results read
--                 keys heads by).
--     commit_sha  the first commit at which the import read this version.
--     blob_sha    the file's git blob id, or '' where the commit holds no file.
--     app_id      the numeric id of the repository's CI GitHub App, or null where the
--                 file names none (defaulting to GitHub Actions, 15368).
--     apps        JSON object mapping check-run name to numeric App id ({} where none).
--     entries     JSON object mapping old check-run name to an ordered array of mapped
--                 check-run names ({} where none).
--     workflows   JSON object mapping check-run name to the path of the workflow file whose
--                 run proves it ({} where none).
--     imported_at when the row was written.
--                 The architecture importer inserts a row where a read finds a text the table
--                 does not hold for the repository (on conflict (repo, blob_sha) do nothing), so
--                 a commit whose file holds a text stored already adds none, and a commit with
--                 no file takes the one row whose blob_sha is ''. Nothing updates or deletes a
--                 row.
--
--   ci_check_map_heads
--                 one row for each repository, naming the version of its file that the newest
--                 read of the file found:
--     repo        the primary key, in the form of ci_check_maps.repo.
--     map_id      the ci_check_maps row of that version.
--     commit_sha  the commit at which that read found it.
--     updated_at  when the row last named another version.
--                 The architecture importer upserts a repository's row, in the transaction of
--                 the write that ends the sync, only where its read finds another version than
--                 the row names, so a branch that moves back to a commit imported before names
--                 that commit's version again. The results read takes each head's map from it.
--                 Nothing deletes a row.
--
-- Two new tables: nothing existing is read, locked or rewritten, and the release before this one
-- neither reads nor writes them, so it rolls beside this one (cmd/dispatch/README.md, "Database
-- migrations"). Rolling back past it is an image rollback alone: an earlier build ignores the
-- tables.
create table ci_check_maps (
    id bigint generated always as identity primary key,
    repo text not null,
    commit_sha text not null,
    blob_sha text not null,
    app_id bigint,
    apps jsonb not null,
    entries jsonb not null,
    workflows jsonb not null,
    imported_at timestamptz not null default now(),
    -- The lookup of a version by its blob id, and the key that keeps one row for each text.
    unique (repo, blob_sha)
);

create table ci_check_map_heads (
    repo text primary key,
    map_id bigint not null references ci_check_maps (id),
    commit_sha text not null,
    updated_at timestamptz not null default now()
);
