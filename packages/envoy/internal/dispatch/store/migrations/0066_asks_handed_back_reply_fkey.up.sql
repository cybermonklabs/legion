-- 0066_asks_handed_back_reply_fkey.up.sql
-- replaces: 0066_asks_handed_back_reply_fkey.up.sql sha256:f2b34807389adc9846f8c2d76ab2b2b532db66742063efed81721403e1871b11
-- replaces: 0066_asks_handed_back_reply_fkey.up.sql sha256:a073457816da87a24a5552b00f75ab8844cad0ae95ab34e3b5fdd3b5e4c2ab84
-- replaces: 0066_asks_handed_back_reply_fkey.up.sql sha256:ea910f94d9eb204fb7c1d742f375d491e8274ab2dd6bf6c089b80854d2cdacb8
-- replaces: 0066_asks_handed_back_reply_fkey.up.sql sha256:31b51de6069fac6eb1bf12bdb55d81138f8ddff69180d11fe89455b8d7d5d469
-- asks.handed_back_reply_id (0064) names a comment: the reply a hand-back answered.
--
-- Adding a foreign key takes SHARE ROW EXCLUSIVE on both tables, asks and comments, which waits
-- behind a write to either table but not behind a read. The key is a migration of its own because
-- 0064 holds asks ACCESS EXCLUSIVE, which a read of asks waits behind: added there, it would hold
-- that lock while it waited for comments, and a comment write that went on to read asks would
-- deadlock with it. Every row is null here, since only a binary that has applied this migration
-- writes the column, so the key is validated as it is added.
--
-- A transaction that writes comments and then writes asks (accepting a suggestion, or a document
-- edit under a comment's anchor, whose version moves the approval request) can still close a
-- cycle with this migration while it waits for comments. Under pgmigrate.LockTimeout either side
-- can then lose: Postgres checks a session for a deadlock once, deadlock_timeout (1 s by default)
-- after it starts to wait, so a write that closes the cycle within that second fails this
-- migration, and one that closes it later fails itself, answered 500. Half a second, shorter than
-- deadlock_timeout, makes this migration give up first instead, before either check runs: it
-- gives up with 55P03, applying nothing, the comment write finishes, and the runner's next attempt
-- (pgmigrate.RetryLockTimeouts), or the next boot with DISPATCH_MIGRATE_STEP off or the next
-- `envoy-dispatch migrate` with it on, applies it. The cost is that a comment write holding
-- comments past half a second on every attempt fails the migration run those attempts belong to.
--
-- Migrations `0064`–`0066` let an approval request follow its document's versions. This migration
-- sets its own `lock_timeout` of 500 ms. An autovacuum of either table fails the migration run if
-- it holds the table through every attempt at the runner's first lock and Postgres does not cancel
-- it: an anti-wraparound one, or a routine one where `deadlock_timeout` is not shorter than the
-- first lock's effective bound (`pgmigrate.FirstLockTimeout`, capped by `pgmigrate.LockTimeout`).
-- In the routine case the first lock gives up before Postgres cancels the autovacuum.
--
-- `0053`'s check guarantees every approval ask a `version` to backfill from; the other two
-- migrations in `0064`–`0066` change no row.
set local lock_timeout = '500ms';

alter table asks
    add constraint asks_handed_back_reply_id_fkey foreign key (handed_back_reply_id) references comments(id);
