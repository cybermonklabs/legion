-- 20261223064553_ci_check_maps_entries_workflows.up.sql
--
-- The renames and the workflows of each version of a repository's .dispatch/ci-checks.yaml, beside
-- the columns 20261223064545_ci_check_maps gives ci_check_maps:
--
--     entries      a JSON object of each old check-run name to the check-run names that prove it
--                  now, in the file's order ({} where the file names none).
--     workflows    a JSON object of each check-run name to the workflow file whose runs prove it
--                  ({} where the file names none).
--
-- The architecture importer writes both with the rest of a new version, and cichecks.ReadHeads reads
-- them with the version each repository's head row names, in the same statement.
--
-- The default {} is a constant, so each add changes the catalog and rewrites no row. A row stored
-- before this migration, or stored while the release rolls by a build that writes neither column,
-- reads as a version that renames no job and names no workflow: such a build decodes the file with
-- yaml.v3's KnownFields and refuses one that holds checks or workflows, so no row it stores came
-- from a file that names either. The release before neither reads nor writes the columns. An image
-- rollback leaves them in place; no down migration is needed.
alter table ci_check_maps
    add column entries jsonb not null default '{}',
    add column workflows jsonb not null default '{}';
