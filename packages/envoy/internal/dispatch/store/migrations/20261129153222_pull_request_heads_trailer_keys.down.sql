-- 20261129153222_pull_request_heads_trailer_keys.down.sql
--
-- The rollback an operator runs by hand: it drops the two columns the migration added. A release
-- that writes them (delivery.UpsertPullRequestHead names them in its insert) fails every pull
-- request write once they are gone, so this is run only with every such release gone; the release
-- before this migration names neither. Dropping a column is a catalog change that rewrites no row,
-- under ACCESS EXCLUSIVE on pull_request_heads until the commit.
alter table pull_request_heads
    drop column attribution_body_trailer_keys,
    drop column attribution_commit_trailer_keys;
