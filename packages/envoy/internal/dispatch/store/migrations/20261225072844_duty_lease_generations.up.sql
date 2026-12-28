-- The generation of each lease or hold name whose holder fences its writes (duty.AdvanceGeneration):
-- a holder advances its name's generation once it holds the lease or hold, before its first write,
-- and each fenced write reads the row for share in its own transaction and writes nothing once the
-- generation has moved past the holder's (duty.BeginFenced). The advance's row lock waits for every
-- open fenced write of an earlier holder, so such a write commits before the advance or finds the
-- new generation. A row is written only by an advance and never deleted.
--
-- A new table: nothing existing is read, locked or rewritten here, and the release before this one
-- neither reads nor writes it, which is what a rolling update requires of a migration
-- (`internal/dispatch/store/README.md`, "Rolling releases"). During the roll a holder of the release
-- before writes as it did and advances no generation, so a successor of this release fences only
-- the holders of this release.
--
-- Rolling Dispatch back past it is an image rollback alone. By hand, with no process of a release
-- that carries it serving, the table goes with
--   drop table duty_lease_generations;
--   delete from schema_migrations where version = 20261225072844;
create table duty_lease_generations (
    name text primary key,
    generation bigint not null
);
