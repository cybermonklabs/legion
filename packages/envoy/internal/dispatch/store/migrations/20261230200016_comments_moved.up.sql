-- 20261230200016_comments_moved.up.sql
--
-- comments.moved marks the comment of a message: one that the bridge made from a message of the
-- release before this one, under the message's own id (message_comments_make, 20261230200104). The
-- insert that makes the comment sets it, and nothing changes it. No other comment is marked, a
-- reply that this release writes in such a comment's thread among them, since it has no message.
--
-- The column has a constant default, which writes one pg_attribute row with the default as every
-- stored row's value and rewrites no row (20261109120000's header). The release before this one
-- names its columns in every insert, so its rows take the default, false, which is true of each of
-- them, and it serves on this schema. Adding the column takes ACCESS EXCLUSIVE on comments until
-- commit, and every read and write of comments waits behind it for the moment of the catalog write.
-- Half a second, shorter than deadlock_timeout, makes this migration give up first with 55P03,
-- having applied nothing, and the runner tries it again within its retry budget
-- (pgmigrate.RetryLockTimeouts). Rolling back past it is an image rollback alone.
set local lock_timeout = '500ms';

alter table comments add column moved boolean not null default false;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (moved) on comments to dispatch_reader;
  end if;
end
$$;
