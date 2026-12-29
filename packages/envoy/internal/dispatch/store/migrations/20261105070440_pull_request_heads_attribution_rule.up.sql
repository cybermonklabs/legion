-- replaces: 20261105070440_pull_request_heads_attribution_rule.up.sql sha256:7b8e00ee7b3a07f06a8b2550d4120f615f030ad8fe840161f005f6648ba6f507
-- replaces: 20261105070440_pull_request_heads_attribution_rule.up.sql sha256:053dc3dd2f6586833dfb6c37f99d7b30de8be4fdcfcd98c09c5f7b9e71b1ee55
-- replaces: 20261105070440_pull_request_heads_attribution_rule.up.sql sha256:0b7b47e2a0dcf958b92cf96f993433046731f1172e40489d782f4c82ed842151
-- replaces: 20261105070440_pull_request_heads_attribution_rule.up.sql sha256:149cd3bf1a71f5ece9df7bedf2773c236b0fdbe4cabde80ca59475fdc2836dfc
-- replaces: 20261105070440_pull_request_heads_attribution_rule.up.sql sha256:d07b03632398928a3a64c3ef43dcc8302208ad1ca29f13a7ae20c1e558188803
alter table pull_request_heads add column attribution_rule integer not null default 0;

-- The merged arm's index follows the arm it serves. pull_request_heads_merged_unread
-- (20261102122300) was partial on `state = 'merged' and issue_key is null and checked_at is
-- null`; the new arm drops the checked_at half of that predicate, since it takes a merged row
-- credited to nobody whether or not a read has reached it, so the index drops it too and stays
-- partial on the two columns that still bound the arm.
--
-- Replacing it leaves the release before this one working, which is what the expand-then-
-- contract rule asks of a drop. That release's query is partial on all three columns, and its
-- predicate is a subset of the new index's, so the new index serves it — every row that query
-- wants is in it, with the one extra test on checked_at left to the recheck. And an index
-- decides a plan, never an answer: the release before this one would still answer that query
-- correctly from a sequential scan if the planner chose one.
--
-- `drop index` takes ACCESS EXCLUSIVE on pull_request_heads for the instant it unlinks the
-- index, and `create index` SHARE while it builds, both inside the runner's one transaction:
-- the table holds a row per pull request Dispatch has seen an event for, so the build reads
-- thousands of rows, not millions.
drop index pull_request_heads_merged_unread;
create index pull_request_heads_merged_unread on pull_request_heads (repo, number)
  where state = 'merged' and issue_key is null;
