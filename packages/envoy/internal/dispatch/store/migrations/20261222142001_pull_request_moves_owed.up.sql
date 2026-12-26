-- 20261222142001_pull_request_moves_owed.up.sql
--
-- The rows of pull_request_heads that the parent pull requests move owes a check: each row whose
-- url names a pull request of another repository with the row's own number, and that has no
-- read_via. The release before keyed such a row under a fork for a pull request of the fork's parent
-- (20261222142000_pull_request_heads_read_via), and the move takes it to the parent's own key once
-- a read of GitHub shows it is the parent's (delivery.Reconcile.ReadParentPullRequests). A write
-- owes the check, and the check settles it, so a row no write has changed since its check is never
-- read again.
--
--   pull_request_heads_moves_to(repo, number, url, read_via)
--             the repository, as the url spells it, of the pull request a row's url names, where
--             the move checks the row; null for every other row. The url must match
--             refs.PullRequestURLPattern, whose text the function holds, with the row's own number
--             and a repository other than the row's, compared without case, and a name other than
--             `.` and `..`.
--
--   pull_request_moves_owed  each row owed a check, by its key.
--     repo, number  the row, as pull_request_heads keys it.
--     revision      a value new at each owe, an insert or the owe of a row owed already. The move
--                   reads it with the row and settles the owe only while it still has that value,
--                   so an owe made while the move reads GitHub stands for the next pass.
--
-- An insert of a row the function names a repository for owes the row's check, and so does an
-- update that changes its key, its url or its read_via and leaves it one. Nothing else owes it,
-- so the head pass's stamp of a read and every other write of a column the move does not read
-- owe none. The move settles the owe of a row it moved, of a row of a repository the App is
-- installed on, of a row a read refused, and of a row the function names no repository for any
-- more, a row gone among them; a row whose check failed stays owed. The trigger keeps no owe
-- current with a later write: a row it owes and a later write takes out of the rule stays owed
-- until the move reads it and settles it without a call to GitHub.
--
-- The last statement owes the check of each row stored before this migration, once. `create
-- trigger` takes SHARE ROW EXCLUSIVE on pull_request_heads until the commit, which holds off every
-- write of the table, so no row is written between the trigger and that statement's read of every
-- row. The read is one scan of the table, under the same lock.
--
-- The release before this one neither reads nor writes pull_request_moves_owed. Its writes of
-- pull_request_heads run the trigger, so a row it keys under a fork while a release rolls is owed
-- its check, which this release makes once every live process serves this build. Rolling back past
-- this migration is an image rollback alone: the trigger then owes the check of each row the
-- release rolled back to keys under a fork, and the next release checks them
-- (internal/dispatch/store/README.md, "Rolling releases").
create function pull_request_heads_moves_to(repo text, number integer, url text, read_via text)
returns text language sql immutable as $$
  select m.part[1] || '/' || m.part[2]
  from (select regexp_match(url, '^[hH][tT][tT][pP][sS]://[gG][iI][tT][hH][uU][bB]\.[cC][oO][mM]/([A-Za-z0-9][A-Za-z0-9_-]{0,38})/([A-Za-z0-9._-]+)/pull/([1-9][0-9]{0,8})$') as part) m
  where read_via is null and m.part is not null and m.part[3]::integer = number
    and m.part[2] not in ('.', '..')
    and lower(m.part[1] || '/' || m.part[2]) <> lower(repo)
$$;

create table pull_request_moves_owed (
    repo text not null,
    -- Pull-request numbers already use integer in pull_request_heads.number.
    -- squawk-ignore prefer-bigint-over-int
    number integer not null,
    revision bigint generated always as identity,
    primary key (repo, number)
);

create function pull_request_moves_owe() returns trigger language plpgsql as $$
begin
  insert into pull_request_moves_owed (repo, number) values (new.repo, new.number)
  on conflict (repo, number) do update set revision = default;
  return null;
end $$;

create trigger pull_request_moves_owe_insert after insert on pull_request_heads
  for each row when (pull_request_heads_moves_to(new.repo, new.number, new.url, new.read_via) is not null)
  execute function pull_request_moves_owe();

create trigger pull_request_moves_owe_update after update of repo, number, url, read_via on pull_request_heads
  for each row when ((old.repo, old.number, old.url, old.read_via) is distinct from (new.repo, new.number, new.url, new.read_via)
    and pull_request_heads_moves_to(new.repo, new.number, new.url, new.read_via) is not null)
  execute function pull_request_moves_owe();

insert into pull_request_moves_owed (repo, number)
select repo, number from pull_request_heads
where pull_request_heads_moves_to(repo, number, url, read_via) is not null;
