-- Run by hand: drops the CI record of commit statuses with every row it holds. Only a build at or
-- after this migration reads or writes it, so roll the image back first; the backfill
-- (envoy-dispatch ci-backfill) reads the open heads' statuses again.
drop table ci_commit_status_by_creator;
drop table ci_commit_statuses;
