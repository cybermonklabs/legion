-- The repositories of the projects not marked public, as 20261217065554_events_store's view of this
-- name says, but of two snapshot rows of one project that share the greatest (event_id, written_at)
-- the repositories of both count. Several Dispatch processes write these rows, naming a repository
-- on an issue makes no event of its own, and written_at counts milliseconds, so two such rows can
-- list different repositories, neither of them all; argMax over the rows took either one, and
-- GitHub's and the CI lane's views then showed the rows of a repository that only the other lists.
--
-- The statement can run again.
CREATE OR REPLACE VIEW events.private_repositories
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT DISTINCT arrayJoin(repositories) AS repository
FROM (
    SELECT project_key, argMax(instant_repositories, (event_id, written_at)) AS repositories
    FROM (
        SELECT project_key, event_id, written_at, groupArrayArray(repositories) AS instant_repositories
        FROM events.project_visibility
        WHERE is_snapshot = 1
        GROUP BY project_key, event_id, written_at
    )
    GROUP BY project_key
)
WHERE project_key NOT IN (SELECT project_key FROM events.public_projects);
