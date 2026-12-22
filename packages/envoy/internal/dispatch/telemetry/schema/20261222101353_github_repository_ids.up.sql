-- GitHub's ids of the repository each row of GitHub's lane names (INFRA-979 row 76). From the
-- listener's release with this change, the payload of each webhook delivery that names a
-- repository carries GitHub's numeric id of it (repository_id) and its GraphQL node id
-- (repository_node_id) beside its owner/name: the listener's payload beside repo, and the marker
-- of a CI delivery too large to store whole beside repository. A CI delivery's copy on the lane
-- (notifications.github.<owner>.<repo>.ci.<event>.<token>) is GitHub's body whole, which names
-- both under repository (repository.id, repository.node_id), from every release. A name names a
-- repository only at the time of the delivery: a renamed repository's deliveries carry its new
-- name, and a repository made later under the old name, after the rename or a delete, carries that
-- name too, so events.github_deliveries' repository reads two repositories as one. The ids stay
-- with the one repository, so a read by them tells the two apart.
--
-- Each id is a column whose DEFAULT reads it from the stored payload: the payload's own field
-- where it has one, else GitHub's repository object's. events.github_deliveries_mv names neither
-- column, so ClickHouse computes both at each insert, and computes them at a read of a part
-- written before this migration: 0 and '' where the payload carries no id, as in a delivery an
-- older listener published and in a message of the lane that is no delivery, such as a checks
-- settlement Envoy makes. The sort key stays (repository, fact_key), so a row is still one
-- delivery by its key and no stored row changes.
--
-- events.github_deliveries_public lists the columns the table had when the view was made, so it is
-- made again to list the two, and legion_reader's grant on it is given again. It is made as
-- migration 20261222123001_github_deliveries_named_repository makes it, with that migration's
-- named_repository column, byte for byte: the runner applies every version a store has not
-- recorded, whatever its order, so a store that applied that migration first applies this one
-- after it, and the view this one makes must keep its filter. named_repository is the repository
-- a row names, from its payload where the row has none (a CI delivery's copy or marker), and the
-- view keeps no row that names none or names a private project's repository.
--
-- Every statement can run again over what it made: ALTER ... ADD COLUMN IF NOT EXISTS, CREATE OR
-- REPLACE VIEW and a GRANT.
ALTER TABLE events.github_deliveries
    ADD COLUMN IF NOT EXISTS repository_id UInt64 DEFAULT if(JSONHas(payload, 'repository_id'),
        toUInt64OrZero(JSONExtractString(payload, 'repository_id')), JSONExtractUInt(payload, 'repository', 'id'));

ALTER TABLE events.github_deliveries
    ADD COLUMN IF NOT EXISTS repository_node_id String DEFAULT if(JSONHas(payload, 'repository_node_id'),
        JSONExtractString(payload, 'repository_node_id'), JSONExtractString(payload, 'repository', 'node_id'));

ALTER TABLE events.github_deliveries
    ADD COLUMN IF NOT EXISTS named_repository String DEFAULT multiIf(repository != '', repository,
        JSONType(payload, 'repository') = 'String', lower(JSONExtractString(payload, 'repository')),
        lower(JSONExtractString(payload, 'repository', 'full_name')));

CREATE OR REPLACE VIEW events.github_deliveries_public
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT * FROM events.github_deliveries
WHERE (SELECT count() FROM events.project_visibility WHERE is_snapshot = 1) > 0
    AND named_repository != ''
    AND named_repository NOT IN (SELECT repository FROM events.private_repositories);

GRANT ON CLUSTER events SELECT ON events.github_deliveries_public TO legion_reader, legion_dispatch_reader;
