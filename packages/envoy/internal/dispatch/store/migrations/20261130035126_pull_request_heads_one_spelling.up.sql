-- 20261130035126_pull_request_heads_one_spelling.up.sql
--
-- One head row for each pull request, whatever letter case its repository's name was written in
-- (INFRA-6535).
--
-- GitHub keeps the capitals of a repository's name in each event (Acme/Widgets), and the intake
-- keyed a pull request's head row by that spelling. A result's read-through keyed it by the
-- name of the issue's repository, which Dispatch stores in lower case (acme/widgets). The primary
-- key of pull_request_heads, (repo, number), compares the name exactly, so one pull request of
-- such a repository got two rows, one under each spelling, and the write that drops a row stored
-- under an old name dropped neither, because it compares the two names without case. From this
-- release on, each writer of a head row writes onto the row of the same pull request that is
-- stored under its repository's name in any letter case (delivery.Attributor's
-- upsertHeadUnderCanonicalName), so no new pair is made.
--
-- This merges each pair stored before into one row. Of the rows of one pull request whose names
-- are equal in any letter case, it keeps the row a read of GitHub wrote last (github_read_at),
-- else the row of GitHub's later update time (event_at), else the name first in byte order: the
-- row the writers of this release write onto (delivery.headKey). That row keeps its own facts.
-- Each other row of the pull request is deleted, and its texts row goes with it (on delete
-- cascade): its facts are those of another answer about the same pull request, older by that
-- order. A pull request of one row, and the rows of another repository's pull request of the same
-- number, are left as they are.
--
-- The delete reads pull_request_heads once, groups it by (lower(repo), number), and deletes by
-- the primary key, so it costs one read of the table and one probe for each row it deletes. It
-- takes ROW EXCLUSIVE on pull_request_heads and, through the cascade, on pull_request_texts. No
-- trigger of either table fires on a delete. No read of this release is in flight while the
-- migration runs.
--
-- The census answers 0 (its file says why). The release before writes head rows still while it
-- serves beside this one, and its intake keys a row by the event's spelling, so a pull request it
-- writes in that window can get a second row again; every reader of this release reads a pull
-- request's rows in any letter case and takes the one above, and this release's next write of
-- that pull request lands on that row. Rolling back past this migration is an image rollback
-- alone: the rows deleted are copies the release before writes again from the next event.
delete from pull_request_heads h
using (
  select r.repo, r.number
  from (
    select x.repo, x.number,
      row_number() over (partition by lower(x.repo), x.number
        order by x.github_read_at desc nulls last, x.event_at desc nulls last, x.repo collate "C") as place
    from pull_request_heads x
  ) r
  where r.place > 1
) d
where h.repo = d.repo and h.number = d.number;
