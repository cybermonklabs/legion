-- 20261204153310_pull_request_heads_merged_by.up.sql
--
-- Who merged a pull request, and the fill that asks GitHub for it where no event named it
-- (dispatch://INFRA-7682, R2: a merge names its merger).
--
--   pull_request_heads.merged_by
--                      the GitHub login of the account that merged the pull request, as the
--                      `pull_request` envelope (merged_by) or GitHub's answer for the one pull
--                      request names it; null where the row is not merged or no write has carried
--                      one yet. A write that names none keeps the one the row holds
--                      (delivery's upsertHeadRow), and a merge event older than the row fills it
--                      where the row holds none (fillMergeFactsQuery).
--   pull_request_heads.merged_by_unreadable_at
--                      when GitHub's answer said the merged pull request has no merger, or that the
--                      pull request or its repository is gone or unreadable to the App: the fill
--                      (delivery/merger_fill.go) reads such a row no more. Null for every other row.
--   pull_request_heads.merged_by_tried_at
--                      when the fill last sent GitHub a read of the row, whatever GitHub answered,
--                      so the fill reads every row it has not tried before any row a second time.
--   github_request_allowances
--                      the count of GitHub requests a bounded reader has sent in the database's
--                      current minute, one row per reader, shared by every process: the fill takes
--                      each of its reads from the row `merger-fill` before the read is sent.
--
-- Each column is nullable with no default, so its statement writes the catalog alone and rewrites
-- no row, under pull_request_heads' ACCESS EXCLUSIVE lock from the alter table to the commit.
-- Neither trigger of the table reads any of them (pull_request_heads_unread_write,
-- pull_request_heads_older_read). github_request_allowances is new and empty. The release before
-- this one names its columns in every insert and update of a head row, so it reads and writes
-- none of them while it still serves (cmd/dispatch/README.md, "Database migrations"). The census
-- answers 0.
--
-- The way back is an image rollback alone. By hand, with no process of this release serving, the
-- block below also takes the schema back: it loses every stored merger, which the next boot of
-- this release fills again from the events it is sent and from GitHub.
--
-- drop table github_request_allowances;
-- alter table pull_request_heads drop column merged_by_tried_at, drop column merged_by_unreadable_at,
--   drop column merged_by;
-- delete from schema_migrations where version = 20261204153310;
alter table pull_request_heads
  add column merged_by text,
  add column merged_by_unreadable_at timestamptz,
  add column merged_by_tried_at timestamptz;

create table github_request_allowances (
    name text primary key,
    minute timestamptz not null,
    sent integer not null
);
