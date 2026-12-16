-- pgmigrate:non-transactional
-- The index of the announcements not yet published, built concurrently:
-- server_build_announcements_unpublished on server_build_announcements (seq) holds the rows whose
-- published_at is null: none once every announcement has reached the stream, which is the state of
-- every pass but the few around a release. An announcer's pass reads whether any row is
-- unpublished (startup's readAnnouncementsQuery), and a publish reads those rows in seq order; no
-- row is ever deleted, one is added each release, so without the index each of those reads scans
-- every announcement the fleet has made.
--
-- It is built `concurrently`, outside the runner's transaction, as an index on an existing table
-- is (internal/dispatch/store/README.md): the build takes SHARE UPDATE EXCLUSIVE, which no
-- announcer's insert or publish waits on. It is the one statement of this file because pgmigrate
-- admits exactly one concurrent index build in a non-transactional migration
-- (pgmigrate/nontransactional.go). It is a performance index: nothing depends on it, and until it
-- is built the reads answer the same without it. A build that fails leaves an INVALID index of
-- this name, which the runner drops and builds again at the next attempt
-- (pgmigrate/nontransactional.go, dropOwnLeftover).
--
-- Its way back is 20261216063740_build_announcements_unpublished.down.sql, which an operator runs
-- by hand.
create index concurrently if not exists server_build_announcements_unpublished
    on server_build_announcements (seq)
    where published_at is null;
