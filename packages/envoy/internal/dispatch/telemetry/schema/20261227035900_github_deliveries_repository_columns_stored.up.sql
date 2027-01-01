-- events.github_deliveries' three repository columns, stored in the parts written before the
-- columns were added (INFRA-979, INFRA-9398).
--
-- 20261222101353_github_repository_ids and 20261222123001_github_deliveries_named_repository added
-- named_repository, repository_id and repository_node_id, each with a DEFAULT that reads payload. A
-- part written before them holds none of the three, so ClickHouse computes them from the part's
-- payloads at each read, and events.github_deliveries_public filters every read by
-- named_repository. Measured through that view on 2026-12-27: rows received on 26 December read 38
-- bytes a row and rows received on 18 December 1,098, and a count of all 3.77 million rows read
-- 2.2 GB.
--
-- MATERIALIZE COLUMN writes the three into those parts from the same DEFAULT expressions, so no
-- answer changes. One ALTER is one mutation. The statement sets no mutations_sync, so ClickHouse
-- answers once the mutation is queued, and each replica runs it in the background: the runner's
-- request does not wait for it. It can run again, with the same result: ClickHouse leaves a DEFAULT
-- column that a Wide part already holds as it is, and writes a Compact part's data file again with
-- the same values.
--
-- Preferably after by_kind_time's MATERIALIZE PROJECTION: if both are pending, ClickHouse may
-- rewrite whole parts once, with the same result. REFERENCE.md, "GitHub's parsed pull request and
-- review fields", says how to see whether that step has finished. Nothing here checks it.
ALTER TABLE events.github_deliveries
    MATERIALIZE COLUMN named_repository,
    MATERIALIZE COLUMN repository_id,
    MATERIALIZE COLUMN repository_node_id;
