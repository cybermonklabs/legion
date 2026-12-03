-- 20261203083507_ci_check_maps.up.sql
--
-- Versioned CI check maps imported from each repository's .dispatch/ci-checks.yaml
-- (dispatch://INFRA-7388/spec#b-r-name-map). Each row is one version of the file:
--   id          record order; the newest row by id for a repository is the active map.
--   repo        the repository's canonical owner/name, lower-cased (the form
--               ciRepoScopeOf keys heads by).
--   commit_sha  the commit the importer read.
--   blob_sha    the file's git blob id, or '' where the commit holds no file.
--   app_id      the numeric id of the repository's CI GitHub App, or null where the
--               file names none (defaulting to GitHub Actions, 15368).
--   apps        JSON object mapping check-run name to numeric App id ({} where none).
--   entries     JSON object mapping old check-run name to an ordered array of mapped
--               check-run names ({} where none).
--   imported_at when the row was written.
-- Nothing updates or deletes a row: the importer inserts a row only when the file's
-- blob changes (or once with blob_sha '' when a commit holds no file).
--
-- A new table: nothing existing is read, locked or rewritten, and the release before
-- this one neither reads nor writes it, so it rolls beside this one
-- (cmd/dispatch/README.md, "Database migrations"). The census answers 0, and rolling
-- back past it is an image rollback alone.
create table ci_check_maps (
    id bigint generated always as identity primary key,
    repo text not null,
    commit_sha text not null,
    blob_sha text not null,
    app_id bigint,
    apps jsonb not null,
    entries jsonb not null,
    imported_at timestamptz not null default now(),
    unique (repo, commit_sha)
);

-- The read: the newest imported version of one repository's CI checks map.
create index ci_check_maps_repo_id on ci_check_maps (repo, id desc);
