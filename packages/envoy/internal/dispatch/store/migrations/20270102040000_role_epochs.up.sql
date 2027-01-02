-- 20270102040000_role_epochs.up.sql
--
-- role_epochs holds the highest epoch of its holder under which an effect of each role was recorded.
-- role is the key of the role's claim (contracts.RoleClaimOf), so the forms of one name share a row.
-- role_epochs_key is the table's key, and rolefence.Raise's on conflict names it: it holds the role's
-- md5, since a role's name can be longer than the 2,704 bytes that an entry of an index holds.
-- holder_epoch only rises: rolefence.Raise writes it in the transaction of the effect and refuses an
-- effect with a lower one, whose holder another has followed. raised_at is when an effect last wrote
-- the row.
--
-- comment_deliveries.holder_epoch is the epoch under which session_id holds the role that the attempt
-- is for. It is null for an attempt that names no session, for one whose target is no role, and for
-- one that a build before this one wrote.
--
-- 20270102040001_message_deliveries_role_sends adds the same column to message_deliveries in a
-- transaction of its own, since one statement can read both tables and would deadlock with a
-- migration that locks them one after the other.
--
-- Expand only: a new table, and a nullable column with no default, which rewrites no row. The release
-- before this one neither reads nor writes any of it, so rolling back past this migration is an image
-- rollback alone.
create table role_epochs (
    role text not null,
    holder_epoch bigint not null check (holder_epoch > 0),
    raised_at timestamptz not null default now()
);

create unique index role_epochs_key on role_epochs (md5(role));

alter table comment_deliveries add column holder_epoch bigint;

grant select (role, holder_epoch, raised_at) on role_epochs to dispatch_reader;
grant select (holder_epoch) on comment_deliveries to dispatch_reader;
