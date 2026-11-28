-- 20261128191029_pull_request_heads_merged_unread_any_issue.up.sql
--
-- The index behind the unread term of the reconcile's merged arm, which now takes a merged row no
-- read has reached whatever its issue (delivery.ListStalePullRequestHeads): an incomplete write
-- of a head row (a `pull_request` envelope naming no head repository or carrying a cut body, or a
-- commit read GitHub refused) keeps the row's issue and leaves the row unread
-- (delivery.UpsertPullRequestHead), and such a merged row is offered again so a read of the whole
-- pull request decides its issue. 20261111060005 made the index partial on `state = 'merged' and
-- issue_key is null and checked_at is null`, so a merged row that kept an issue was in no index of
-- the arm; this one leaves it partial on `state = 'merged' and checked_at is null`.
--
-- Replacing an index leaves the release before this one working, which is what the expand-then-
-- contract rule asks of a drop (cmd/dispatch/README.md, "Database migrations"). That release's
-- unread term is `state = 'merged' and issue_key is null and checked_at is null`, which implies
-- this predicate, so every row it wants is in the new index, with the test on issue_key left to
-- the recheck. And an index decides a plan, never an answer: that release would answer the same
-- rows from a sequential scan if the planner chose one.
--
-- `drop index` takes ACCESS EXCLUSIVE on pull_request_heads for the instant it unlinks the index,
-- and `create index` SHARE while it builds, both inside the runner's one transaction: the table
-- holds a row per pull request Dispatch has seen an event for, so the build reads thousands of
-- rows, not millions. The census answers 0: this migration refuses and rewrites no row.
drop index pull_request_heads_merged_unread;
create index pull_request_heads_merged_unread on pull_request_heads (repo, number)
  where state = 'merged' and checked_at is null;
