-- 20261224183158_request_keys_holder.up.sql
--
-- request_keys.holder names the claim that holds a key: a value of the sequence
-- request_keys_holder, which a claim's insert and each takeover draw, so no two claims of a login
-- and key ever hold the same one. Every statement that checks the holder (api/request_keys.go,
-- api/recovery_handle.go) matches holder as well as attempt: the takeover, the lease renewal, the
-- commit mark, the recovery point, the stored answer and the release.
-- attempt alone does not tell two claims apart: an insert takes its default, 1, again once a
-- release has deleted the row. An old holder whose key a repeat took over, and then freed with an
-- unstored answer such as 503 WRITE_CONFLICT, would otherwise match the row of the next claim
-- under the key, and its late write would commit beside that claim's. created_at cannot tell them
-- apart either: its default is now(), its transaction's start, which two claims can share.
--
-- The previous release names its insert columns and never names holder, so its claims take the
-- default too. It matches attempt alone, as before, and its takeover leaves holder as it was but
-- moves attempt, which this release's statements also match. A row claimed before this migration
-- holds a null holder, which a takeover matches with "is not distinct from" and replaces.
-- A rollback is an image rollback alone: the previous release reads neither the column nor the
-- sequence.
--
-- The column is nullable, and its default is set after the add, so no stored row is rewritten.
-- The add holds ACCESS EXCLUSIVE on request_keys until the migration's transaction commits,
-- bounded by the runner's lock_timeout (pgmigrate.LockTimeout).
alter table request_keys add column holder bigint;

create sequence request_keys_holder owned by request_keys.holder;

alter table request_keys alter column holder set default nextval('request_keys_holder');

grant select (holder) on request_keys to dispatch_reader;
