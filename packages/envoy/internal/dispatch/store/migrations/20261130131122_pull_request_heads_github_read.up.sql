-- 20261130131122_pull_request_heads_github_read.up.sql
--
-- Which pull_request_heads rows hold GitHub's own answer to a read of the pull request.
--
--   github_read_at  when a read of GitHub wrote the row's head_sha, state and event_at, with
--                   event_at GitHub's own updated_at for the pull request; null where no read of
--                   GitHub wrote what the row holds.
--
-- The column is added nullable with no default, so every row stored before this migration reads
-- as one no read of GitHub wrote, and no row is rewritten. The release before this migration
-- names github_read_at in none of its statements: a row it inserts has github_read_at null, and
-- its upsert's `do update` leaves the column as it was.
--
-- The trigger pull_request_heads_unread_write takes the mark away from a marked row whose update
-- changes one of its facts and leaves github_read_at as it was, since such an update carries no
-- read of GitHub: the row is then unmarked (github_read_at null), unchecked (checked_at null) and
-- judged by no rule (attribution_rule 0). The facts are head_sha, head_ref, base_ref, state,
-- issue_key, attribution_source, title, url and event_at. An update that changes no fact (a stamp
-- of checked_at, a write of the same answer) keeps the mark, and so does an update that writes
-- github_read_at. A foreign key's `on delete set null` of issue_key is an update that changes a
-- fact. The trigger does nothing to a row whose github_read_at is null.
--
-- Adding a nullable column with no default writes the catalog alone, under pull_request_heads'
-- ACCESS EXCLUSIVE lock for milliseconds. `create function` locks no table. `create trigger`
-- takes SHARE ROW EXCLUSIVE on pull_request_heads until the commit, so a write of a head row waits
-- for that moment while a read does not. None of the three reads a row, so the time the locks are
-- held does not grow with the table.
-- Rolling back past this migration is an image rollback alone: the release before reads none of
-- it, and the trigger only ever clears the column of a row whose column is set.
-- replaces: 20261130131122_pull_request_heads_github_read.up.sql sha256:0bf1d5f180de5ab89002688b259c976fc91330a27a4278ba3405e08f20b353aa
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
