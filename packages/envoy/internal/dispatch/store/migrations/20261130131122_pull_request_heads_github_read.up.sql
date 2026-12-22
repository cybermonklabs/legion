-- 20261130131122_pull_request_heads_github_read.up.sql
--
-- Which pull_request_heads rows hold GitHub's own answer to a read of the pull request.
--
--   github_read_at  meant to be set on a row whose head_sha, state and event_at a read of GitHub
--                   wrote, with event_at GitHub's own updated_at for the pull request.
--                   20261130131126 reads its value as the moment that read began. No statement
--                   in Dispatch's Go code writes or reads the column, so it is null on every row,
--                   the rows the reconcile's own reads of GitHub write included.
--
-- The column is added nullable with no default, so every row stored before this migration reads
-- as one no read of GitHub wrote, and no row is rewritten. The release before this migration
-- names github_read_at in none of its statements: a row it inserts has github_read_at null, and
-- its upsert's `do update` leaves the column as it was.
--
-- The trigger pull_request_heads_unread_write takes the mark away from a marked row whose update
-- changes one of its facts and leaves github_read_at as it was, since such an update carries no
-- read of GitHub: the row is then unmarked (github_read_at null), unchecked (checked_at null) and
-- judged by no rule (attribution_rule 0). As this migration wrote the trigger, the facts were
-- head_sha, head_ref, base_ref, state, issue_key, attribution_source, title, url and event_at;
-- 20261130131125 took issue_key and attribution_source out of them. An update that changes no fact
-- (a stamp of checked_at, a write of the same answer) keeps the mark, and so does an update that
-- writes github_read_at. As this migration wrote the trigger, a foreign key's `on delete set null`
-- of issue_key was an update that changes a fact; since 20261130131125 it changes none. The
-- trigger does nothing to a row whose github_read_at is null, so it changes no row.
--
-- The migration has no non-transactional marker, so it runs in one transaction. Its first
-- statement adds a nullable column with no default, which writes the catalog alone in
-- milliseconds. It takes pull_request_heads' ACCESS EXCLUSIVE lock and holds it until the
-- commit, so every read and every write of a head row waits for the whole migration.
-- `create function` locks no table. `create trigger` takes SHARE ROW EXCLUSIVE on
-- pull_request_heads, a weaker lock than the one the transaction already holds. None of the three
-- reads a row, so the time the locks are held does not grow with the table.
-- Rolling back past this migration is an image rollback alone: the release before reads none of
-- it, and the trigger only ever clears the column of a row whose column is set.
-- replaces: 20261130131122_pull_request_heads_github_read.up.sql sha256:0bf1d5f180de5ab89002688b259c976fc91330a27a4278ba3405e08f20b353aa
-- replaces: 20261130131122_pull_request_heads_github_read.up.sql sha256:d76700d1294d093ddd02f88511e78c0d3d2add191177a51c178d157f8b7f48e6
alter table pull_request_heads add column github_read_at timestamptz;

create function pull_request_heads_unread_write() returns trigger language plpgsql as $$
begin
  if old.github_read_at is not null
     and new.github_read_at is not distinct from old.github_read_at
     and (new.head_sha, new.head_ref, new.base_ref, new.state, new.issue_key,
          new.attribution_source, new.title, new.url, new.event_at)
         is distinct from
         (old.head_sha, old.head_ref, old.base_ref, old.state, old.issue_key,
          old.attribution_source, old.title, old.url, old.event_at)
  then
    new.github_read_at := null;
    new.checked_at := null;
    new.attribution_rule := 0;
  end if;
  return new;
end $$;

create trigger pull_request_heads_unread_write before update on pull_request_heads
  for each row execute function pull_request_heads_unread_write();
