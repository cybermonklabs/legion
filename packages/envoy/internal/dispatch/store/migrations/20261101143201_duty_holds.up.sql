-- replaces: 20261101143201_duty_holds.up.sql sha256:2bb23bad46427383233cbd305612fcfde83e1dd80ae42c50962f75b47a1ccb00
--
-- One holder per name, a lease a process keeps by renewing it (duty.Hold). The events outbox's
-- single publisher holds "dispatch-outbox" here, and other singleton duties can hold one name each.
-- The loop leases (duty.Exclusive, migration 0115) are session advisory locks,
-- which a process holds only while one connection stays open; a publisher holds its role for as
-- long as it runs, across every connection its pool replaces, so the lease is a row instead.
--
-- holder is a uuid that the holding duty draws when it is built: the outbox draws one at boot, and
-- each delivery intake draws its own. It is not the process's server_processes instance.
-- expires_at is when the hold lapses, on the database's clock: now() + the hold's TTL, written by
-- the statement that takes or renews it, or now() when its holder lapses it (duty.Hold.Lapse),
-- which keeps the row and its token for the next holder to read. Two processes' wall clocks differ
-- by whatever their hosts' do, so the database's is the one clock a lapse is judged by. A holder
-- takes a name whose row is absent, lapsed (expires_at <= now()) or already its own, in one
-- statement. token is free text the holder records (an intake's deliver subject; the outbox's
-- host and process id).
--
-- Release deletes the row and sends pg_notify('dispatch_duty_holds', name) in the same statement,
-- so a standby listening there takes the name at once rather than at the lapse.
--
-- A new table: nothing existing is read, locked or rewritten here, and the release before this
-- one neither reads nor writes it, which is what a rolling update requires of a migration
-- (`internal/dispatch/store/README.md`).
--
-- Each delivery intake holds one name per durable (`delivery.intakeHoldName`). While a take-over is
-- pending its token is `<subject> start=<seq>`, from just before deleting the durable until
-- creating it again at the recorded stream sequence (`intakeHoldToken` in
-- `internal/dispatch/delivery/held_durable.go`).
--
-- Its identifier is its UTC creation time, as for migrations added after the numbered series
-- closed (`internal/dispatch/store/README.md`).
-- replaces: 20261101143201_duty_holds.up.sql sha256:904026f998ef0fba819b48ab8da4f491ccbebf26a120cbdc05c1a885df0a8b8d
-- replaces: 20261101143201_duty_holds.up.sql sha256:f0de2b7809daf504ec0541db32090b20f96af2537b39a5c185d6cbd9fdcb4f2a
create table duty_holds (
    name text primary key,
    holder uuid not null,
    token text not null default '',
    expires_at timestamptz not null
);
